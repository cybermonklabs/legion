//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestWindowIssueFromExternalLink(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qURL     = "https://github.com/acme/widgets/pull/20"
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	qFirst := map[string]string{q: windowFree(20), p: "failure Held by #20"}
	pFirst := map[string]string{q: "failure Held by #30", p: windowFree(30)}
	notJudged := map[string]string{q: qPending, p: pPending}
	type link struct{ issue, url string }
	for _, row := range []struct {
		name       string
		attributed string
		links      []link
		unread     bool
		rank       string
		want       map[string]string
	}{
		{name: "an issue of another repository links it", links: []link{{"GDGT-1", qURL}}, rank: "GDGT-1", want: qFirst},
		{name: "the link spells the URL in another case", links: []link{{"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}}, rank: "GDGT-1", want: qFirst},
		{name: "two issues link it under two spellings", links: []link{{"GDGT-2", qURL}, {"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}},
			rank: "GDGT-1", want: qFirst},
		{name: "its attribution names another issue that links it", attributed: "LINK-3",
			links: []link{{"LINK-3", qURL}, {"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}}, rank: "LINK-3", want: pFirst},
		{name: "no issue links it", rank: "no issue", want: pFirst},
		{name: "no read has decided its attribution", links: []link{{"GDGT-1", qURL}}, unread: true, rank: "not read", want: notJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedIssueLinkWindow(t, ctx, pool, row.attributed)
			for _, l := range row.links {
				if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, l.issue, l.url); err != nil {
					t.Fatalf("link %s from %s: %v", l.url, l.issue, err)
				}
			}
			if row.unread {
				if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 20`); err != nil {
					t.Fatal(err)
				}
			}
			a := windowAttributor()
			if got := windowRankBy(t, ctx, pool, a, 20); got != row.rank {
				t.Fatalf("#20 ranks by %s, want %s", got, row.rank)
			}
			requireVerdicts(t, row.name, windowVerdictsBy(t, ctx, pool, a), row.want)
		})
	}

	t.Run("a link added and then removed", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowVerdictReconcile(t)
		ctx, pool := t.Context(), r.pool
		seedIssueLinkWindow(t, ctx, pool, "")
		fake.mu.Lock()
		fake.rest[20] = linkTestPull(20, "the work")
		fake.mu.Unlock()
		a := windowAttributor()
		require := func(step, rank string, want map[string]string) {
			t.Helper()
			if got := windowRankBy(t, ctx, pool, a, 20); got != rank {
				t.Fatalf("%s: #20 ranks by %s, want %s", step, got, rank)
			}
			requireVerdicts(t, step, windowVerdictsBy(t, ctx, pool, a), want)
		}
		refresh := func(step string) {
			t.Helper()
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			got, owed := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), linkReadOwed(t, ctx, pool, "acme/widgets", 20)
			if got != "no issue, read" || owed {
				t.Fatalf("%s: #20 is %s with its link's read owed %v, want no issue, read, and no read owed", step, got, owed)
			}
		}
		require("before the link", "no issue", pFirst)

		linkPull(t, ctx, pool, "GDGT-1", qURL)
		seedReadHead(t, ctx, pool, "acme/widgets", 20, "open", "")
		if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "no issue, read" || !linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
			t.Fatalf("setup: #20 after the link and a head write = %s, want no issue, read, with its link's read owed", got)
		}
		require("while the read GDGT-1's link owes is pending", "not read", notJudged)

		refresh("the read GDGT-1's link owes")
		require("once a read answers GDGT-1's link", "GDGT-1", qFirst)

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = 'GDGT-1' and url = $1`, qURL); err != nil {
			t.Fatal(err)
		}
		commitLinkChange(t, ctx, pool, tx, a, []string{qURL})
		require("while the read the link's removal owes is pending", "not read", notJudged)

		refresh("the read the link's removal owes")
		require("once a read answers the link's removal", "no issue", pFirst)
	})
}

func TestAHeadDoesNotSurpassAnUncommittedLink(t *testing.T) {
	t.Parallel()
	t.Run("first", func(t *testing.T) { testHeadAndUncommittedLink(t, false) })
	t.Run("reopened", func(t *testing.T) { testHeadAndUncommittedLink(t, true) })
}

func testHeadAndUncommittedLink(t *testing.T, reopen bool) {
	t.Helper()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	seedWindowSubject(t, ctx, r.pool, 41, "LINK-2", "main", "head-41")
	if reopen {
		seedReadHead(t, ctx, r.pool, "acme/widgets", 40, "closed", "LINK-3")
		seedReadHead(t, ctx, r.pool, "acme/widgets", 99, "closed", "")
	}
	linkPull(t, ctx, r.pool, "LINK-1", "https://github.com/acme/widgets/pull/99")
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 99) || windowRESTReads(fake)["acme/widgets#99"] != 0 {
		t.Fatal("a link without an open head must remain pending without a GitHub read")
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(40, "main"), windowTestPull(41, "main")}
	fake.rest[40] = windowRESTPullAt(40, "LINK-3: the work", "main", "head-40")
	fake.mu.Unlock()

	const url = "https://github.com/acme/widgets/pull/40"
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ('LINK-1', $1, 'url')`, url); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		r.attributor.QueueLinkedReads(b, []string{url})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 40)); got != "LINK-3, read" {
		t.Fatalf("open head while the link transaction is open: %q", got)
	}
	seedWindowObservation(t, ctx, r.pool, 40, "head-40")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "action_required Not judged: #41 waits for whether #40 holds it; the Dispatch issue of #40"; got != want {
		t.Fatalf("#41 after the attribution changed: %q, want %q", got, want)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Held by #40"; got != want {
		t.Fatalf("#41 after reconciling the committed link: %q, want %q", got, want)
	}
	if linkReadOwed(t, ctx, r.pool, "acme/widgets", 40) {
		t.Fatal("#40 still owes attribution after the link was read")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOlderEventCannotReplaceACompletedLinkRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		broker *events.Broker
	}{
		{"with attribution events", events.NewBroker()},
		{"without an event broker", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowVerdictReconcile(t)
			ctx, pool := t.Context(), r.pool
			seedWindowRepository(t, ctx, pool)
			seedLinkIssues(t, ctx, pool, 3)
			seedReadyPull(t, ctx, pool, 20, "LINK-3")
			seedReadyPull(t, ctx, pool, 30, "LINK-2")
			const updated = "2026-03-01T00:00:00Z"
			payload := withTestIDs(map[string]string{
				"kind": "pr", "action": "edited", "repo": "acme/widgets", "number": "20",
				"title": "LINK-3: the work", "body": "", "head_ref": "branch-20",
				"head_repo": "acme/widgets", "head_sha": "head-20", "base_ref": "main",
				"state": "open", "merged": "false", "url": "https://github.com/acme/widgets/pull/20",
				"updated_at": updated,
			}, "acme/widgets", 20)
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, payload["title"])
			fake.rest[20]["updated_at"] = updated
			fake.mu.Unlock()
			requireVerdicts(t, "the title's LINK-3 attribution before the link", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": "failure Held by #30", "head-30": windowFree(30)})

			tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(tracer.release) })
			t.Cleanup(release)
			traced := storetest.Traced(t, pool, tracer, nil)
			intake := newIntake(tuningFor(t), nil, traced, nil, r.github, row.broker, nil, r.attributor)
			done := make(chan error, 1)
			go func() {
				_, err := intake.recordPullRequestHead(ctx, payload, 20)
				done <- err
			}()
			testwait.Receive(t, "the older event's attribution of #20 before publication", tracer.paused)

			linkPull(t, ctx, pool, "LINK-1", payload["url"])
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the link's targeted refresh: %v", err)
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, read" {
				t.Fatalf("#20 after the completed link refresh = %s, want LINK-1, read", got)
			}
			if linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
				t.Fatal("setup: the completed link refresh still owes #20 a read")
			}
			var eventAt time.Time
			if err := pool.QueryRow(ctx, `select event_at from pull_request_heads where repo = 'acme/widgets' and number = 20`).Scan(&eventAt); err != nil {
				t.Fatal(err)
			}
			if !eventAt.Equal(*envelopeTime(updated)) {
				t.Fatalf("setup: the link refresh's GitHub updated_at = %s, want the event's %s", eventAt, updated)
			}
			requireVerdicts(t, "the link's LINK-1 attribution before the older event resumes", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": windowFree(20), "head-30": "failure Held by #20"})

			release()
			if err := testwait.Receive(t, "the older event's publication", done); err != nil {
				t.Fatalf("the older event: %v", err)
			}
			head := readHead(t, ctx, pool, "acme/widgets", 20)
			if head.IssueKey == nil || *head.IssueKey != "LINK-1" {
				t.Errorf("#20 after releasing the older event = %s, want the completed LINK-1 attribution to survive", headIssue(head))
			}
			if got := windowVerdicts(t, ctx, pool)["head-30"]; strings.HasPrefix(got, "success ") {
				t.Errorf("the conflicting #30 got a new success from the older event's LINK-3 attribution: %s", got)
			}
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the next targeted refresh: %v", err)
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, read" {
				t.Fatalf("#20 after the next targeted refresh = %s, want LINK-1, read", got)
			}
			requireVerdicts(t, "after the older event and any exact retry", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": windowFree(20), "head-30": "failure Held by #20"})
			reads := windowRESTReads(fake)
			if len(reads) != 1 || reads["acme/widgets#20"] < 1 || reads["acme/widgets#20"] > 2 {
				t.Fatalf("REST reads = %v, want only #20, once for its link and at most once for its overtaken event", reads)
			}
		})
	}
}

func windowVerdicts(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	return windowVerdictsBy(t, ctx, pool, windowAttributor())
}

func windowVerdictsBy(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor) map[string]string {
	t.Helper()
	s, err := a.LoadWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
	}
	verdicts := map[string]string{}
	for _, v := range mergewindow.Evaluate(s, answers).Heads {
		verdicts[v.Head] = v.Conclusion + " " + v.Title
	}
	return verdicts
}

// If this test fails because it is brittle, delete it.
func TestAStaleRankFromAnOvertakenReadGivesNoNewSuccess(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qURL     = "https://github.com/acme/widgets/pull/20"
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	for _, row := range []struct {
		name              string
		stored, overtaken string
		before            map[string]string
	}{
		{"a stale lower rank", "LINK-1", "LINK-3", map[string]string{q: windowFree(20), p: "failure Held by #20"}},
		{"a stale higher rank", "LINK-3", "LINK-1", map[string]string{q: "failure Held by #30", p: windowFree(30)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowVerdictReconcile(t)
			ctx := t.Context()
			pool := r.pool
			seedWindowRepository(t, ctx, pool)
			seedLinkIssues(t, ctx, pool, 3)
			seedReadyPull(t, ctx, pool, 20, row.stored)
			seedReadyPull(t, ctx, pool, 30, "LINK-2")
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, "the work")
			fake.mu.Unlock()
			requireVerdicts(t, "before the links", windowVerdicts(t, ctx, pool), row.before)

			linkPull(t, ctx, pool, row.overtaken, qURL)
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the refresh that applies the overtaken link: %v", err)
			}
			if got, want := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), row.overtaken+", read"; got != want {
				t.Fatalf("setup: #20 after its first link = %s, want %s", got, want)
			}
			markLinks(t, ctx, pool, windowAttributor(), qURL)
			tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(tracer.release) })
			t.Cleanup(release)
			r.pool = storetest.Traced(t, pool, tracer, nil)
			done := make(chan error, 1)
			go func() { done <- r.Refresh(ctx) }()
			testwait.Receive(t, "the window read's attribution of #20", tracer.paused)
			linkPull(t, ctx, pool, row.stored, qURL)
			release()
			if err := testwait.Receive(t, "the refresh", done); err != nil {
				t.Fatalf("the refresh: %v", err)
			}
			r.pool = pool
			if got, want := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), row.overtaken+", unread"; got != want {
				t.Fatalf("setup: #20 after the overtaken read = %s, want %s", got, want)
			}
			if !linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
				t.Fatal("setup: #20 owes the window no read after a read its link overtook")
			}
			requireVerdicts(t, "while the read #20's links owe is pending, #20's row naming the overtaken "+row.overtaken,
				windowVerdicts(t, ctx, pool), map[string]string{q: qPending, p: pPending})

			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the next refresh: %v", err)
			}
			if got, want := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), row.stored+", read"; got != want {
				t.Fatalf("#20 after the next refresh = %s, want %s", got, want)
			}
			if linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
				t.Fatal("#20 still owes the window a read after a read answered its links")
			}
			requireVerdicts(t, "once a read applies #20's links", windowVerdicts(t, ctx, pool), row.before)
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != 3 {
				t.Fatalf("the refreshes read #20 over REST %d times, want 3", got)
			}
		})
	}
}

func TestAQueuedPullRequestKeepsItsVerdictWhileItsLinkReadIsOwed(t *testing.T) {
	t.Parallel()
	r, _ := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set queued = true, queue_head = 'head-20' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	queued := "success In the merge queue: #20 lands"
	requireVerdicts(t, "with #20 queued", windowVerdicts(t, ctx, r.pool), map[string]string{"head-20": queued, "head-30": "failure Held by #20"})
	linkPull(t, ctx, r.pool, "LINK-3", "https://github.com/acme/widgets/pull/20")
	requireVerdicts(t, "with #20 queued and its link's read owed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-20": queued, "head-30": "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"})
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set queued = false, queue_head = '' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	requireVerdicts(t, "with #20 dequeued and its link's read still owed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-20": "action_required Not judged: #20 waits for its Dispatch issue",
			"head-30": "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"})
}

// If this test fails because it is brittle, delete it.
func TestAStampOnlyAnswerLeavesTheLinkReadOwed(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	for _, row := range []struct {
		name    string
		refuse  func(*windowTestGitHub)
		restore func(*windowTestGitHub)
		reads   int
		noToken bool
	}{
		{"a 403 that is no rate limit", func(g *windowTestGitHub) { g.restForbidden = true }, func(g *windowTestGitHub) { g.restForbidden = false }, 1, false},
		{"no installation", func(g *windowTestGitHub) { g.app.answerInstallation("acme/widgets", http.StatusNotFound) },
			func(g *windowTestGitHub) { g.app.answerInstallation("acme/widgets", 0) }, 0, true},
		{"no pull request", func(g *windowTestGitHub) { delete(g.rest, 20) }, func(g *windowTestGitHub) { g.rest[20] = linkTestPull(20, "the work") }, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowVerdictReconcile(t)
			ctx := t.Context()
			seedWindowRepository(t, ctx, r.pool)
			seedLinkIssues(t, ctx, r.pool, 3)
			seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
			seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, "the work")
			row.refuse(fake)
			fake.mu.Unlock()
			requireVerdicts(t, "before the link", windowVerdicts(t, ctx, r.pool), map[string]string{q: windowFree(20), p: "failure Held by #20"})

			linkPull(t, ctx, r.pool, "LINK-3", "https://github.com/acme/widgets/pull/20")
			for range 2 {
				if err := r.Refresh(ctx); err != nil {
					t.Fatalf("a refresh GitHub answers with %s: %v", row.name, err)
				}
			}
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != row.reads {
				t.Fatalf("two refreshes answered with %s read #20 over REST %d times, want %d", row.name, got, row.reads)
			}
			if mints := fake.app.tokenMints.Load(); row.noToken && mints != 0 {
				t.Fatalf("%d installation tokens were minted while the installation lookup answered 404: the fixture's installation is not missing", mints)
			}
			if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
				t.Fatalf("after GitHub answered the read of #20 with %s, the window owes no read of #20: an answer with nothing to attribute ended the read the link owes", row.name)
			}
			requireVerdicts(t, "while GitHub answers the read of #20 with "+row.name, windowVerdicts(t, ctx, r.pool), map[string]string{q: qPending, p: pPending})

			fake.mu.Lock()
			row.restore(fake)
			fake.mu.Unlock()
			if _, err := r.pool.Exec(ctx, `
				update pull_request_link_reads set due_at = clock_timestamp() - interval '1 second'
				where repo = 'acme/widgets' and number = 20`); err != nil {
				t.Fatal(err)
			}
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the refresh once GitHub answers: %v", err)
			}
			if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-3, read" {
				t.Fatalf("#20 after the refresh once GitHub answers = %s, want LINK-3, read", got)
			}
			if linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
				t.Fatal("#20 still owes the window a read after a read attributed it")
			}
			requireVerdicts(t, "once a read applies #20's link", windowVerdicts(t, ctx, r.pool), map[string]string{q: "failure Held by #30", p: windowFree(30)})
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != row.reads+1 {
				t.Fatalf("the refreshes read #20 over REST %d times, want %d", got, row.reads+1)
			}
		})
	}
}

func TestARefusedHeadStampDoesNotDecideAnUnknownIssue(t *testing.T) {
	t.Parallel()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	seedReadyPull(t, ctx, r.pool, 20, "")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-1")
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.restForbidden = true
	fake.mu.Unlock()

	const want = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	if got := windowVerdicts(t, ctx, r.pool)["head-30"]; got != want {
		t.Fatalf("before any read of #20: %q, want %q", got, want)
	}
	if err := r.attributor.RefreshPullRequestHead(ctx, r.pool, r.github, r.broker, nil, "acme/widgets", 20, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := windowRESTReads(fake)["acme/widgets#20"]; got != 1 {
		t.Fatalf("the App read #20 %d times, want one refused request", got)
	}
	if got := windowVerdicts(t, ctx, r.pool)["head-30"]; got != want {
		t.Fatalf("after a refused read of #20: %q, want %q", got, want)
	}
}

func TestARefusedCommitReadDoesNotSettleARemovedLink(t *testing.T) {
	t.Parallel()
	const (
		url = "https://github.com/acme/widgets/pull/20"
		q   = "head-20"
		p   = "head-30"
	)
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	setIssueRank(t, ctx, r.pool, "LINK-1", "c")
	setIssueRank(t, ctx, r.pool, "LINK-2", "b")
	setIssueRank(t, ctx, r.pool, "LINK-3", "a")
	seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
	fake.rest[20] = linkTestPull(20, "the work")
	var refused atomic.Bool
	var commitReads atomic.Int32
	fake.app.handle("GET /repos/acme/widgets/pulls/20/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		if refused.Load() {
			w.WriteHeader(http.StatusBadGateway)
			mustEncode(t, w, map[string]string{"message": "Server Error"})
			return
		}
		mustEncode(t, w, []any{map[string]any{"sha": "head-20", "commit": map[string]string{"message": "LINK-3: the work"}}})
	})
	retries := []time.Duration{time.Second, 2 * time.Second}
	refresh := func(spans ...time.Duration) {
		t.Helper()
		if err := callPastPageRetries(t, r, func() error { return r.Refresh(ctx) }, spans...); err != nil {
			t.Fatal(err)
		}
	}
	linkPull(t, ctx, r.pool, "LINK-1", url)
	refresh()
	requireVerdicts(t, "with #20 linked to the lowest issue", windowVerdicts(t, ctx, r.pool), map[string]string{q: "failure Held by #30", p: windowFree(30)})

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = 'LINK-1' and url = $1`, url); err != nil {
		t.Fatal(err)
	}
	commitLinkChange(t, ctx, r.pool, tx, windowAttributor(), []string{url})
	refused.Store(true)
	refresh(retries...)
	if reads := commitReads.Load(); reads != 3 {
		t.Fatalf("#20's commit messages were requested %d times, want three attempts for the one refused page", reads)
	}
	const (
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	requireVerdicts(t, "when the only remaining attribution read is refused", windowVerdicts(t, ctx, r.pool), map[string]string{q: qPending, p: pPending})

	refused.Store(false)
	if _, err := r.pool.Exec(ctx, `update pull_request_link_reads set due_at = now() - interval '1 second' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	refresh()
	requireVerdicts(t, "when #20's commit names the highest issue", windowVerdicts(t, ctx, r.pool), map[string]string{q: windowFree(20), p: "failure Held by #20"})
}

// If this test fails because it is brittle, delete it.
func TestWindowReconcilePassReadsAnotherInstallationPastARateLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		staleHead bool
		scope     string
	}{
		{"a GraphQL limit at the queue read", false, "graphql:installation:1"},
		{"a REST limit at the repair of a stale head", true, githubapp.InstallationScope(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
			onInstallationTwo(t, r, fake)
			// acme/other alone: the test wants the pass to record no read of acme/widgets.
			seedPublicWindowRead(t, t.Context(), r.pool, "acme/other")
			if row.staleHead {
				if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = 'head-6' where repo = 'acme/widgets' and number = 7`); err != nil {
					t.Fatal(err)
				}
			}
			fake.mu.Lock()
			if row.staleHead {
				fake.restRateLimited = true
			} else {
				fake.limitedInstallation = 1
			}
			fake.mu.Unlock()

			err := r.Pass(t.Context())
			if _, limited := githubapp.AsRateLimit(err); !limited || !strings.Contains(err.Error(), "merge window acme/widgets: ") || strings.Contains(err.Error(), "acme/other") {
				t.Fatalf("the pass = %v, want a rate limit naming acme/widgets alone", err)
			}
			var read []string
			if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(repo order by repo), '{}') from merge_window_repositories`).Scan(&read); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(read, []string{"acme/other"}) {
				t.Fatalf("the repositories with a complete read = %v, want acme/other alone", read)
			}
			other, err := readWindowOf(t.Context(), r.pool, "acme/other")
			if err != nil {
				t.Fatal(err)
			}
			if other.Repository == nil || other.Repository.DefaultBranch != "main" || other.Repository.BaseSHA != "base" {
				t.Fatalf("acme/other's queue read = %+v, want main at base", other.Repository)
			}
			if len(other.PullRequests) != 1 || other.PullRequests[0].Head.Number != 7 || other.PullRequests[0].Facts == nil {
				t.Fatalf("acme/other's pull requests = %+v, want #7 with its ordinary head facts", other.PullRequests)
			}
			snapshot := func(repo string) mergewindow.Snapshot {
				t.Helper()
				s, err := r.attributor.LoadWindowSnapshot(t.Context(), r.pool, repo, time.Now())
				if err != nil {
					t.Fatalf("load %s's snapshot: %v", repo, err)
				}
				return s
			}
			if s := snapshot("acme/widgets"); s.Unread != "GitHub not read yet" {
				t.Errorf("acme/widgets' snapshot reads GitHub as %q, want it not read yet", s.Unread)
			}
			s := snapshot("acme/other")
			if s.Unread != "GitHub not read yet" {
				t.Fatalf("an ordinary pass alone reported complete readiness: %+v", s)
			}
			requireOnlyLimit(t, r, row.scope)
		})
	}
}

func TestWindowReconcilePassReadsTheHeadsWhileGitHubRefusesTheBranchRules(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.rulesRefused = true
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass = %v; want it complete, since it uses no rules", err)
	}
	read, err := readWindowOf(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if read.Repository == nil || read.Repository.BaseSHA != "base" {
		t.Fatalf("the pass recorded the repository as %+v, want main at base", read.Repository)
	}
	if len(read.PullRequests) != 1 || read.PullRequests[0].Head.Number != 7 || read.PullRequests[0].Facts == nil {
		t.Fatalf("the pass recorded the pull requests %+v, want #7 with its head facts", read.PullRequests)
	}
}

// With no push event, an ordinary pass repairs the stale head row. The
// repaired row does not inherit the old head's GitHub readiness.
func TestAPushNoEventReachedRepairsTheHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 40, 41, "main")
	requireVerdicts(t, "before the push", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-40": windowFree(40), "head-41": "failure Held by #40"})
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(40, "main", "head-40b"), windowTestPull(41, "main")}
	fake.rest[40] = windowRESTPullAt(40, "LINK-1: the work", "main", "head-40b")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 40); got.HeadSHA != "head-40b" || got.BaseRef != "main" || headIssue(got) != "LINK-1, read" {
		t.Fatalf("#40's head row after the pass = %s on %s, %s; want head-40b on main, LINK-1, read", got.HeadSHA, got.BaseRef, headIssue(got))
	}
	for _, head := range []string{"head-40b", "head-41"} {
		if verdict := windowVerdicts(t, ctx, r.pool)[head]; !strings.HasPrefix(verdict, "action_required Not judged:") {
			t.Fatalf("the ordinary pass let %s proceed without a current readiness observation: %q", head, verdict)
		}
	}
	seedWindowObservation(t, ctx, r.pool, 40, "head-40b")
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-40b": windowFree(40), "head-41": "failure Held by #40"})
	if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#40": 1}; !maps.Equal(got, want) {
		t.Fatalf("the pass read %v over REST, want %v: the head it found stale and no other", got, want)
	}
}

func TestAnIncompleteHeadRepairDoesNotFreeTheWindow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 41, "LINK-2", "main", "head-41")
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(40, "main"), windowTestPull(41, "main")}
	fake.rest[40] = windowRESTPullAt(40, "the work", "main", "head-40")
	fake.mu.Unlock()
	commitReads, commitsReadable := 0, false
	fake.app.handle("GET /repos/acme/widgets/pulls/40/commits", func(w http.ResponseWriter, _ *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		commitReads++
		if commitsReadable {
			mustEncode(t, w, []any{map[string]any{"sha": "head-40", "commit": map[string]any{"message": "LINK-1: the work"}}})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		mustEncode(t, w, map[string]any{"message": "commit messages unavailable"})
	})

	var retries []time.Duration
	for try := 1; try < githubPageAttempts; try++ {
		retries = append(retries, time.Duration(try)*githubPageRetryWait)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Pass(ctx) }, retries...); err != nil {
		t.Fatalf("read the newly discovered pull request: %v", err)
	}
	fake.mu.Lock()
	reads := commitReads
	fake.mu.Unlock()
	if reads == 0 {
		t.Fatal("#40's commit message read was not attempted")
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "action_required Not judged: #41 waits for whether #40 holds it; the Dispatch issue of #40"; got != want {
		t.Fatalf("#41 while #40's commit messages are unread: %q, want %q", got, want)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 1 {
		t.Fatalf("the failed pass read #40 %d times, want once", got)
	}
	fake.mu.Lock()
	commitsReadable = true
	fake.mu.Unlock()
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("refresh before the retry is due: %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 1 {
		t.Fatalf("the refresh retried #40 before it was due: %d reads", got)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete pass after recovery: %v", err)
	}
	seedWindowObservation(t, ctx, r.pool, 40, "head-40")
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Held by #40"; got != want {
		t.Fatalf("#41 after #40's attribution was read: %q, want %q", got, want)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 2 {
		t.Fatalf("the two passes and one refresh read #40 %d times, want twice", got)
	}
}

func TestARetargetNoEventReachedRepairsTheHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 42, 43, "release")
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(42, "main"), windowTestPull(43, "main")}
	fake.rest[42] = windowRESTPullAt(42, "LINK-1: the work", "main", "head-42")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 42); got.HeadSHA != "head-42" || got.BaseRef != "main" || headIssue(got) != "LINK-1, read" {
		t.Fatalf("#42's head row after the pass = %s on %s, %s; want head-42 on main, LINK-1, read", got.HeadSHA, got.BaseRef, headIssue(got))
	}
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-42": windowFree(42), "head-43": "failure Held by #42"})
	if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#42": 1}; !maps.Equal(got, want) {
		t.Fatalf("the pass read %v over REST, want %v: the retargeted head and no other", got, want)
	}
}

func TestAHeadRepairThatDoesNotAnswerLeavesTheStateUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		set     func(*windowTestGitHub)
		head    string
		limited bool
	}{
		{"GitHub refuses the read", func(g *windowTestGitHub) { g.restForbidden = true }, "head-44", false},
		{"GitHub has no such pull request", func(g *windowTestGitHub) { delete(g.rest, 44) }, "head-44", false},
		{"GitHub has moved the head again", func(g *windowTestGitHub) {
			g.rest[44] = windowRESTPullAt(44, "LINK-1: the work", "main", "head-44c")
		}, "head-44c", false},
		{"GitHub has no REST budget", func(g *windowTestGitHub) { g.restRateLimited = true }, "head-44", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowVerdictReconcile(t)
			ctx := t.Context()
			seedRankedWindowPair(t, ctx, r.pool, 44, 45, "main")
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
			fake.rest[44] = windowRESTPullAt(44, "LINK-1: the work", "main", "head-44b")
			row.set(fake)
			fake.mu.Unlock()
			err := r.Pass(ctx)
			if row.limited {
				if got, ok := githubapp.AsRateLimit(err); !ok || got.Wait != time.Minute {
					t.Fatalf("Pass: %v, want GitHub's one-minute rate limit", err)
				}
			} else if err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := readHead(t, ctx, r.pool, "acme/widgets", 44); got.HeadSHA != row.head {
				t.Fatalf("#44's head row after the repair = %s, want %s", got.HeadSHA, row.head)
			}
			const unread = "action_required Not judged: #44 waits for its GitHub facts at its current head and base"
			requireVerdicts(t, "after a repair "+row.name, windowVerdicts(t, ctx, r.pool),
				map[string]string{row.head: unread, "head-45": "action_required Not judged: #45 waits for whether #44 holds it; the GitHub facts of #44 at its current head and base"})
			if got := windowRESTReads(fake)["acme/widgets#44"]; got != 1 {
				t.Fatalf("the pass read #44 over REST %d times, want once: a read GitHub did not answer is no busy retry", got)
			}
		})
	}
}

func TestAStaleHeadAnIssueLinkOwesIsReadOnce(t *testing.T) {
	t.Parallel()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 46, "LINK-1", "main", "head-46")
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(46, "main", "head-46b")}
	fake.rest[46] = windowRESTPullAt(46, "the work", "main", "head-46b")
	fake.mu.Unlock()
	linkPull(t, ctx, r.pool, "LINK-2", "https://github.com/acme/widgets/pull/46")
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#46"]; got != 1 {
		t.Fatalf("the pass read #46 over REST %d times, want once: the read its link owes writes the head row", got)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 46); got.HeadSHA != "head-46b" || headIssue(got) != "LINK-2, read" {
		t.Fatalf("#46's head row after the pass = %s, %s; want head-46b, LINK-2, read", got.HeadSHA, headIssue(got))
	}
	if linkReadOwed(t, ctx, r.pool, "acme/widgets", 46) {
		t.Fatal("#46 still owes the window a read after the pass read it")
	}
	seedWindowObservation(t, ctx, r.pool, 46, "head-46b")
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool), map[string]string{"head-46b": windowFree(46)})
}

func seedStackedLayers(t *testing.T) (*WindowReconcile, *windowTestGitHub, map[string]any) {
	t.Helper()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 50, "LINK-1", "main", "head-50")
	seedWindowSubject(t, ctx, r.pool, 51, "LINK-2", "branch-50", "head-51")
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness=github_readiness || '{"base_ref":"branch-50","base":"head-50"}'
		where repo='acme/widgets' and number=51`); err != nil {
		t.Fatal(err)
	}
	upper := windowTestPull(51, "branch-50")
	upper["stack"] = map[string]any{"number": 3, "baseRefName": "main", "size": 2}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(50, "main"), upper}
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass before #50 closed: %v", err)
	}
	requireVerdicts(t, "before #50 closed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-50": windowFree(50), "head-51": windowFree(51)})
	return r, fake, upper
}

func TestALowerLayerGitHubAnswersClosedLeavesTheChain(t *testing.T) {
	t.Parallel()
	merged := func(g *windowTestGitHub) {
		pull := windowTestPull(50, "main")
		pull["state"] = "MERGED"
		g.direct[50] = pull
		rest := windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
		rest["state"], rest["merged"], rest["merged_at"], rest["merge_commit_sha"] = "closed", true, "2026-03-01T00:00:00Z", "merge-50"
		g.rest[50] = rest
	}
	for _, row := range []struct {
		name  string
		set   func(*testing.T, *WindowReconcile, *windowTestGitHub)
		state string
		reads map[string]int
	}{
		{"merged", func(_ *testing.T, _ *WindowReconcile, g *windowTestGitHub) { merged(g) }, "merged", map[string]int{"acme/widgets#50": 1}},
		{"closed", func(_ *testing.T, _ *WindowReconcile, g *windowTestGitHub) {
			pull := windowTestPull(50, "main")
			pull["state"] = "CLOSED"
			g.direct[50] = pull
			rest := windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
			rest["state"] = "closed"
			g.rest[50] = rest
		}, "closed", map[string]int{"acme/widgets#50": 1}},
		{"merged, with a read its issue link owes", func(t *testing.T, r *WindowReconcile, g *windowTestGitHub) {
			merged(g)
			linkPull(t, t.Context(), r.pool, "LINK-1", "https://github.com/acme/widgets/pull/50")
		}, "merged", map[string]int{"acme/widgets#50": 1}},
		{"merged, with its close event during the read", func(t *testing.T, r *WindowReconcile, g *windowTestGitHub) {
			merged(g)
			ctx := t.Context()
			g.beforeDirect = sync.OnceFunc(func() {
				if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
					`{"kind":"pr","action":"closed","repo":"acme/widgets","number":"50","head_sha":"head-50","base_ref":"main","draft":"false"}`); err != nil {
					t.Error(err)
				}
				at := time.Now()
				if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
					Repo: "acme/widgets", Number: 50, HeadSHA: "head-50", HeadRef: "branch-50", BaseRef: "main", State: "merged",
					MergeCommitSHA: "merge-50", MergedAt: &at, FromEvent: true, EventAt: &at,
				}); err != nil {
					t.Error(err)
				}
			})
		}, "merged", map[string]int{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, upper := seedStackedLayers(t)
			ctx := t.Context()

			fake.mu.Lock()
			fake.pulls = []map[string]any{upper}
			row.set(t, r, fake)
			fake.mu.Unlock()
			for pass := range 2 {
				step := fmt.Sprintf("pass %d after #50 closed", pass+1)
				if err := r.Pass(ctx); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				want := map[string]string{"head-51": "action_required Not judged: #51 waits for its stack"}
				if got := windowVerdicts(t, ctx, r.pool); !maps.Equal(got, want) {
					t.Errorf("%s: the window judges %v, want %v", step, got, want)
				}
				if got := windowSelection(t, ctx, r.pool); !slices.Equal(got, []int{51}) {
					t.Errorf("%s: ReadWindow answers %v, want #51 alone: #50 is no layer once it closed", step, got)
				}
				if got := readHead(t, ctx, r.pool, "acme/widgets", 50); got.State != row.state {
					t.Errorf("%s: #50's head row is %s, want %s as GitHub answered", step, got.State, row.state)
				}
				if got := windowRESTReads(fake); !maps.Equal(got, row.reads) {
					t.Errorf("%s: the passes read %v over REST, want %v", step, got, row.reads)
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

func TestAClosedLayerWhoseRepairDoesNotSettleGivesNoNewSuccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		set  func(*windowTestGitHub)
	}{
		{"a 403 that is no rate limit", func(g *windowTestGitHub) { g.restForbidden = true }},
		{"no such pull request", func(g *windowTestGitHub) { delete(g.rest, 50) }},
		{"a server error", func(g *windowTestGitHub) { g.restRefused = true }},
		{"an answer that it is open", func(g *windowTestGitHub) {
			g.rest[50] = windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, upper := seedStackedLayers(t)
			ctx := t.Context()
			merged := windowTestPull(50, "main")
			merged["state"], merged["updatedAt"] = "MERGED", "2026-03-01T00:00:00Z"
			rest := windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
			rest["state"], rest["merged"], rest["merged_at"], rest["merge_commit_sha"] = "closed", true, "2026-03-01T00:00:00Z", "merge-50"
			fake.mu.Lock()
			fake.pulls, fake.direct[50], fake.rest[50] = []map[string]any{upper}, merged, rest
			row.set(fake)
			fake.mu.Unlock()
			judge := func(step string, verdicts map[string]string, selection []int) {
				t.Helper()
				if got := windowVerdicts(t, ctx, r.pool); !maps.Equal(got, verdicts) {
					t.Errorf("%s: the window judges %v, want %v", step, got, verdicts)
				}
				if got := windowSelection(t, ctx, r.pool); !slices.Equal(got, selection) {
					t.Errorf("%s: ReadWindow answers %v, want %v", step, got, selection)
				}
				if got := readHead(t, ctx, r.pool, "acme/widgets", 50); got.State != "open" {
					t.Errorf("%s: #50's head row is %s, want open: no read of GitHub settled it", step, got.State)
				}
				if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#50": 1}; !maps.Equal(got, want) {
					t.Errorf("%s: the window read %v over REST, want %v: one read, no retry", step, got, want)
				}
				if t.Failed() {
					t.FailNow()
				}
			}
			unjudged := map[string]string{"head-51": "action_required Not judged: #51 waits for its stack"}
			for pass := range 2 {
				step := fmt.Sprintf("pass %d after #50 merged", pass+1)
				if err := r.Pass(ctx); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				judge(step, unjudged, []int{51})
			}
			for _, kept := range []struct {
				step    string
				payload map[string]any
			}{
				{"after a late event older than the read that says #50 is open", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "open", "updated_at": "2026-02-01T00:00:00Z"}},
				{"after an event newer than the read that says #50 is closed", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "closed", "updated_at": "2026-03-01T12:00:00Z"}},
				{"after an open event tied with the latest closed event", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "open", "updated_at": "2026-03-01T12:00:00Z"}},
				{"after an event with no time that says #50 is open", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "open"}},
			} {
				recordWindowPayload(t, ctx, r.pool, kept.payload)
				judge(kept.step, unjudged, []int{51})
			}
			recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "reopened", "number": "50",
				"head_sha": "head-50", "base_ref": "main", "state": "open", "draft": "false", "updated_at": "2026-03-02T00:00:00Z"})
			judge("after a newer event reopens #50 without a new observation", map[string]string{
				"head-50": "action_required Not judged: #50 waits for GitHub's conflict result for it",
				"head-51": windowFree(51),
			}, []int{50, 51})
			seedWindowObservation(t, ctx, r.pool, 50, "head-50")
			judge("after GitHub answers #50 at the reopened head", map[string]string{
				"head-50": windowFree(50), "head-51": windowFree(51),
			}, []int{50, 51})
		})
	}
}

func windowSelection(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	read, err := readWindowOf(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	numbers := make([]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		numbers[i] = p.Head.Number
	}
	return numbers
}

func seedIssueLinkWindow(t *testing.T, ctx context.Context, pool *store.Pool, attributed string) {
	t.Helper()
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 3)
	seedGadgetsIssue(t, ctx, pool, 1)
	seedGadgetsIssue(t, ctx, pool, 2)
	for key, rank := range map[string]string{"LINK-1": "0010", "LINK-2": "0020", "LINK-3": "0030", "GDGT-1": "0010", "GDGT-2": "0030"} {
		setIssueRank(t, ctx, pool, key, rank)
	}
	seedReadyPull(t, ctx, pool, 20, attributed)
	seedReadyPull(t, ctx, pool, 30, "LINK-2")
}

func setIssueRank(t *testing.T, ctx context.Context, pool *store.Pool, key, rank string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update issues set rank = $2 where key = $1`, key, rank); err != nil {
		t.Fatalf("give %s the board rank %s: %v", key, rank, err)
	}
}

func requireVerdicts(t *testing.T, step string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the window judges %v, want %v", step, got, want)
	}
}

func windowFree(n int) string {
	return fmt.Sprintf("success No ready pull request of higher delivery rank conflicts with #%d", n)
}

// The snapshot carries strict check successes at the current head. readWindow
// also carries GitHub's ordinary mergeability answer for the retained facts.
func TestTheLoaderCarriesThePassedChecksAndGitHubsMergeableAnswer(t *testing.T) {
	t.Parallel()

	t.Run("the checks that passed at the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1,
			windowRecordRun{"ci-ok", 100, "success"},
			windowRecordRun{"lint", 101, "failure"},
			windowRecordRun{"slow", 102, ""},
			windowRecordRun{"optional", 103, "skipped"},
			windowRecordRun{"neutral", 104, "neutral"}),
			cievents.WindowStatus{Context: "legacy", State: "success"},
			cievents.WindowStatus{Context: "old", State: "failure"})
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if want := []string{"ci-ok", "legacy"}; !slices.Equal(pr.SuccessfulChecks, want) {
			t.Errorf("the successful checks of #7 at h1 = %v, want %v", pr.SuccessfulChecks, want)
		}
		if want := []string{"ci-ok", "legacy", "neutral", "optional"}; !slices.Equal(pr.PassedChecks, want) {
			t.Errorf("the window's passed checks of #7 at h1 = %v, want %v", pr.PassedChecks, want)
		}
		if want := []string{"lint", "old"}; !slices.Equal(pr.FailedChecks, want) {
			t.Errorf("the failed checks of #7 at h1 = %v, want %v", pr.FailedChecks, want)
		}
	})

	t.Run("the checks that passed at the head of the legacy view", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 1, Snapshot: "h1-1",
			CheckRuns: []cirecord.CheckRunRef{
				{Name: "ci-ok", ID: 100, Conclusion: "success"},
				{Name: "lint", ID: 101, Conclusion: "failure"},
				{Name: "slow", ID: 102},
				{Name: "optional", ID: 103, Conclusion: "skipped"},
				{Name: "neutral", ID: 104, Conclusion: "neutral"},
			},
			Failed: cirecord.StatusGroup{Count: 1, Checks: []string{"lint"}},
			Statuses: []cirecord.StatusRef{
				{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"},
				{Context: "old", State: "failure", CreatedAt: "2026-01-01T00:01:00Z"},
			}})
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if want := []string{"ci-ok", "legacy"}; !slices.Equal(pr.SuccessfulChecks, want) {
			t.Errorf("the successful checks of #7 at h1 = %v, want %v", pr.SuccessfulChecks, want)
		}
		if want := []string{"ci-ok", "legacy", "neutral", "optional"}; !slices.Equal(pr.PassedChecks, want) {
			t.Errorf("the window's passed checks of #7 at h1 = %v, want %v", pr.PassedChecks, want)
		}
		if want := []string{"lint", "old"}; !slices.Equal(pr.FailedChecks, want) {
			t.Errorf("the failed checks of #7 at h1 = %v, want %v", pr.FailedChecks, want)
		}
	})

	t.Run("GitHub's mergeable answer at the head and base", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		pass := func(step string, mergeable any) {
			t.Helper()
			pull := windowTestPull(7, "main")
			if mergeable != nil {
				pull["mergeable"] = mergeable
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{pull}
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("%s: Pass: %v", step, err)
			}
		}
		mergeable := func() string {
			t.Helper()
			return windowConflictRecord(t, ctx, r.pool, "acme/widgets", 7)
		}
		for _, step := range []struct {
			name      string
			mergeable any
			want      string
		}{
			{"GitHub's first answer holds no mergeable", nil, mergewindow.MergeableUnknown},
			{"GitHub answers MERGEABLE", "MERGEABLE", mergewindow.MergeableYes},
			{"GitHub answers UNKNOWN after MERGEABLE", "UNKNOWN", mergewindow.MergeableUnknown},
			{"GitHub answers CONFLICTING", "CONFLICTING", mergewindow.MergeableConflicting},
			{"GitHub answers UNKNOWN after CONFLICTING", "UNKNOWN", mergewindow.MergeableConflicting},
			{"GitHub's answer holds no mergeable", nil, mergewindow.MergeableConflicting},
			{"GitHub answers MERGEABLE again", "MERGEABLE", mergewindow.MergeableYes},
			{"GitHub's answer holds no mergeable after MERGEABLE", nil, mergewindow.MergeableUnknown},
		} {
			pass(step.name, step.mergeable)
			if got := mergeable(); got != step.want {
				t.Errorf("after %s, #7's mergeable answer = %q, want %q", step.name, got, step.want)
			}
		}
	})

	t.Run("a stacked MERGEABLE answer survives a lower layer's push", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "branch-7")
		lower := windowTestPull(7, "main")
		lower["mergeable"] = "MERGEABLE"
		upper := windowTestPull(8, "branch-7")
		upper["mergeable"] = "MERGEABLE"
		for _, pull := range []map[string]any{lower, upper} {
			pull["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{lower, upper}
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		mergeable := func() string {
			t.Helper()
			return windowConflictRecord(t, t.Context(), r.pool, "acme/widgets", 8)
		}
		if got := mergeable(); got != mergewindow.MergeableYes {
			t.Fatalf("upper layer at its current lower head = %q, want MERGEABLE", got)
		}
		if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = 'head-7-next' where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Fatal(err)
		}
		if got := mergeable(); got != mergewindow.MergeableYes {
			t.Fatalf("upper layer's MERGEABLE answer after its lower head moved = %q, want MERGEABLE", got)
		}
	})
}

func TestAnUnreadPullRequestOnAnotherTrunkHoldsNothingOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, "head-7")
	seedUnapprovedWindowPull(t, ctx, pool, 8)
	seedUnapprovedWindowPull(t, ctx, pool, 9)
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set checked_at = clock_timestamp() where repo = 'acme/widgets' and number = 7;
		update pull_request_heads set base_ref = case number when 8 then 'release' else 'branch-8' end
		where repo = 'acme/widgets' and number in (8, 9);
		update pull_request_window_facts
		set stack_head = 'head-8', stack_base = 'release', stack_number = null, stack_base_ref = null
		where repo = 'acme/widgets' and number = 8;
		update pull_request_window_facts
		set stack_head = 'head-9', stack_base = 'branch-8', stack_number = 33, stack_base_ref = 'main'
		where repo = 'acme/widgets' and number = 9`); err != nil {
		t.Fatal(err)
	}
	s, err := windowAttributor().LoadEveryWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(s.PullRequests, func(p mergewindow.PullRequest) bool {
		return p.Number == 8 && p.BaseRef == "release" && p.GitHubReadiness == nil
	}) {
		t.Fatalf("snapshot did not include unread #8 on release: %+v", s.PullRequests)
	}
	for _, head := range mergewindow.Evaluate(s, nil).Heads {
		for _, p := range head.PullRequests {
			if p.Number != 7 {
				continue
			}
			if slices.ContainsFunc(p.Unread, func(fact string) bool { return strings.Contains(fact, "#8") }) {
				t.Fatalf("#7 is %v on %v: #8 lands on release and holds nothing on main", p.Kind, p.Unread)
			}
			return
		}
	}
	t.Fatal("no verdict for #7")
}

// A repository whose events all applied, at a repair pass that owes more reads than its bound
// (windowRepairReads), is still read: the window does not give way, "GitHub not read since …", only
// because a pull request's owed read waits for the next pass. Seen in legion on 2026-12-30 (check
// run 162963642618 on #15268): passes from 01:47Z to 01:57Z each repaired, complete and caught up,
// and the window gave way at the bound after its last whole read. The row at 5 owed is the control.
// A read owed for longer than the bound is unread only for its own pull request, naming since
// when, beside 44 reads owed for less; a peer it might outrank carries that fact as a peer's.
func TestMoreOwedReadsThanTheRepairBoundDoNotMakeTheWindowGiveWay(t *testing.T) {
	t.Parallel()
	for _, owed := range []int{5, windowRepairReads + 5} {
		t.Run(fmt.Sprintf("%d owed", owed), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories
				set read_at = clock_timestamp() - $1::interval, github_readiness_complete_at = clock_timestamp()
				where repo = 'acme/widgets'`, mergewindow.GitHubReadBound+time.Minute); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			for n := 100; n < 100+owed; n++ {
				fake.direct[n] = windowTestPull(n, "main")
			}
			fake.mu.Unlock()
			for n := 100; n < 100+owed; n++ {
				if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass with %d owed: %v", owed, err)
			}
			var now time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", now)
			if err != nil {
				t.Fatal(err)
			}
			if s.GiveWay || strings.HasPrefix(s.Unread, "GitHub not read") {
				t.Fatalf("after a caught-up repair pass with %d owed the window gives way %t, unread %q", owed, s.GiveWay, s.Unread)
			}
		})
	}
	t.Run("one stale beside 44 fresh", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		r.WithEventFeed(caughtUpFeed())
		fake.mu.Lock()
		for n := 100; n < 145; n++ {
			fake.pulls = append(fake.pulls, windowTestPull(n, "main"))
		}
		fake.mu.Unlock()
		for n := 100; n < 145; n++ {
			seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		}
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("the cold start: %v", err)
		}
		for n := 100; n < 145; n++ {
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
		}
		const stale = 120
		if _, err := r.pool.Exec(ctx, `update merge_window_repairs set owed_at = clock_timestamp() - $1::interval
			where repo = 'acme/widgets' and number = $2`, mergewindow.GitHubReadBound+time.Minute, stale); err != nil {
			t.Fatal(err)
		}
		var now time.Time
		if err := r.pool.QueryRow(ctx, `update merge_window_repositories set github_readiness_complete_at = clock_timestamp()
			where repo = 'acme/widgets' returning clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", now)
		if err != nil {
			t.Fatal(err)
		}
		if s.GiveWay || s.Unread != "" {
			t.Fatalf("one stale owed read made the window give way %t, unread %q", s.GiveWay, s.Unread)
		}
		for _, p := range s.PullRequests {
			if (p.ReadOwedSince != nil) != (p.Number == stale) {
				t.Errorf("#%d has a read owed since %v; want only #%d past the bound", p.Number, p.ReadOwedSince, stale)
			}
		}
		own := fmt.Sprintf("the GitHub facts of #%d, not read since ", stale)
		judged := 0
		for _, h := range mergewindow.Evaluate(s, nil).Heads {
			for _, v := range h.PullRequests {
				if v.Number < 100 || v.Number >= 145 {
					continue
				}
				judged++
				for _, fact := range v.Unread {
					if strings.Contains(fact, "not read since") && !strings.HasPrefix(fact, own) {
						t.Errorf("#%d is unread for %q; want an owed read named only for #%d", v.Number, fact, stale)
					}
				}
				if v.Number == stale && (v.Kind != mergewindow.NotJudged ||
					!slices.ContainsFunc(v.Unread, func(fact string) bool { return strings.HasPrefix(fact, own) })) {
					t.Errorf("#%d is %v, unread %q; want Not judged for its owed read", v.Number, v.Kind, v.Unread)
				}
			}
		}
		if judged != 45 {
			t.Fatalf("the window judged %d of the 45 pull requests", judged)
		}
	})
}
