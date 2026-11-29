package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// windowRows is every row of the window's facts, reviews and merge groups, one line each and
// sorted, without their timestamps: what a test compares after each write.
func windowRows(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select 'facts head=' || head_sha || ' draft=' || coalesce(draft::text, '<nil>') || ' queued=' || queued::text
			|| ' failed=[' || array_to_string(failed_checks, ' ') || '] checks=' || checks_head
			|| ' stack=' || stack_head || '/' || stack_base || ':' || coalesce(stack_number::text, '<nil>') || '/' || coalesce(stack_base_ref, '<nil>')
			|| ' unread=[' || array_to_string(unread, ' ') || ']'
		from pull_request_window_facts
		union all select 'review ' || reviewer || ' ' || review_id || ' ' || state || ' ' || commit_sha from pull_request_reviews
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

// A reviewer's opinions arrive in any order: the row keeps the latest by submission time and then
// review id, so an older review delivered late changes nothing. A dismissal dismisses only the
// review it names, and the replay of a dismissed review does not restore it; a newer review does.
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

// ReadWindow answers a subject's stack below it through base-ref chains, up to the default
// branch and no further: an open pull request whose head branch shares the default branch's
// name, as a fork's often does, is no layer of a pull request that lands on the default branch.
// A pull request approved at no commit and not queued is no subject, and its layers are not read
// for it; a closed pull request is not read at all.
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
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('acme/widgets', 3, 'alice', 1, 'APPROVED', 'top', now()), ('acme/widgets', 5, 'alice', 2, 'APPROVED', 'shut', now())`); err != nil {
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

// recordWindowPayload records one envelope payload of acme/widgets for the window, failing the
// test on an error.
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

// A chain steps onto no fork's pull request: a fork's head branch can share a name with a layer
// of this repository's stack. Fork #10 and this repository's #20 both have the head branch
// layer-1, and #30 is approved on top of layer-1; #30's layer is #20, whatever the numbers' order.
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
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "review", "action": "submitted", "number": "30", "head_sha": "head-30",
		"author": "alice", "review_id": "1", "state": "approved", "commit_id": "head-30", "submitted_at": "2026-01-01T00:00:00Z"})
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

// A pull_request event older than the newest one applied, by GitHub's updated_at, writes none of
// its facts: GitHub does not deliver in order, and a delivery can come again. Equal times apply,
// and an event with no time applies. The queue place is ordered by queue moves alone: a queue move
// delivered after a newer event that said nothing of the queue, a label, still applies.
func TestALatePullRequestEventDoesNotMoveTheFactsBack(t *testing.T) {
	t.Parallel()
	const early, middle, late = "2026-01-01T00:00:00Z", "2026-01-01T00:02:00Z", "2026-01-01T00:05:00Z"
	for _, row := range []struct {
		name   string
		events []map[string]any
		want   string
	}{
		{"an enqueue, then a dequeue delivered late",
			[]map[string]any{{"action": "enqueued", "head_sha": "h1", "updated_at": late}, {"action": "dequeued", "head_sha": "h1", "updated_at": early}},
			"head=h1 queued=true"},
		{"a dequeue, then an enqueue delivered late",
			[]map[string]any{{"action": "dequeued", "head_sha": "h1", "updated_at": late}, {"action": "enqueued", "head_sha": "h1", "updated_at": early}},
			"head=h1 queued=false"},
		{"a push to h2, then the push to h1 delivered late",
			[]map[string]any{{"action": "synchronize", "head_sha": "h2", "updated_at": late}, {"action": "synchronize", "head_sha": "h1", "updated_at": early}},
			"head=h2 queued=false"},
		{"an enqueue, then a dequeue of the same time",
			[]map[string]any{{"action": "enqueued", "head_sha": "h1", "updated_at": early}, {"action": "dequeued", "head_sha": "h1", "updated_at": early}},
			"head=h1 queued=false"},
		{"an enqueue, then a dequeue with no time",
			[]map[string]any{{"action": "enqueued", "head_sha": "h1", "updated_at": late}, {"action": "dequeued", "head_sha": "h1"}},
			"head=h1 queued=false"},
		{"an enqueue, a newer label, then the dequeue between them delivered late",
			[]map[string]any{{"action": "enqueued", "head_sha": "h1", "updated_at": early}, {"action": "labeled", "head_sha": "h1", "updated_at": late}, {"action": "dequeued", "head_sha": "h1", "updated_at": middle}},
			"head=h1 queued=false"},
		{"a dequeue, a newer label, then the enqueue between them delivered late",
			[]map[string]any{{"action": "dequeued", "head_sha": "h1", "updated_at": early}, {"action": "labeled", "head_sha": "h1", "updated_at": late}, {"action": "enqueued", "head_sha": "h1", "updated_at": middle}},
			"head=h1 queued=true"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			for _, event := range row.events {
				event["kind"], event["number"], event["base_ref"] = "pr", "7", "main"
				recordWindowPayload(t, ctx, pool, event)
			}
			var got string
			if err := pool.QueryRow(ctx, `select 'head=' || head_sha || ' queued=' || queued::text from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != row.want {
				t.Fatalf("#7's facts = %s, want %s", got, row.want)
			}
		})
	}
}

// A pull_request event that is too old to apply leaves its row as it found it, its updated_at
// included: the reconcile writes nothing over a row an event touched after its read began, so a
// touch by an event that wrote nothing would keep the pass in flight from repairing the row.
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

// A pull_request event that waits for its row's lock is judged by the row as it is once the lock
// is granted: a reconcile write that commits a newer read while the event waits makes the event
// too old to apply. Another transaction locks #7's row first, the event's update then waits on it,
// and the other transaction writes a read at h2 of a newer time and commits; the event, of h1 at an
// older time, must leave the row at h2.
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
	done := make(chan error, 1)
	go func() {
		_, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"h1","base_ref":"main","updated_at":"2026-01-01T00:02:00Z"}`)
		done <- err
	}()
	testwait.Eventually(t, "the event's update waits for the row's lock", func() bool {
		var waiting int
		err := pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and query like '%update pull_request_window_facts f%'`).Scan(&waiting)
		return err == nil && waiting == 1
	})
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

// Only a settlement at the row's head clears its checks from unread: a late settlement of an
// older head says nothing of the head's own checks, which stay unread until their own record or
// settlement comes.
func TestALateSettlementLeavesTheHeadsChecksUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "synchronize", "number": "7", "head_sha": "h2", "base_ref": "main", "draft": "false"})
	if _, err := pool.Exec(ctx, `update pull_request_window_facts set unread = '{checks}' where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "checks", "number": "7", "sha": "h1", "failed": map[string]any{"checks": []string{"ci-ok"}}})
	if got, want := windowRows(t, ctx, pool), "facts head=h2 draft=false queued=false failed=[ci-ok] checks=h1 stack=/:<nil>/<nil> unread=[checks]"; got != want {
		t.Fatalf("after a late settlement of h1:\n%s\nwant\n%s", got, want)
	}
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "checks", "number": "7", "sha": "h2"})
	if got, want := windowRows(t, ctx, pool), "facts head=h2 draft=false queued=false failed=[] checks=h2 stack=/:<nil>/<nil> unread=[]"; got != want {
		t.Fatalf("after the settlement of h2:\n%s\nwant\n%s", got, want)
	}
}
