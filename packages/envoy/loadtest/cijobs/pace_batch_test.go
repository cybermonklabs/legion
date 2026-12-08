package cijobs

import (
	"testing"
	"time"
)

func TestTransientBackoffSurvivesABatchBoundary(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	p := NewPacer(clock, PaceState{})
	for _, delay := range []time.Duration{2, 4, 8, 16, 32} {
		p.BeginBatch()
		d := p.Observe(Answer{Status: 503}, nil)
		if d.Action != Backoff || d.Delay != delay*time.Second {
			t.Fatalf("new batch lost transient streak: delay=%s want=%s", d.Delay, delay*time.Second)
		}
		now = d.NextAt
		p = NewPacer(clock, p.State)
	}
	p.BeginBatch()
	d := p.Before(false)
	if d.Action != EndBatch || d.Exit != 10 || !d.NextAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("fifth backoff did not yield for five minutes: %+v", d)
	}
	p = NewPacer(clock, p.State)
	p.BeginBatch()
	if d := p.Before(false); d.Action != Pause {
		t.Fatalf("five-minute pause not durable: %+v", d)
	}
	now = d.NextAt
	p = NewPacer(clock, p.State)
	p.BeginBatch()
	if d := p.Before(false); d.Action != Continue || p.State.Failures != 0 {
		t.Fatalf("transient cycle never cleared: %+v %+v", d, p.State)
	}
}
