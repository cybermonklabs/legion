//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAPassAtAParentPullRequestsHeadStands checks that a result at the fork's commit stands
// at the parent's pull request, whether its head was already stored or the result write learned it.
func TestAPassAtAParentPullRequestsHeadStands(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	atParent := fmt.Sprintf("pull request 22415 at %.7s of %s", apitest.HeadCommit, parityParentRepo)

	t.Run("a a stored parent row", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "RPA", parityBeforeMergeCheck)
		learned := pair.clock.Now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityParentHead(t, stack.rig.Database, 22415, apitest.HeadCommit, issue, learned)
		})
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.each(func(stack *parityStack) {
			if repo := apitest.StoredCommitRepo(t, stack.rig.Database, displaymodel.CheckResult{ID: stack.ids[0]}); repo != nil {
				t.Fatalf("the pass at the fork's commit stored commit_repo %q on %s's stack, want none: the commit is the issue's own repository's", *repo, stack.who)
			}
		})

		read := pair.Read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atParent)
		if answer := apitest.CheckOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		read.callsNone(t)
	})

	t.Run("b a parent's pull request the record learns", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "RPB", parityBeforeMergeCheck)
		pair.github.namesParentPulls(apitest.HeadCommit, parityParentPull(22415, apitest.HeadCommit, issue))
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.pinLearnedTime(t, parityParentRepo, 22415)

		read := pair.Read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atParent)
		if answer := apitest.CheckOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		var readVia *string
		if err := pair.writer.rig.Database.Pool.QueryRow(context.Background(),
			`select read_via from pull_request_heads where repo = $1 and number = 22415`, parityParentRepo).Scan(&readVia); err != nil {
			t.Fatalf("read the writer's row of %s#22415: %v", parityParentRepo, err)
		}
		if readVia == nil || *readVia != parityRepo {
			t.Fatalf("the writer stored %s#22415 read via %v, want %s", parityParentRepo, readVia, parityRepo)
		}
		read.callsNone(t)
	})
}

// A pass the release before recorded at a fork's commit while a release rolled, after the new
// release's first reconcile pass had moved the parent's pull request to the parent's key, still
// stands at that pull request once the roll ends. The release before reads the moved row's own
// repository as the head's (its attributed arm reads h.repo), so its record route stores the
// parent as the result's commit repository (headRepositoryOther); the commit is the same commit,
// the head of the parent's pull request, and the basis names that repository. The read takes such
// a result as a commit of the issue's own repository, the fork the issue holds the parent's pull
// request through, and asks GitHub nothing for it, the parent's installation least of all.
//
// Control: before the row the release before wrote is laid in, the pass recorded by this release
// (no commit repository) stands at the same basis, so the read can answer "stands".
//
// Mutant: the results read takes the stored commit repository as it is (the pass stands at nothing,
// unknown for repository_unreadable, after an installation lookup of the parent).
func TestAPassTheReleaseBeforeRecordedAtAParentsHeadDuringTheRollStands(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "RPR", parityBeforeMergeCheck)
	learned := pair.clock.Now().Add(-time.Hour)
	atParent := fmt.Sprintf("pull request 22415 at %.7s of %s", apitest.HeadCommit, parityParentRepo)
	pair.each(func(stack *parityStack) {
		storeParityParentHead(t, stack.rig.Database, 22415, apitest.HeadCommit, issue, learned)
	})
	pair.Record(t, issue, "k1", apitest.HeadCommit)

	before := pair.Read(t, issue, "the read before the old pod's row")
	standsAtBasis(t, before.writer, "k1", pair.writer.ids[0], atParent)
	if t.Failed() {
		t.Fatalf("control: the pass this release recorded does not stand at %s", atParent)
	}

	layInTheReleaseBeforesCommitRepo(t, pair)
	after := pair.Read(t, issue, "the read after the roll")
	standsAtBasis(t, after.writer, "k1", pair.writer.ids[0], atParent)
	if answer := apitest.CheckOf(t, after.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
		t.Errorf("after the roll, the pass the release before recorded: pass_stands answer = %q, want %q", answer, model.PassStandsYes)
	}
	after.callsNone(t)
}

func layInTheReleaseBeforesCommitRepo(t *testing.T, pair *parityPair) {
	t.Helper()
	pair.each(func(stack *parityStack) {
		if _, err := stack.rig.Database.Pool.Exec(context.Background(),
			`update check_results set commit_repo = $1 where id = $2::uuid`, parityParentRepo, stack.ids[0]); err != nil {
			t.Fatalf("lay in the release before's commit_repo on %s's stack: %v", stack.who, err)
		}
	})
}

// TestAPassTheReleaseBeforeRecordedAtAParentsHeadThatMovedIsTheForksCommit checks a pass
// whose stored repository is the parent. After the head moves, it reads as another commit
// of the fork, with no repository or reason on the answer and no GitHub installation lookup.
//
// Control: this release's pass reads the same way before the test sets its stored repository.
//
// Mutant: the read takes the stored parent as the commit's repository instead of the fork.
func TestAPassTheReleaseBeforeRecordedAtAParentsHeadThatMovedIsTheForksCommit(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "RPM", parityBeforeMergeCheck)
	learned := pair.clock.Now().Add(-time.Hour)
	const movedHead = "5151515151515151515151515151515151515151"
	pair.each(func(stack *parityStack) {
		storeParityParentHead(t, stack.rig.Database, 22415, apitest.HeadCommit, issue, learned)
	})
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	movedAt := pair.clock.Now()
	pair.each(func(stack *parityStack) {
		pool := stack.rig.Database.Pool
		if err := delivery.UpsertPullRequestHead(t.Context(), pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: parityParentRepo, Number: 22415, HeadSHA: movedHead, HeadRef: issue + "-fix",
			BaseRef: "main", State: "open", IssueKey: &issue, ReadVia: parityRepo,
			AttributionSource: "branch", AttributionComplete: true, EventAt: &movedAt, CheckedAt: &movedAt,
			HeldRepositoryID: apitest.TestRepositoryIDOf(parityRepo),
		})); err != nil {
			t.Fatalf("move the head of %s#22415 on %s's stack: %v", parityParentRepo, stack.who, err)
		}
		if err := delivery.RecordDefaultBranch(t.Context(), pool, parityRepo, "main", movedAt, "repository_read"); err != nil {
			t.Fatalf("store the default branch of %s on %s's stack: %v", parityRepo, stack.who, err)
		}
	})
	otherCommitOfOwn := func(read parityRead, what string) {
		t.Helper()
		stands := apitest.StandsAt(t, read.writer, "k1", pair.writer.ids[0], what, model.CommitOtherCommit, false)
		if stands.Repo != "" || stands.Reason != "" {
			t.Errorf("%s stands at another commit naming %q for %q, want neither a repository nor a reason", what, stands.Repo, stands.Reason)
		}
	}

	otherCommitOfOwn(pair.Read(t, issue, "the read before the old pod's row"), "control: this release's pass")
	if t.Failed() {
		t.Fatal("control: the pass this release recorded does not read as the fork's commit")
	}
	layInTheReleaseBeforesCommitRepo(t, pair)
	after := pair.Read(t, issue, "the read after the roll")
	otherCommitOfOwn(after, "the pass the release before recorded")
	after.Calls(t, parityInstallation, 0)
}
