package rolemove

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// Mover runs Next against the stores. Check says, one sentence each, what stands in the way of a move to the role service
// that no side shows. Report hears each decision before it is carried out. Both can be nil.
type Mover struct {
	Notes    Notes
	Listener Side
	Service  Side
	State    State
	Check    func(ctx context.Context) []string
	Report   func(Decision)

	next    Decision
	results []WriteResult
}

const pause = 100 * time.Millisecond

// Run takes decisions until the move ends, or until ctx does. A mover that is stopped leaves the group as it is: a
// replica of the role service gives up its stop, and a new start goes on from the groups' records.
func (m *Mover) Run(ctx context.Context) (Decision, error) {
	idle := false
	for {
		d := m.Decide(ctx, time.Now)
		if m.Report != nil {
			m.Report(d)
		}
		if d.End != "" {
			return d, nil
		}
		wait := time.Until(d.Until)
		if len(d.Actions) == 0 && idle {
			wait = max(wait, pause)
		}
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
			}
		}
		if err := ctx.Err(); err != nil {
			return d, err
		}
		idle = true
		if len(d.Actions) > 0 {
			m.Act(ctx)
			idle = slices.ContainsFunc(m.results, func(r WriteResult) bool { return r.State == WriteUnknown })
		}
	}
}

// Decide reads what the last decision asked for, and takes the next one. now is asked once everything is read.
func (m *Mover) Decide(ctx context.Context, now func() time.Time) Decision {
	in := Input{Results: m.results}
	if m.next.Check {
		in.Checked = new([]string)
		if m.Check != nil {
			*in.Checked = m.Check(ctx)
		}
	}
	var reads sync.WaitGroup
	if m.next.Notes {
		reads.Go(func() { in.Notes = new(m.Notes.Read(ctx)) })
	}
	for i, request := range m.next.Sides {
		if request != nil {
			reads.Go(func() { in.Sides[i] = new([2]Side{m.Listener, m.Service}[i].Read(ctx, *request)) })
		}
	}
	reads.Wait()
	in.Now = now()
	m.next = Next(m.State, in)
	m.State = m.next.State
	return m.next
}

// Act carries out the writes of the last decision, and waits for the answers to all of them.
func (m *Mover) Act(ctx context.Context) {
	m.results = make([]WriteResult, len(m.next.Actions))
	var writes sync.WaitGroup
	for i, a := range m.next.Actions {
		writes.Go(func() { m.results[i] = m.write(ctx, a) })
	}
	writes.Wait()
	m.next = Decision{State: m.State}
}

func (m *Mover) write(ctx context.Context, a Action) WriteResult {
	side := m.Listener
	if a.Side == rolelease.SideService {
		side = m.Service
	}
	switch a.Kind {
	case ActionNote:
		return m.Notes.Write(ctx, a.Note)
	case ActionCutoff:
		return side.WriteCutoff(ctx, a.Cutoff)
	case ActionCopy:
		return side.WriteCopy(ctx, a.Copy)
	case ActionNotice:
		return side.WriteNotice(ctx, a.Notice)
	case ActionHolder:
		return side.WriteHolder(ctx, a.Holder)
	case ActionDelete:
		return side.Delete(ctx, a.Delete)
	case ActionLane:
		return side.MarkLane(ctx, a.Lane)
	}
	return side.EndUnread(ctx, a.End)
}
