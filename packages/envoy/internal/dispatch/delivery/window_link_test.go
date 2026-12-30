package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedLinkIssues(t *testing.T, ctx context.Context, pool *store.Pool, count int) {
	t.Helper()
	seedProjectRepository(t, ctx, pool, "LINK", "Link", "acme/widgets")
	for number := 1; number <= count; number++ {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'LINK', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
		`, fmt.Sprintf("LINK-%d", number), number); err != nil {
			t.Fatalf("seed LINK-%d: %v", number, err)
		}
	}
}

// seedReadHead stores repo#number's head row as a complete read stores it, with GitHub's ids of
// the pull request (withTestHeadIDs), the ones linkTestPull answers for it: every read and event
// that writes a read row carries them.
func seedReadHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, state, issue string) {
	t.Helper()
	read := time.Now()
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	head := PullRequestHead{Repo: repo, Number: number, HeadSHA: fmt.Sprintf("head-%d", number), HeadRef: fmt.Sprintf("branch-%d", number),
		BaseRef: "main", State: state, AttributionSource: "none", AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &read, unreadMarks: marks}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.Title = &issue, string(sourceTitleBody), issue+": the work"
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(head)); err != nil {
		t.Fatalf("seed the head row of %s#%d: %v", repo, number, err)
	}
}

func windowAttributor() *Attributor {
	return NewAttributor().WithMergeWindow([]string{"acme/widgets"})
}

func linkPull(t *testing.T, ctx context.Context, pool *store.Pool, issue string, urls ...string) {
	t.Helper()
	storeLinks(t, ctx, pool, issue, urls)
	if err := windowAttributor().LeaveLinkedHeadsUnread(ctx, pool, urls); err != nil {
		t.Fatalf("leave the linked heads unread: %v", err)
	}
}

func storeLinks(t *testing.T, ctx context.Context, pool *store.Pool, issue string, urls []string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, url := range urls {
		if _, err := tx.Exec(ctx, `delete from issue_external_links where url = $1`, url); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
			t.Fatal(err)
		}
	}
	commitLinks(t, ctx, tx, windowAttributor(), urls)
}

func markLinks(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor, urls ...string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	commitLinkChange(t, ctx, pool, tx, a, urls)
}

func commitLinkChange(t *testing.T, ctx context.Context, pool *store.Pool, tx pgx.Tx, a *Attributor, urls []string) {
	t.Helper()
	commitLinks(t, ctx, tx, a, urls)
	if err := a.LeaveLinkedHeadsUnread(ctx, pool, urls); err != nil {
		t.Fatalf("leave the linked heads unread: %v", err)
	}
}

func commitLinks(t *testing.T, ctx context.Context, tx pgx.Tx, a *Attributor, urls []string) {
	t.Helper()
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		a.QueueLinkedReads(b, urls)
		return nil
	}); err != nil {
		t.Fatalf("owe the merge window the reads of %v: %v", urls, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAHeadDoesNotSurpassAnUncommittedLink(t *testing.T) {
	t.Parallel()
	t.Run("first", func(t *testing.T) { testHeadAndUncommittedLink(t, false) })
	t.Run("reopened", func(t *testing.T) { testHeadAndUncommittedLink(t, true) })
}

func testHeadAndUncommittedLink(t *testing.T, reopen bool) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Not judged: #41 waits for whether #40 holds it; the Dispatch issue of #40"; got != want {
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

func headIssue(row readHeadRow) string {
	issue, read := "no issue", "unread"
	if row.IssueKey != nil {
		issue = *row.IssueKey
	}
	if row.CheckedAt != nil {
		read = "read"
	}
	return issue + ", " + read
}

func TestALinkMarkWakesTheWindowRefreshOfItsRepositoryAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	seedReadHead(t, ctx, pool, "acme/widgets", 30, "open", "")
	seedReadHead(t, ctx, pool, "acme/widgets", 31, "merged", "")
	seedReadHead(t, ctx, pool, "acme/gadgets", 32, "open", "")
	url := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	mark := func(urls ...string) {
		t.Helper()
		markLinks(t, ctx, pool, windowAttributor(), urls...)
	}
	wakes := listenConn(t, ctx, pool, MergeWindowRefreshChannel)

	mark(url("acme/widgets", 30))
	if wake := nextNotification(t, wakes, "the refresh wake of acme/widgets#30's mark"); wake.Payload != "acme/widgets" {
		t.Fatalf("the mark of acme/widgets#30 woke %+v, want the refresh of acme/widgets", wake)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 30)); got != "no issue, unread" {
		t.Fatalf("acme/widgets#30 once its wake arrived = %s, want unread", got)
	}

	mark(url("acme/widgets", 31), url("acme/gadgets", 32))
	if wake := notifiedBeforeMarker(t, ctx, pool, wakes, MergeWindowRefreshChannel); wake != nil {
		t.Fatalf("a merged row and a repository the window does not read woke %+v, want nothing", wake)
	}
	for _, row := range []struct {
		repo   string
		number int
	}{{"acme/widgets", 31}, {"acme/gadgets", 32}} {
		if got := headIssue(readHead(t, ctx, pool, row.repo, row.number)); got != "no issue, unread" {
			t.Fatalf("%s#%d after its link changed = %s, want unread", row.repo, row.number, got)
		}
	}

	mark(url("acme/widgets", 30))
	if wake := nextNotification(t, wakes, "the refresh wake of acme/widgets#30's second mark"); wake.Payload != "acme/widgets" {
		t.Fatalf("a second link change of the unread acme/widgets#30 woke %+v, want the refresh of acme/widgets", wake)
	}
}

// linkTestPull is GitHub's REST read of acme/widgets#number with its ids, as GitHub always
// answers it: the pull request's own (testPullRequestID) and its base repository's
// (windowRESTBase), the id seedProjectRepository records for the project.
func linkTestPull(number int, title string) map[string]any {
	return map[string]any{
		"id": testPullRequestID("acme/widgets", number), "number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"state":    "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": fmt.Sprintf("branch-%d", number), "sha": fmt.Sprintf("head-%d", number), "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": windowRESTBase("main"),
	}
}

// windowRESTBase is the base of a REST read of an acme/widgets pull request on ref: the ref and
// the base repository with GitHub's id of it (testRepositoryID).
func windowRESTBase(ref string) map[string]any {
	return map[string]any{"ref": ref, "repo": map[string]any{"id": testRepositoryID("acme/widgets"), "full_name": "acme/widgets"}}
}

func windowRESTReads(fake *windowTestGitHub) map[string]int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return maps.Clone(fake.restRead)
}

func TestTheWindowReadsALinkedHeadOnceAndAgainAfterARefusedRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 19, "main")
	seedReadHead(t, ctx, r.pool, "acme/widgets", 20, "open", "LINK-1")
	seedReadHead(t, ctx, r.pool, "acme/widgets", 21, "open", "LINK-1")
	seedReadHead(t, ctx, r.pool, "acme/gadgets", 22, "open", "")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.mu.Unlock()
	want := func(step string, twenty int) {
		t.Helper()
		got := windowRESTReads(fake)
		others := 0
		for pull, count := range got {
			if pull != "acme/widgets#20" {
				others += count
			}
		}
		if got["acme/widgets#20"] != twenty || others != 0 {
			t.Fatalf("%s: REST reads %v, want %d of acme/widgets#20 and none of any other", step, got, twenty)
		}
	}
	for _, row := range []int{7, 19} {
		if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", row)); got != "no issue, unread" {
			t.Fatalf("setup: acme/widgets#%d = %s, want unread", row, got)
		}
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's first complete pass: %v", err)
	}
	want("the window's first complete pass", 0)

	const twenty = "https://github.com/acme/widgets/pull/20"
	linkPull(t, ctx, r.pool, "LINK-2", twenty, "https://github.com/acme/gadgets/pull/22")
	markLinks(t, ctx, r.pool, windowAttributor(), twenty)
	fake.mu.Lock()
	fake.restRefused = true
	fake.mu.Unlock()
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("a refresh whose head read GitHub refused: %v", err)
	}
	want("the refresh after the link", 1)
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-1, unread" {
		t.Fatalf("#20 after a refused read = %s, want LINK-1, unread", got)
	}
	if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
		t.Fatal("#20 after a refused read owes the window no read")
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("a second refresh at once: %v", err)
	}
	want("a second refresh at once, with GitHub still refusing", 1)

	fake.mu.Lock()
	fake.restRefused = false
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	want("the complete pass after the refusal", 2)
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-2, read" {
		t.Fatalf("#20 after the complete pass = %s, want LINK-2, read", got)
	}
	for _, row := range []struct {
		repo   string
		number int
	}{{"acme/widgets", 7}, {"acme/widgets", 19}, {"acme/gadgets", 22}} {
		if got := headIssue(readHead(t, ctx, r.pool, row.repo, row.number)); got != "no issue, unread" {
			t.Fatalf("%s#%d = %s, want it unread for the delivery reconcile", row.repo, row.number, got)
		}
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	want("a refresh once #20 is read", 2)
}

func TestOwedWindowReadsUseTheWindowRepositoryAfterALinkOrClaimChange(t *testing.T) {
	t.Parallel()
	const number = 20
	const url = "https://github.com/acme/widgets/pull/20"
	for _, reason := range []string{"current link", "removed link", "refused claim"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedLinkIssues(t, ctx, r.pool, 2)
			seedReadHead(t, ctx, r.pool, forkRepo, number, "open", "LINK-1")
			nameTheParentsPullRequest(t, ctx, r.pool, number)
			fake.app.answerInstallation(parentRepo, http.StatusNotFound)
			fake.rest[number] = linkTestPull(number, "LINK-2: the work")
			repo, err := settingRepo(forkRepo)
			if err != nil {
				t.Fatal(err)
			}
			wantRequests := []string{
				"GET /repos/acme/widgets/installation",
				"POST /app/installations/1/access_tokens",
				"GET /repos/acme/widgets/pulls/20",
			}
			switch reason {
			case "current link":
				linkPull(t, ctx, r.pool, "LINK-2", url)
			case "removed link":
				linkPull(t, ctx, r.pool, "LINK-1", url)
				tx, err := r.pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = 'LINK-1' and url = $1`, url); err != nil {
					t.Fatal(err)
				}
				commitLinkChange(t, ctx, r.pool, tx, r.attributor, []string{url})
			case "refused claim":
				r.WithHeads(r.attributor.WithMergeBotClaims([]string{forkRepo}), nil)
				fake.rest[number]["body"] = "Dispatch: LINK-2"
				fake.restForbidden = true
				client, sent := recordedClient(t, fake.app)
				r.github = client
				pull := windowGitHubPull{Number: number, Head: "head-20", HeadRef: "branch-20", BaseRef: "main"}
				if err := r.headRow(ctx, repo, pull, true, true, &windowPassCost{}); err != nil {
					t.Fatal(err)
				}
				if got := sent(); !slices.Equal(got, wantRequests) {
					t.Fatalf("initial claim read sent %q, want %q", got, wantRequests)
				}
				fake.restForbidden = false
			}
			if !linkReadOwed(t, ctx, r.pool, forkRepo, number) {
				t.Fatal("the window owes no read")
			}
			if _, err := r.pool.Exec(ctx, `update pull_request_link_reads set due_at = clock_timestamp()
				where repo = $1 and number = $2`, forkRepo, number); err != nil {
				t.Fatal(err)
			}
			client, sent := recordedClient(t, fake.app)
			r.github = client
			if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, false); err != nil {
				t.Fatal(err)
			}
			if got := sent(); !slices.Equal(got, wantRequests) {
				t.Errorf("owed window read sent %q, want %q", got, wantRequests)
			}
			if linkReadOwed(t, ctx, r.pool, forkRepo, number) {
				t.Error("the answered window generation is still owed")
			}
			if got := headIssue(readHead(t, ctx, r.pool, forkRepo, number)); got != "LINK-2, read" {
				t.Errorf("the fork head is %s, want LINK-2, read", got)
			}
		})
	}
}

func TestAHeadWriteBetweenALinkAndItsReadLeavesTheReadOwed(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 2)
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's first complete pass: %v", err)
	}
	seedReadHead(t, ctx, r.pool, "acme/widgets", 20, "open", "LINK-1")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.mu.Unlock()
	linkPull(t, ctx, r.pool, "LINK-2", "https://github.com/acme/widgets/pull/20")
	seedReadHead(t, ctx, r.pool, "acme/widgets", 20, "open", "LINK-1")
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-1, read" {
		t.Fatalf("setup: #20 after the head write = %s, want LINK-1, read", got)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#20"]; got != 1 {
		t.Fatalf("the refresh read #20 over REST %d times, want 1", got)
	}
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-2, read" {
		t.Fatalf("#20 after the refresh = %s, want LINK-2, read", got)
	}
}

func TestALinkThatOvertakesTheWindowsReadIsReadAgain(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 3)
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's first complete pass: %v", err)
	}
	seedReadHead(t, ctx, r.pool, "acme/widgets", 20, "open", "LINK-1")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.mu.Unlock()
	const twenty = "https://github.com/acme/widgets/pull/20"
	pool := r.pool
	linkPull(t, ctx, pool, "LINK-2", twenty)

	tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(tracer.release) })
	t.Cleanup(release)
	r.pool = storetest.Traced(t, pool, tracer, nil)
	done := make(chan error, 1)
	go func() { done <- r.Refresh(ctx) }()
	testwait.Receive(t, "the window read's attribution of #20", tracer.paused)
	linkPull(t, ctx, pool, "LINK-3", twenty)
	release()
	if err := testwait.Receive(t, "the refresh", done); err != nil {
		t.Fatalf("the refresh: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, unread" {
		t.Fatalf("#20 after a read LINK-3's link overtook = %s, want LINK-1, unread", got)
	}
	r.pool = pool
	for range 2 {
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-3, read" {
		t.Fatalf("#20 after the next refreshes = %s, want LINK-3, read", got)
	}
	if got := windowRESTReads(fake)["acme/widgets#20"]; got != 2 {
		t.Fatalf("the refreshes read #20 over REST %d times, want 2", got)
	}
}

type pauseAfterQuery struct {
	sql     string
	skip    atomic.Int32
	once    sync.Once
	paused  chan struct{}
	release chan struct{}
}

type pauseAfterQueryKey struct{}

func (p *pauseAfterQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != p.sql {
		return ctx
	}
	return context.WithValue(ctx, pauseAfterQueryKey{}, true)
}

func (p *pauseAfterQuery) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(pauseAfterQueryKey{}) == nil {
		return
	}
	p.pause()
}

func (p *pauseAfterQuery) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *pauseAfterQuery) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if data.SQL == p.sql {
		p.pause()
	}
}

func (p *pauseAfterQuery) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (p *pauseAfterQuery) pause() {
	if p.skip.Add(-1) >= 0 {
		return
	}
	p.once.Do(func() {
		close(p.paused)
		<-p.release
	})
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
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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

func TestAnOlderCommitReadCannotReplaceACompletedLinkRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx, pool := t.Context(), r.pool
	const repo, url = "acme/widgets", "https://github.com/acme/widgets/pull/20"
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 3)
	seedReadyPull(t, ctx, pool, 20, "LINK-3")
	payload := linkTestPull(20, "LINK-3: the work")
	fake.rest[20] = payload
	fake.app.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{payload})
	})

	pulls, err := r.attributor.ReadCommitPulls(ctx, pool, r.github, nil, repo, "head-20", time.Now())
	if err != nil || !pulls.AtHead || len(pulls.Heads) != 1 || !pulls.Heads[0].AttributionComplete ||
		pulls.Heads[0].IssueKey == nil || *pulls.Heads[0].IssueKey != "LINK-3" {
		t.Fatalf("the earlier read-through = %+v, %v; want #20 at its head attributed to LINK-3", pulls, err)
	}
	linkPull(t, ctx, pool, "LINK-1", url)
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("the link's targeted refresh: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, repo, 20)); got != "LINK-1, read" {
		t.Fatalf("the completed link read left %s, want LINK-1, read", got)
	}
	if _, err := StoreCommitPulls(ctx, pool, nil, pulls); err != nil {
		t.Fatalf("store the earlier results read: %v", err)
	}
	if head := readHead(t, ctx, pool, repo, 20); head.IssueKey == nil || *head.IssueKey != "LINK-1" {
		t.Fatalf("the earlier results read replaced the completed LINK-1 attribution: %s", headIssue(head))
	}
}

func TestAnEventRechecksAttributionAfterWaitingForTheHeadLock(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx, pool := t.Context(), r.pool
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 3)
	seedReadHead(t, ctx, pool, "acme/widgets", 20, "open", "LINK-3")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-3: the work")
	fake.mu.Unlock()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	t.Cleanup(release)
	if _, err := holder.Exec(ctx, `select from pull_request_heads where repo = 'acme/widgets' and number = 20 for no key update`); err != nil {
		t.Fatal(err)
	}
	intake := newIntake(tuningFor(t), nil, pool, nil, r.github, events.NewBroker(), nil, r.attributor)
	done := make(chan error, 1)
	go func() {
		_, err := intake.recordPullRequestHead(ctx, withTestIDs(map[string]string{
			"kind": "pr", "action": "edited", "repo": "acme/widgets", "number": "20",
			"title": "LINK-3: the work", "body": "", "head_ref": "branch-20",
			"head_repo": "acme/widgets", "head_sha": "head-20", "base_ref": "main",
			"state": "open", "merged": "false", "url": "https://github.com/acme/widgets/pull/20",
			"updated_at": "2026-03-01T00:00:00Z",
		}, "acme/widgets", 20), 20)
		done <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	link, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, link)
	const url = "https://github.com/acme/widgets/pull/20"
	if _, err := link.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ('LINK-1', $1, 'url')`, url); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, link, func(b *store.WriteBatch) error {
		r.attributor.QueueLinkedReads(b, []string{url})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := link.Commit(ctx); err != nil {
		t.Fatalf("commit the link while the event is waiting for the head lock: %v", err)
	}
	generation := func() int64 {
		t.Helper()
		var got int64
		if err := pool.QueryRow(ctx, `select generation from pull_request_link_reads where repo = 'acme/widgets' and number = 20`).Scan(&got); err != nil {
			t.Fatalf("read #20's pending link generation: %v", err)
		}
		return got
	}
	linked := generation()
	release()
	if err := testwait.Receive(t, "the event after the head lock is released", done); err != nil {
		t.Fatalf("the event: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-3, unread" {
		t.Fatalf("#20 after the event waited across a link commit = %s, want LINK-3, unread", got)
	}
	if got := generation(); got < linked {
		t.Fatalf("the event replaced the link generation %d with older generation %d", linked, got)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("the exact linked refresh: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, read" {
		t.Fatalf("#20 after its linked refresh = %s, want LINK-1, read", got)
	}
	if linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
		t.Fatal("#20's answered link read is still owed")
	}
	if got := windowRESTReads(fake); len(got) != 1 || got["acme/widgets#20"] != 1 {
		t.Fatalf("REST reads = %v, want only #20 once", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestALinkChangeDuringAHeadReadLeavesTheRowForAnotherRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stops bool
	}{
		{"the reader goes on", false},
		{"the reader stops once its head write commits", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedLinkIssues(t, ctx, pool, 3)
			seedReadHead(t, ctx, pool, "acme/widgets", 40, "open", "LINK-1")
			const url = "https://github.com/acme/widgets/pull/40"
			fake := newFakeGitHub(t)
			var reads atomic.Int32
			fake.handle("GET /repos/acme/widgets/pulls/40", func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				mustEncode(t, w, map[string]any{
					"id": testPullRequestID("acme/widgets", 40), "number": 40, "title": "LINK-1: the work", "body": "", "html_url": url,
					"state": "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
					"head": map[string]any{"ref": "branch-40", "sha": "head-40", "repo": map[string]any{"full_name": "acme/widgets"}},
					"base": windowRESTBase("main"),
				})
			})
			fake.handle("GET /repos/acme/widgets/pulls/40/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{})
			})
			client := fake.newTestClient()
			attributor := NewAttributor()
			linkPull(t, ctx, pool, "LINK-2", url)

			reader, stop := context.WithCancel(ctx)
			defer stop()
			tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(tracer.release) })
			t.Cleanup(release)
			traced := storetest.Traced(t, pool, multitracer.New(tracer, afterCommit(func() {
				if row.stops {
					stop()
				}
			})), nil)
			done := make(chan error, 1)
			go func() {
				done <- attributor.RefreshPullRequestHead(reader, traced, client, nil, nil, "acme/widgets", 40, time.Now())
			}()
			testwait.Receive(t, "the read's attribution of #40", tracer.paused)
			linkPull(t, ctx, pool, "LINK-3", url)
			release()
			if err := testwait.Receive(t, "the read of #40", done); err != nil && !row.stops {
				t.Fatalf("the read of #40: %v", err)
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 40)); got != "LINK-1, unread" {
				t.Fatalf("#40 after a read LINK-3's link overtook = %s, want LINK-1, unread: the next read applies LINK-3", got)
			}
			if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/widgets", 40, time.Now()); err != nil {
				t.Fatalf("the next read of #40: %v", err)
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 40)); got != "LINK-3, read" {
				t.Fatalf("#40 after the next read = %s, want LINK-3, read", got)
			}
			if got := reads.Load(); got != 2 {
				t.Fatalf("GitHub was read %d times for #40, want 2", got)
			}
		})
	}
}

type afterCommit func()

type afterCommitKey struct{}

func (f afterCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, afterCommitKey{}, data.SQL == "commit")
}

func (f afterCommit) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if committed, _ := ctx.Value(afterCommitKey{}).(bool); committed {
		f()
	}
}

// A link's mark that runs while a head write is open, after that write judged the links, leaves the
// row it commits unread. The write hides a row it inserts, and shows one that was unread as unread.
func TestALinksMarkBesideAnOpenHeadWriteLeavesItsRowUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		stored bool
	}{
		{"a row that was unread", true},
		{"a row the write inserts", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedLinkIssues(t, ctx, pool, 2)
			const url = "https://github.com/acme/widgets/pull/40"
			issue, read := "LINK-1", time.Now()
			head := PullRequestHead{Repo: "acme/widgets", Number: 40, HeadSHA: "head-40", HeadRef: "branch-40", BaseRef: "main",
				State: "open", IssueKey: &issue, AttributionSource: string(sourceTitleBody), Title: "LINK-1: the work", URL: url}
			if row.stored {
				if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
					t.Fatalf("seed the unread head: %v", err)
				}
			}
			head.AttributionComplete, head.CheckedAt = true, &read

			pause := &pauseAfterQuery{sql: upsertHeadQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(pause.release) })
			t.Cleanup(release)
			writer := storetest.Traced(t, pool, pause, nil)
			written := make(chan error, 1)
			go func() { written <- UpsertPullRequestHead(ctx, writer, nil, head) }()
			testwait.Receive(t, "the head write", pause.paused)

			storeLinks(t, ctx, pool, "LINK-2", []string{url})
			marker := storetest.SingleConnection(t, &store.Store{Pool: pool}).Pool
			pids := make(chan uint32, 1)
			if err := marker.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
				pids <- conn.Conn().PgConn().PID()
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			marked := make(chan error, 1)
			go func() { marked <- NewAttributor().LeaveLinkedHeadsUnread(ctx, marker, []string{url}) }()
			early := awaitParkingRace(t, pool, pids, marked)
			release()
			if err := testwait.Receive(t, "the head write", written); err != nil {
				t.Fatalf("the head write: %v", err)
			}
			if !early {
				if err := testwait.Receive(t, "the link's mark", marked); err != nil {
					t.Fatalf("the link's mark: %v", err)
				}
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 40)); got != "LINK-1, unread" {
				t.Fatalf("#40 after LINK-2's link and the head write = %s, want LINK-1, unread: the next read applies LINK-2", got)
			}
		})
	}
}

func TestACloseBeforeAnUnlinksMarkCommitsEndsOnTheIssueThatDecidesThen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		relinked bool
	}{
		{"its commits decide", false},
		{"a link to another issue commits before the close reads the row", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			unlinked, trailer, relinked := seedGadgetsIssue(t, ctx, pool, 1), seedGadgetsIssue(t, ctx, pool, 2), seedGadgetsIssue(t, ctx, pool, 3)
			const number, url = 546, "https://github.com/acme/gadgets/pull/546"
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/gadgets/pulls/546", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, headReadPullJSON(number, false))
			})
			fake.handle("GET /repos/acme/gadgets/pulls/546/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []map[string]any{headReadCommit(headReadX, "feat: the work\n\nDispatch: "+trailer)})
			})
			client := fake.newTestClient()
			link := func(issue string) {
				t.Helper()
				if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
					t.Fatalf("link %s to #%d: %v", issue, number, err)
				}
			}
			link(unlinked)
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, gadgetsRepo, number, time.Now()); err != nil {
				t.Fatalf("read #%d: %v", number, err)
			}
			if got := headIssue(readHead(t, ctx, pool, gadgetsRepo, number)); got != unlinked+", read" {
				t.Fatalf("#%d before the link is removed = %s, want %s, read", number, got, unlinked)
			}
			if _, err := pool.Exec(ctx, `delete from issue_external_links where url = $1`, url); err != nil {
				t.Fatalf("unlink #%d: %v", number, err)
			}

			mark, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackOnItsOwnContext(ctx, mark)
			if tag, err := mark.Exec(ctx, leaveHeadUnread, gadgetsRepo, number); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("leave #%d unread, uncommitted: %v (%v)", number, err, tag)
			}
			pull := headReadPullJSON(number, false)
			pull["state"], pull["updated_at"] = "closed", "2026-12-01T00:05:00Z"
			closed := envelopePayload(t, map[string]any{"action": "closed", "repository": map[string]any{"full_name": gadgetsRepo}, "pull_request": pull})
			eventPool, eventPID := windowChecksConnection(t, pool, nil)
			intake := newIntake(tuningFor(t), nil, eventPool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
			done := make(chan error, 1)
			go func() {
				_, err := intake.recordPullRequestHead(ctx, closed, number)
				done <- err
			}()
			if err, early := storetest.WaitForQueuedBehind(t, mark, eventPID, done); early {
				t.Fatalf("the close of #%d answered %v before the mark of its removed link committed, want it to wait for the row", number, err)
			}
			want := trailer
			if row.relinked {
				want = relinked
				link(relinked)
			}
			if err := mark.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the close of #546", done); err != nil {
				t.Fatalf("the close of #%d: %v", number, err)
			}
			if got := headIssue(readHead(t, ctx, pool, gadgetsRepo, number)); got != want+", read" {
				t.Fatalf("#%d after it closed = %s, want %s, read: no pass reads a closed row again", number, got, want)
			}
		})
	}
}

func linkReadOwed(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) bool {
	t.Helper()
	var owed bool
	if err := pool.QueryRow(ctx, `
		select exists (select from pull_request_link_reads where repo = lower($1) and number = $2)`, repo, number).Scan(&owed); err != nil {
		t.Fatalf("read whether %s#%d owes a link read: %v", repo, number, err)
	}
	return owed
}

func seedWindowRepository(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{ci-ok}', now())`); err != nil {
		t.Fatal(err)
	}
}

func setIssueRank(t *testing.T, ctx context.Context, pool *store.Pool, key, rank string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update issues set rank = $2 where key = $1`, key, rank); err != nil {
		t.Fatalf("give %s the board rank %s: %v", key, rank, err)
	}
}

func seedReadyPull(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
	t.Helper()
	head := fmt.Sprintf("head-%d", number)
	seedReadHead(t, ctx, pool, "acme/widgets", number, "open", issue)
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number), "head_sha": head, "base_ref": "main", "draft": "false"})
	seedWriterApproval(t, ctx, pool, number, "alice", head)
	recordGreenChecks(t, ctx, pool, number, head)
}

func windowSnapshotNow(t testing.TB, ctx context.Context, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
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

func requireVerdicts(t *testing.T, step string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the window judges %v, want %v", step, got, want)
	}
}

func windowFree(n int) string {
	return fmt.Sprintf("success No ready pull request of higher delivery rank conflicts with #%d", n)
}

// If this test fails because it is brittle, delete it.
func TestAStaleRankFromAnOvertakenReadGivesNoNewSuccess(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qURL     = "https://github.com/acme/widgets/pull/20"
		qPending = "failure Not judged: #20 waits for its Dispatch issue"
		pPending = "failure Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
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
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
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
		map[string]string{"head-20": queued, "head-30": "failure Held by #20"})
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set queued = false, queue_head = '' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	requireVerdicts(t, "with #20 dequeued and its link's read still owed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-20": "failure Not judged: #20 waits for its Dispatch issue",
			"head-30": "failure Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"})
}

func TestTheWindowsEvaluatorWakesWhenALinkReadIsOwedAndWhenItEnds(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	seedReadHead(t, ctx, r.pool, "acme/widgets", 20, "open", "LINK-1")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.restRefused = true
	fake.mu.Unlock()
	evaluator := listenConn(t, ctx, r.pool, mergewindow.MergeWindowChannel)
	wakes := func() int {
		return len(notificationsBeforeMarker(t, ctx, r.pool, evaluator, mergewindow.MergeWindowChannel))
	}

	linkPull(t, ctx, r.pool, "LINK-1", "https://github.com/acme/widgets/pull/20")
	if wakes() == 0 {
		t.Fatal("the link's mark of #20 woke no evaluator")
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("a refresh whose read GitHub refused: %v", err)
	}
	if n := wakes(); n != 0 {
		t.Fatalf("a refused read woke the evaluator %d times, want none", n)
	}
	if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
		t.Fatal("a refused read ended #20's owed read")
	}

	fake.mu.Lock()
	fake.restRefused = false
	fake.mu.Unlock()
	if _, err := r.pool.Exec(ctx, `
		update pull_request_link_reads set due_at = clock_timestamp() - interval '1 second'
		where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-1, read" {
		t.Fatalf("#20 after the read = %s, want LINK-1, read", got)
	}
	if linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
		t.Fatal("#20 still owes the window a read after a read answered its links")
	}
	if wakes() == 0 {
		t.Fatal("the end of #20's owed read woke no evaluator, where the read answered the issue the row held")
	}
}

// If this test fails because it is brittle, delete it.
func TestLinkReadsPastTheCapFromOneWakeEndBeforeThePeriodicPass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	run, boot, readAt := startWokenWindowRun(t, r)

	numbers := make([]int, windowHeadReads+1)
	urls := make([]string, len(numbers))
	for i := range numbers {
		numbers[i] = 100 + i
		seedReadHead(t, ctx, r.pool, "acme/widgets", numbers[i], "open", "")
		fake.mu.Lock()
		fake.rest[numbers[i]] = linkTestPull(numbers[i], "the work")
		fake.mu.Unlock()
		urls[i] = fmt.Sprintf("https://github.com/acme/widgets/pull/%d", numbers[i])
	}
	markLinks(t, ctx, r.pool, windowAttributor(), urls...)
	owed := func() []int {
		rows, err := r.pool.Query(ctx, `
			select number from pull_request_link_reads where repo = 'acme/widgets' order by number`)
		if err != nil {
			t.Fatal(err)
		}
		left, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatal(err)
		}
		return left
	}
	run.clock.Set(run.nextGap(t, "the loop's gap before the refresh the links' wake asks for"))
	run.clock.Set(run.nextGap(t, "the loop's gap before the refresh a refresh of windowHeadReads reads asks for"))
	waitFor(t, func() bool { return len(owed()) == 0 }, func() string {
		return fmt.Sprintf("the reads owed after one wake of %d links and the refresh it asked for: %v; REST reads %v", len(numbers), owed(), windowRESTReads(fake))
	})
	reads := windowRESTReads(fake)
	for _, number := range numbers {
		if got := reads[fmt.Sprintf("acme/widgets#%d", number)]; got != 1 {
			t.Fatalf("acme/widgets#%d was read over REST %d times, want once: %v", number, got, reads)
		}
	}
	if at, _ := readAt(); !at.Equal(boot) {
		t.Fatalf("the repository's last complete read moved from %s to %s: a periodic pass made the reads", boot, at)
	}
}

func windowRepositoryRead(t *testing.T, ctx context.Context, pool *store.Pool, repo string) bool {
	t.Helper()
	var read bool
	if err := pool.QueryRow(ctx, `select exists (select from merge_window_repositories where repo = $1)`, repo).Scan(&read); err != nil {
		t.Fatal(err)
	}
	return read
}

func TestALinkOwesTheWindowItsReadBeforeTheRepositorysFirstCompleteRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 2)
	seedReadHead(t, ctx, r.pool, "acme/widgets", 20, "open", "LINK-1")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.mu.Unlock()
	if windowRepositoryRead(t, ctx, r.pool, "acme/widgets") {
		t.Fatal("setup: the window has recorded a read of acme/widgets")
	}
	wakes := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	linkPull(t, ctx, r.pool, "LINK-2", "https://github.com/acme/widgets/pull/20")
	if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
		t.Fatal("a link of acme/widgets#20, a repository the window runs for and has not yet read, owes the window no read")
	}
	nextNotification(t, wakes, "the refresh the mark wakes")
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's first complete pass: %v", err)
	}
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-2, read" {
		t.Fatalf("#20 after the first complete pass = %s, want LINK-2, read", got)
	}
	if linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
		t.Fatal("#20 still owes the window a read after the first complete pass read it")
	}
	if got := windowRESTReads(fake); got["acme/widgets#20"] != 1 || len(got) != 1 {
		t.Fatalf("REST reads %v, want one of acme/widgets#20 and none of any other", got)
	}
}

func TestALinkOwesNoReadToARepositoryTheWindowDoesNotRunFor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{ci-ok}', now()), ('acme/gadgets', 'main', 'base', '{ci-ok}', now())`); err != nil {
		t.Fatal(err)
	}
	seedReadHead(t, ctx, pool, "acme/widgets", 20, "open", "")
	seedReadHead(t, ctx, pool, "acme/gadgets", 22, "open", "")
	refresh := listenConn(t, ctx, pool, MergeWindowRefreshChannel)
	evaluator := listenConn(t, ctx, pool, mergewindow.MergeWindowChannel)
	for _, row := range []struct {
		name       string
		attributor *Attributor
		repo       string
		number     int
	}{
		{"a repository the window no longer runs for", windowAttributor(), "acme/gadgets", 22},
		{"a process whose window is off", NewAttributor(), "acme/widgets", 20},
	} {
		markLinks(t, ctx, pool, row.attributor, fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number))
		if linkReadOwed(t, ctx, pool, row.repo, row.number) {
			t.Fatalf("%s: %s#%d owes the window a read", row.name, row.repo, row.number)
		}
		if wake := notifiedBeforeMarker(t, ctx, pool, refresh, MergeWindowRefreshChannel); wake != nil {
			t.Fatalf("%s: the mark woke the refresh: %+v", row.name, wake)
		}
		if wake := notifiedBeforeMarker(t, ctx, pool, evaluator, mergewindow.MergeWindowChannel); wake != nil {
			t.Fatalf("%s: the mark woke the evaluator: %+v", row.name, wake)
		}
		if got := headIssue(readHead(t, ctx, pool, row.repo, row.number)); got != "no issue, unread" {
			t.Fatalf("%s: %s#%d after its link changed = %s, want unread for the delivery reconcile", row.name, row.repo, row.number, got)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAStampOnlyAnswerLeavesTheLinkReadOwed(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qPending = "failure Not judged: #20 waits for its Dispatch issue"
		pPending = "failure Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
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
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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

	const want = "failure Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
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
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
	var retries []time.Duration
	for try := 1; try < githubPageAttempts; try++ {
		retries = append(retries, time.Duration(try)*githubPageRetryWait)
	}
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
	if reads := commitReads.Load(); reads != githubPageAttempts {
		t.Fatalf("#20's commit messages were requested %d times, want %d: one read GitHub did not answer, in its attempts", reads, githubPageAttempts)
	}
	const (
		qPending = "failure Not judged: #20 waits for its Dispatch issue"
		pPending = "failure Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	requireVerdicts(t, "when the only remaining attribution read is refused", windowVerdicts(t, ctx, r.pool), map[string]string{q: qPending, p: pPending})

	refused.Store(false)
	if _, err := r.pool.Exec(ctx, `update pull_request_link_reads set due_at = now() - interval '1 second' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	refresh()
	requireVerdicts(t, "when #20's commit names the highest issue", windowVerdicts(t, ctx, r.pool), map[string]string{q: windowFree(20), p: "failure Held by #20"})
}
