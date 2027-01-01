package codegraphsched

import (
	"testing"
	"time"
)

func (f *fixture) defaultBranch(test bool, repositoryID int64) string {
	f.t.Helper()
	var branch string
	requireOK(f.t, f.db.QueryRow(f.ctx, `select default_branch from codegraph_sources where test = $1 and repository_id = $2`, test, repositoryID).Scan(&branch))
	return branch
}

// A default-branch change that GitHub's `repository` `edited` event names moves the source to the
// new branch in the test and the production row sets, clears the push recorded on the old branch,
// marks each chain of the source due and wakes the role, so the next run fetches the new branch's
// tip with no push (ruling 213 item 5). Later pushes of the new branch mark the chains, and pushes
// of the old branch mark nothing. A redelivery marks the chains again and changes nothing else. A
// repository that is no source, or a branch name that is no literal branch, changes nothing and
// wakes nothing.
//
// Fails where a default-branch change changes no row: the source stays on main, and a push of
// stable marks nothing.
func TestADefaultBranchChangeMovesTheSourceAndMarksItsChainsDue(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.add(false, engineA)
	pushedAt := f.now.Add(-time.Minute).Truncate(time.Second)
	count, err := f.admin.Pushed(f.ctx, Push{Repo: testRepo, Branch: "main", RepositoryID: testRepositoryID, Before: commitA, After: commitB, PushedAt: pushedAt})
	requireOK(t, err)
	if count != 2 {
		t.Fatalf("control: a push of main marked %d chains, want the two of both row sets", count)
	}
	listener := listenDue(t, f)

	before := f.dueVersions()
	count, err = f.admin.DefaultBranchChanged(f.ctx, testRepositoryID, "main", "stable")
	requireOK(t, err)
	if count != 2 {
		t.Fatalf("the default-branch change marked %d chains, want 2", count)
	}
	requireEachMarkedOnce(t, before, f.dueVersions(), "the default-branch change")
	for _, test := range []bool{true, false} {
		if branch := f.defaultBranch(test, testRepositoryID); branch != "stable" {
			t.Fatalf("test=%t: the source's default branch is %q, want stable", test, branch)
		}
		if commit, at := f.recordedPush(test, testRepositoryID); commit != "" || at != nil {
			t.Fatalf("test=%t: the push recorded on main stays, %q at %v", test, commit, at)
		}
	}
	if !listener.heard(5 * time.Second) {
		t.Fatal("the default-branch change sent no notification on " + DueChannel)
	}

	for _, push := range []struct {
		branch string
		want   int64
	}{{"main", 0}, {"stable", 2}} {
		count, err := f.admin.Pushed(f.ctx, Push{Repo: testRepo, Branch: push.branch, RepositoryID: testRepositoryID, After: commitC, PushedAt: pushedAt.Add(time.Second)})
		requireOK(t, err)
		if count != push.want {
			t.Fatalf("a push of %s after the change marked %d chains, want %d", push.branch, count, push.want)
		}
	}
	if !listener.heard(5 * time.Second) {
		t.Fatal("the push of stable sent no notification")
	}

	before = f.dueVersions()
	count, err = f.admin.DefaultBranchChanged(f.ctx, testRepositoryID, "main", "stable")
	requireOK(t, err)
	if count != 2 {
		t.Fatalf("the redelivery marked %d chains, want 2", count)
	}
	requireEachMarkedOnce(t, before, f.dueVersions(), "the redelivery")
	if commit, _ := f.recordedPush(true, testRepositoryID); commit != commitC {
		t.Fatalf("the redelivery cleared the push recorded on stable: %q", commit)
	}
	if !listener.heard(5 * time.Second) {
		t.Fatal("the redelivery sent no notification")
	}

	for _, change := range []struct {
		name         string
		repositoryID int64
		to           string
	}{{"a repository that is no source", anotherTestRepositoryID, "stable"}, {"a branch that is no literal branch", testRepositoryID, "refs/heads/next"}} {
		before := f.dueVersions()
		count, err := f.admin.DefaultBranchChanged(f.ctx, change.repositoryID, "stable", change.to)
		requireOK(t, err)
		if after := f.dueVersions(); count != 0 || after[f.chainOf(true)] != before[f.chainOf(true)] {
			t.Fatalf("%s marked %d chains", change.name, count)
		}
		if branch := f.defaultBranch(true, testRepositoryID); branch != "stable" {
			t.Fatalf("%s moved the source to %q", change.name, branch)
		}
		if listener.heard(300 * time.Millisecond) {
			t.Fatalf("%s woke the role", change.name)
		}
	}
}

func (f *fixture) chainOf(test bool) string {
	f.t.Helper()
	for chain := range f.chainsOf(test, testRepositoryID) {
		return chain
	}
	f.t.Fatal("the source has no chain")
	return ""
}
