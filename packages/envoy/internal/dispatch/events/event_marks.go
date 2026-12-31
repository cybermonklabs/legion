package events

import (
	"context"
	"sync"
)

const eventMarksKept = 32

type EventMarks struct {
	mu     sync.Mutex
	boot   Mark
	recent []Mark
}

func (m *EventMarks) SetBoot(mark Mark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.boot = mark
}

func (m *EventMarks) add(mark Mark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.recent) >= eventMarksKept {
		kept := m.recent[:0]
		for i, mark0 := range m.recent {
			if i%2 == 0 {
				kept = append(kept, mark0)
			}
		}
		m.recent = kept
	}
	m.recent = append(m.recent, mark)
}

func (m *EventMarks) forget() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recent = nil
}

func (m *EventMarks) candidates() []Mark {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Mark, 0, len(m.recent)+1)
	for i := len(m.recent) - 1; i >= 0; i-- {
		out = append(out, m.recent[i])
	}
	if m.boot.Xid != 0 {
		out = append(out, m.boot)
	}
	return out
}

func (m *EventMarks) WriterFloor(ctx context.Context, horizon *Horizon) (floor int64, ok bool, newest int64, err error) {
	mark, err := horizon.Mark(ctx)
	if err != nil {
		return 0, false, 0, err
	}
	m.add(mark)
	floor, ok, err = horizon.WriterFloor(ctx, m.candidates()...)
	if err != nil || ok {
		return floor, ok, mark.Newest, err
	}
	persisted, err := horizon.Persisted(ctx)
	return max(floor, persisted), false, mark.Newest, err
}
