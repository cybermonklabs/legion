package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func windowRows(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select 'facts head=' || f.head_sha || ' draft=' || coalesce(f.draft::text, '<nil>') || ' queued=' || f.queued::text
			|| ' request=' || coalesce(f.queue_request::text, '<nil>')
			|| ' failed=[' || coalesce(array_to_string(c.failed_checks, ' '), '') || '] checks=' || coalesce(c.head_sha, '')
			|| ' stack=' || f.stack_head || '/' || f.stack_base || ':' || coalesce(f.stack_number::text, '<nil>') || '/' || coalesce(f.stack_base_ref, '<nil>')
			|| ' unread=[' || array_to_string(f.unread, ' ') || ']'
		from pull_request_window_facts f
		left join pull_request_serving_window_checks c on (c.repo, c.number, c.head_sha) = (f.repo, f.number, f.head_sha)
		union all select 'review ' || reviewer || ' ' || review_id || ' ' || state || ' ' || commit_sha
			|| case when write_access then ' writer' else '' end from pull_request_reviews
		union all select 'group ' || head_sha || ' ' || head_ref || ' ' || base_sha || case when destroyed_at is null then '' else ' destroyed' end
			from merge_window_merge_groups
		order by 1`)
	if err != nil {
		t.Fatalf("read the window's rows: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("read the window's rows: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the window's rows: %v", err)
	}
	return strings.Join(lines, "\n")
}

// If this test fails because it is brittle, delete it.
func TestWindowReviewOrderingAndDismissal(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, step := range []struct{ id, state, action, want string }{
		{"12", "approved", "submitted", "review alice 12 APPROVED h1"},
		{"11", "changes_requested", "submitted", "review alice 12 APPROVED h1"},
		{"13", "changes_requested", "submitted", "review alice 13 CHANGES_REQUESTED h1"},
		{"12", "approved", "dismissed", "review alice 13 CHANGES_REQUESTED h1"},
		{"13", "changes_requested", "dismissed", "review alice 13 DISMISSED h1"},
		{"13", "approved", "submitted", "review alice 13 DISMISSED h1"},
		{"14", "approved", "submitted", "review alice 14 APPROVED h1"},
	} {
		payload, err := json.Marshal(map[string]string{"kind": "review", "repo": "acme/widgets", "number": "7", "head_sha": "h1", "author": "alice",
			"review_id": step.id, "state": step.state, "action": step.action, "commit_id": "h1", "submitted_at": "2026-01-01T00:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, string(payload)); err != nil {
			t.Fatalf("record review %s %s: %v", step.id, step.action, err)
		}
		rows := windowRows(t, ctx, pool)
		if got := rows[strings.Index(rows, "review "):]; got != step.want {
			t.Fatalf("after review %s %s %s the review row is %q, want %q", step.id, step.state, step.action, got, step.want)
		}
	}
}

func TestReadWindowStopsTheChainAtTheDefaultBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, head := range []PullRequestHead{
		{Number: 1, HeadSHA: "fork", HeadRef: "main", BaseRef: "main", State: "open"},
		{Number: 2, HeadSHA: "bottom", HeadRef: "layer-1", BaseRef: "main", State: "open"},
		{Number: 3, HeadSHA: "top", HeadRef: "layer-2", BaseRef: "layer-1", State: "open"},
		{Number: 4, HeadSHA: "alone", HeadRef: "alone", BaseRef: "main", State: "open"},
		{Number: 5, HeadSHA: "shut", HeadRef: "shut", BaseRef: "main", State: "closed"},
	} {
		head.Repo = "acme/widgets"
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("seed #%d: %v", head.Number, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now());
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ('acme/widgets', 3, 'alice', 1, 'APPROVED', 'top', now(), true), ('acme/widgets', 5, 'alice', 2, 'APPROVED', 'shut', now(), true)`); err != nil {
		t.Fatal(err)
	}
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	var numbers []string
	for _, p := range read.PullRequests {
		numbers = append(numbers, fmt.Sprint(p.Head.Number))
	}
	if got := strings.Join(numbers, " "); got != "2 3" {
		t.Fatalf("ReadWindow answered #%s, want #2 and #3: the subject #3 and the layer below it, and not the fork #1 whose head branch is named main", got)
	}
}

func TestReadWindowAnswersAPullRequestWhoseStackReadFailed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 4; n++ {
		sha, ref := fmt.Sprintf("head-%d", n), fmt.Sprintf("branch-%d", n)
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: n, HeadSHA: sha, HeadRef: ref, BaseRef: "release", State: "open"}); err != nil {
			t.Fatalf("seed #%d: %v", n, err)
		}
		recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": fmt.Sprint(n),
			"head_sha": sha, "head_ref": ref, "base_ref": "release", "draft": "false", "stack_read": "true"})
		if n%2 == 1 {
			seedWriterApproval(t, ctx, pool, n, "alice", sha)
		}
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_window_facts set unread = array_append(unread, $1) where repo = 'acme/widgets' and number in (1, 2)`,
		mergewindow.UnreadStack); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		every bool
		want  string
	}{{false, "1"}, {true, "1 2"}} {
		read, err := readWindow(ctx, pool, windowPullRequests, "acme/widgets", mergewindow.ApprovalCheck{}, row.every)
		if err != nil {
			t.Fatal(err)
		}
		var numbers []string
		for _, p := range read.PullRequests {
			numbers = append(numbers, fmt.Sprint(p.Head.Number))
		}
		if got := strings.Join(numbers, " "); got != row.want {
			t.Errorf("the read of every pull request %t answered #%s, want #%s", row.every, got, row.want)
		}
	}
}

func recordWindowPayload(t *testing.T, ctx context.Context, pool *store.Pool, payload map[string]any) {
	t.Helper()
	payload["repo"] = "acme/widgets"
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, string(raw)); err != nil {
		t.Fatalf("record %s: %v", raw, err)
	}
}

func TestReadWindowStepsOntoNoForksBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, pr := range []struct {
		number           int
		head, base, from string
	}{
		{10, "layer-1", "main", "stranger/widgets"},
		{20, "layer-1", "main", "acme/widgets"},
		{30, "layer-2", "layer-1", "acme/widgets"},
	} {
		sha := fmt.Sprintf("head-%d", pr.number)
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: pr.number, HeadSHA: sha, HeadRef: pr.head, BaseRef: pr.base, State: "open"}); err != nil {
			t.Fatalf("seed #%d: %v", pr.number, err)
		}
		recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": fmt.Sprint(pr.number),
			"head_sha": sha, "head_ref": pr.head, "base_ref": pr.base, "head_repo": pr.from, "draft": "false"})
	}
	seedWriterApproval(t, ctx, pool, 30, "alice", "head-30")
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	var numbers []string
	for _, p := range read.PullRequests {
		numbers = append(numbers, fmt.Sprint(p.Head.Number))
	}
	if got := strings.Join(numbers, " "); got != "20 30" {
		t.Fatalf("ReadWindow answered #%s, want #20 and #30: #30's layer is this repository's #20, not fork #10", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestALatePullRequestEventDoesNotMoveTheFactsBack(t *testing.T) {
	t.Parallel()
	const early, middle, late = "2026-01-01T00:00:00Z", "2026-01-01T00:02:00Z", "2026-01-01T00:05:00Z"
	for _, row := range []struct {
		name   string
		events []map[string]any
		want   string
	}{
		{"a push to h2, then the push to h1 delivered late",
			[]map[string]any{{"action": "synchronize", "head_sha": "h2", "updated_at": late}, {"action": "synchronize", "head_sha": "h1", "updated_at": early}},
			"head=h2 queued=false request=<nil>"},
		{"an enqueue, then a push while the queue read is due",
			[]map[string]any{{"action": "enqueued", "head_sha": "h1", "updated_at": early}, {"action": "synchronize", "head_sha": "h2", "updated_at": late}},
			"head=h2 queued=false request=2"},
		{"queue moves never set queued, in any order and at any time",
			[]map[string]any{
				{"action": "enqueued", "head_sha": "h1", "updated_at": late}, {"action": "dequeued", "head_sha": "h1", "updated_at": early},
				{"action": "dequeued", "head_sha": "h1", "updated_at": late}, {"action": "enqueued", "head_sha": "h1", "updated_at": early},
				{"action": "dequeued", "head_sha": "h1", "updated_at": early}, {"action": "dequeued", "head_sha": "h1"},
				{"action": "labeled", "head_sha": "h1", "updated_at": late}, {"action": "dequeued", "head_sha": "h1", "updated_at": middle},
				{"action": "enqueued", "head_sha": "h1", "updated_at": middle},
			},
			"head=h1 queued=false request=8"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			for _, event := range row.events {
				event["kind"], event["number"], event["base_ref"] = "pr", "7", "main"
				recordWindowPayload(t, ctx, pool, event)
			}
			var got string
			if err := pool.QueryRow(ctx, `
				select 'head=' || head_sha || ' queued=' || queued::text || ' request=' || coalesce(queue_request::text, '<nil>')
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != row.want {
				t.Fatalf("#7's facts = %s, want %s", got, row.want)
			}
		})
	}
}

func TestARefusedPullRequestEventLeavesTheRowUntouched(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "labeled", "number": "7", "head_sha": "h2", "base_ref": "main", "updated_at": "2026-01-01T00:05:00Z"})
	var before time.Time
	if err := pool.QueryRow(ctx, `select updated_at from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	wrote, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"},
		`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"h1","base_ref":"main","updated_at":"2026-01-01T00:00:00Z"}`)
	if err != nil || wrote {
		t.Fatalf("a pull_request event older than the one applied: wrote %t, %v; want nothing written", wrote, err)
	}
	var after time.Time
	var head string
	if err := pool.QueryRow(ctx, `select updated_at, head_sha from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&after, &head); err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) || head != "h2" {
		t.Fatalf("after a refused event: updated_at %v (was %v), head %s; want the row as it was, at h2", after, before, head)
	}
}

func TestAPullRequestEventIsFencedByTheRowItLocks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": "7", "head_sha": "h0", "base_ref": "main", "updated_at": "2026-01-01T00:00:00Z"})
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, holder)
	if _, err := holder.Exec(ctx, `select 1 from pull_request_window_facts where repo = 'acme/widgets' and number = 7 for update`); err != nil {
		t.Fatal(err)
	}
	backend := windowFirstBackend{table: "pull_request_window_facts", pids: make(chan uint32, 1)}
	events := storetest.Traced(t, pool, backend, nil)
	done := make(chan error, 1)
	go func() {
		_, err := RecordWindowEnvelope(ctx, events, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"h1","base_ref":"main","updated_at":"2026-01-01T00:02:00Z"}`)
		done <- err
	}()
	pid := testwait.Receive(t, "the event's backend", backend.pids)
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("the event answered %v before it queued behind the facts row", err)
	}
	if _, err := holder.Exec(ctx, `
		update pull_request_window_facts set head_sha = 'h2', event_at = '2026-01-01T00:05:00Z', updated_at = now()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the event's write", done); err != nil {
		t.Fatal(err)
	}
	var head string
	if err := pool.QueryRow(ctx, `select head_sha from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if head != "h2" {
		t.Fatalf("head after an older event that waited for a newer read = %s, want h2", head)
	}
}

// Only a view of the row's head clears its checks from unread: a view of an older head, recorded
// late, says nothing of the head's own checks, which stay unread until a view of the head itself
// comes, and its failure is no failure of the head.
func TestALateSettlementLeavesTheHeadsChecksUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h2")
	recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"lint", 100, "failure"}))
	if got, want := windowCurrentChecks(t, ctx, pool), "checks= failed=[] passed=[] running=[] unread=true"; got != want {
		t.Fatalf("after a late view of h1, #7 reads %s, want %s", got, want)
	}
	recordWindowView(t, ctx, pool, 7, "h2", windowRecord(1, windowRecordRun{"lint", 200, "success"}))
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h2 failed=[] passed=[lint] running=[] unread=false"; got != want {
		t.Fatalf("after the view of h2, #7 reads %s, want %s", got, want)
	}
}

func recordWindowView(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string, record cievents.Head, statuses ...cievents.WindowStatus) {
	t.Helper()
	cieventstest.ServeForTest(t, pool)
	view := windowViewOf(record)
	view.Evidence = mustWindowEvidence(t, ctx, pool, head)
	if len(statuses) > 0 {
		view.MergeStatuses(statuses)
	}
	if _, err := recordWindowObservation(ctx, pool, "acme/widgets", number, head, view, nil); err != nil {
		t.Fatalf("record the window's view of #%d at %s: %v", number, head, err)
	}
}

func advanceWindowFixtureEvidence(ctx context.Context, pool *store.Pool, head string) error {
	_, err := pool.Exec(ctx, `insert into ci_head_evidence (repo, head_sha, generation) values ('acme/widgets', $1, 1)
		on conflict (repo, head_sha) do update set generation = ci_head_evidence.generation + 1`, head)
	return err
}

func windowRecord(generation uint64, runs ...windowRecordRun) cievents.Head {
	head := cievents.Head{Known: true, Generation: generation}
	for _, run := range runs {
		held := cievidence.CheckRun{ID: run.id, Name: run.name, AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunInProgress, StartedAt: windowRunStart}
		if run.conclusion != "" {
			held.Status, held.Conclusion = cievidence.RunCompleted, cievidence.Conclusion(run.conclusion)
		}
		head.Runs = append(head.Runs, held)
	}
	return head
}

type windowRecordRun struct {
	name       string
	id         int64
	conclusion string
}

func windowCurrentChecks(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number == 7 && p.Facts != nil {
			return fmt.Sprintf("checks=%s failed=%v passed=%v running=%v unread=%t", p.Facts.ChecksHead, p.Facts.FailedChecks,
				p.Facts.PassedChecks, p.Facts.RunningChecks, slices.Contains(p.Facts.Unread, mergewindow.UnreadChecks))
		}
	}
	t.Fatalf("ReadWindow answered no facts of #7: %+v", read.PullRequests)
	return ""
}

func seedApprovedSeven(t *testing.T, ctx context.Context, pool *store.Pool, head string) {
	t.Helper()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: head, HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "synchronize", "number": "7", "head_sha": head, "base_ref": "main", "draft": "false"})
	seedWriterApproval(t, ctx, pool, 7, "alice", head)
}

func seedWriterApproval(t *testing.T, ctx context.Context, pool *store.Pool, number int, reviewer, commit string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := writeWindowReview(ctx, tx, PullRequestReview{Repo: "acme/widgets", Number: number, Reviewer: reviewer, ReviewID: int64(number),
		State: "APPROVED", CommitSHA: commit, SubmittedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

type readWindowQueryer struct {
	store.Queryer
	queries int
	between func()
}

func (q *readWindowQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if q.queries++; q.queries == 2 {
		q.between()
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func TestReadWindowFilesEachReviewUnderItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		seven bool
		want  string
	}{
		{"beside an open pull request", true, "#7 alice"},
		{"with no pull request open in the first read", false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if row.seven {
				seedApprovedSeven(t, ctx, pool, "head-7")
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 8, HeadSHA: "head-8", HeadRef: "branch-8", BaseRef: "main", State: "closed"}); err != nil {
				t.Fatal(err)
			}
			seedWriterApproval(t, ctx, pool, 8, "bob", "head-8")
			q := &readWindowQueryer{Queryer: pool, between: func() {
				if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'open' where repo = 'acme/widgets' and number = 8`); err != nil {
					t.Error(err)
				}
			}}
			read, err := ReadWindow(ctx, q, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range read.PullRequests {
				for _, review := range p.Reviews {
					got = append(got, fmt.Sprintf("#%d %s", p.Head.Number, review.Reviewer))
				}
			}
			if strings.Join(got, ", ") != row.want {
				t.Fatalf("ReadWindow's reviews with #8 reopened between its two reads = %q, want %q", got, row.want)
			}
			if q.queries < 2 {
				t.Fatalf("ReadWindow made %d queries, so #8 never reopened between the head rows and the reviews", q.queries)
			}
		})
	}
}

func TestReadWindowKeepsAnApprovalReplacedBetweenItsReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		facts  bool
		before string
	}{
		{"over an approval a writers-only read returned", true, "review alice 7 APPROVED head-7 writer"},
		{"with no facts row in the first read", false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if row.facts {
				seedApprovedSeven(t, ctx, pool, "head-7")
			} else if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
				t.Fatal(err)
			}
			var factsBefore bool
			var reviewsBefore, reviewsAfter string
			q := &readWindowQueryer{Queryer: pool, between: func() {
				factsBefore = strings.Contains(windowRows(t, ctx, pool), "facts head=")
				reviewsBefore = windowReviewRows(t, ctx, pool)
				recordWindowPayload(t, ctx, pool, map[string]any{"kind": "review", "action": "submitted", "number": "7", "author": "alice", "review_id": "99",
					"state": "approved", "commit_id": "head-7", "head_sha": "head-7", "submitted_at": "2026-01-02T00:00:00Z"})
				reviewsAfter = windowReviewRows(t, ctx, pool)
			}}
			read, err := ReadWindow(ctx, q, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if q.queries < 2 || factsBefore != row.facts || reviewsBefore != row.before || reviewsAfter != "review alice 99 APPROVED head-7" {
				t.Fatalf("the replacement did not come between ReadWindow's reads as planned: %d queries, a stored facts row before the hook %t, reviews %q before and %q after",
					q.queries, factsBefore, reviewsBefore, reviewsAfter)
			}
			i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
			counted := i >= 0 && slices.ContainsFunc(read.PullRequests[i].Reviews, func(r PullRequestReview) bool { return r.Reviewer == "alice" && r.State == "APPROVED" })
			unread := i >= 0 && read.PullRequests[i].Facts != nil && slices.Contains(read.PullRequests[i].Facts.Unread, mergewindow.UnreadReviews)
			if !counted && !unread {
				t.Fatalf("ReadWindow with alice's approval of #7 replaced between its reads answered %+v, want #7 with her approval counted or its reviews unread", read.PullRequests)
			}
		})
	}
}

// A view can arrive before the push that makes its head current. An obsolete evidence stamp
// cannot replace the projection of current facts. ci-ok is a required check in this fixture.
// The three check lists come from the projection, not the row's failed_checks column. A view an
// older build took by other rules (no Projection) is served as no view: the head's checks read
// unread, naming why, though its evidence is current.
// Mutant: the reader serves a view of another projection (Dispatch verification reads passed by its
// status; the older-view row fails).
func TestWindowUsesCurrentHeadCheckFacts(t *testing.T) {
	t.Parallel()
	ok, failed := "success", "failure"
	for _, row := range []struct {
		name  string
		steps func(t *testing.T, ctx context.Context, pool *store.Pool)
		want  string
	}{
		{"a red view before its push", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 100, ok}))
			recordWindowView(t, ctx, pool, 7, "h2", windowRecord(1, windowRecordRun{"ci-ok", 200, failed}))
			seedApprovedSeven(t, ctx, pool, "h2")
		}, "checks=h2 failed=[ci-ok] passed=[] running=[] unread=false"},
		{"an older view recorded last", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			cieventstest.ServeForTest(t, pool)
			stale := windowViewOf(windowRecord(2, windowRecordRun{"ci-ok", 900, failed}))
			stale.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
			if err := advanceWindowFixtureEvidence(ctx, pool, "h1"); err != nil {
				t.Fatal(err)
			}
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(3, windowRecordRun{"ci-ok", 900, failed}, windowRecordRun{"ci-ok", 901, ok}))
			if wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", stale, nil); err != nil || wrote {
				t.Fatalf("stale projection wrote=%t, err=%v; want it refused", wrote, err)
			}
		}, "checks=h1 failed=[] passed=[ci-ok] running=[] unread=false"},
		{"a run still running, a skipped and a neutral one, and a pending status", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 100, ""}, windowRecordRun{"docs", 101, "neutral"}, windowRecordRun{"lint", 102, "skipped"}),
				cievents.WindowStatus{Context: "deploy", State: "pending"})
		}, "checks=h1 failed=[] passed=[docs lint] running=[ci-ok deploy] unread=false"},
		{"queued and waiting runs still run", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			record := windowRecord(1, windowRecordRun{"build", 100, ""}, windowRecordRun{"ci-ok", 101, ""})
			record.Runs[0].Status, record.Runs[1].Status = cievidence.RunQueued, cievidence.RunWaiting
			recordWindowView(t, ctx, pool, 7, "h1", record)
		}, "checks=h1 failed=[] passed=[] running=[build ci-ok] unread=false"},
		{"a running check that completes", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 100, ""}))
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(2, windowRecordRun{"ci-ok", 100, ok}))
		}, "checks=h1 failed=[] passed=[ci-ok] running=[] unread=false"},
		{"a run and a status of one name", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"build", 100, ok}, windowRecordRun{"ci-ok", 101, ok}),
				cievents.WindowStatus{Context: "build", State: "failure"},
				cievents.WindowStatus{Context: "ci-ok", State: "pending"})
		}, "checks=h1 failed=[build] passed=[] running=[ci-ok] unread=false"},
		{"a failed_checks column the view does not hold", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 100, ok}))
			tag, err := pool.Exec(ctx, `
				update pull_request_event_window_checks set failed_checks = '{ci-ok}'
				where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store a failed_checks the view does not hold: %v, %v", tag, err)
			}
		}, "checks=h1 failed=[] passed=[ci-ok] running=[] unread=false"},
		{"a view an older build stored, as a build before R32 stored it", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 100, ok}, windowRecordRun{"Legion verification", 101, ok}))
			tag, err := pool.Exec(ctx, `
				update pull_request_event_window_checks
				set settlement = jsonb_set(jsonb_set(settlement,
					'{passed,Dispatch verification}', '"success"'),
					'{statuses}', '[{"context": "Dispatch verification", "state": "success", "created_at": "2026-12-01T00:00:00Z"}]')
					- 'projection'
				where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store a view an older build stored: %v, %v", tag, err)
			}
			read, err := ReadWindow(ctx, pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
			if i < 0 || read.PullRequests[i].Facts == nil || read.PullRequests[i].Facts.UnreadCauses[mergewindow.UnreadChecks] != windowOlderViewCause {
				t.Fatalf("ReadWindow answered %+v; want #7's checks unread because an older build stored their view", read.PullRequests)
			}
		}, "checks= failed=[] passed=[] running=[] unread=true"},
		{"a required check a gap of the record touches", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			record := windowRecord(1, windowRecordRun{"ci-ok", 100, ok})
			record.Missing = []cievents.Gap{{SuiteID: 1, Name: "ci-ok", Reason: cievents.GapUnresolved}}
			recordWindowView(t, ctx, pool, 7, "h1", record)
			read, err := ReadWindow(ctx, pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
			if i < 0 {
				t.Fatalf("ReadWindow answered no #7: %+v", read.PullRequests)
			}
			pr := windowPullRequest(read.PullRequests[i])
			if ready := mergewindow.Ready(pr, []string{"ci-ok"}, mergewindow.ApprovalCheck{}); ready.Ready || !strings.HasPrefix(ready.Reason, "the required check ci-ok reads unread: ") {
				t.Fatalf("Ready(#7) = %+v, want ci-ok refused as unread", ready)
			}
		}, "checks=h1 failed=[] passed=[] running=[] unread=false"},
		{"a sparse legacy settlement does not drop a failure", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 2, Snapshot: "first", CheckRuns: []cirecord.CheckRunRef{
				{Name: "ci-ok", ID: 100, Conclusion: failed}, {Name: "lint", ID: 101, Conclusion: ok},
			}, Failed: cirecord.StatusGroup{Checks: []string{"ci-ok"}}})
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 3, Snapshot: "second", CheckRuns: []cirecord.CheckRunRef{
				{Name: "lint", ID: 102, Conclusion: ok},
			}})
		}, "checks=h1 failed=[ci-ok] passed=[lint] running=[] unread=false"},
		{"mixed legacy attempts take the newest run per name", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 3, Snapshot: "first", CheckRuns: []cirecord.CheckRunRef{
				{Name: "ci-ok", ID: 901, Conclusion: ok}, {Name: "lint", ID: 800, Conclusion: failed},
			}, Failed: cirecord.StatusGroup{Checks: []string{"lint"}}})
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 2, Snapshot: "second", CheckRuns: []cirecord.CheckRunRef{
				{Name: "ci-ok", ID: 900, Conclusion: failed}, {Name: "lint", ID: 801, Conclusion: ok},
			}, Failed: cirecord.StatusGroup{Checks: []string{"ci-ok"}}})
		}, "checks=h1 failed=[] passed=[ci-ok lint] running=[] unread=false"},
		{"an older status does not undo a newer legacy status", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			checks := []cirecord.CheckRunRef{{Name: "ci-ok", ID: 100, Conclusion: ok}}
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 5, Snapshot: "first", CheckRuns: checks,
				Statuses: []cirecord.StatusRef{{Context: "legacy", State: "failure", CreatedAt: "2026-01-01T00:02:00Z"}}})
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 4, Snapshot: "second", CheckRuns: checks,
				Statuses: []cirecord.StatusRef{{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"}}})
		}, "checks=h1 failed=[legacy] passed=[ci-ok] running=[] unread=false"},
		{"a newer status in an otherwise stale legacy settlement", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 5, Snapshot: "first",
				CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 100, Conclusion: failed}},
				Failed:    cirecord.StatusGroup{Checks: []string{"ci-ok"}},
				Statuses:  []cirecord.StatusRef{{Context: "legacy", State: "failure", CreatedAt: "2026-01-01T00:02:00Z"}}})
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 4, Snapshot: "second",
				CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 99, Conclusion: ok}},
				Statuses:  []cirecord.StatusRef{{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:03:00Z"}}})
		}, "checks=h1 failed=[ci-ok] passed=[legacy] running=[] unread=false"},
		{"legacy pending and waiting conclusions still run", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 1, CheckRuns: []cirecord.CheckRunRef{
				{Name: "build", ID: 100, Conclusion: "pending"}, {Name: "ci-ok", ID: 101, Conclusion: "waiting"},
			}})
		}, "checks=h1 failed=[] passed=[] running=[build ci-ok] unread=false"},
		{"a legacy run concluded action_required in no failed group", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 1,
				CheckRuns: []cirecord.CheckRunRef{{Name: contracts.CIOKJob, ID: 100, Conclusion: "action_required"}}})
			read, err := ReadWindow(ctx, pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
			if i < 0 {
				t.Fatalf("ReadWindow answered no #7: %+v", read.PullRequests)
			}
			pr := windowPullRequest(read.PullRequests[i])
			if ready := mergewindow.Ready(pr, []string{contracts.CIOKJob}, mergewindow.ApprovalCheck{}); ready.Ready || ready.Reason != "the required check ci-ok has no passing run at h1" {
				t.Fatalf("Ready(#7) = %+v, want no passing ci-ok run", ready)
			}
		}, "checks=h1 failed=[] passed=[] running=[] unread=false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedWindowRepository(t, ctx, pool)
			row.steps(t, ctx, pool)
			if got := windowCurrentChecks(t, ctx, pool); got != row.want {
				t.Fatalf("#7's checks = %s, want %s", got, row.want)
			}
		})
	}
}

func windowReviewRows(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	rows := windowRows(t, ctx, pool)
	var reviews []string
	for line := range strings.SplitSeq(rows, "\n") {
		if strings.HasPrefix(line, "review ") {
			reviews = append(reviews, line)
		}
	}
	return strings.Join(reviews, "\n")
}

func TestWindowDoesNotRestoreADismissedReview(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	review := func(id, state, action, submitted string) map[string]any {
		return map[string]any{"kind": "review", "action": action, "number": "7", "head_sha": "h1", "author": "alice",
			"review_id": id, "state": state, "commit_id": "h1", "submitted_at": submitted}
	}
	for _, step := range []struct {
		name    string
		payload map[string]any
		want    string
	}{
		{"the dismissal of review 5, before it", review("5", "dismissed", "dismissed", "2026-01-01T00:00:00Z"), "review alice 5 DISMISSED h1"},
		{"review 5's approval", review("5", "approved", "submitted", "2026-01-01T00:00:00Z"), "review alice 5 DISMISSED h1"},
		{"a newer approval, review 6", review("6", "approved", "submitted", "2026-01-01T00:05:00Z"), "review alice 6 APPROVED h1"},
		{"review 5's dismissal again", review("5", "dismissed", "dismissed", "2026-01-01T00:00:00Z"), "review alice 6 APPROVED h1"},
	} {
		recordWindowPayload(t, ctx, pool, step.payload)
		if got := windowReviewRows(t, ctx, pool); got != step.want {
			t.Fatalf("after %s the review rows are %q, want %q", step.name, got, step.want)
		}
	}
}

func TestTheWindowNotifiesOnlyWhenARowChanges(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	labeled := func(head, at string) map[string]any {
		return map[string]any{"kind": "pr", "action": "labeled", "number": "7", "head_sha": head, "base_ref": "main", "updated_at": at}
	}
	group := map[string]any{"kind": "merge_group", "action": "checks_requested", "head_sha": "group", "head_ref": "queue", "base_sha": "base"}
	for _, probe := range []struct {
		name    string
		payload map[string]any
		heard   bool
	}{
		{"a pull_request event that applies", labeled("h2", "2026-01-01T00:05:00Z"), true},
		{"an older pull_request event, refused", labeled("h1", "2026-01-01T00:00:00Z"), false},
		{"a merge group's first checks_requested", group, true},
		{"the same checks_requested again", group, false},
	} {
		conn := listenConn(t, ctx, pool, mergewindow.MergeWindowChannel)
		recordWindowPayload(t, ctx, pool, probe.payload)
		requireNotifiedBeforeMarker(t, ctx, pool, conn, mergewindow.MergeWindowChannel, probe.name, probe.heard)
	}
}

// If this test fails because it is brittle, delete it.
func TestWindowSelectsOneInRepositoryLayer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	checked := map[int]time.Time{10: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), 20: time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC), 30: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	for _, pr := range []struct {
		number           int
		head, base, from string
	}{
		{10, "layer-1", "main", ""},
		{20, "layer-1", "main", "acme/widgets"},
		{30, "layer-2", "layer-1", "acme/widgets"},
	} {
		sha, issue, at := fmt.Sprintf("head-%d", pr.number), seedHeadIssue(t, ctx, pool, pr.number), checked[pr.number]
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: pr.number, HeadSHA: sha, HeadRef: pr.head, BaseRef: pr.base,
			State: "open", IssueKey: &issue, AttributionComplete: true, CheckedAt: &at}); err != nil {
			t.Fatalf("seed #%d: %v", pr.number, err)
		}
		recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": fmt.Sprint(pr.number),
			"head_sha": sha, "head_ref": pr.head, "base_ref": pr.base, "head_repo": pr.from, "draft": "false"})
		seedWriterApproval(t, ctx, pool, pr.number, "alice", sha)
	}
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range read.PullRequests {
		issue, at := "<nil>", "<nil>"
		if p.Head.IssueKey != nil {
			issue = *p.Head.IssueKey
		}
		if p.Head.CheckedAt != nil {
			at = p.Head.CheckedAt.UTC().Format(time.RFC3339)
		}
		got = append(got, fmt.Sprintf("#%d %s layer=%t issue=%s checked=%s", p.Head.Number, p.Head.HeadRef, p.SelectedLayer, issue, at))
	}
	want := []string{
		"#10 layer-1 layer=false issue=HEAD-10 checked=2026-11-29T10:00:00Z",
		"#20 layer-1 layer=true issue=HEAD-20 checked=2026-11-29T11:00:00Z",
		"#30 layer-2 layer=true issue=HEAD-30 checked=2026-11-29T12:00:00Z",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ReadWindow answered\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
