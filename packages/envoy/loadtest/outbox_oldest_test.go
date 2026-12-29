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
					r.ReadDurationSeconds = &outboxOldestDurations{Total: new(0.1)}
				}
				if c.state == "unavailable" {
					r.Error = new("deadline exceeded")
				}
				readings = append(readings, r)
			}
			m := outboxOldestMeasure(readings, winStart, winStart.Add(time.Minute), "", 0)
			if m.State != c.want || (c.want == measureUnmeasured && m.Value != nil) {
				t.Fatalf("oldest minute = %+v, want %s", m, c.want)
			}
			if c.want != measureUnmeasured && (m.Basis == nil || m.Basis.Total != 12) {
				t.Fatalf("independent oldest read basis = %+v", m.Basis)
			}
		})
	}
	if m := outboxOldestMeasure(nil, winStart, winStart.Add(time.Minute), "", 0); m.State != measureUnmeasured || m.Value != nil {
		t.Fatalf("missing oldest file = %+v", m)
	}
}

func TestSharedRunOldestFutureBoundUsesTheObservedReadDuration(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		skew time.Duration
		want measureState
	}{{time.Millisecond, measurePass}, {20 * time.Millisecond, measurePass}, {21 * time.Millisecond, measureUnmeasured}} {
		var readings []outboxOldestRead
		for i := range 12 {
			at := winStart.Add(time.Duration(i*5) * time.Second)
			readings = append(readings, outboxOldestRead{ObservedAt: at, State: "owed", EventID: new(int64(1)), Owner: new("owner"), Since: new(at.Add(c.skew)), Destinations: []outboxOldestDestination{{Kind: "owner_topic"}}, ReadDurationSeconds: &outboxOldestDurations{Total: new(0.02)}})
		}
		m := outboxOldestMeasure(readings, winStart, winStart.Add(time.Minute), "", 0)
		if m.State != c.want || (m.Value != nil && *m.Value != 0) {
			t.Fatalf("skew %s = %+v, want %s", c.skew, m, c.want)
		}
	}
}

func TestSharedRunOldestTimingMeasuresReportPhasesAndLeaveMissingTimingUnmeasured(t *testing.T) {
	t.Parallel()
	window := reportWindow{From: winStart, To: winStart.Add(2 * time.Hour)}
	d := func(total, pg, role, session float64) *outboxOldestDurations {
		return &outboxOldestDurations{Total: new(total), Postgres: new(pg), RoleClaim: new(role), Session: new(session)}
	}
	readings := []outboxOldestRead{
		{ObservedAt: winStart, State: "none", ReadDurationSeconds: d(0.05, 0.04, 0, 0)},
		{ObservedAt: winStart.Add(5 * time.Second), State: "owed", ReadDurationSeconds: d(0.12, 0.05, 0.07, 0.06)},
		{ObservedAt: winStart.Add(10 * time.Second), State: "unavailable", Error: new("timeout"), ReadDurationSeconds: d(2.0, 1.9, 0.1, 0)},
		{ObservedAt: winStart.Add(time.Hour), State: "owed", ReadDurationSeconds: d(9.9, 9.9, 0, 0)},
	}
	got := outboxOldestTimingMeasures(readings, window)
	for id, want := range map[string]float64{
		"outbox.oldest_owner_destination.read_duration.total.p95":      2.0,
		"outbox.oldest_owner_destination.read_duration.postgres.p95":   1.9,
		"outbox.oldest_owner_destination.read_duration.role_claim.p95": 0.1,
		"outbox.oldest_owner_destination.read_duration.session.p95":    0.06,
		"outbox.oldest_owner_destination.read_duration.samples":        3,
		"outbox.oldest_owner_destination.read_duration.timeouts":       1,
	} {
		m := measureByID(t, got, id)
		if m.State != measurePass || m.Gated || m.Value == nil || *m.Value != want {
			t.Fatalf("%s = %+v, want ungated diagnostic %v", id, m, want)
		}
	}
	for _, c := range []struct {
		name string
		bad  outboxOldestRead
	}{
		{
			name: "missing read_duration_seconds",
			bad:  outboxOldestRead{ObservedAt: winStart.Add(15 * time.Second), State: "none"},
		},
		{
			name: "missing phase key",
			bad: outboxOldestRead{
				ObservedAt:          winStart.Add(15 * time.Second),
				State:               "owed",
				ReadDurationSeconds: &outboxOldestDurations{Total: new(0.1), Postgres: new(0.05), RoleClaim: new(0.04)},
			},
		},
		{
			name: "zero total startup failure",
			bad: outboxOldestRead{
				ObservedAt:          winStart.Add(15 * time.Second),
				State:               "unavailable",
				Error:               new("unavailable"),
				ReadDurationSeconds: d(0, 0, 0, 0),
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			invalid := append(append([]outboxOldestRead(nil), readings[:3]...), c.bad)
			ms := outboxOldestTimingMeasures(invalid, window)
			for _, phase := range []string{"total", "postgres", "role_claim", "session"} {
				m := measureByID(t, ms, "outbox.oldest_owner_destination.read_duration."+phase+".p95")
				if m.State != measureUnmeasured || m.Value != nil {
					t.Fatalf("%s phase %s = %+v, want unmeasured nil", c.name, phase, m)
				}
			}
		})
	}
}
