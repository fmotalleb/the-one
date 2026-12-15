// Package supervisor coordinates the service graph through a single event loop.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fmotalleb/the-one/internal/config"
	"github.com/fmotalleb/the-one/internal/notify"
	"github.com/fmotalleb/the-one/internal/process"
)

// Service states exposed through the status API and metrics.
const (
	Waiting  = "waiting"
	Starting = "starting"
	Running  = "running"
	Healthy  = "healthy"
	Backoff  = "backoff"
	Failed   = "failed"
	Stopping = "stopping"
	Stopped  = "stopped"
)

type service struct {
	name                    string
	cfg                     *config.Service
	env                     []string
	slots                   []*instance
	dependents              []*service
	started, ready, pending bool
}

type instance struct {
	svc               *service
	index             int
	state             string
	child             *process.Child
	cancel            context.CancelFunc
	failure           error
	retries           int
	backoff, previous time.Duration
}

type eventKind int

const (
	exited eventKind = iota
	probed
	expired
	retry
)

type event struct {
	kind  eventKind
	slot  *instance
	child *process.Child
	err   error
}

// Manager owns one container's scheduling and shutdown lifecycle.
type Manager struct {
	cfg       *config.Config
	services  map[string]*service
	events    chan event
	processes *process.Manager
	workers   sync.WaitGroup
	snapshot  atomic.Pointer[Snapshot]
	failed    *service
}

// New builds the dependency index from validated configuration and resolved environments.
func New(cfg *config.Config, envs map[string][]string) *Manager {
	m := &Manager{cfg: cfg, services: make(map[string]*service), events: make(chan event)}
	for _, name := range cfg.Order {
		spec := cfg.Services[name]
		s := &service{name: name, cfg: spec, env: envs[name]}
		m.services[name] = s
		for _, key := range spec.Requires {
			parent := m.services[key]
			if !slices.Contains(parent.dependents, s) {
				parent.dependents = append(parent.dependents, s)
			}
		}
	}
	m.publish()
	return m
}

// Run owns the process manager for the lifetime of the container.
func (m *Manager) Run(ctx context.Context, force <-chan os.Signal) error {
	m.processes = process.New()
	defer m.processes.Close()
	work, cancel := context.WithCancel(ctx)
	err := m.loop(work)
	cancel()
	m.publish()
	shutdown, stop := context.WithTimeout(context.Background(), m.cfg.ShutdownTimeout)
	defer stop()
	if m.failed != nil {
		m.workers.Go(func() {
			const alertTimeout = 5 * time.Second
			alerts, finish := context.WithTimeout(shutdown, alertTimeout)
			defer finish()
			notify.Failure(alerts, m.cfg.Contacts, m.failed.cfg.Notify, m.failed.name, err)
		})
	}
	go func() {
		select {
		case <-force:
			stop()
		case <-shutdown.Done():
		}
	}()
	m.shutdown(shutdown)
	m.workers.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (m *Manager) loop(ctx context.Context) error {
	for _, name := range m.cfg.Order {
		s := m.services[name]
		if len(s.cfg.Requires) == 0 {
			if err := m.start(ctx, s); err != nil {
				return err
			}
		}
	}
	for {
		m.publish()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-m.events:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := m.handle(ctx, e); err != nil {
				return err
			}
		}
	}
}

func (m *Manager) start(ctx context.Context, s *service) error {
	s.started = true
	s.ready = false
	s.pending = false
	s.slots = make([]*instance, s.cfg.Instances)
	for i := range s.slots {
		s.slots[i] = &instance{svc: s, index: i, state: Starting}
	}
	for _, slot := range s.slots {
		if err := m.launch(ctx, slot); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) launch(ctx context.Context, slot *instance) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s := slot.svc
	spec := s.cfg
	slot.failure = nil
	child, err := m.processes.Start(ctx, process.Spec{
		Command: spec.Command, Dir: spec.WorkingDir, Env: s.env, Stdout: spec.Stdout, Stderr: spec.Stderr,
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return m.restart(ctx, slot, err)
	}
	slot.child = child
	slot.state = Running
	slog.Info("started", "service", s.name, "instance", slot.index, "pid", child.PID, "retry", slot.retries)
	watch, cancel := context.WithCancel(ctx)
	slot.cancel = cancel
	m.workers.Go(func() {
		select {
		case <-child.Done:
			m.send(watch, event{kind: exited, slot: slot, child: child})
		case <-watch.Done():
		}
	})
	if spec.Type == config.Normal {
		if spec.HealthCheck == nil {
			return m.healthy(ctx, slot)
		}
		m.workers.Go(func() {
			err := m.probe(watch, s)
			m.send(watch, event{kind: probed, slot: slot, child: child, err: err})
		})
	} else if spec.Timeout > 0 {
		m.after(watch, spec.Timeout, event{kind: expired, slot: slot, child: child, err: errors.New("shot timed out")})
	}
	return nil
}

func (m *Manager) send(ctx context.Context, e event) {
	select {
	case m.events <- e:
	case <-ctx.Done():
	}
}

func (m *Manager) after(ctx context.Context, d time.Duration, e event) {
	m.workers.Go(func() {
		select {
		case <-time.After(d):
			m.send(ctx, e)
		case <-ctx.Done():
		}
	})
}

func (m *Manager) handle(ctx context.Context, e event) error {
	slot := e.slot
	if e.kind == retry {
		return m.launch(ctx, slot)
	}
	if slot.child != e.child {
		return nil
	}
	if e.kind == exited {
		return m.exit(ctx, slot)
	}
	// A probe result or timeout that arrives after exit is stale.
	select {
	case <-e.child.Done:
		return nil
	default:
	}
	if e.err != nil {
		slot.failure = e.err
		e.child.Signal(syscall.SIGKILL)
		return nil
	}
	return m.healthy(ctx, slot)
}

func (m *Manager) exit(ctx context.Context, slot *instance) error {
	child := slot.child
	slot.cancel()
	slot.child = nil
	// Clean up descendants before allowing the slot to be reused.
	child.Signal(syscall.SIGKILL)
	s := slot.svc
	slog.Info("exited", "service", s.name, "instance", slot.index, "code", child.ExitCode)
	if slot.failure == nil && child.ExitCode != 0 {
		slot.failure = fmt.Errorf("exit code %d", child.ExitCode)
	}
	if s.cfg.Type != config.Normal && slot.failure == nil {
		return m.healthy(ctx, slot)
	}
	slot.state = Backoff
	s.ready = s.cfg.Type == config.Normal && slices.ContainsFunc(s.slots, func(i *instance) bool { return i.state == Healthy })
	return m.restart(ctx, slot, slot.failure)
}

func (m *Manager) restart(ctx context.Context, slot *instance, cause error) error {
	policy := slot.svc.cfg.Restart
	if cause != nil {
		if policy.Count != nil && slot.retries >= *policy.Count {
			slot.state = Failed
			m.failed = slot.svc
			return fmt.Errorf("service %s instance %d exhausted %d retries: %w", slot.svc.name, slot.index, slot.retries, cause)
		}
		slot.retries++
	} else {
		slot.retries = 0
		slot.previous, slot.backoff = 0, 0
	}
	slot.state = Backoff
	delay := slot.nextDelay(policy)
	slog.Warn("restart scheduled", "service", slot.svc.name, "instance", slot.index, "delay", delay, "cause", cause)
	m.after(ctx, delay, event{kind: retry, slot: slot})
	return nil
}

func (slot *instance) nextDelay(policy config.Restart) time.Duration {
	switch {
	case slot.backoff == 0:
		slot.backoff = policy.Delay
	case policy.MaxDelay-slot.backoff < slot.previous:
		slot.backoff = policy.MaxDelay
	default:
		slot.previous, slot.backoff = slot.backoff, slot.previous+slot.backoff
	}
	return slot.backoff
}

func (m *Manager) healthy(ctx context.Context, slot *instance) error {
	slot.state = Healthy
	s := slot.svc
	if s.cfg.Type != config.Normal {
		for _, other := range s.slots {
			if other.state != Healthy {
				return nil
			}
		}
	}
	if s.ready {
		return nil
	}
	s.ready = true
	slog.Info("healthy", "service", s.name)
	for _, dep := range s.dependents {
		if dep.started {
			if dep.cfg.Type != config.MultiShot {
				continue
			}
			dep.pending = true
		}
		if err := m.maybeStart(ctx, dep); err != nil {
			return err
		}
	}
	if s.pending {
		return m.maybeStart(ctx, s)
	}
	return nil
}

func (m *Manager) maybeStart(ctx context.Context, s *service) error {
	if s.started && !s.ready {
		return nil
	}
	for _, name := range s.cfg.Requires {
		if !m.services[name].ready {
			return nil
		}
	}
	return m.start(ctx, s)
}
