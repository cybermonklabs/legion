package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The rule tests judge a row's added migrations against the embedded set read once (with), which
// judges only the added migrations: each comes after every embedded one, so it changes no embedded
// migration's owed builds and no call's resolution below it. Each row of
// TestALaterMigrationKeepsOffAMarkedBuildsIndex and TestAReleaseListsAnIndexBeforeALaterOneRetiresIt
// so gets the verdict of the whole set read afresh, the embedded set followed by the row's files,
// under each list the row reads: markedBuildRefusals' over the whole set, and the release step's own
// reading (readReleaseOrder, which ReleaseOrderRefusals runs).
func TestARowJudgedAgainstTheSetReadOnceGetsTheWholeSetsVerdict(t *testing.T) {
	t.Parallel()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	later, release := readLaterMigrations(set), readReleaseOrder(set)
	same := func(t *testing.T, lists string, once, whole []string) {
		t.Helper()
		if !slices.Equal(once, whole) {
			t.Errorf("%s: the set read once gives\n%s\nthe whole set read afresh gives\n%s", lists, strings.Join(once, "\n"), strings.Join(whole, "\n"))
		}
	}
	for _, row := range laterRuleRows() {
		t.Run("later migrations: "+row.name, func(t *testing.T) {
			t.Parallel()
			added := addedMigrations(t, row.files...)
			whole := slices.Concat(set, added)
			same(t, fmt.Sprintf("retired %q, no longer owed %q", row.retired, row.noLongerOwed), laterRuleVerdict(later.with(added), row.retired, row.noLongerOwed),
				append(markedBuildRefusals(whole, row.retired, row.noLongerOwed), retirementRefusals(markedBuildsOf(inVersionOrder(whole)), row.retired, row.noLongerOwed, listFirst)...))
		})
	}
	for _, row := range releaseOrderRows() {
		t.Run("release order: "+row.name, func(t *testing.T) {
			t.Parallel()
			added := addedMigrations(t, row.files...)
			once, whole := release.with(added), readReleaseOrder(slices.Concat(set, added))
			for _, released := range [][]string{nil, {row.index}} {
				same(t, fmt.Sprintf("retired %q, released list %q", row.retired, released), once.refusals(row.retired, released), whole.refusals(row.retired, released))
			}
		})
	}
}
