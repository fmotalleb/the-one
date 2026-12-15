package supervisor

import "slices"

// Snapshot is immutable after publication. API requests never access live slots.
type Snapshot struct {
	Services map[string]Status `json:"services"`
	Count    int               `json:"count"`
}

// Status aggregates the current instances of a single service.
type Status struct {
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	State     string           `json:"state"`
	Instances []InstanceStatus `json:"instances"`
}

// InstanceStatus describes a slot across restarts.
type InstanceStatus struct {
	Index   int    `json:"index"`
	PID     int    `json:"pid,omitempty"`
	State   string `json:"state"`
	Retries int    `json:"retries"`
}

// Snapshot returns the latest published state for read-only use.
func (m *Manager) Snapshot() *Snapshot { return m.snapshot.Load() }

func (m *Manager) publish() {
	snap := &Snapshot{Count: len(m.services), Services: make(map[string]Status, len(m.services))}
	for name, s := range m.services {
		entry := Status{Name: name, Type: s.cfg.Type, State: Waiting}
		for _, slot := range s.slots {
			inst := InstanceStatus{Index: slot.index, State: slot.state, Retries: slot.retries}
			if slot.child != nil && slot.state != Stopped {
				inst.PID = slot.child.PID
			}
			entry.Instances = append(entry.Instances, inst)
			if priority(slot.state) > priority(entry.State) {
				entry.State = slot.state
			}
		}
		if s.ready && entry.State != Failed && entry.State != Stopping && entry.State != Stopped {
			entry.State = Healthy
		}
		snap.Services[name] = entry
	}
	m.snapshot.Store(snap)
}

func priority(state string) int {
	return slices.Index([]string{Waiting, Healthy, Stopped, Starting, Backoff, Running, Stopping, Failed}, state)
}
