package codegraphsched

import (
	"testing"
	"time"
)

// chainsOf reads the due version of each chain of one repository ID in one row set.
func (f *fixture) chainsOf(test bool, repositoryID int64) map[string]int64 {
	f.t.Helper()
	rows, err := f.db.Query(f.ctx, `select chain_id::text, due_version from codegraph_chains where test = $1 and repository_id = $2`, test, repositoryID)
	requireOK(f.t, err)
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var due int64
		requireOK(f.t, rows.Scan(&id, &due))
		out[id] = due
	}
	requireOK(f.t, rows.Err())
	return out
}

// A gap is the CodeGraph side of a GitHub message the delivery layer lost, let expire or gave up
// (ruling 213 item 4). A gap of one repository ID marks each chain of that source due, in the test
// and the production row sets, and wakes the role in the same transaction; a gap whose repository
// is unknown (ID 0) marks each chain of every enabled source. A repository that is no enabled
// source marks nothing and wakes nothing.
//
// Fails where a gap marks no chain due or sends no notification.
func TestAGapMarksEachChainOfItsSourceDueAndWakesTheRole(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.add(false, engineA)
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "example/another", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main", Test: true}))
	const removedRepositoryID int64 = 123456791
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "example/removed", RepositoryID: removedRepositoryID, DefaultBranch: "main", Test: true}))
	requireOK(t, f.admin.RemoveSource(f.ctx, "example/removed", true))
	sets := []struct {
		name         string
		test         bool
		repositoryID int64
	}{
		{"the source's test chains", true, testRepositoryID},
		{"the source's production chains", false, testRepositoryID},
		{"another source's chains", true, anotherTestRepositoryID},
		{"a removed source's chains", true, removedRepositoryID},
	}
	read := func() []map[string]int64 {
		out := make([]map[string]int64, len(sets))
		for i, set := range sets {
			out[i] = f.chainsOf(set.test, set.repositoryID)
			if len(out[i]) == 0 {
				t.Fatalf("%s: the fixture holds none, and an empty population proves nothing", set.name)
			}
		}
		return out
	}
	listener := listenDue(t, f)

	for _, gap := range []struct {
		name         string
		repositoryID int64
		chains       int64
		marked       []bool
	}{
		{"a gap of the source", testRepositoryID, 2, []bool{true, true, false, false}},
		{"a gap whose repository is unknown", 0, 3, []bool{true, true, true, false}},
		{"a gap of a removed source", removedRepositoryID, 0, []bool{false, false, false, false}},
		{"a gap of a repository that is no source", 987654321, 0, []bool{false, false, false, false}},
	} {
		before := read()
		count, err := f.admin.Gap(f.ctx, gap.repositoryID)
		requireOK(t, err)
		if count != gap.chains {
			t.Fatalf("%s marked %d chains, want %d", gap.name, count, gap.chains)
		}
		after := read()
		for i, set := range sets {
			for chain, due := range before[i] {
				want := due
				if gap.marked[i] {
					want = due + 1
				}
				if after[i][chain] != want {
					t.Fatalf("%s: %s: chain %s due version %d -> %d, want %d", gap.name, set.name, chain, due, after[i][chain], want)
				}
			}
		}
		if heard := listener.heard(2 * time.Second); heard != (gap.chains > 0) {
			t.Fatalf("%s: heard a notification on %s = %t, want %t", gap.name, DueChannel, heard, gap.chains > 0)
		}
	}
}
