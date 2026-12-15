package supervisor

import (
	"context"
	"log/slog"
	"syscall"
	"time"

	"github.com/fmotalleb/the-one/internal/process"
)

func (m *Manager) shutdown(ctx context.Context) {
	defer m.publish()
	const pollInterval = 10 * time.Millisecond
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	order := m.cfg.Order
	for i := len(order) - 1; i >= 0; i-- {
		s := m.services[order[i]]
		for _, slot := range s.slots {
			if slot.child != nil {
				slot.state = Stopping
				slot.child.Signal(syscall.SIGTERM)
			}
		}
		if alive(s) {
			m.publish()
		}
		for alive(s) {
			select {
			case <-ctx.Done():
				m.killAll()
				return
			case <-tick.C:
			}
		}
		for _, slot := range s.slots {
			if slot.state == Stopping {
				slot.state = Stopped
			}
		}
	}
}

func alive(s *service) bool {
	for _, slot := range s.slots {
		if slot.child != nil && slot.child.GroupAlive() {
			return true
		}
	}
	return false
}

func (m *Manager) killAll() {
	slog.Warn("forcing shutdown")
	var children []*process.Child
	for _, s := range m.services {
		for _, slot := range s.slots {
			if slot.child != nil {
				slot.child.Signal(syscall.SIGKILL)
				children = append(children, slot.child)
			}
		}
	}
	for _, child := range children {
		<-child.Done
	}
	for _, s := range m.services {
		for _, slot := range s.slots {
			if slot.child != nil {
				slot.state = Stopped
			}
		}
	}
}
