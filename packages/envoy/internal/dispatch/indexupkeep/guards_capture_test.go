package indexupkeep

import (
	"log/slog"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/dbgauge/dbgaugetest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
)

// TestTheGuardsDecideOnTheCapturesAsOnTheirHandReadValues holds the server's path from the gauge to
// Admit: a pass reads the Cloud SQL gauge, here replaying production's captured answers, and judges
// its named table's due graph by that reading at the default build of 4 workers, with the pass's
// clock at the capture's own time, as dbgaugetest.Serve's gauge reads it. On the admitting capture
// the rebuild starts, and its start line carries the busy cores, current cores, free disk and newest
// sample a person read from the capture's files; at dbgaugetest.RefuseBar the refusing capture
// refuses it by load on its busy cores, not on its sample's age. The control: the admitting capture
// judged ten minutes after its read, past the load guard's 6, is refused by load on the sample's age,
// so the clock does not make a stale reading pass.
func TestTheGuardsDecideOnTheCapturesAsOnTheirHandReadValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		capture   string
		bar       float64
		late      time.Duration
		admitted  bool
		sampleAge bool
	}{
		{name: "the admitting capture", capture: dbgaugetest.Admit, admitted: true},
		{name: "the refusing capture at RefuseBar", capture: dbgaugetest.Refuse, bar: dbgaugetest.RefuseBar},
		{name: "the admitting capture judged ten minutes late", capture: dbgaugetest.Admit, late: 10 * time.Minute, sampleAge: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			gauge := dbgaugetest.Serve(t, row.capture)
			captured := gauge.Now()
			upkeep, err := New(Options{Store: h.db, Gauge: gauge, GaugeConfig: "cloudsql:example-project:us-central1:example-instance",
				Config: Config{Tables: named(t, "public.cap"), CPUBar: row.bar, BuildWorkers: DefaultBuildWorkers, BuildMemory: "64MB"},
				Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
				Now:    func() time.Time { return captured.Add(row.late) }})
			if err != nil {
				t.Fatal(err)
			}
			h.upkeep = upkeep
			h.graphTable("cap", true, "all")
			h.passAndSettle()

			hand := dbgaugetest.HandRead(t, row.capture)
			started, refused := h.started(StatementRebuild), h.lines(LineRefused)
			if row.admitted {
				if len(started) != 1 || started[0] != "public.cap_all" || len(refused) != 0 {
					t.Fatalf("the rebuild started %q and %d refusals, want public.cap_all started on the capture; the log:\n%s", started, len(refused), h.logs.String())
				}
				sameReadingFields(t, h.lines(LineStarted)[0], hand, 1+float64(DefaultBuildWorkers))
				return
			}
			if len(started) != 0 || len(refused) != 1 {
				t.Fatalf("the rebuild started %q and %d refusals, want one refusal; the log:\n%s", started, len(refused), h.logs.String())
			}
			if guard, _ := horizontest.Field(refused[0], "guard"); guard != string(GuardLoad) {
				t.Fatalf("refused by %q, want load: %s", guard, refused[0])
			}
			if _, aged := horizontest.Field(refused[0], "sample_age"); aged != row.sampleAge {
				t.Errorf("the refusal names a sample_age: %t, want %t: %s", aged, row.sampleAge, refused[0])
			}
			sameReadingFields(t, refused[0], hand, 1+float64(DefaultBuildWorkers))
		})
	}
}

// sameReadingFields fails the test when line's busy cores, statement cores, current cores, free
// bytes, reserve bytes and newest sample are not what a person read from the capture.
func sameReadingFields(t *testing.T, line string, hand dbgauge.Reading, statementCores float64) {
	t.Helper()
	float := func(key string) float64 {
		raw, _ := horizontest.Field(line, key)
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Errorf("%s=%q is no number: %s", key, raw, line)
		}
		return value
	}
	for _, want := range []struct {
		key   string
		value float64
	}{
		{"busy_cores", hand.BusyCores},
		{"statement_cores", statementCores},
		{"current_cores", hand.CurrentCores},
		{"free_bytes", float64(hand.FreeBytes)},
		{"reserve_bytes", float64(hand.ReserveBytes)},
	} {
		if got := float(want.key); math.Abs(got-want.value) > 1e-9 {
			t.Errorf("%s=%v, want the hand-read %v: %s", want.key, got, want.value, line)
		}
	}
	newest, _ := horizontest.Field(line, "newest_sample")
	if parsed, err := time.Parse(time.RFC3339Nano, newest); err != nil || !parsed.Equal(hand.NewestSample) {
		t.Errorf("newest_sample=%q, want the hand-read %s: %s", newest, hand.NewestSample.Format(time.RFC3339Nano), line)
	}
}
