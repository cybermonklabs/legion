//go:build testhooks

package store

import (
	"maps"
	"strings"
	"testing"
)

const (
	reviewsLeave = "20990101000000_reviews_leave"
	countsLeave  = "20990102000000_counts_leave"
)

func leavingBy(migrations map[string]string) RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	for name, migration := range migrations {
		table := classes[name]
		table.Leaving = migration
		classes[name] = table
	}
	return classes
}

func TestALaterMigrationLeavesOutTheTablesOfAnEarlierOne(t *testing.T) {
	t.Parallel()
	render := func(classes RowSecurityList, migration string) string {
		t.Helper()
		left := contentLeftThrough(classes, migration)
		sql, err := left.propagateSQL("artifacts", activePropagationTables(left))
		if err != nil {
			t.Fatal(err)
		}
		return sql
	}
	both := leavingBy(map[string]string{"artifact_reviews": reviewsLeave, "artifact_version_counts": countsLeave})
	first, second := render(both, reviewsLeave), render(both, countsLeave)
	for _, file := range []struct {
		name, sql       string
		reviews, counts bool
	}{{"the first", first, false, true}, {"the second", second, false, false}} {
		reviews := strings.Contains(file.sql, "update public.artifact_reviews t set")
		counts := strings.Contains(file.sql, "update public.artifact_version_counts t set")
		if reviews != file.reviews || counts != file.counts {
			t.Errorf("%s migration passes the keys of a document on to its reviews: %t, and to its count: %t, want %t and %t", file.name, reviews, counts, file.reviews, file.counts)
		}
	}
	if render(leavingBy(map[string]string{"artifact_reviews": reviewsLeave}), reviewsLeave) != first {
		t.Error("the later migration changes the text of the earlier one")
	}
	if render(leavingBy(map[string]string{"artifact_version_counts": countsLeave}), countsLeave) == second {
		t.Error("the later migration has one text with the earlier one and without it, so no test fails where it puts the table of the earlier one back")
	}

	dropped := RowSecurityList{"artifact_reviews": both["artifact_reviews"]}
	standing := maps.Clone(both)
	delete(standing, "artifact_reviews")
	if after := withLeftTables(standing, dropped); render(after, reviewsLeave) != first || render(after, countsLeave) != second {
		t.Error("once the table of the first migration is dropped, the two migrations have another text")
	}
}
