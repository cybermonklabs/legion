package wirecapture

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	keptSweepInterval = 5 * time.Minute
	// The preceding steps take about 40 seconds; 75 puts the pass near the middle of
	// the undeployed-send's existing 65-second refresh wait, without changing a program.
	keptSweepLead         = 75 * time.Second
	undeployedRefreshWait = 65 * time.Second
	keptSweepMetric       = "envoy_role_kept_sweep_passes_total"
)

type sweepAlignment struct {
	PhaseNS     time.Duration `json:"phase_ns"`
	IntervalNS  time.Duration `json:"interval_ns"`
	LeadNS      time.Duration `json:"lead_ns"`
	RequestedAt time.Time     `json:"requested_at"`
	StartAt     time.Time     `json:"planned_start_at"`
	SweepAt     time.Time     `json:"sweep_at"`
	// RedeliveryLease is the start of the webhook-redelivery lease period the start falls in
	// (redeliveryLeaseOf).
	RedeliveryLease time.Time `json:"redelivery_lease"`
	ReleasedAt      time.Time `json:"released_at"`
	RecordingAt     time.Time `json:"recording_at"`
}

// planSweepAlignment plans a stack's start keptSweepLead before the listener's next kept-role
// sweep after now, moved one interval later while Dispatch's first redelivery sweep could meet the
// hour boundary, or while it and the restarts that follow the stack could boot Dispatch in two
// redelivery lease periods.
func planSweepAlignment(now time.Time, phase time.Duration, restarts int) sweepAlignment {
	wait := phase - time.Duration(now.UnixNano()%int64(keptSweepInterval))
	if wait <= 0 {
		wait += keptSweepInterval
	}
	sweep := now.Add(wait)
	start := sweep.Add(-keptSweepLead)
	for !start.After(now) || meetsHourBoundary(start) || !restartsKeepRedeliveryLease(start, phase, restarts) {
		start, sweep = start.Add(keptSweepInterval), sweep.Add(keptSweepInterval)
	}
	return sweepAlignment{
		PhaseNS: phase, IntervalNS: keptSweepInterval, LeadNS: keptSweepLead,
		RequestedAt: now, StartAt: start, SweepAt: sweep, RedeliveryLease: redeliveryLeaseOf(start),
	}
}

func (a *sweepAlignment) wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(time.Until(a.StartAt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	a.ReleasedAt = time.Now()
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.ReleasedAt.Sub(a.StartAt) >= time.Second || !a.ReleasedAt.Before(a.SweepAt) {
		return fmt.Errorf("INVALID FIXTURE: missed kept-role sweep alignment: planned start %s, actual start %s, sweep %s", a.StartAt, a.ReleasedAt, a.SweepAt)
	}
	return nil
}

type keptSweepReading struct {
	At       time.Time `json:"at"`
	Step     int       `json:"step,omitempty"`
	Boundary string    `json:"boundary"`
	Passes   int64     `json:"passes"`
	Sample   string    `json:"sample"`
}

type keptSweepEvidence struct {
	Metric    string         `json:"metric"`
	Alignment sweepAlignment `json:"alignment"`
	// ListenerRoundTrip is the round trip the stack's listener proxy was built with
	// (listenerRoundTrip).
	ListenerRoundTrip time.Duration      `json:"listener_round_trip_ns"`
	Fixture           bool               `json:"fixture"`
	WaitStartedAt     time.Time          `json:"wait_started_at"`
	WaitFinishedAt    time.Time          `json:"wait_finished_at"`
	StoppedAt         time.Time          `json:"stopped_at"`
	FixedStopAt       time.Time          `json:"fixed_stop_at,omitzero"`
	RoleRereads       int                `json:"role_claim_rereads,omitempty"`
	Readings          []keptSweepReading `json:"readings"`
	Invalid           []string           `json:"invalid,omitempty"`
}

func (e *keptSweepEvidence) observe(reading keptSweepReading) error {
	e.Readings = append(e.Readings, reading)
	err := e.validate(reading)
	if err != nil {
		e.Invalid = append(e.Invalid, err.Error())
	}
	return err
}

func (e *keptSweepEvidence) validate(r keptSweepReading) error {
	invalid := func(reason string) error {
		return fmt.Errorf("INVALID FIXTURE: kept-role sweep at step %d %s (%s): %s", r.Step, r.Boundary, r.At.Format(time.RFC3339Nano), reason)
	}
	want := int64(0)
	switch r.Boundary {
	case "startup", "snapshot_before", "snapshot_after":
	case "before_step":
		if r.Step > 19 {
			want = 1
		}
	case "after_step":
		if r.Step >= 19 {
			want = 1
		}
	case "wait_start":
		if r.Step != 19 || !e.WaitStartedAt.IsZero() {
			return invalid("the undeployed-send wait must start once, in step 19")
		}
	case "before_send":
		want = 1
		if r.Step != 19 || e.WaitStartedAt.IsZero() || r.At.Sub(e.WaitStartedAt) < undeployedRefreshWait {
			return invalid("step 19 missed its complete >=65s deployed-subject refresh wait")
		}
		if !e.Alignment.SweepAt.After(e.WaitStartedAt) || e.Alignment.SweepAt.After(r.At) {
			return invalid("the scheduled pass is outside step 19's wait")
		}
	case "stop", "listener_stop":
		if e.Fixture {
			want = 1
		}
	default:
		return invalid("unknown sweep checkpoint")
	}
	if r.Passes != want {
		return invalid(fmt.Sprintf("%s = %d, want %d; a pass in another step invalidates the run", keptSweepMetric, r.Passes, want))
	}
	if want == 0 && !r.At.Before(e.Alignment.SweepAt) {
		return invalid("the no-sweep window ended before this checkpoint")
	}
	if want == 1 {
		if r.Boundary != "before_send" && e.WaitFinishedAt.IsZero() {
			return invalid("step 19's wait and before-send pass count were not validated")
		}
		if !r.At.Before(e.Alignment.SweepAt.Add(keptSweepInterval)) {
			return invalid("the next scheduled pass was reached before fixture stop")
		}
	}
	switch r.Boundary {
	case "wait_start":
		e.WaitStartedAt = r.At
	case "before_send":
		e.WaitFinishedAt = r.At
	}
	return nil
}

func sweepCounter(body string) (int64, string, error) {
	if !strings.Contains(body, "# TYPE "+keptSweepMetric+" counter\n") {
		return 0, "", fmt.Errorf("metrics omit the declaration of %s", keptSweepMetric)
	}
	for line := range strings.SplitSeq(body, "\n") {
		if value, ok := strings.CutPrefix(line, keptSweepMetric+" "); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil || count < 0 {
				return 0, line, fmt.Errorf("invalid counter sample %q", line)
			}
			return count, line, nil
		}
	}
	// This registry emits no sample until a counter is incremented.
	return 0, "", nil
}

func TestSweepInAnotherStepInvalidatesTheFixture(t *testing.T) {
	phase := time.Unix(300, 0)
	for _, reading := range []keptSweepReading{
		{At: phase.Add(-time.Second), Step: 1, Boundary: "after_step", Passes: 1},
		{At: phase.Add(-time.Second), Step: 18, Boundary: "after_step", Passes: 1},
		{At: phase, Step: 18, Boundary: "after_step", Passes: 0},
	} {
		evidence := keptSweepEvidence{Fixture: true, Alignment: sweepAlignment{SweepAt: phase}}
		err := evidence.observe(reading)
		if err == nil || !strings.Contains(err.Error(), "INVALID FIXTURE") {
			t.Fatalf("a sweep outside step 19's wait was not refused: %+v: %v", reading, err)
		}
	}
}

func TestSweepRequiresTheStep19WaitAndOnePass(t *testing.T) {
	phase := time.Unix(300, 0)
	for _, tc := range []struct {
		name     string
		waitAt   time.Time
		sendAt   time.Time
		passes   int64
		accepted bool
	}{
		{"aligned", phase.Add(-35 * time.Second), phase.Add(30 * time.Second), 1, true},
		{"no_wait", time.Time{}, phase.Add(30 * time.Second), 1, false},
		{"short_wait", phase.Add(-35 * time.Second), phase.Add(29 * time.Second), 1, false},
		{"phase_before_wait", phase.Add(time.Second), phase.Add(66 * time.Second), 1, false},
		{"no_pass", phase.Add(-35 * time.Second), phase.Add(30 * time.Second), 0, false},
		{"two_passes", phase.Add(-35 * time.Second), phase.Add(30 * time.Second), 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := keptSweepEvidence{Fixture: true, Alignment: sweepAlignment{SweepAt: phase}, WaitStartedAt: tc.waitAt}
			err := evidence.observe(keptSweepReading{At: tc.sendAt, Step: 19, Boundary: "before_send", Passes: tc.passes})
			if (err == nil) != tc.accepted {
				t.Fatalf("before-send validation = %v, accepted = %v", err, tc.accepted)
			}
		})
	}
}

func TestSweepStaysAtOneThroughStopAndZeroThroughRestartSnapshot(t *testing.T) {
	phase := time.Unix(300, 0)
	for _, tc := range []struct {
		name     string
		fixture  bool
		boundary string
		passes   int64
		accepted bool
	}{
		{"fixture_stop", true, "stop", 1, true},
		{"extra_pass_at_stop", true, "stop", 2, false},
		{"missing_pass_at_stop", true, "stop", 0, false},
		{"restart_snapshot", false, "snapshot_after", 0, true},
		{"sweep_during_restart", false, "snapshot_after", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := phase.Add(-time.Second)
			evidence := keptSweepEvidence{Fixture: tc.fixture, Alignment: sweepAlignment{SweepAt: phase}}
			if tc.fixture {
				at = phase.Add(time.Minute)
				evidence.WaitFinishedAt = phase.Add(30 * time.Second)
			}
			err := evidence.observe(keptSweepReading{At: at, Boundary: tc.boundary, Passes: tc.passes})
			if (err == nil) != tc.accepted {
				t.Fatalf("%s validation = %v, accepted = %v", tc.boundary, err, tc.accepted)
			}
		})
	}
}

func TestPhaseAlignmentRollsPastAMissedStart(t *testing.T) {
	for _, tc := range []struct {
		now, start, sweep time.Duration
	}{
		{44 * time.Second, 45 * time.Second, 120 * time.Second},
		{45 * time.Second, 345 * time.Second, 420 * time.Second},
		{46 * time.Second, 345 * time.Second, 420 * time.Second},
		{120 * time.Second, 345 * time.Second, 420 * time.Second},
	} {
		epoch := time.Date(2026, 12, 13, 12, 10, 0, 0, time.UTC)
		got := planSweepAlignment(epoch.Add(tc.now), 2*time.Minute, 0)
		if !got.StartAt.Equal(epoch.Add(tc.start)) || !got.SweepAt.Equal(epoch.Add(tc.sweep)) {
			t.Errorf("at %s: start %s, sweep %s; want %s, %s", tc.now, got.StartAt.Sub(epoch), got.SweepAt.Sub(epoch), tc.start, tc.sweep)
		}
	}
}

func TestPhaseAlignmentWaitUsesWallClockAndCancellation(t *testing.T) {
	t.Run("wall_clock", func(t *testing.T) {
		now := time.Now()
		alignment := sweepAlignment{StartAt: now.Add(10 * time.Millisecond), SweepAt: now.Add(time.Minute)}
		if err := alignment.wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if alignment.ReleasedAt.Before(alignment.StartAt) {
			t.Fatalf("released at %s before the planned start %s", alignment.ReleasedAt, alignment.StartAt)
		}
	})
	t.Run("missed_start", func(t *testing.T) {
		now := time.Now()
		alignment := sweepAlignment{StartAt: now.Add(-2 * time.Second), SweepAt: now.Add(time.Minute)}
		if err := alignment.wait(t.Context()); err == nil || !strings.Contains(err.Error(), "INVALID FIXTURE") {
			t.Fatalf("late alignment returned %v, want an invalid fixture", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancelAt := time.AfterFunc(10*time.Millisecond, cancel)
		defer cancelAt.Stop()
		defer cancel()
		alignment := sweepAlignment{StartAt: time.Now().Add(time.Hour)}
		if err := alignment.wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled alignment returned %v, want context.Canceled", err)
		}
	})
}

func TestSweepCounterDistinguishesZeroFromAnUnknownMetric(t *testing.T) {
	declaration := "# TYPE envoy_role_kept_sweep_passes_total counter\n"
	for _, tc := range []struct {
		name string
		body string
		want int64
		ok   bool
	}{
		{"unraised", declaration, 0, true},
		{"one", declaration + "envoy_role_kept_sweep_passes_total 1\n", 1, true},
		{"unknown", "", 0, false},
		{"malformed", declaration + "envoy_role_kept_sweep_passes_total invalid\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, _, err := sweepCounter(tc.body)
			if (err == nil) != tc.ok || count != tc.want {
				t.Fatalf("counter = %d, %v; want %d, accepted %v", count, err, tc.want, tc.ok)
			}
		})
	}
}
