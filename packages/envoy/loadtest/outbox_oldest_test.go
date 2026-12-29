package main

import (
	"testing"
	"time"
)

func TestSharedRunOldestMinuteStates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		state string
		age   time.Duration
		want  measureState
	}{
		{"empty database", "none", 0, measurePass},
		{"fresh oldest owner", "owed", time.Second, measurePass},
		{"late oldest owner", "owed", 3 * time.Second, measureFail},
		{"bounded read failed", "unavailable", 0, measureUnmeasured},
		{"partial owed read", "partial", 0, measureUnmeasured},
	} {
		t.Run(c.name, func(t *testing.T) {
			var readings []outboxOldestRead
			for i := range 12 {
				at := winStart.Add(time.Duration(i*5) * time.Second)
				r := outboxOldestRead{ObservedAt: at, State: c.state}
				if c.state == "owed" {
					r.EventID, r.Owner, r.Since = new(int64(42)), new("COPY-1"), new(at.Add(-c.age))
					r.Destinations = []outboxOldestDestination{{Kind: "task_dependency", Key: "COPY-2"}}
				}
				if c.state == "unavailable" {
					r.Error = new("deadline exceeded")
				}
				readings = append(readings, r)
			}
			m := outboxOldestMeasure(readings, winStart, winStart.Add(time.Minute), "")
			if m.State != c.want || (c.want == measureUnmeasured && m.Value != nil) {
				t.Fatalf("oldest minute = %+v, want %s", m, c.want)
			}
			if c.want != measureUnmeasured && (m.Basis == nil || m.Basis.Total != 12) {
				t.Fatalf("independent oldest read basis = %+v", m.Basis)
			}
		})
	}
	if m := outboxOldestMeasure(nil, winStart, winStart.Add(time.Minute), ""); m.State != measureUnmeasured || m.Value != nil {
		t.Fatalf("missing oldest file = %+v", m)
	}
}
