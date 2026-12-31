package embedqueue

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// Both probes that the coverage read makes of each window kind's stored ages, of those with no model
// and of those of another one, go through the ages index. PostgreSQL takes it only for a kind that
// the statement names as a literal and the index's predicate holds.
func TestCoverageReadsTheStoredAgesThroughTheirIndex(t *testing.T) {
	t.Parallel()
	plan := explainRead(t, openHeadCoverage(t), upkeepCoverageReadStatement, []any{configuredIdentity, upkeep.OwnSources}, true, false)
	probes := map[string]int{}
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "search_upkeep_window_ages" {
			continue
		}
		if node.Index != "search_upkeep_window_ages_model" || !strings.Contains(node.IndexCond, "model ") {
			t.Errorf("the coverage read takes stored ages by %v with the condition %q, want search_upkeep_window_ages_model by kind and model", node, node.IndexCond)
		}
		for _, kind := range windowCoverageKinds {
			if strings.Contains(node.IndexCond, "kind = '"+kind+"'") {
				probes[kind]++
			}
		}
	}
	for _, kind := range windowCoverageKinds {
		if probes[kind] != 2 {
			t.Errorf("the coverage read probes the ages index %d times for %s, want 2:\n%s", probes[kind], kind, explaintest.Outline(t, plan))
		}
	}
}
