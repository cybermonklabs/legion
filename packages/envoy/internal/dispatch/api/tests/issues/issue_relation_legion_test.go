//go:build testhooks

package issues_test

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestLegionIssueAndBoardKeepEqualDependencySpellings(t *testing.T) {
	t.Parallel()
	for _, targets := range [][]string{nil, {}, {"CORE-3", "CORE-2"}} {
		const key = "CORE-1"
		state := legion.IssueState{Phase: legion.PhaseAwaitingChildren}
		current := legion.IssueCurrent{
			Recorded: true, State: state,
			Admission: &legion.Admission{Blocked: []legion.BlockedIssue{{Issue: key, BlockedBy: targets}}},
		}
		var population core.LegionBoardPopulationForTest
		card := core.LegionBoardPopulationCardForTest(&population, core.NewLegionBoardIssueForTest(core.LegionBoardIssueFieldsForTest{Key: key, State: state}), targets, 0)
		for name, answer := range map[string]any{
			"the issue's Legion state": core.LegionIssueStateOfForTest(key, current),
			"the board's card":         card,
			"the board's wait":         core.CardWaitingForTest(&card, legion.ColumnAwaitingChildren, false),
		} {
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			requireIssueWaits(t, name, fields, targets)
		}
	}
}
