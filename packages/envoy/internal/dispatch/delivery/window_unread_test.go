package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// windowUnreadWay is one way a read of the window reconcile leaves facts of acme/widgets#number
// unread. prepare sets GitHub, the CI record and the store up for it, and runs any read it needs
// first; read runs the read that leaves the facts unread, a complete pass where it is nil; facts is
// each fact that read leaves unread with the whole answer that leaves it so, and stored, where it is
// set, the answer as the facts row keeps it; answer has GitHub and the CI record answer every read.
type windowUnreadWay struct {
	name      string
	number    int
	checkMode bool
	prepare   func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI)
	read      func(t *testing.T, r *WindowReconcile) error
	facts     map[string]string
	stored    map[string]string
	answer    func(fake *windowTestGitHub, ci *windowTestCI)
}

// windowTestRequestID is the request id the fake's INTERNAL refusals quote where a way sets it.
const windowTestRequestID = "C0C0:1A2B:3C4D5E:6F7A8B:65A1B2C3"

// windowUnapproved is windowTestPull with no review at all.
func windowUnapproved(number int) map[string]any {
	pull := windowTestPull(number, "main")
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	return pull
}

// withReviewPage is pull with page as the page info of the first page of its reviews.
func withReviewPage(pull map[string]any, page map[string]any) map[string]any {
	pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = page
	return pull
}

// queueEntryOf is an entry of the merge queue at group naming pull request number at its head,
// or naming no pull request where number is 0.
func queueEntryOf(number int, group string) map[string]any {
	if number == 0 {
		return map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS"}
	}
	return queueEntryAt(number, fmt.Sprintf("head-%d", number), group)
}

// queueEntryAt is an entry of the merge queue at group naming pull request number at head.
func queueEntryAt(number int, head, group string) map[string]any {
	return map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS",
		"pullRequest": map[string]any{"number": number, "headRefOid": head}}
}

// windowCheckOnlyPull is acme/widgets#number at head with no review, whose head branch's last
// commit is commit, with a run of the approval check by its App there where run is not 0: in
// check mode the run is its approval, which the list records no pull request by.
func windowCheckOnlyPull(number int, head, commit string, run int64) map[string]any {
	pull := windowUnapproved(number)
	pull["headRefOid"] = head
	if run == 0 {
		pull["approvalCheck"] = approvalCheckAnswer(commit)
		return pull
	}
	pull["approvalCheck"] = approvalCheckAnswer(commit, approvalCheckSuite(windowTestApprovalCheck.AppID, commit, approvalCheckRun(run, "success")))
	return pull
}

// windowApprovalCheckPull is #7 approved at head-7, whose head branch's last commit is commit, with
// a run of the approval check by its App there where run is not 0.
func windowApprovalCheckPull(commit string, run int64, conclusion string) map[string]any {
	pull := windowTestPull(7, "main")
	if run == 0 {
		pull["approvalCheck"] = approvalCheckAnswer(commit)
		return pull
	}
	pull["approvalCheck"] = approvalCheckAnswer(commit, approvalCheckSuite(windowTestApprovalCheck.AppID, commit, approvalCheckRun(run, conclusion)))
	return pull
}

// windowUnreadWays is each way a read of the window reconcile leaves a fact of a pull request
// unread: the pull request holds an approval or a queue place, and is left out of GitHub's list
// where the way is a direct read's.
func windowUnreadWays() []windowUnreadWay {
	listed := func(pull map[string]any) func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
		return func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 20, "main")
			fake.pulls = append(fake.pulls, pull)
		}
	}
	answered := func(fake *windowTestGitHub, _ *windowTestCI) {
		fake.reviewsPastBound, fake.reviewsRefused, fake.reviewsGone = false, false, false
		fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(20, "main")}
	}
	morePages := map[string]any{"hasNextPage": true, "endCursor": "page-0"}
	queued := func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 25, "main")
		fake.direct[25] = windowUnapproved(25)
		fake.queue = []any{queueEntryOf(25, "group-25")}
		fake.mu.Unlock()
		defer fake.mu.Lock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the pass that reads #25 queued: %v", err)
		}
	}
	dequeued := func(fake *windowTestGitHub, _ *windowTestCI) { fake.queue, fake.queueRefused = nil, false }
	ciRead := func(hasRow bool, readErr error) func(*testing.T, *WindowReconcile, *windowTestGitHub, *windowTestCI) {
		return func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
			if hasRow {
				fake.mu.Unlock()
				err := r.Pass(t.Context())
				fake.mu.Lock()
				if err != nil {
					t.Fatalf("the pass that reads #7's CI record: %v", err)
				}
			}
			ci.set(cistore.State{}, false, readErr)
		}
	}
	ciAnswered := func(_ *windowTestGitHub, ci *windowTestCI) { ci.set(cistore.State{}, true, nil) }
	return []windowUnreadWay{
		{name: "a page of its reviews past the bound", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), morePages))(t, r, fake, ci)
				fake.reviewsPastBound = true
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "GitHub answered more than 10 pages of its reviews, the most one read takes"},
			answer: answered},
		{name: "a page of its reviews GitHub refuses", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), morePages))(t, r, fake, ci)
				fake.reviewsRefused = true
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "the read of page 2 of its reviews failed: window GraphQL FORBIDDEN: Resource not accessible by integration"},
			answer: answered},
		{name: "a page of its reviews GitHub answers no pull request for", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), morePages))(t, r, fake, ci)
				fake.reviewsGone = true
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "GitHub answered no pull request for page 2 of its reviews"},
			answer: answered},
		{name: "a page of its reviews whose cursor does not advance", number: 20,
			prepare: listed(withReviewPage(windowTestPull(20, "main"), map[string]any{"hasNextPage": true})),
			facts:   map[string]string{mergewindow.UnreadReviews: "GitHub answered page 1 of its reviews: a page cursor did not advance"},
			answer:  answered},
		{name: "a direct read GitHub answers no pull request for", number: 21,
			prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 21, "main")
				recordWindowApproval(t, r, "bob", 21, 21)
			},
			facts: map[string]string{
				mergewindow.UnreadState:   "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 21.",
				mergewindow.UnreadReviews: "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 21.",
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.direct[21] = windowTestPull(21, "main") }},
		{name: "a direct read GitHub answers null for with no error", number: 23,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 23, "main")
				recordWindowApproval(t, r, "bob", 23, 23)
				fake.direct[23] = nil
			},
			facts: map[string]string{
				mergewindow.UnreadState:   "GitHub answered no pull request",
				mergewindow.UnreadReviews: "GitHub answered no pull request",
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.direct[23] = windowTestPull(23, "main") }},
		{name: "a stack GitHub refuses", number: 22,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 22, "main")
				fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(22, "main"), windowTestPull(7, "main")}, true
			},
			facts:  map[string]string{mergewindow.UnreadStack: "GitHub answered FORBIDDEN: Resource not accessible by integration"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.stackRefused = false }},
		{name: "a stack with no trunk", number: 22,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 22, "main")
				pull := windowTestPull(22, "main")
				pull["stack"] = map[string]any{"number": 3}
				fake.pulls = append(fake.pulls, pull)
			},
			facts: map[string]string{mergewindow.UnreadStack: "GitHub answered a stack with no number or trunk"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(22, "main")}
			}},
		{name: "an approval check GitHub answers at another commit", number: 7, checkMode: true,
			prepare: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowApprovalCheckPull("other-7", 0, "")}
			},
			facts: map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered other-7 as the last commit of its head branch, not its head head-7"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
			}},
		{name: "a read of the merge queue GitHub refuses", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				queued(t, r, fake)
				fake.queueRefused, fake.requestID = true, windowTestRequestID
			},
			facts: map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query. " +
				"Please include `" + windowTestRequestID + "` when reporting this issue."},
			stored: map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query."},
			answer: dequeued},
		{name: "an entry of the merge queue that names no pull request", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				queued(t, r, fake)
				fake.queue = []any{queueEntryOf(0, "group-unnamed")}
			},
			facts:  map[string]string{mergewindow.UnreadQueue: "GitHub answered an entry of the merge queue with no pull request"},
			answer: dequeued},
		{name: "a refused repair while the head row and facts disagree", number: 44,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedRankedWindowPair(t, t.Context(), r.pool, 44, 45, "main")
				fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
				fake.restForbidden = true
			},
			facts: map[string]string{mergewindow.UnreadState: "the read of its head row failed: fetch acme/widgets PR #44: the GitHub App cannot read the repository: acme/widgets: status 403: {\"message\":\"Resource not accessible by integration\"}\n"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.restForbidden = false
				fake.rest[44] = windowRESTPullAt(44, "LINK-1: the work", "main", "head-44b")
			}},
		{name: "no CI record of the head without a checks row", number: 7,
			prepare: ciRead(false, nil),
			facts:   map[string]string{mergewindow.UnreadChecks: "no CI record of the head"},
			answer:  ciAnswered},
		{name: "no CI record of the head with a checks row", number: 7,
			prepare: ciRead(true, nil),
			facts:   map[string]string{mergewindow.UnreadChecks: "no CI record of the head"},
			answer:  ciAnswered},
		{name: "a CI record read that fails without a checks row", number: 7,
			prepare: ciRead(false, errors.New("the CI record could not be read")),
			facts:   map[string]string{mergewindow.UnreadChecks: "the read of its head's CI record failed: the CI record could not be read"},
			answer:  ciAnswered},
		{name: "a CI record read that fails with a checks row", number: 7,
			prepare: ciRead(true, errors.New("the CI record could not be read")),
			facts:   map[string]string{mergewindow.UnreadChecks: "the read of its head's CI record failed: the CI record could not be read"},
			answer:  ciAnswered},
		{name: "a refresh that stopped before it read an approval", number: 30,
			prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 30, "main")
				recordWindowApproval(t, r, "bob", 30, 30)
			},
			read: func(t *testing.T, r *WindowReconcile) error {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return r.Refresh(ctx)
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "the refresh stopped before it read them: context canceled"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.direct[30] = windowTestPull(30, "main") }},
		{name: "a refresh's read of an approval check a settlement asked for that fails", number: 7, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
				fake.mu.Unlock()
				defer fake.mu.Lock()
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass that reads run 701: %v", err)
				}
				recordApprovalSettlement(t, t.Context(), r.pool, 7, "head-7", 702, "failure")
				fake.mu.Lock()
				fake.direct[7], fake.directRefused = windowApprovalCheckPull("head-7", 702, "failure"), true
				fake.mu.Unlock()
			},
			read: func(t *testing.T, r *WindowReconcile) error { return r.Refresh(t.Context()) },
			facts: map[string]string{
				mergewindow.UnreadReviews:       "window GraphQL INTERNAL: Something went wrong while executing your query.",
				mergewindow.UnreadApprovalCheck: "the read of it failed: window GraphQL INTERNAL: Something went wrong while executing your query.",
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.directRefused = false
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 702, "failure")}
			}},
	}
}

// start is the way's reconcile after prepare, with its log in logs from then on.
func (w windowUnreadWay) start(t *testing.T) (*WindowReconcile, *windowTestGitHub, *windowTestCI, *logtest.Buffer) {
	t.Helper()
	var r *WindowReconcile
	var fake *windowTestGitHub
	var ci *windowTestCI
	if w.checkMode {
		r, fake = newApprovalCheckReconcile(t)
		ci = r.ci.(*windowTestCI)
	} else {
		ci = &windowTestCI{present: true}
		r, fake = newWindowTestReconcile(t, ci)
	}
	fake.mu.Lock()
	w.prepare(t, r, fake, ci)
	fake.mu.Unlock()
	logs := &logtest.Buffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return r, fake, ci, logs
}

// leave runs the way's read, which leaves its facts unread; a read that fails is one of the ways.
func (w windowUnreadWay) leave(t *testing.T, r *WindowReconcile) {
	t.Helper()
	read := w.read
	if read == nil {
		read = func(t *testing.T, r *WindowReconcile) error { return r.Pass(t.Context()) }
	}
	_ = read(t, r)
}

// windowOpenPullOf is open pull request #n of acme/widgets as the loader reads it, whether or not
// it is a subject of the window: a dequeued pull request with no approval is read and answered,
// and then is none.
func windowOpenPullOf(t *testing.T, r *WindowReconcile, n int) WindowPullRequest {
	t.Helper()
	all, err := readWindowPullRequests(t.Context(), r.pool, windowPullRequests, "acme/widgets")
	if err != nil {
		t.Fatalf("read the open pull requests: %v", err)
	}
	for _, p := range all {
		if p.Head.Number == n {
			return p
		}
	}
	t.Fatalf("acme/widgets has no open #%d", n)
	return WindowPullRequest{}
}

// windowOpenFactsOf is the facts of windowOpenPullOf.
func windowOpenFactsOf(t *testing.T, r *WindowReconcile, n int) *WindowFacts {
	t.Helper()
	return windowOpenPullOf(t, r, n).Facts
}

// windowGitHubFacts is every fact of a pull request a complete pass reads from GitHub.
var windowGitHubFacts = []string{mergewindow.UnreadState, mergewindow.UnreadReviews, mergewindow.UnreadStack,
	mergewindow.UnreadQueue, mergewindow.UnreadApprovalCheck}

func windowReadinessOf(t *testing.T, r *WindowReconcile, number int) mergewindow.Readiness {
	t.Helper()
	pr := windowPullRequest(windowFactsOf(t, r, number))
	for i := range pr.Approvals {
		if pr.Approvals[i].Commit == pr.Head {
			pr.Approvals[i].Proof.Ready = true
		}
	}
	return mergewindow.Ready(pr, nil, mergewindow.ApprovalCheck{})
}

// The preceding release's own statements, which edit unread without unread_causes: a current
// writer edits both, so it would hide a missing database repair while both releases serve.
func precedingReadyForReview(t *testing.T, r *WindowReconcile, number int, head string) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
		values ($1, $2, $3, $4, clock_timestamp())
		on conflict (repo, number) do update set updated_at = pull_request_window_facts.updated_at where false`,
		"acme/widgets", number, head, []string{"state"}); err != nil {
		t.Fatalf("the earlier build's lock of #%d's facts: %v", number, err)
	}
	if _, err := tx.Exec(ctx, `
			with stamp as materialized (select clock_timestamp() as written_at)
			update pull_request_window_facts f
			set head_sha = case when $3 <> '' then $3 else f.head_sha end,
				draft = coalesce($4, f.draft),
				cross_repository = coalesce($5, f.cross_repository),
				stack_head = case when $6 then $3 else f.stack_head end,
				stack_base = case when $6 then $7 else f.stack_base end,
				stack_number = case when $6 then $8 else f.stack_number end,
				stack_base_ref = case when $6 then $9 else f.stack_base_ref end,
				event_at = greatest(f.event_at, $10),
				closed_head = case when $12 and $10::timestamptz is not null and (f.event_at is null or $10 > f.event_at)
					then null else f.closed_head end,
				updated_at = stamp.written_at,
				unread = array(select distinct u from unnest(f.unread || '{}'::text[]) u where not (u = any($11::text[])) order by u)
			from stamp
			where f.repo = $1 and f.number = $2 and ($10::timestamptz is null or f.event_at is null or $10 >= f.event_at)`,
		"acme/widgets", number, head, new(false), (*bool)(nil), false, "main", (*int)(nil), (*string)(nil), (*time.Time)(nil),
		[]string{"state"}, false); err != nil {
		t.Fatalf("the earlier build's ready_for_review of #%d: %v", number, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func precedingMarkUnread(t *testing.T, r *WindowReconcile, number int, facts ...string) {
	t.Helper()
	ctx := t.Context()
	var started time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`,
		"acme/widgets", number, started).Scan(&older); err != nil {
		t.Fatal(err)
	}
	if !older {
		t.Fatalf("the earlier build's mark of #%d was fenced off before its write", number)
	}
	tag, err := tx.Exec(ctx, `
			update pull_request_window_facts set unread = array(select distinct u from unnest(unread || $3::text[]) u where not (u = any($4::text[])) order by u), updated_at = now()
			where repo = $1 and number = $2`, "acme/widgets", number, facts, []string{})
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier build's mark of #%d's %v: %d rows, %v", number, facts, tag.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func precedingChecksAnswer(t *testing.T, r *WindowReconcile, number int, head string) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	precedingChecksAnswerIn(t, tx, number, head)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func precedingChecksAnswerIn(t *testing.T, tx pgx.Tx, number int, head string) {
	t.Helper()
	ctx := t.Context()
	view := cistore.SummaryOf(windowGreenRecord)
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do nothing`, "acme/widgets", number, head, encoded, view.FailedChecks())
	if err != nil {
		t.Fatalf("the earlier build's insert of #%d's checks at %s: %v", number, head, err)
	}
	if tag.RowsAffected() == 0 {
		var raw []byte
		var unread bool
		if err := tx.QueryRow(ctx, `
		select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, "acme/widgets", number, head).Scan(&raw, &unread); err != nil {
			t.Fatal(err)
		}
		if !unread {
			t.Fatalf("#%d's checks at %s are read: the earlier build writes such a row again only for a changed view", number, head)
		}
		if _, err := tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, "acme/widgets", number, head, encoded, view.FailedChecks()); err != nil {
			t.Fatalf("the earlier build's answer of #%d's checks at %s: %v", number, head, err)
		}
	}
}

// windowChangedSummary is windowGreenRecord's view with one more check passed: a settlement that
// writes a read checks row again writes it for a view like this one.
func windowChangedSummary() cistore.Summary {
	changed := cistore.State{Generation: windowGreenRecord.Generation + 1, Checks: maps.Clone(windowGreenRecord.Checks)}
	changed.Checks["lint"] = cistore.Check{Name: "lint", CheckRunID: 3, Status: "completed", Conclusion: "success"}
	return cistore.SummaryOf(changed)
}

// precedingChecksRewriteIn is the earlier build's write of #number's read checks row at head for
// a settlement whose view changed (windowChangedSummary). It holds the row locked until tx ends.
func precedingChecksRewriteIn(ctx context.Context, tx pgx.Tx, number int, head string) error {
	view := windowChangedSummary()
	encoded, err := json.Marshal(view)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, "acme/widgets", number, head, encoded, view.FailedChecks())
	return err
}

// seedWindowRequiredChecks records acme/widgets' rules as a complete read stores them, before any
// pass has read them, so an ask of an approval check read in the first pass finds ci-ok required.
func seedWindowRequiredChecks(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{CodeQL,ci-ok}', now())
		on conflict (repo) do nothing`); err != nil {
		t.Fatalf("seed acme/widgets' required checks: %v", err)
	}
}

// waitForWindowLockWaiter waits until a backend of r's database waits on a lock in a statement
// whose text holds statement.
func waitForWindowLockWaiter(t *testing.T, r *WindowReconcile, what, statement string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var waiting int
		if err := r.pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and strpos(query, $1) > 0 and `+lockwaittest.Waiting, statement).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

// settleWithAskAcrossFailingRead runs, during r's next CI record read of #7, which ci fails, this
// build's settlement of head-7's checks in check mode: it answers the checks row (inserts it where
// row is "", answers it where row is "unread", writes it again for a changed view where row is
// "read"), then asks for an approval check read (askWindowApprovalCheckRead), which holds the
// facts row. The pass runs on a goroutine of its own and sends its answer to passed, and the
// settlement commits once the read's reason write waits on that facts row.
func settleWithAskAcrossFailingRead(t *testing.T, r *WindowReconcile, ci *windowTestCI, row string, passed chan<- error) {
	t.Helper()
	view := cistore.SummaryOf(windowGreenRecord)
	if row == "read" {
		view = windowChangedSummary()
	}
	holding := make(chan bool, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	settled := make(chan error, 1)
	ci.during = func() {
		go func() {
			_, err := recordWindowObservation(context.Background(), r.pool, "acme/widgets", 7, "head-7", view, func(tx pgx.Tx) error {
				asked, err := askWindowApprovalCheckRead(context.Background(), tx, "acme/widgets", 7, "head-7", "ci-ok",
					cistore.CheckRunRef{ID: 9001, Name: "ci-ok", Conclusion: "success"})
				holding <- asked && err == nil
				<-released
				return err
			})
			settled <- err
		}()
		if !<-holding {
			t.Error("the settlement's ask of an approval check read did not ask, so it holds no facts row")
			release()
		}
	}
	go func() { passed <- r.Pass(t.Context()) }()
	waitForWindowLockWaiter(t, r, "the read's reason write waiting on the facts row the settlement's ask holds",
		"pull_request_window_facts")
	release()
	if err := testwait.Receive(t, "the settlement's commit", settled); err != nil {
		t.Fatalf("the settlement: %v", err)
	}
}

func precedingChecksMark(t *testing.T, r *WindowReconcile, number int, head string) {
	t.Helper()
	var started time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	tag, err := r.pool.Exec(t.Context(), `
			update pull_request_window_checks set unread = true
			where repo = $1 and number = $2 and head_sha = $3 and updated_at < $4 and not unread`,
		"acme/widgets", number, head, started)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier build's mark of #%d's checks at %s: %d rows, %v", number, head, tag.RowsAffected(), err)
	}
}

func storedUnreadCause(t *testing.T, r *WindowReconcile, number int, key string) *string {
	t.Helper()
	var cause *string
	if err := r.pool.QueryRow(t.Context(), `
		select unread_causes->>$2 from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number, key).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	return cause
}

func TestWindowReconcileRecordsAndLogsEachUnreadCause(t *testing.T) {
	t.Parallel()
	for _, way := range windowUnreadWays() {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, logs := way.start(t)
			way.leave(t, r)
			facts := windowOpenFactsOf(t, r, way.number)
			if facts == nil {
				t.Fatalf("#%d has no facts after the read", way.number)
			}
			for fact, answer := range way.facts {
				stored := answer
				if s, ok := way.stored[fact]; ok {
					stored = s
				}
				if !slices.Contains(facts.Unread, fact) || facts.UnreadCauses[fact] != stored {
					t.Errorf("#%d's %s after the read: unread %v, answer %q; want it unread for %q", way.number, fact, facts.Unread, facts.UnreadCauses[fact], stored)
				}
			}
			if way.number == 44 {
				pull := windowFactsOf(t, r, 44)
				if pull.Head.HeadSHA != "head-44" || pull.Facts.HeadSHA != "head-44b" {
					t.Fatalf("the refused repair did not leave the two heads apart: head=%s, facts=%s", pull.Head.HeadSHA, pull.Facts.HeadSHA)
				}
			}
			if cause, ok := way.facts[mergewindow.UnreadState]; ok {
				if ready := windowReadinessOf(t, r, way.number); ready.Cause != cause {
					t.Errorf("state readiness lost its failure: %+v, want %q", ready, cause)
				}
			}
			if cause, ok := way.facts[mergewindow.UnreadChecks]; ok {
				if ready := windowReadinessOf(t, r, way.number); ready.Unread != "the checks of #7 at head-7" || ready.Cause != cause {
					t.Errorf("checks readiness = %+v, want the unread checks and %q", ready, cause)
				}
			}
			for fact := range facts.UnreadCauses {
				if _, ok := way.facts[fact]; !ok {
					t.Errorf("#%d holds an answer for %s, which the read did not leave unread: %v", way.number, fact, facts.UnreadCauses)
				}
			}
			var lines []map[string]any
			for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
				if line["level"] == "WARN" && line["repo"] == "acme/widgets" && line["number"] == float64(way.number) {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 {
				t.Fatalf("the read logged #%d %d times, want once: %s", way.number, len(lines), logs.String())
			}
			unread, _ := lines[0]["unread"].(map[string]any)
			for fact, answer := range way.facts {
				if unread[fact] != answer {
					t.Errorf("the log's answer for #%d's %s = %v, want %q", way.number, fact, unread[fact], answer)
				}
			}
			if way.name == "a refresh that stopped before it read an approval" {
				const want = "the refresh stopped before it read them: a later refresh stopped."
				for _, requestID := range []string{"REFRESH-A", "REFRESH-B"} {
					ctx, cancel := context.WithCancelCause(t.Context())
					cancel(fmt.Errorf("a later refresh stopped. Please include `%s` when reporting this issue.", requestID))
					_ = r.Refresh(ctx)
					if got := windowOpenFactsOf(t, r, way.number).UnreadCauses[mergewindow.UnreadReviews]; got != want {
						t.Errorf("the later refresh kept %q, want %q", got, want)
					}
				}
				later := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread"))
				if len(later) != 3 {
					t.Errorf("three canceled refreshes logged %d unread rows, want three", len(later))
				}
			}
			if _, ok := way.facts[mergewindow.UnreadChecks]; ok {
				const want = "the read of its head's CI record failed: a later CI read failed."
				for _, requestID := range []string{"CI-REQUEST-A", "CI-REQUEST-B"} {
					ci.set(cistore.State{}, false, fmt.Errorf("a later CI read failed. Please include `%s` when reporting this issue.", requestID))
					if err := r.Pass(t.Context()); err != nil {
						t.Fatal(err)
					}
					if ready := windowReadinessOf(t, r, way.number); ready.Cause != want {
						t.Errorf("CI readiness after request %s = %+v, want %q", requestID, ready, want)
					}
					var stored string
					if err := r.pool.QueryRow(t.Context(), `select unread_causes->>'checks@head-7' from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					if stored != want {
						t.Errorf("stored CI reason after request %s = %q, want %q", requestID, stored, want)
					}
				}
				laterLines := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread"))
				if len(laterLines) != 3 {
					t.Fatalf("the three CI reads logged %d unread rows, want three: %s", len(laterLines), logs.String())
				}
				for i, requestID := range []string{"CI-REQUEST-A", "CI-REQUEST-B"} {
					unread, _ := laterLines[i+1]["unread"].(map[string]any)
					if answer, _ := unread[mergewindow.UnreadChecks].(string); !strings.Contains(answer, requestID) {
						t.Errorf("CI read %d's log lost its whole answer: %v", i+2, unread)
					}
				}
			}

			fake.mu.Lock()
			way.answer(fake, ci)
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass whose reads GitHub answers: %v", err)
			}
			after := windowOpenFactsOf(t, r, way.number)
			for fact := range way.facts {
				if slices.Contains(after.Unread, fact) || after.UnreadCauses[fact] != "" {
					t.Errorf("#%d's %s after the pass that answers it: unread %v, answers %v; want it read with no answer", way.number, fact, after.Unread, after.UnreadCauses)
				}
			}
		})
	}
	t.Run("a CI failure belongs only to the head read", func(t *testing.T) {
		t.Parallel()
		ci := &windowTestCI{present: false, err: errors.New("an older head's CI read failed")}
		r, fake := newWindowTestReconcile(t, ci)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 7); ready.Cause != "the read of its head's CI record failed: an older head's CI read failed" {
			t.Fatalf("readiness at the failed head = %+v", ready)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		if facts := windowOpenFactsOf(t, r, 7); facts.UnreadCauses[mergewindow.UnreadChecks] != "" {
			t.Errorf("a new head inherited the older head's CI failure: %+v", facts)
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
		fake.mu.Unlock()
		ci.set(cistore.State{}, true, nil)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 7); !ready.Ready || ready.Cause != "" {
			t.Errorf("readiness after the successful new-head read = %+v", ready)
		}
		var stored map[string]string
		if err := r.pool.QueryRow(t.Context(), `select unread_causes from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if len(stored) != 0 {
			t.Errorf("the successful read kept an older head's failure: %v", stored)
		}
	})
	t.Run("a later read replaces the failure reason", func(t *testing.T) {
		t.Parallel()
		ways := windowUnreadWays()
		way := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == "a page of its reviews GitHub refuses" })]
		r, fake, _, _ := way.start(t)
		way.leave(t, r)
		if ready := windowReadinessOf(t, r, 20); ready.Cause != "the read of page 2 of its reviews failed: window GraphQL FORBIDDEN: Resource not accessible by integration" {
			t.Fatalf("readiness after the first failure = %+v", ready)
		}
		fake.mu.Lock()
		fake.reviewsRefused, fake.reviewsGone = false, true
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		const want = "GitHub answered no pull request for page 2 of its reviews"
		if ready := windowReadinessOf(t, r, 20); ready.Unread != "the reviews of #20" || ready.Cause != want {
			t.Errorf("readiness after the different failure = %+v, want the newest reason %q", ready, want)
		}
		var stored string
		if err := r.pool.QueryRow(t.Context(), `select unread_causes->>'reviews' from pull_request_window_facts where repo = 'acme/widgets' and number = 20`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != want {
			t.Errorf("stored reason after the different failure = %q, want %q", stored, want)
		}
	})
	t.Run("another request ID leaves the stored reason unchanged", func(t *testing.T) {
		t.Parallel()
		ways := windowUnreadWays()
		way := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == "a read of the merge queue GitHub refuses" })]
		r, fake, _, logs := way.start(t)
		way.leave(t, r)
		const want = "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query."
		for _, requestID := range []string{windowTestRequestID, "ANOTHER-REQUEST-ID"} {
			if requestID != windowTestRequestID {
				fake.mu.Lock()
				fake.requestID = requestID
				fake.mu.Unlock()
				way.leave(t, r)
			}
			var stored string
			if err := r.pool.QueryRow(t.Context(), `select unread_causes->>'queue' from pull_request_window_facts where repo = 'acme/widgets' and number = 25`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != want {
				t.Errorf("stored reason for request %s = %q, want %q", requestID, stored, want)
			}
			if ready := windowReadinessOf(t, r, 25); ready.Unread != "the queue of #25" || ready.Cause != want {
				t.Errorf("readiness for request %s = %+v, want the unchanged normalized reason", requestID, ready)
			}
		}
		lines := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread"))
		if len(lines) != 2 {
			t.Fatalf("the two failed passes logged %d unread rows, want two: %s", len(lines), logs.String())
		}
		for i, requestID := range []string{windowTestRequestID, "ANOTHER-REQUEST-ID"} {
			unread, _ := lines[i]["unread"].(map[string]any)
			if answer, _ := unread[mergewindow.UnreadQueue].(string); !strings.Contains(answer, requestID) {
				t.Errorf("pass %d's log lost its whole answer: %v", i+1, unread)
			}
		}
	})
	t.Run("an answering event ends the state failure's lifetime", func(t *testing.T) {
		t.Parallel()
		ways := windowUnreadWays()
		way := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == "a direct read GitHub answers no pull request for" })]
		r, _, _, _ := way.start(t)
		way.leave(t, r)
		if ready := windowReadinessOf(t, r, 21); !strings.Contains(ready.Cause, "Could not resolve to a PullRequest") {
			t.Fatalf("state readiness after the failed read = %+v", ready)
		}
		recordWindowPayload(t, t.Context(), r.pool, map[string]any{
			"kind": "pr", "action": "ready_for_review", "number": "21", "head_sha": "head-21", "base_ref": "main",
		})
		facts := windowOpenFactsOf(t, r, 21)
		if slices.Contains(facts.Unread, mergewindow.UnreadState) || facts.UnreadCauses[mergewindow.UnreadState] != "" {
			t.Fatalf("the event did not answer the state: %+v", facts)
		}
		var cause *string
		if err := r.pool.QueryRow(t.Context(), `select unread_causes->>'state' from pull_request_window_facts where repo = 'acme/widgets' and number = 21`).Scan(&cause); err != nil {
			t.Fatal(err)
		}
		if cause != nil {
			t.Errorf("the answering event kept the stored state failure: %q", *cause)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 21, HeadSHA: "head-21b", HeadRef: "branch-21", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 21); ready.Unread != "the state of #21 at head-21" || ready.Cause != "" {
			t.Errorf("readiness after the later head move = %+v, want unread state with no earlier failure", ready)
		}
	})
	t.Run("an earlier build's answer, a head move and its mark again show no earlier answer", func(t *testing.T) {
		t.Parallel()
		ways := windowUnreadWays()
		way := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == "a direct read GitHub answers no pull request for" })]
		r, _, _, _ := way.start(t)
		way.leave(t, r)
		const notFound = "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 21."
		if ready := windowReadinessOf(t, r, 21); ready.Cause != notFound {
			t.Fatalf("state readiness before the earlier build's answer = %+v, want %q", ready, notFound)
		}
		precedingReadyForReview(t, r, 21, "head-21")
		if cause := storedUnreadCause(t, r, 21, mergewindow.UnreadState); cause != nil {
			t.Errorf("the earlier build's answer of the state kept its failure: %q", *cause)
		}
		if facts := windowOpenFactsOf(t, r, 21); slices.Contains(facts.Unread, mergewindow.UnreadState) || facts.UnreadCauses[mergewindow.UnreadReviews] != notFound {
			t.Errorf("after the earlier build's answer of the state = %+v, want the state read and the reviews unread for %q", facts, notFound)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 21, HeadSHA: "head-21b", HeadRef: "branch-21", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 21); ready.Unread != "the state of #21 at head-21" || ready.Cause != "" {
			t.Errorf("readiness after the head move = %+v, want the state unread with no earlier failure", ready)
		}
		precedingMarkUnread(t, r, 21, mergewindow.UnreadState, mergewindow.UnreadReviews)
		if ready := windowReadinessOf(t, r, 21); ready.Unread != "the state of #21 at head-21" || ready.Cause != "" {
			t.Errorf("readiness after the earlier build's mark again = %+v, want the state unread with no earlier failure", ready)
		}
		if facts := windowOpenFactsOf(t, r, 21); facts.UnreadCauses[mergewindow.UnreadState] != "" || facts.UnreadCauses[mergewindow.UnreadReviews] != notFound {
			t.Errorf("answers after the earlier build's mark again = %v, want the reviews' alone, %q", facts.UnreadCauses, notFound)
		}
		precedingReadyForReview(t, r, 24, "head-24")
		precedingMarkUnread(t, r, 24, mergewindow.UnreadState)
		var none bool
		if err := r.pool.QueryRow(t.Context(), `select unread_causes is null from pull_request_window_facts where repo = 'acme/widgets' and number = 24`).Scan(&none); err != nil {
			t.Fatal(err)
		}
		if !none {
			t.Error("the earlier build's writes of a facts row it made recorded answers, want none")
		}
	})
	for _, name := range []string{"a CI record read that fails without a checks row", "a CI record read that fails with a checks row"} {
		t.Run("an earlier build's answer of the checks after "+name+" and its mark again show no earlier reason", func(t *testing.T) {
			t.Parallel()
			ways := windowUnreadWays()
			way := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == name })]
			r, _, _, _ := way.start(t)
			way.leave(t, r)
			const failed = "the read of its head's CI record failed: the CI record could not be read"
			precedingChecksAnswer(t, r, 7, "head-7b")
			if ready := windowReadinessOf(t, r, 7); ready.Unread != "the checks of #7 at head-7" || ready.Cause != failed {
				t.Errorf("readiness after the earlier build's answer at another head = %+v, want head-7's checks unread for %q", ready, failed)
			}
			precedingChecksAnswer(t, r, 7, "head-7")
			if cause := storedUnreadCause(t, r, 7, "checks@head-7"); cause != nil {
				t.Errorf("the earlier build's answer of the checks at head-7 kept the failure: %q", *cause)
			}
			precedingChecksMark(t, r, 7, "head-7")
			if ready := windowReadinessOf(t, r, 7); ready.Unread != "the checks of #7 at head-7" || ready.Cause != "" {
				t.Errorf("readiness after the earlier build's mark again = %+v, want the checks unread with no earlier reason", ready)
			}
		})
	}
	// A settlement that answers head-7's checks during a CI record read that fails leaves no reason
	// of that read, whichever commits first. Each answer write (an inserted clean row, an unread row
	// answered, a read row written again for a changed view) commits three ways: before the read's
	// reason write (the fence on that write); open across it and committed after (the checks
	// triggers, deferred to the settlement's commit); and, as a settlement in check mode does, with
	// its ask of an approval check read holding the facts row that the reason write then waits on
	// (the reason write locks that row before it reads the fence). The unread row is one the
	// preceding release marked, so it holds no reason before the read. An open settlement commits
	// once the statement it holds up waits on its lock, so the order does not rest on timing.
	answers := map[string]string{"": "inserts the head's checks row", "unread": "answers the head's unread checks row",
		"read": "rewrites the head's read checks row with a changed view"}
	commits := map[string]string{"before": "and commits before the reason write", "after": "and commits after the reason write",
		"ask": "and holds the facts row with its approval check ask across the reason write"}
	for _, row := range []string{"", "unread", "read"} {
		for _, commit := range []string{"before", "after", "ask"} {
			t.Run("a settlement during a CI record read that fails "+answers[row]+" "+commits[commit], func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				ci := &windowTestCI{present: true}
				r, _ := newWindowTestReconcile(t, ci)
				if row != "" {
					if err := r.Pass(ctx); err != nil {
						t.Fatalf("the pass that reads head-7's CI record: %v", err)
					}
				} else if commit == "ask" {
					seedWindowRequiredChecks(t, r)
				}
				if row == "unread" {
					precedingChecksMark(t, r, 7, "head-7")
				}
				ci.set(cistore.State{}, false, errors.New("the CI record could not be read"))
				passed := make(chan error, 1)
				switch {
				case commit == "ask":
					settleWithAskAcrossFailingRead(t, r, ci, row, passed)
				case commit == "after" && row == "read":
					// The rewrite holds the read row that the read's unread mark then waits on.
					opened := make(chan pgx.Tx, 1)
					ci.during = func() {
						tx, err := r.pool.Begin(ctx)
						if err != nil {
							t.Error(err)
							return
						}
						t.Cleanup(func() { rollbackOnItsOwnContext(context.Background(), tx) })
						if err := precedingChecksRewriteIn(ctx, tx, 7, "head-7"); err != nil {
							t.Errorf("the settlement's rewrite of head-7's read checks row: %v", err)
							return
						}
						opened <- tx
					}
					go func() { passed <- r.Pass(ctx) }()
					open := testwait.Receive(t, "the settlement's open rewrite of head-7's read checks row", opened)
					waitForWindowLockWaiter(t, r, "the read's unread mark waiting on the settlement's checks row",
						"update pull_request_window_checks set unread = true")
					if err := open.Commit(ctx); err != nil {
						t.Fatalf("commit the settlement: %v", err)
					}
				case commit == "after":
					var open pgx.Tx
					ci.during = func() {
						tx, err := r.pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						open = tx
						t.Cleanup(func() { rollbackOnItsOwnContext(context.Background(), tx) })
						precedingChecksAnswerIn(t, tx, 7, "head-7")
					}
					passed <- r.Pass(ctx)
					if open == nil {
						t.Fatal("the pass made no CI record read")
					}
					if err := open.Commit(ctx); err != nil {
						t.Fatalf("commit the settlement: %v", err)
					}
				case row == "read":
					ci.during = func() {
						tx, err := r.pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						defer rollbackOnItsOwnContext(ctx, tx)
						if err := precedingChecksRewriteIn(ctx, tx, 7, "head-7"); err != nil {
							t.Fatalf("the settlement's rewrite of head-7's read checks row: %v", err)
						}
						if err := tx.Commit(ctx); err != nil {
							t.Fatalf("commit the settlement: %v", err)
						}
					}
					passed <- r.Pass(ctx)
				default:
					ci.during = func() { recordGreenSettlement(t, ctx, r.pool, 7, "head-7") }
					passed <- r.Pass(ctx)
				}
				if err := testwait.Receive(t, "the pass whose CI record read fails during the settlement", passed); err != nil {
					t.Fatalf("the pass whose CI record read fails during the settlement: %v", err)
				}
				if cause := storedUnreadCause(t, r, 7, "checks@head-7"); cause != nil {
					t.Errorf("a reason stands after the settlement answered head-7's checks: %q", *cause)
				}
				precedingChecksMark(t, r, 7, "head-7")
				if ready := windowReadinessOf(t, r, 7); ready.Unread != "the checks of #7 at head-7" || ready.Cause != "" {
					t.Errorf("readiness after the earlier build's mark = %+v, want the checks unread with no reason of the answered read", ready)
				}
			})
		}
	}
}

// A complete pass whose reads GitHub answers reads again each fact of an open pull request that an
// earlier read left unread, with no event between, so no open pull request holds such a fact after
// it. Each row starts with one way's mark (windowUnreadWays) on a pull request that holds an
// approval or a queue place, left out of GitHub's list where the way is a direct read's. Beside
// them: the unread reviews of a pull request that holds neither, which the retained reads take
// by that mark alone; three pull requests with no approving review that one other arm of the
// retained reads alone reaches (a queued one, and in check mode a dequeued one whose approval
// check a read left unread, and one whose stored read of it a push left behind); and a pull request
// whose list read, or whose direct read in the same batch, fails in that pass, which leaves the
// others to be read. The pass reads each pull request once, from the list or directly
// (windowTestGitHub.initialReads): a listed one whose read fails, which leaves its reviews unread
// and so retained, gets no direct read; a further page of its reviews and the REST read that
// repairs a head row are no second read. Negative controls: dropping one arm of the retained reads
// fails the row of the pull request only that arm reaches; a pass that returns at a listed read's
// failure, or a direct read that stops at one pull request's failure, fails its neighbour's row; a
// list that leaves a pull request whose read failed out of the numbers it read fails the row of #26
// by its count, since GitHub answers its direct read as its list did.
func TestWindowReconcilePassReadsEachUnreadFactAgain(t *testing.T) {
	t.Parallel()
	priorReadAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedPriorReadAt := func(t *testing.T, r *WindowReconcile) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', 'base', '{CodeQL,ci-ok}', $1)
			on conflict (repo) do update set read_at = excluded.read_at`, priorReadAt); err != nil {
			t.Fatalf("seed the prior complete-read timestamp: %v", err)
		}
	}
	type row struct {
		windowUnreadWay
		failing int // a pull request whose read fails in the pass that answers the others
		// marked, where set, says whether the row's fact is unread, read from the loader rather than
		// from the facts the window's subjects hold, for a pull request that is no subject once the
		// pass answers it, or whose fact the loader marks.
		marked func(t *testing.T, r *WindowReconcile) bool
	}
	var rows []row
	for _, way := range windowUnreadWays() {
		rows = append(rows, row{windowUnreadWay: way})
	}
	ways := windowUnreadWays()
	direct := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == "a direct read GitHub answers no pull request for" })]
	rows = append(rows,
		row{windowUnreadWay: windowUnreadWay{name: "the unread reviews of a pull request with no approval and no queue place", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 20, "main")
				fake.pulls = append(fake.pulls, withReviewPage(windowUnapproved(20), map[string]any{"hasNextPage": true, "endCursor": "page-0"}))
				fake.reviewsRefused = true
			},
			facts: map[string]string{mergewindow.UnreadReviews: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.reviewsRefused = false
				fake.pulls, fake.direct[20] = []map[string]any{windowTestPull(7, "main")}, windowUnapproved(20)
			}}},
		row{windowUnreadWay: windowUnreadWay{name: "a direct read's pull request beside a listed one whose read fails", number: 21,
			prepare: direct.prepare, facts: direct.facts,
			answer: func(fake *windowTestGitHub, ci *windowTestCI) {
				direct.answer(fake, ci)
				listed := withReviewPage(windowTestPull(26, "main"), map[string]any{"hasNextPage": true, "endCursor": "page-0"})
				fake.pulls, fake.direct[26] = append(fake.pulls, listed), listed
				fake.reviewsRefused = true
			}}, failing: 26},
		row{windowUnreadWay: windowUnreadWay{name: "a direct read's pull request after one in its batch whose read fails", number: 21,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				direct.prepare(t, r, fake, ci)
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
				recordWindowApproval(t, r, "bob", 19, 19)
			},
			facts: direct.facts,
			answer: func(fake *windowTestGitHub, ci *windowTestCI) {
				direct.answer(fake, ci)
				fake.direct[19] = withReviewPage(windowTestPull(19, "main"), map[string]any{"hasNextPage": true, "endCursor": "page-0"})
				fake.reviewsRefused = true
			}}, failing: 19},
		// A queued pull request with no approval, which the list does not record, whose head row
		// a refused repair leaves behind its facts: only the arm of queued pull requests reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "a refused repair of a queued pull request with no approval", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 25, "main")
				pull := windowUnapproved(25)
				pull["headRefOid"] = "head-25b"
				fake.direct[25], fake.queue, fake.restForbidden = pull, []any{queueEntryAt(25, "head-25b", "group-25")}, true
			},
			facts: map[string]string{mergewindow.UnreadState: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.restForbidden = false
				fake.rest[25] = windowRESTPullAt(25, "the work", "main", "head-25b")
			}},
			marked: func(t *testing.T, r *WindowReconcile) bool {
				return slices.Contains(windowOpenFactsOf(t, r, 25).Unread, mergewindow.UnreadState)
			}},
		// In check mode, a pull request with no approving review whose approval check a read left
		// unread while it was queued, and which left the queue since: only the arm of unread approval
		// checks reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "an approval check GitHub answers at another commit, of a dequeued pull request with no review", number: 27, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 27, "main")
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
				fake.direct[27], fake.queue = windowCheckOnlyPull(27, "head-27", "other-27", 0), []any{queueEntryOf(27, "group-27")}
			},
			facts: map[string]string{mergewindow.UnreadApprovalCheck: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.direct[27], fake.queue = windowCheckOnlyPull(27, "head-27", "head-27", 727), nil
			}},
			marked: func(t *testing.T, r *WindowReconcile) bool {
				return slices.Contains(windowOpenFactsOf(t, r, 27).Unread, mergewindow.UnreadApprovalCheck)
			}},
		// In check mode, a pull request with no approving review whose approval check a read held
		// while it was queued, at a head a push then left behind: the loader takes the check as
		// unread, and only the arm of a run the stored read does not hold reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "an approval check read at a head a push left behind, of a dequeued pull request with no review", number: 28, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 28, "main")
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
				fake.direct[28], fake.queue = windowCheckOnlyPull(28, "head-28", "head-28", 728), []any{queueEntryOf(28, "group-28")}
			},
			read: func(t *testing.T, r *WindowReconcile) error {
				err := r.Pass(t.Context())
				if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
					Repo: "acme/widgets", Number: 28, HeadSHA: "head-28b", HeadRef: "branch-28", BaseRef: "main", State: "open",
				}); err != nil {
					t.Fatal(err)
				}
				return err
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.direct[28], fake.queue = windowCheckOnlyPull(28, "head-28b", "head-28b", 729), nil
			}},
			marked: func(t *testing.T, r *WindowReconcile) bool {
				_, unread := windowApprovalCheck(windowOpenPullOf(t, r, 28), windowTestApprovalCheck)
				return unread
			}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, _ := row.start(t)
			row.leave(t, r)
			if row.marked != nil {
				if !row.marked(t, r) {
					t.Fatalf("#%d's fact is read before the pass, want it unread", row.number)
				}
			} else if before := windowFactsOf(t, r, row.number).Facts; before == nil || !slices.ContainsFunc(slices.Collect(maps.Keys(row.facts)), func(fact string) bool {
				return slices.Contains(before.Unread, fact)
			}) {
				t.Fatalf("#%d before the pass = %+v, want its facts %v unread", row.number, before, slices.Collect(maps.Keys(row.facts)))
			}
			fake.mu.Lock()
			row.answer(fake, ci)
			clear(fake.initialReads)
			fake.mu.Unlock()
			seedPriorReadAt(t, r)
			err := r.Pass(t.Context())
			if (err != nil) != (row.failing != 0) {
				t.Fatalf("the pass whose reads GitHub answers = %v; want an error only for #%d's read", err, row.failing)
			}
			fake.mu.Lock()
			reads := maps.Clone(fake.initialReads)
			fake.mu.Unlock()
			for number, n := range reads {
				if n > 1 {
					t.Errorf("the pass read #%d %d times from the list and directly, want once", number, n)
				}
			}
			if row.failing != 0 && reads[row.failing] != 1 {
				t.Errorf("the pass read #%d, whose read fails, %d times from the list and directly, want once", row.failing, reads[row.failing])
			}
			read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if read.Repository == nil {
				t.Fatal("the repository lost its prior complete-read record")
			}
			if row.failing != 0 {
				if !read.Repository.ReadAt.Equal(priorReadAt) {
					t.Errorf("the pass with #%d's failed read advanced read_at to %s, want %s", row.failing, read.Repository.ReadAt, priorReadAt)
				}
			} else if !read.Repository.ReadAt.After(priorReadAt) {
				t.Errorf("the clean answering pass left read_at at %s, want it after %s", read.Repository.ReadAt, priorReadAt)
			}
			for _, p := range read.PullRequests {
				if p.Head.Number == row.failing || p.Facts == nil {
					continue
				}
				if unread := slices.DeleteFunc(slices.Clone(p.Facts.Unread), func(fact string) bool {
					return !slices.Contains(windowGitHubFacts, fact)
				}); len(unread) > 0 {
					t.Errorf("#%d after the pass that answers every read = %v unread (%v), want none", p.Head.Number, unread, p.Facts.UnreadCauses)
				}
			}
			if row.marked != nil && row.marked(t, r) {
				t.Errorf("#%d's fact after the pass that answers every read is unread, want it read", row.number)
			}
		})
	}
	t.Run("a rate-limited listed neighbour starts no retained read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedRankedWindowPair(t, ctx, r.pool, 44, 45, "main")
		seedWindowSubject(t, ctx, r.pool, 21, "LINK-2", "main", "head-21")
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
		fake.direct[21] = windowTestPull(21, "main")
		fake.restRateLimited = true
		fake.mu.Unlock()
		seedPriorReadAt(t, r)
		if err := r.Pass(ctx); err == nil {
			t.Fatal("the rate-limited repository read succeeded")
		} else if _, limited := githubapp.AsRateLimit(err); !limited {
			t.Fatalf("the repository read failed without GitHub's rate limit: %v", err)
		}
		read, err := ReadWindow(ctx, r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if read.Repository == nil {
			t.Fatal("the rate-limited pass lost the prior complete-read record")
		}
		if !read.Repository.ReadAt.Equal(priorReadAt) {
			t.Errorf("the rate-limited pass advanced read_at to %s, want %s", read.Repository.ReadAt, priorReadAt)
		}
		fake.mu.Lock()
		directReads := fake.directReads
		fake.mu.Unlock()
		if directReads != 0 {
			t.Errorf("the rate-limited repository started %d retained direct reads, want none", directReads)
		}
		if facts := windowFactsOf(t, r, 21).Facts; len(facts.Unread) != 0 || len(facts.UnreadCauses) != 0 {
			t.Errorf("the rate-limited neighbour changed #21's facts: %+v", facts)
		}
	})
}
