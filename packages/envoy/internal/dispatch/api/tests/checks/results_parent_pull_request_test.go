//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A pass recorded at a fork's commit, the head of a pull request of the fork's parent, stands at
// that pull request, which the basis names by its own repository: Dispatch keeps the parent's pull
// request under the parent (acme-upstream/widgets) and reads its head as the commit of the fork it
// was learned through (read_via, acme/widgets), the repository the issue resolves to and the one a
// result recorded with no commit repository is taken to be of: the record stores none for a pass at
// the fork's commit. The writer and the read-only caller answer alike, whether the row is stored (a)
// or the read learns it from GitHub's answer for the fork's commit (b), where the writer stores it
// and the read-only caller lays it on its own read, and whether the App is installed on the parent
// (c) or not (b): an installed parent's row is read via the fork too, its head being the fork's.
//
// Mutants: the attributed arm reads the row's own repository (the head is then the parent's, and the
// record stores the parent as the pass's commit repository); the basis ignores the pull request's
// own repository (it names none); the read-only caller's answers carry no read_via (its basis is the
// parent's commit, and the two forms differ).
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
			storeParityParentHead(t, stack.rig.Database, 22415, apitest.HeadCommit, issue, learned, parityRepo, 4242)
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

	t.Run("b a parent's pull request the read learns", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "RPB", parityBeforeMergeCheck)
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.github.namesParentPulls(apitest.HeadCommit, parityParentPull(22415, apitest.HeadCommit, issue))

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
		read.Calls(t, parityPulls, 1)
	})

	t.Run("c an installed parent's pull request the read learns", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "RPC", parityBeforeMergeCheck)
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.github.installsOnParent()
		pair.github.namesParentPulls(apitest.HeadCommit, parityParentPull(22415, apitest.HeadCommit, issue))

		read := pair.Read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atParent)
		if answer := apitest.CheckOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		var readVia, headRepo *string
		if err := pair.writer.rig.Database.Pool.QueryRow(context.Background(),
			`select read_via, head_repo from pull_request_heads where repo = $1 and number = 22415`, parityParentRepo).Scan(&readVia, &headRepo); err != nil {
			t.Fatalf("read the writer's row of %s#22415: %v", parityParentRepo, err)
		}
		if readVia != nil || headRepo == nil || *headRepo != parityRepo {
			t.Fatalf("the writer stored %s#22415 read via %v, head %v; want no read_via and head %s: the parent is installed, its head is the fork's", parityParentRepo, readVia, headRepo, parityRepo)
		}
		read.Calls(t, parityPulls, 1)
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
		storeParityParentHead(t, stack.rig.Database, 22415, apitest.HeadCommit, issue, learned, "", 0)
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

// A pass the release before recorded at a parent's head during a roll names the parent as its
// commit's repository. Once GitHub moves that pull request's head, the pass stands at no basis, and
// it reads as the pass this release recorded at the fork's commit reads: at another commit, naming no
// repository, with no read of the parent, on which the App is installed nowhere.
//
// Control: before the row the release before wrote is laid in, this release's pass reads so too.
//
// Mutant: the results read takes the stored commit repository as it is (the pass is unknown for
// repository_unreadable, naming the parent, after an installation lookup of it).
func TestAPassTheReleaseBeforeRecordedAtAParentsHeadThatMovedIsTheForksCommit(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "RPM", parityBeforeMergeCheck)
	learned := pair.clock.Now().Add(-time.Hour)
	const movedHead = "5151515151515151515151515151515151515151"
	pair.each(func(stack *parityStack) {
		storeParityParentHead(t, stack.rig.Database, 22415, apitest.HeadCommit, issue, learned, "", 0)
	})
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	pair.each(func(stack *parityStack) {
		if _, err := stack.rig.Database.Pool.Exec(context.Background(),
			`update pull_request_heads set head_sha = $1 where repo = $2 and number = 22415`, movedHead, parityParentRepo); err != nil {
			t.Fatalf("move the head of %s#22415 on %s's stack: %v", parityParentRepo, stack.who, err)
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
