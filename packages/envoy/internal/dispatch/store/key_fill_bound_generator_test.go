//go:build testhooks

package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyFillEndsWhereOnlyTheFirstRunOfAConnectionOutlastsItsLimit(t *testing.T) {
	t.Parallel()
	quoting := manyChildrenCases[1]
	quoting.children = 3
	for _, each := range []struct {
		name, table, when string
		store             func(*testing.T, *Store)
	}{
		{"in the walk", "handoffs", "true", func(t *testing.T, database *Store) {
			plant(t, database, "handoffs", map[string]any{"issue_key": "KEYCASE-1", "phase": "first", "version": 1})
		}},
		{"in the pages of followers", "messages", "new.in_reply_to is not null", func(t *testing.T, database *Store) {
			quoting.store(t, database, true)
			changeRow(t, database, `update messages set project_key = project_key where in_reply_to is not null`)
		}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fillClock(t, database)
			seedContentProjects(t, database)
			each.store(t, database)
			slowFirstRun(t, database, each.table, each.when)
			classes := classesThatJudge(each.table, "slow_first_run", "it waits on or refuses the first run of each connection, and otherwise returns the row as it is")
			if err := database.fillKeys(testwait.Context(t), discardLog, classes, []keyFill{{table: each.table}}); err != nil {
				t.Fatalf("the fill gave up, want a later try on the same connection to finish: %v", err)
			}
			requireSlowFirstRun(t, database)
			requireRowSecurityExpectedKeys(t, database, []string{each.table})
		})
	}
}
