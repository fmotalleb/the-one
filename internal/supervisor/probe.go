package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/fmotalleb/the-one/internal/config"
	"github.com/fmotalleb/the-one/internal/process"
)

const maxProbeOutput = 64 << 10

func (m *Manager) probe(ctx context.Context, s *service) error {
	p := s.cfg.HealthCheck
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	var err error
	for i := 0; i < p.Attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(p.Interval):
			}
		}
		if err = m.check(ctx, s, p); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return err
}

func (m *Manager) check(ctx context.Context, s *service, p *config.Probe) error {
	switch p.Type {
	case "tcp":
		conn, err := new(net.Dialer).DialContext(ctx, "tcp", p.Address)
		if err != nil {
			return err
		}
		return conn.Close()
	case "http":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Address, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return errors.New(resp.Status)
		}
		if p.Pattern != nil {
			body, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeOutput))
			if err != nil {
				return err
			}
			if !p.Pattern.Match(body) {
				return errors.New("HTTP body did not match")
			}
		}
		return nil
	default:
		return m.commandProbe(ctx, s, p)
	}
}

func (m *Manager) commandProbe(ctx context.Context, s *service, p *config.Probe) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	child, err := m.processes.Start(ctx, process.Spec{
		Command: p.Command, Dir: s.cfg.WorkingDir, Env: s.env, Capture: writer, Stderr: os.DevNull,
	})
	_ = writer.Close()
	if err != nil {
		return err
	}
	output := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(io.LimitReader(reader, maxProbeOutput))
		output <- data
		_, _ = io.Copy(io.Discard, reader)
	}()
	select {
	case <-ctx.Done():
		child.Signal(syscall.SIGKILL)
		<-child.Done
		return ctx.Err()
	case <-child.Done:
		child.Signal(syscall.SIGKILL)
	}
	if !slices.Contains(p.OKExitCodes, child.ExitCode) {
		return fmt.Errorf("probe exited %d", child.ExitCode)
	}
	select {
	case data := <-output:
		if p.Pattern != nil && !p.Pattern.Match(data) {
			return errors.New("probe output did not match")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
