package events

import (
	"context"
	"log/slog"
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

// LiveReadFloor answers the id at or below which no event can still be open, from which a live
// reader of the log starts. It waits for bootMark, the channel that closes once the process's boot
// mark is in m or could not be taken; nil waits for none.
func (m *EventMarks) LiveReadFloor(ctx context.Context, horizon *Horizon, bootMark <-chan struct{}) (int64, error) {
	if bootMark != nil {
		select {
		case <-bootMark:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	floor, ok, _, err := m.WriterFloor(ctx, horizon)
	if err != nil {
		return 0, err
	}
	if !ok && floor == 0 {
		slog.Warn("dispatch: a live reader's start reads the whole event log: an event insert of this database has been open since before every mark this process keeps, and no horizon is proven or persisted")
	}
	return floor, nil
}

// LogWasReset forgets what m and horizon say of the log before its reset.
func (m *EventMarks) LogWasReset(horizon *Horizon) {
	horizon.Reset()
	m.forget()
}
