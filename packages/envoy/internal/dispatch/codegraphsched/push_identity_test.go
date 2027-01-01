package codegraphsched

import (
	"testing"
	"time"
)

// A repository rename changes no chain, because the immutable repository ID names the source: a
// push that GitHub sends under the repository's new name, before anyone edits the source row,
// marks the source's chains due and records its push (ruling 213 item 5). A push of another
// repository ID under the source's name marks nothing.
//
// Fails where the hand-off also matches the row's repository name: the renamed push marks nothing.
func TestAPushUnderARenamedRepositorysNewNameMarksItsChains(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	pushedAt := f.now.Add(-time.Minute).Truncate(time.Second)
	before := f.dueVersions()
	count, err := f.admin.Pushed(f.ctx, Push{Repo: "Example/Renamed", Branch: "main", RepositoryID: testRepositoryID, Before: commitA, After: commitB, PushedAt: pushedAt})
	requireOK(t, err)
	if count != 1 {
		t.Fatalf("a push under the renamed repository's new name marked %d chains, want 1", count)
	}
	requireEachMarkedOnce(t, before, f.dueVersions(), "renamed push")
	if commit, at := f.recordedPush(true, testRepositoryID); commit != commitB || at == nil || !at.Equal(pushedAt) {
		t.Fatalf("recorded push = %q at %v, want %s at %v", commit, at, commitB, pushedAt)
	}
	count, err = f.admin.Pushed(f.ctx, Push{Repo: testRepo, Branch: "main", RepositoryID: anotherTestRepositoryID, After: commitC, PushedAt: pushedAt.Add(time.Second)})
	requireOK(t, err)
	if count != 0 {
		t.Fatalf("a push of another repository ID under the source's name marked %d chains", count)
	}
}

// A newly added source is due at once and needs no push: its chains' due mark exceeds their
// covered mark, and the same transaction wakes the role (ruling 213 item 5).
//
// Fails where adding a source sends no notification: the role would read the new chains only at
// its next wake.
func TestANewSourceIsDueAtOnceAndWakesTheRole(t *testing.T) {
	f := setup(t)
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineA, true)))
	listener := listenDue(t, f)
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
	var due, covered int64
	requireOK(t, f.db.QueryRow(f.ctx, `select due_version, covered_version from codegraph_chains where test and repository_id = $1`,
		testRepositoryID).Scan(&due, &covered))
	if due <= covered {
		t.Fatalf("the new source's chain has due %d and covered %d, want it due", due, covered)
	}
	if !listener.heard(5 * time.Second) {
		t.Fatal("adding a source sent no notification on " + DueChannel)
	}
}
