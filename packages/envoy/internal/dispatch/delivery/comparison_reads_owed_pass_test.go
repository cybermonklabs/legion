package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// tidyPull is pull request number of acme/widgets as GitHub lists it among a commit's pull
// requests: open, headed at head on its own repository's branch, and titled, described and named
// after no issue, so its attribution reads its commit messages (attributeHead).
func tidyPull(number int, head string) map[string]any {
	return map[string]any{
		"number": number, "title": "Tidy the build", "body": "", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"state": "open", "merged": false, "updated_at": "2026-02-01T00:00:00Z",
		"head": map[string]any{"ref": "tidy", "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main"},
	}
}

// TestOnePassAsksGitHubForAPullRequestsCommitsOnce: two owed reads of one pass whose commits GitHub
// names one pull request for attribute it twice, and the second takes the first's commit messages
// (CommitMessageReads): the pass asks GitHub for each commit's pull requests once and for the pull
// request's commits once. The memo is the pass's alone: the next pass, owed both reads again, pages
// the commits again.
func TestOnePassAsksGitHubForAPullRequestsCommitsOnce(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
	rig.fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{tidyPull(8, owedMergedHead)})
	})
	rig.fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	owe := func(freshness Freshness) {
		for _, sha := range []string{owedPullsCommit, owedBranchCommit} {
			rig.owe(OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: sha, IssueKey: issue, Freshness: freshness})
		}
	}
	owe(AnswerMissing)
	rig.reconcile().runOnce(rig.ctx)
	for _, sha := range []string{owedPullsCommit, owedBranchCommit} {
		if sent := rig.count("GET /repos/acme/widgets/commits/" + sha + "/pulls"); sent != 1 {
			t.Errorf("the pass read the pull requests of %s %d times, want once", sha, sent)
		}
	}
	if sent := rig.count("GET /repos/acme/widgets/pulls/8/commits"); sent != 1 {
		t.Errorf("the pass paged #8's commits %d times, want once for both owed reads that name it (all it sent: %v)", sent, rig.reads())
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the pass left %v owed, want none", left)
	}

	owe(AnswerStale)
	rig.reconcile().runOnce(rig.ctx)
	if sent := rig.count("GET /repos/acme/widgets/pulls/8/commits"); sent != 2 {
		t.Errorf("two passes paged #8's commits %d times, want once each: the memo outlived its pass", sent)
	}
}

// TestAnIncompleteHeadPastTheCommitIsRecordedWithTheRead: GitHub names, for the owed commit, a pull
// request headed past it whose commits it fails to list, so its attribution is incomplete
// (incompletePastCredits). The pass records the read with that pull request's credit, nobody's
// (""), and for CommitPullReadStaleAfter rather than CommitPullSettledFor, so the results read
// reads the commit's discovery failed and owes it again within five minutes. Once GitHub lists the
// commits, the next pass completes the attribution and records none.
func TestAnIncompleteHeadPastTheCommitIsRecordedWithTheRead(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
	var listing atomic.Bool
	rig.fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{tidyPull(9, owedMergedHead)})
	})
	rig.fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		if !listing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Internal Server Error"}`)
			return
		}
		mustEncode(t, w, []any{})
	})
	rig.owe(OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: issue})
	rig.reconcile().runOnce(rig.ctx)

	now := time.Now()
	answer, err := ReadStoredCommitPullsAnswer(rig.ctx, rig.pool, "acme/widgets", owedPullsCommit, now)
	if err != nil || answer.Freshness != AnswerFresh || !slices.Equal(answer.IncompletePast, []string{""}) {
		t.Fatalf("the read naming #9 incomplete stands %+v, %v; want fresh with one incomplete head past it credited to nobody", answer, err)
	}
	later, err := ReadStoredCommitPulls(rig.ctx, rig.pool, "acme/widgets", owedPullsCommit, now.Add(CommitPullReadStaleAfter+time.Minute))
	if err != nil || later != AnswerStale {
		t.Errorf("past CommitPullReadStaleAfter the read stands %v, %v; want stale: a read naming an incomplete head past the commit is not settled", later, err)
	}

	listing.Store(true)
	rig.owe(OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: issue, Freshness: AnswerStale})
	rig.reconcile().runOnce(rig.ctx)
	answer, err = ReadStoredCommitPullsAnswer(rig.ctx, rig.pool, "acme/widgets", owedPullsCommit, time.Now())
	if err != nil || len(answer.IncompletePast) != 0 {
		t.Errorf("once GitHub lists #9's commits the read stands %+v, %v; want no incomplete head past the commit", answer, err)
	}
}
