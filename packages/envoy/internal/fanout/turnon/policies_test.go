package turnon

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/alertrules"
)

// The policies the read requires are the alert names alertrules renders for the rules the owner
// marks answers, and INFRA-8633's envoy-fanout-target-down, so a rule renamed or added in
// delivery.rules.yaml fails here before a read looks for a policy no apply makes.
func TestThePolicyNamesAreTheMarksRulesAsRendered(t *testing.T) {
	t.Parallel()
	file, err := alertrules.Load(filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	group, err := file.Render(nil)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, rule := range group.Rules {
		if rule.Annotations["owner"] == "marks" {
			want = append(want, rule.Alert)
		}
	}
	want = append(want, FanoutTargetDownPolicy)
	if got := PolicyNames(); !slices.Equal(got, want) {
		t.Errorf("PolicyNames() = %v, want %v", got, want)
	}
}
