package prclose

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestACloseGitHubAppliedUnderA5xxAnswerIsRecordedWithItsEvent(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"done", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			at := r.now.Add(-time.Minute)
			if status == "in_progress" {
				at = r.now.Add(-8 * 24 * time.Hour)
			}
			key := r.seedClose(1, status, at)
			if status == "in_progress" {
				r.priority(key, false)
			}
			r.github.mu.Lock()
			r.github.loseCloseAnswer = true
			r.github.mu.Unlock()

			r.pass()
			r.assertGitHubState(1, "closed")
			r.assertCloseCounts(1, key, 1, 1, 0)

			r.now = r.now.Add(5 * time.Minute)
			r.pass()
			r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
			r.assertCloseCounts(1, key, 1, 1, 1)
			var dropped bool
			must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null from pull_request_closes where number = 1`).Scan(&dropped))
			if dropped {
				t.Error("the attempt was dropped although Dispatch's own PATCH closed the pull request")
			}
		})
	}
}

func TestAnInternalCloseOwesAReadWithoutReplacingAJournalledMerge(t *testing.T) {
	t.Parallel()
	r := newRulesRig(t)
	key := r.seedClose(1, "done", r.now.Add(-time.Minute))
	r.exec(`update issues set mode='a2' where key=$1`, key)
	r.exec(`insert into repository_protected_bases (repo,base_ref,source) values ($1,'main','github_default')`, testRepo)
	r.pass()
	r.assertGitHubState(1, "closed")
	r.assertCloseCounts(1, key, 1, 1, 1)
	var reread bool
	var head, state string
	must(t, r.pool.QueryRow(r.ctx, `select head_sha,state,checked_at is null from pull_request_heads
		where repo=$1 and number=1`, testRepo).Scan(&head, &state, &reread))
	if state != "open" || !reread {
		t.Fatalf("internal close wrote state %q, reread owed = %t; want an observation awaiting readback", state, reread)
	}
	tx, err := r.pool.Begin(r.ctx)
	must(t, err)
	defer tx.Rollback(r.ctx)
	commit := strings.Repeat("b", 40)
	_, err = delivery.FinalizeConfirmedMerge(r.ctx, tx, r.broker, testRepo, 1, head, commit, "main", r.now)
	must(t, err)
	must(t, tx.Commit(r.ctx))
	later := r.now.Add(time.Second)
	must(t, delivery.UpsertPullRequestHead(r.ctx, r.pool, r.broker, delivery.PullRequestHead{
		Repo: testRepo, Number: 1, HeadSHA: head, BaseRef: "main", State: "closed",
		IssueKey: &key, AttributionComplete: true, FromEvent: true, EventAt: &later,
	}))
	var outcome, gotCommit string
	var obligations, events int
	must(t, r.pool.QueryRow(r.ctx, `select outcome, merged_commit,
		(select count(*) from work_obligations where addressed_issue=$1 and kind='pull_request_finalized'),
		(select count(*) from events where issue_key=$1 and type='pull_request.finalized')
		from work_pr_finalized where issue_key=$1 and repo=$2 and number=1`, key, testRepo).
		Scan(&outcome, &gotCommit, &obligations, &events))
	if outcome != "merged" || gotCommit != commit || obligations != 1 || events != 1 {
		t.Fatalf("observed close and webhook left outcome %q, commit %q, %d obligations, %d events", outcome, gotCommit, obligations, events)
	}
}
