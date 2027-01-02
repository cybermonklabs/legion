//go:build testhooks

package issues_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func TestALegionIssueKeepsEqualDependencySpellings(t *testing.T) {
	t.Parallel()
	for _, targets := range [][]string{nil, {}, {"CORE-3", "CORE-2"}} {
		const key = "CORE-1"
		state := legion.IssueState{Phase: legion.PhaseAwaitingChildren}
		current := legion.IssueCurrent{
			Recorded: true, State: state,
			Admission: &legion.Admission{Blocked: []legion.BlockedIssue{{Issue: key, BlockedBy: targets}}},
		}
		encoded, err := json.Marshal(core.LegionIssueStateOfForTest(key, current))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		requireIssueWaits(t, "the issue's Legion state", fields, targets)
	}
}
