package markcheck

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/alertrules"
)

// JudgeRule judges a rule's hold to the step: envoy_marks_reconcile_held, rendered for the judge's
// stack at for: 30s, whose selectors take the stack's labels the rig's scrapes lack, fires over a
// reconcile hold whose series has read 1 for 31 seconds, and not over one that has read 1 for 29,
// nor over a series that has read 0 throughout.
func TestJudgeRuleFiresAfterItsHold(t *testing.T) {
	t.Parallel()
	const name = "envoy_marks_reconcile_held"
	file, err := alertrules.Load(filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	if err != nil {
		t.Fatalf("load the alert rules: %v", err)
	}
	var rule alertrules.Rule
	for _, r := range file.Rules {
		if r.Name == name {
			rule = r
		}
	}
	if rule.Name == "" {
		t.Fatalf("the alert rules hold no rule %s", name)
	}
	start := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	held := func(value float64, seconds int) []Sample {
		var out []Sample
		for i := range seconds + 1 {
			at := start.Add(time.Duration(i)*time.Second + 300*time.Millisecond)
			out = append(out,
				Sample{Series: `envoy_marks_reconcile_held{key="",partition="0",step="fence"}`, At: at, Value: value},
				Sample{Series: `envoy_marks_held_sessions{partition="0"}`, At: at, Value: 0})
		}
		return out
	}
	for _, row := range []struct {
		name    string
		samples []Sample
		fires   bool
	}{
		{name: "held 31 s", samples: held(1, 31), fires: true},
		{name: "held 29 s", samples: held(1, 29)},
		{name: "never held", samples: held(0, 31)},
	} {
		fired, err := JudgeRule(rule, 30*time.Second, row.samples)
		if err != nil {
			t.Fatalf("%s: judge %s: %v", row.name, name, err)
		}
		if fired != row.fires {
			t.Errorf("%s: %s at for: 30s fired %t, want %t", row.name, name, fired, row.fires)
		}
	}
}
