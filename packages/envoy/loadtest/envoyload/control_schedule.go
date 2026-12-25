package envoyload

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// scheduleTrace holds what a step's schedule planned and when each of its actions ran. The C6 and
// C7 controls of finding 5 store it; it is not for merge.
type scheduleTrace struct {
	mu      sync.Mutex
	planned []tracedAction
	start   time.Time
}

type tracedAction struct {
	kind           string
	at             time.Duration
	requests       int
	started, ended time.Time
	err            string
}

func (t *scheduleTrace) plan(actions []tracedAction, start time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.planned, t.start = actions, start
}

func (t *scheduleTrace) ran(i int, started, ended time.Time, err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.planned[i].started, t.planned[i].ended = started, ended
	if err != nil {
		t.planned[i].err = err.Error()
	}
}

type traceBin struct {
	FromS           int            `json:"from_s"`
	Planned         map[string]int `json:"planned"`
	Started         map[string]int `json:"started"`
	PlannedRequests int            `json:"planned_requests"`
	StartedRequests int            `json:"started_requests"`
	BusyMS          map[string]int `json:"busy_ms"`
	MaxLagMS        int            `json:"max_lag_ms"`
}

type traceSlow struct {
	Kind     string  `json:"kind"`
	AtS      float64 `json:"at_s"`
	LagMS    int     `json:"lag_ms"`
	TookMS   int     `json:"took_ms"`
	Requests int     `json:"requests"`
	Error    string  `json:"error,omitempty"`
}

type traceRecord struct {
	Phase   string      `json:"phase"`
	Step    int         `json:"step"`
	Start   time.Time   `json:"start"`
	Bins    []traceBin  `json:"bins"`
	Slowest []traceSlow `json:"slowest"`
}

// record sums the trace in 10-second bins: planned by each action's offset, started by when it
// began, and the time each kind held the loop. Slowest is the 60 actions that held it longest.
func (t *scheduleTrace) record(phase string, step int) traceRecord {
	const width = 10 * time.Second
	t.mu.Lock()
	defer t.mu.Unlock()
	out := traceRecord{Phase: phase, Step: step, Start: t.start}
	bin := func(offset time.Duration) *traceBin {
		i := int(offset / width)
		for len(out.Bins) <= i {
			out.Bins = append(out.Bins, traceBin{FromS: len(out.Bins) * int(width/time.Second),
				Planned: map[string]int{}, Started: map[string]int{}, BusyMS: map[string]int{}})
		}
		return &out.Bins[i]
	}
	var slow []traceSlow
	for _, a := range t.planned {
		b := bin(a.at)
		b.Planned[a.kind]++
		b.PlannedRequests += a.requests
		if a.started.IsZero() {
			continue
		}
		offset, took := a.started.Sub(t.start), a.ended.Sub(a.started)
		lag := int((offset - a.at) / time.Millisecond)
		b = bin(max(offset, 0))
		b.Started[a.kind]++
		b.StartedRequests += a.requests
		b.BusyMS[a.kind] += int(took / time.Millisecond)
		b.MaxLagMS = max(b.MaxLagMS, lag)
		slow = append(slow, traceSlow{a.kind, a.at.Seconds(), lag, int(took / time.Millisecond), a.requests, a.err})
	}
	slices.SortFunc(slow, func(a, b traceSlow) int { return cmp.Compare(b.TookMS, a.TookMS) })
	out.Slowest = slow[:min(len(slow), 60)]
	return out
}

func messageTrace(message ProfileMessage) (string, int) {
	kind, requests := "message", 1
	for _, group := range message.Recipients {
		if group.Kind != "service_durable" {
			requests += len(group.IDs)
		} else if len(group.IDs) > 0 {
			kind = "message+fetch"
		}
	}
	return kind, requests
}

// risingRamp drops actions from the schedule's first ramp so that each list's rate rises evenly
// from 0 at the clock to its full rate at the ramp's end: of the actions planned near offset t it
// keeps the share t/ramp, spread evenly in time order.
func risingRamp(s Schedule, ramp time.Duration) Schedule {
	s.Churn = rise(s.Churn, ramp, func(c ProfileChurn) time.Duration { return c.At })
	s.Registrations = rise(s.Registrations, ramp, func(r ProfileRegistration) time.Duration { return r.At })
	s.Messages = rise(s.Messages, ramp, func(m ProfileMessage) time.Duration { return m.At })
	s.RoleSends = rise(s.RoleSends, ramp, func(r ProfileRoleSend) time.Duration { return r.At })
	s.Webhooks = rise(s.Webhooks, ramp, func(w ProfileWebhook) time.Duration { return w.At })
	s.QuestionMaps = rise(s.QuestionMaps, ramp, func(at time.Duration) time.Duration { return at })
	return s
}

func rise[T any](items []T, ramp time.Duration, at func(T) time.Duration) []T {
	var kept []T
	share := 0.0
	for _, item := range items {
		if offset := at(item); offset < ramp {
			before := int(share)
			if share += float64(offset) / float64(ramp); int(share) == before {
				continue
			}
		}
		kept = append(kept, item)
	}
	return kept
}
