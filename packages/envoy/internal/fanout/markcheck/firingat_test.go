package markcheck

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/alertrules"
)

// lagRuleAt is envoy_marks_fanout_lag with its threshold set to threshold, as a case renders it.
func lagRuleAt(t *testing.T, threshold time.Duration) alertrules.Rule {
	t.Helper()
	file, err := alertrules.Load(filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	if err != nil {
		t.Fatalf("load the alert rules: %v", err)
	}
	for _, rule := range file.Rules {
		if rule.Name == LagRule {
			return LagRuleAt(rule, threshold)
		}
	}
	t.Fatalf("the alert rules hold no rule %s", LagRule)
	return alertrules.Rule{}
}

// FiringAt judges each time on the rule itself, to promtool's step: a partition whose series stop
// at a lag below the threshold fires once the last lag plus the time since its last report passes
// the threshold, and not earlier than one minute plus one scrape interval before that; one whose
// series stay below the threshold never fires, at lag 0 sampled each second judged 50 seconds past
// a whole minute among them.
func TestFiringAtJudgesEachTime(t *testing.T) {
	t.Parallel()
	const threshold = 5 * time.Minute
	rule := lagRuleAt(t, threshold)
	start := time.Date(2026, 12, 25, 9, 0, 0, 300_000_000, time.UTC)
	report := func(lag float64, from, to time.Duration) []Sample {
		var out []Sample
		for at := from; at <= to; at += time.Second {
			when := start.Add(at)
			out = append(out,
				Sample{Series: `envoy_fanout_partition_lag_seconds{partition="0"}`, At: when, Value: lag},
				Sample{Series: `envoy_marks_ends_lag_seconds{partition="0"}`, At: when, Value: 0},
				Sample{Series: `envoy_marks_partitions_configured`, At: when, Value: 1})
		}
		return out
	}
	const lastReport = 2 * time.Minute
	const lag = 40 * time.Second
	passes := lastReport + threshold - lag
	margin := LagRuleMargin
	for _, row := range []struct {
		name    string
		samples []Sample
		at      []time.Duration
		fires   []bool
	}{
		{
			name:    "stopped at 40 s of lag",
			samples: report(lag.Seconds(), 0, lastReport),
			at:      []time.Duration{lastReport, passes - margin - time.Second, passes - time.Second, passes + 2*time.Second, passes + 3*time.Minute},
			fires:   []bool{false, false, false, true, true},
		},
		{
			name:    "reporting 0 throughout",
			samples: report(0, 0, 10*time.Minute),
			at:      []time.Duration{time.Minute, 5*time.Minute + 50*time.Second, 9*time.Minute + 50*time.Second, 10 * time.Minute},
			fires:   []bool{false, false, false, false},
		},
		{
			name:    "reporting two minutes below the threshold throughout",
			samples: report((threshold - 2*time.Minute).Seconds(), 0, 10*time.Minute),
			at:      []time.Duration{5*time.Minute + 50*time.Second, 9*time.Minute + 50*time.Second},
			fires:   []bool{false, false},
		},
	} {
		var at []time.Time
		for _, d := range row.at {
			at = append(at, start.Add(d))
		}
		fired, err := FiringAt(rule, row.samples, at)
		if err != nil {
			t.Fatalf("%s: judge %s: %v", row.name, LagRule, err)
		}
		if len(fired) != len(at) {
			t.Fatalf("%s: FiringAt answered %d times for %d", row.name, len(fired), len(at))
		}
		for i := range at {
			if fired[i] != row.fires[i] {
				t.Errorf("%s: %s at %s past the first sample fired %t, want %t", row.name, LagRule, row.at[i], fired[i], row.fires[i])
			}
		}
	}
	if _, err := FiringAt(rule, report(0, time.Minute, 2*time.Minute), []time.Time{start}); err == nil {
		t.Errorf("FiringAt judged a time before the first sample, want an error")
	}
}
