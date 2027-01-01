package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgx/v5"
)

func windowTestPullAt(number int, base, head string) map[string]any {
	pull := windowTestPull(number, base)
	pull["headRefOid"] = head
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
		map[string]any{"databaseId": number, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z",
			"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": head}},
	}}
	return pull
}

func windowRESTPullAt(number int, title, base, head string) map[string]any {
	pull := linkTestPull(number, title)
	pull["head"] = map[string]any{"ref": fmt.Sprintf("branch-%d", number), "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}}
	pull["base"] = windowRESTBase(base)
	return pull
}

func seedWindowSubject(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue, base, head string) {
	t.Helper()
	read := time.Now()
	row := PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: base,
		State: "open", IssueKey: &issue, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		Title: issue + ": the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), CheckedAt: &read,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(row)); err != nil {
		t.Fatalf("seed the head row of #%d: %v", number, err)
	}
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number),
		"head_sha": head, "base_ref": base, "draft": "false"})
	seedWindowObservation(t, ctx, pool, number, head)
	recordGreenChecks(t, ctx, pool, number, head)
}

func seedRankedWindowPair(t *testing.T, ctx context.Context, pool *store.Pool, high, low int, base string) {
	t.Helper()
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 2)
	seedWindowSubject(t, ctx, pool, high, "LINK-1", base, fmt.Sprintf("head-%d", high))
	seedWindowSubject(t, ctx, pool, low, "LINK-2", "main", fmt.Sprintf("head-%d", low))
}

func TestAHeadRepairWakesTheWindowAfterItsNewHeadIsReadable(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 40, 41, "main")
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set complete_read_at = read_at where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 40, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	fake.mu.Lock()
	fake.direct[40] = windowTestPullAt(40, "main", "head-40b")
	fake.rest[40] = windowRESTPullAt(40, "LINK-1: the work", "main", "head-40b")
	fake.beforeREST = sync.OnceFunc(func() {
		close(entered)
		<-release
	})
	fake.mu.Unlock()
	conn := listenConn(t, ctx, r.pool, mergewindow.MergeWindowChannel)
	done := make(chan error, 1)
	go func() { done <- r.Repair(ctx) }()
	testwait.Receive(t, "GitHub REST repair after the partial window write", entered)
	if got := windowFactsOf(t, r, 40); got.Head.HeadSHA != "head-40" {
		t.Fatalf("the window at its first wake reads head %s, want the old head-40", got.Head.HeadSHA)
	}
	notificationsBeforeMarker(t, ctx, r.pool, conn, mergewindow.MergeWindowChannel)
	resume()
	if err := testwait.Receive(t, "completed repair", done); err != nil {
		t.Fatal(err)
	}
	if got := windowFactsOf(t, r, 40); got.Head.HeadSHA != "head-40b" {
		t.Fatalf("the window after the repair reads head %s, want head-40b", got.Head.HeadSHA)
	}
	nextNotification(t, conn, "the window's wake once its repair made the new head readable")
}

func TestAnAgreeingHeadRowCostsTheWindowNoRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass over the agreeing row: %v", err)
	}
	if got := windowRESTReads(fake); len(got) != 0 {
		t.Fatalf("a pass over a head row the read agrees with read %v over REST, want nothing", got)
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
	fake.rest[7] = windowRESTPullAt(7, "an approved change", "main", "head-7b")
	fake.mu.Unlock()
	for range 2 {
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the pass over the moved head: %v", err)
		}
	}
	if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#7": 1}; !maps.Equal(got, want) {
		t.Fatalf("two passes over the moved head read %v over REST, want %v: one repair, and none once the row agrees", got, want)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 7); got.HeadSHA != "head-7b" {
		t.Fatalf("#7's head row after the repair = %s, want head-7b", got.HeadSHA)
	}
}

func TestAFencedReadRepairsNoHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	seedWindowSubject(t, ctx, r.pool, 47, "LINK-1", "main", "head-47")
	fake.mu.Lock()
	fake.pulls = nil
	fake.direct[47] = windowTestPull(47, "main")
	fake.rest[47] = windowRESTPullAt(47, "LINK-1: the work", "main", "head-47")
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"synchronize","repo":"acme/widgets","number":"47","head_sha":"head-47b","base_ref":"main","draft":"false"}`); err != nil {
			t.Error(err)
		}
		at := time.Now()
		if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 47, HeadSHA: "head-47b", HeadRef: "branch-47", BaseRef: "main",
			State: "open", FromEvent: true, EventAt: &at,
		}); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 47); got.HeadSHA != "head-47b" {
		t.Fatalf("#47's head row after the fenced read = %s, want the event's head-47b", got.HeadSHA)
	}
	if got := windowRESTReads(fake)["acme/widgets#47"]; got != 0 {
		t.Fatalf("the fenced read read #47 over REST %d times, want none", got)
	}
}

func testWindowHeadRepairReasons(t *testing.T) {
	const refused = "the read of its head row failed: fetch acme/widgets PR #44: the GitHub App cannot read the repository: acme/widgets: status 403: {\"message\":\"Resource not accessible by integration\"}\n"
	start := func(t *testing.T) *WindowReconcile {
		t.Helper()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedRankedWindowPair(t, t.Context(), r.pool, 44, 45, "main")
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
		fake.restForbidden = true
		fake.mu.Unlock()
		return r
	}
	apart := func(t *testing.T, r *WindowReconcile, step string) {
		t.Helper()
		if pull := windowFactsOf(t, r, 44); pull.Head.HeadSHA != "head-44" || pull.Facts.HeadSHA != "head-44b" {
			t.Fatalf("%s: head row %s, facts %s; want the refused repair to leave head-44 and head-44b apart", step, pull.Head.HeadSHA, pull.Facts.HeadSHA)
		}
	}
	t.Run("a refused head repair's reason stands in each version of the facts a later pass commits", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		ctx := t.Context()
		_ = r.Pass(ctx)
		apart(t, r, "after the first pass")
		if cause := storedUnreadCause(t, r, 44, mergewindow.UnreadState); cause == nil || *cause != refused {
			t.Fatalf("#44's state reason after the first refused repair = %v, want %q", windowValue(cause), refused)
		}
		for _, statement := range []string{
			`create table facts_versions (seq bigserial, xid bigint, unread text[], causes jsonb)`,
			`create function facts_version() returns trigger language plpgsql as $$
			begin
				insert into facts_versions (xid, unread, causes) values (txid_current(), new.unread, new.unread_causes);
				return null;
			end $$`,
			`create trigger facts_version after update on pull_request_window_facts
				for each row when (new.number = 44) execute function facts_version()`,
		} {
			if _, err := r.pool.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		_ = r.Pass(ctx)
		apart(t, r, "after the second pass")
		rows, err := r.pool.Query(ctx, `
			select distinct on (xid) xid, unread, coalesce(causes->>'state', '') from facts_versions order by xid, seq desc`)
		if err != nil {
			t.Fatal(err)
		}
		var xid int64
		var unread []string
		var cause string
		versions, err := pgx.ForEachRow(rows, []any{&xid, &unread, &cause}, func() error {
			if !slices.Contains(unread, mergewindow.UnreadState) || cause != refused {
				t.Errorf("transaction %d committed #44's facts with unread %v and state reason %q; want the state unread for %q", xid, unread, cause, refused)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		switch n := versions.RowsAffected(); {
		case n == 0:
			t.Fatal("the second pass committed no version of #44's facts, so the row saw none")
		case n > 1:
			t.Errorf("the second pass committed %d versions of #44's facts, want one: the same refusal wrote its mark again", n)
		}
	})
	t.Run("a refused head repair's reason stands while an issue link owes the row a read", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		ctx := t.Context()
		if _, err := r.pool.Exec(ctx, `update pull_request_heads set issue_key = null where lower(repo) = 'acme/widgets' and number = 44`); err != nil {
			t.Fatal(err)
		}
		for pass := 1; pass <= 2; pass++ {
			step := fmt.Sprintf("after pass %d", pass)
			_ = r.Pass(ctx)
			apart(t, r, step)
			var owed int
			if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_link_reads where repo = 'acme/widgets' and number = 44`).Scan(&owed); err != nil {
				t.Fatal(err)
			}
			if owed != 1 {
				t.Fatalf("%s: #44 owes %d link reads, want the one its refused repair owes", step, owed)
			}
			if cause := storedUnreadCause(t, r, 44, mergewindow.UnreadState); cause == nil || *cause != refused {
				t.Errorf("%s: #44's state reason = %v, want %q", step, windowValue(cause), refused)
			}
		}
	})
}
