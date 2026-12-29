//go:build testhooks

package issues_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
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
		var population api.LegionBoardPopulationForTest
		card := api.LegionBoardPopulationCardForTest(&population, api.NewLegionBoardIssueForTest(api.LegionBoardIssueFieldsForTest{Key: key, State: state}), targets, 0)
		for name, answer := range map[string]any{
			"the issue's Legion state": api.LegionIssueStateOfForTest(key, current),
			"the board's card":         card,
			"the board's wait":         api.CardWaitingForTest(&card, legion.ColumnAwaitingChildren, false),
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
