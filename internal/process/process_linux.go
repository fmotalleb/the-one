// Package process owns all child waits in the Linux supervisor process.
package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Spec launches argv directly. Each child runs in a separate process group.
type Spec struct {
	Command        []string
	Dir            string
	Env            []string
	Stdout, Stderr string
	Capture        *os.File
}

type Child struct {
	PID  int
	Done <-chan struct{}
	done chan struct{}
	// ExitCode becomes readable once Done is closed.
	ExitCode int
}

// Manager must be the only wait owner, including for short-lived probes.
type Manager struct {
	mu       sync.Mutex
	children map[int]*Child
	sig      chan os.Signal
	stop     chan struct{}
	done     chan struct{}
}

func New() *Manager {
	m := &Manager{
		children: make(map[int]*Child), sig: make(chan os.Signal, 1),
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	signal.Notify(m.sig, syscall.SIGCHLD)
	go m.loop()
	return m
}

func (m *Manager) loop() {
	defer close(m.done)
	m.reap()
	for {
		select {
		case <-m.sig:
			m.reap()
		case <-m.stop:
			m.reap()
			return
		}
	}
}

func (m *Manager) Close() {
	signal.Stop(m.sig)
	close(m.stop)
	<-m.done
}

// Drain every available exit on each signal because SIGCHLD is coalesced.
func (m *Manager) reap() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || pid == 0 {
			if err != nil && !errors.Is(err, syscall.ECHILD) {
				slog.Error("wait4", "error", err)
			}
			return
		}
		child, ok := m.children[pid]
		if !ok {
			slog.Debug("reaped orphan", "pid", pid)
			continue
		}
		delete(m.children, pid)
		child.ExitCode = status.ExitStatus()
		if status.Signaled() {
			child.ExitCode = 128 + int(status.Signal())
		}
		close(child.done)
	}
}

func (m *Manager) Start(ctx context.Context, s Spec) (*Child, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.Command) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	path := s.Command[0]
	if !strings.ContainsRune(path, '/') {
		var err error
		path, err = exec.LookPath(path)
		if err != nil {
			return nil, err
		}
	}
	out := s.Capture
	if out == nil {
		f, err := output(s.Stdout, s.Dir, os.Stdout)
		if err != nil {
			return nil, err
		}
		out = f
		defer closeOutput(out)
	}
	stderr, err := output(s.Stderr, s.Dir, os.Stderr)
	if err != nil {
		return nil, err
	}
	defer closeOutput(stderr)
	attr := &os.ProcAttr{
		Dir: s.Dir, Env: s.Env, Files: []*os.File{nil, out, stderr},
		Sys: &syscall.SysProcAttr{Setpgid: true},
	}
	// Serialize spawn and registration with wait4, even if the process exits
	// before StartProcess returns.
	m.mu.Lock()
	defer m.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	p, err := os.StartProcess(path, s.Command, attr)
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	child := &Child{PID: p.Pid, Done: done, done: done}
	m.children[p.Pid] = child
	_ = p.Release()
	return child, nil
}

func output(name, dir string, fallback *os.File) (*os.File, error) {
	switch name {
	case "":
		return fallback, nil
	case "stdout":
		return os.Stdout, nil
	case "stderr":
		return os.Stderr, nil
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(dir, name)
	}
	return os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
}

func closeOutput(f *os.File) {
	if f != os.Stdout && f != os.Stderr {
		_ = f.Close()
	}
}

func (c *Child) Signal(sig syscall.Signal) {
	err := syscall.Kill(-c.PID, sig)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		slog.Error("signal process group", "pid", c.PID, "error", err)
	}
}

func (c *Child) GroupAlive() bool {
	return !errors.Is(syscall.Kill(-c.PID, 0), syscall.ESRCH)
}
