package delivery

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestReviewAMoveThatSeesAnotherRepositoryIdRemovesTheCredit(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name      string
		id        int64
		want      string
		refusedID int64
	}{
		{name: "control: the verified id", id: writerForkID, want: "issue"},
		{name: "another id", id: writerOtherID, refusedID: writerOtherID},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, false)
			storeForkKeyedRow(t, r.ctx, r.pool, 541, parentURL(541), "open", r.issue, time.Now().Add(-time.Hour))
			survivor := writerPull{repo: parentRepo, number: 541, headRepo: forkRepo, headID: arm.id, headRef: "legion/" + r.issue, title: "the work"}
			r.seed(survivor, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
			if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set read_inputs_digest = 'read', base_sha_head = head_sha, base_sha_unordered = false
				where repo = $1 and number = 541`, parentRepo); err != nil {
				t.Fatal(err)
			}
			r.serve(survivor)
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			if moved, _, err := reconcile.moveParentPullRequests(r.ctx); err != nil || moved != 1 {
				t.Fatalf("the guarded move answered %d, %v; want one move", moved, err)
			}
			if r.row(forkRepo, 541).found {
				t.Fatal("control: the fork-keyed row is still stored")
			}
			stored, err := storedHeadOf(r.ctx, r.pool, parentRepo, 541)
			if err != nil {
				t.Fatal(err)
			}
			if stored.refusedID != arm.refusedID {
				t.Errorf("the move stored refused repository ID %d, want %d", stored.refusedID, arm.refusedID)
			}
			now := time.Now()
			_, rejudged, err := listStaleHeadHalves(r.ctx, r.pool, 100, now, now.Add(-ReconcileInterval/2))
			if err != nil {
				t.Fatal(err)
			}
			r.storedPass()
			row := r.row(parentRepo, 541)
			t.Logf("after the move: %+v, refused id %d, heads due for another read %d", row, stored.refusedID, len(rejudged))
			want := arm.want
			if want == "issue" {
				want = r.issue
			}
			if row.issue != want {
				t.Errorf("the moved row credits %q, want %q", row.issue, want)
			}
		})
	}
}

func TestReviewACompletionThatSeesAnotherRepositoryIdRemovesTheCredit(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name string
		id   int64
		want string
	}{{"control: the verified id", writerForkID, "issue"}, {"another id", writerOtherID, ""}} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, true)
			p := r.serve(writerPull{repo: parentRepo, number: 1601, headRepo: forkRepo, headID: arm.id, headRef: "legion/" + r.issue, state: "closed"})
			r.storedPassRow(p, new(forkRepo), writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, &r.issue)
			r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
				payload := p.json()
				payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, p.sha()
				payload["created_at"], payload["user"] = writerStoredAt, map[string]any{"login": "octocat"}
				mustEncode(t, w, payload)
			})
			r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": p.sha(), "commit": map[string]any{
					"message": "Draw it", "author": map[string]any{"date": writerStoredAt}, "committer": map[string]any{"date": writerStoredAt}}}})
			})
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			if err := reconcile.completePartialPullRequest(r.ctx, DeliveryPullRequest{Repo: p.repo, Number: p.number}, time.Now()); err != nil {
				t.Fatal(err)
			}
			var stale bool
			var mergeCommit string
			if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale, coalesce(merge_commit_sha, '') from delivery_pull_requests where repo = $1 and number = $2`,
				p.repo, p.number).Scan(&stale, &mergeCommit); err != nil || mergeCommit != p.sha() {
				t.Fatalf("control: the completion stored merge commit %q (%v), want %s", mergeCommit, err, p.sha())
			}
			stored, err := storedHeadOf(r.ctx, r.pool, p.repo, p.number)
			if err != nil {
				t.Fatal(err)
			}
			r.storedPass()
			t.Logf("after the completion: inputs stale %v, refused id %d", stale, stored.refusedID)
			want := arm.want
			if want == "issue" {
				want = r.issue
			}
			r.storedCredits("after the completion", p, want, want)
		})
	}
}

// A completion whose answer is another pull request at the number (the repository made again
// under its old name, and the number reached again) writes nothing of that answer's head onto the
// head row: GitHub's id for the head repository is the other pull request's, not the row's. It
// marks no inputs stale, its own or a case-variant sibling's (followHeadIssue): a read of them
// asks for the head row's pull request, which the number no longer serves, and a stale row that
// GitHub does not serve is listed again each day (attributionGoneBackOff).
func TestACompletionThatGitHubAnswersWithAnotherPullRequestLeavesTheHeadRow(t *testing.T) {
	t.Parallel()
	const number = 1602
	const sibling = "Upstream/Widgets"
	another := testPullRequestID(parentRepo, number) + 1
	type state struct {
		refusedID     int64
		headIssue     bool
		stale         bool
		deliveryIssue bool
		siblingStale  bool
		siblingIssue  bool
	}
	for _, arm := range []struct {
		name      string
		pullID    int64
		headID    int64
		refused   bool
		overtaken bool
		want      state
	}{
		{name: "control: the row's pull request with another head id", headID: writerOtherID,
			want: state{refusedID: writerOtherID, stale: true, siblingStale: true}},
		{name: "another pull request with another head id", pullID: another, headID: writerOtherID,
			want: state{headIssue: true, deliveryIssue: true, siblingIssue: true}},
		{name: "another pull request at a row that holds a refusal", pullID: another, headID: writerForkID, refused: true,
			want: state{refusedID: writerOtherID, siblingIssue: true}},
		{name: "another pull request at a row written after its answer", pullID: another, headID: writerOtherID, overtaken: true,
			want: state{headIssue: true, deliveryIssue: true, siblingIssue: true}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, true)
			p := r.serve(writerPull{repo: parentRepo, number: number, pullID: arm.pullID, headRepo: forkRepo, headID: arm.headID,
				headRef: "legion/" + r.issue, state: "closed"})
			r.storedPassRow(p, new(forkRepo), writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, &r.issue)
			if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`,
				p.repo, p.number, testPullRequestID(p.repo, p.number)); err != nil {
				t.Fatal(err)
			}
			if arm.refused {
				if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set head_repository_refused_id = $3, issue_key = null
					where repo = $1 and number = $2`, p.repo, p.number, writerOtherID); err != nil {
					t.Fatal(err)
				}
			}
			if arm.overtaken {
				if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set event_at = $3::timestamptz where repo = $1 and number = $2`,
					p.repo, p.number, writerLaterAt); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Now().Add(-time.Hour)
			if _, err := r.pool.Exec(r.ctx, `
				insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial, issue_key,
					attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
					attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
				values ($1, $2, 'feat: a spelling', $3, 'octocat', $4, $4, false, $5, '{}', '{}', '{}', '{}', '{}', '{}', '{}', $6)`,
				sibling, number, p.url(), at, r.issue, forkRepo); err != nil {
				t.Fatal(err)
			}
			r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
				payload := p.json()
				payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, p.sha()
				payload["created_at"], payload["user"] = writerStoredAt, map[string]any{"login": "octocat"}
				if arm.pullID != 0 {
					// The other pull request's branch names no issue of the row's, so a judgement
					// of its inputs would change the credit.
					payload["head"].(map[string]any)["ref"] = "legion/NOPE-1"
				}
				mustEncode(t, w, payload)
			})
			r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": p.sha(), "commit": map[string]any{
					"message": "Draw it", "author": map[string]any{"date": writerStoredAt}, "committer": map[string]any{"date": writerStoredAt}}}})
			})
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			if err := reconcile.completePartialPullRequest(r.ctx, DeliveryPullRequest{Repo: p.repo, Number: p.number}, time.Now()); err != nil {
				t.Fatal(err)
			}
			var got state
			var mergeCommit, deliveryIssue, siblingIssue string
			if err := r.pool.QueryRow(r.ctx, `select coalesce(merge_commit_sha, ''), attribution_inputs_stale, coalesce(issue_key, '')
				from delivery_pull_requests where repo = $1 and number = $2`,
				p.repo, p.number).Scan(&mergeCommit, &got.stale, &deliveryIssue); err != nil || mergeCommit != p.sha() {
				t.Fatalf("control: the completion stored merge commit %q (%v), want %s", mergeCommit, err, p.sha())
			}
			if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale, coalesce(issue_key, '')
				from delivery_pull_requests where repo = $1 and number = $2`, sibling, number).Scan(&got.siblingStale, &siblingIssue); err != nil {
				t.Fatal(err)
			}
			stored, err := storedHeadOf(r.ctx, r.pool, p.repo, p.number)
			if err != nil {
				t.Fatal(err)
			}
			if stored.pullID != testPullRequestID(p.repo, p.number) {
				t.Errorf("the completion left the head row with pull request ID %d, want %d", stored.pullID, testPullRequestID(p.repo, p.number))
			}
			row := r.row(p.repo, p.number)
			if row.headRepoID != writerForkID {
				t.Errorf("the completion left the head row with head repository ID %d, want %d", row.headRepoID, writerForkID)
			}
			got.refusedID = stored.refusedID
			got.headIssue, got.deliveryIssue, got.siblingIssue = row.issue == r.issue, deliveryIssue == r.issue, siblingIssue == r.issue
			for name, issue := range map[string]string{"head row": row.issue, "delivery row": deliveryIssue, "sibling row": siblingIssue} {
				if issue != "" && issue != r.issue {
					t.Errorf("the %s credits %q, want %q or none", name, issue, r.issue)
				}
			}
			if got != arm.want {
				t.Errorf("after the completion: %+v, want %+v", got, arm.want)
			}
		})
	}
}
