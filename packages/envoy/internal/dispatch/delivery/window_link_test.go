package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seedLinkIssues writes project LINK, whose default repository is acme/widgets, and its issues
// LINK-1 to LINK-<count>.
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

// seedReadHead writes the head row of repo#number (open, closed or merged) as a complete
// read left it: read now, credited to issue ("" for nobody) by its title.
func seedReadHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, state, issue string) {
	t.Helper()
	read := time.Now()
	head := PullRequestHead{Repo: repo, Number: number, HeadSHA: fmt.Sprintf("head-%d", number), HeadRef: fmt.Sprintf("branch-%d", number),
		BaseRef: "main", State: state, AttributionSource: "none", AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &read}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.Title = &issue, string(sourceTitleBody), issue+": the work"
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("seed the head row of %s#%d: %v", repo, number, err)
	}
}

// windowAttributor is the Attributor of a process whose merge window runs for acme/widgets alone,
// with no rename pairs: what marks a link as the API of such a process does
// (Attributor.WithMergeWindow).
func windowAttributor() *Attributor {
	return NewAttributor(refs.Renames{}).WithMergeWindow([]string{"acme/widgets"})
}

// linkPull makes issue the one issue that links url, as an issue write stores its links
// (issue_external_links), owing in the same transaction the merge window's reads that change owes
// (Attributor.QueueLinkedReads), and then marks the pull request's head row as that write does
// after its commit (Attributor.LeaveLinkedHeadsUnread), in a process whose merge window runs for
// acme/widgets.
func linkPull(t *testing.T, ctx context.Context, pool *store.Pool, issue string, urls ...string) {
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
	commitLinkChange(t, ctx, pool, tx, windowAttributor(), urls)
}

// markLinks is an issue write's change of the links urls as a process whose Attributor is a
// leaves it, the links themselves aside: the merge window's reads owed in a transaction of its
// own, then the head rows left unread after its commit.
func markLinks(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor, urls ...string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	commitLinkChange(t, ctx, pool, tx, a, urls)
}

// commitLinkChange owes on tx, last, the merge window's reads the change of the links urls owes
// (Attributor.QueueLinkedReads), commits tx, and then leaves the pull requests' head rows unread
// (Attributor.LeaveLinkedHeadsUnread), as api's writeIssue does.
func commitLinkChange(t *testing.T, ctx context.Context, pool *store.Pool, tx pgx.Tx, a *Attributor, urls []string) {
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
	if err := a.LeaveLinkedHeadsUnread(ctx, pool, urls); err != nil {
		t.Fatalf("leave the linked heads unread: %v", err)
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
	setIssuePriority(t, ctx, r.pool, "LINK-1", 1)
	setIssuePriority(t, ctx, r.pool, "LINK-2", 2)
	setIssuePriority(t, ctx, r.pool, "LINK-3", 3)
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
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Not judged: the Dispatch issue of #40"; got != want {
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

// headIssue is a head row's issue and whether a read has decided it, as one line.
func headIssue(row storedHead) string {
	issue, read := "no issue", "unread"
	if row.IssueKey != nil {
		issue = *row.IssueKey
	}
	if row.CheckedAt != nil {
		read = "read"
	}
	return issue + ", " + read
}

// A link's change wakes the merge window's refresh from the transaction that owes the read, so the
// wake arrives only once the read is owed: one wake for the window's repository when one of the
// pull requests it names is open in it, and none for a merged row or a repository the window does
// not run for. A second link change of a row already unread wakes the refresh again, since a read
// in flight may have judged the row before it.
//
// Negative control: a mark that wakes nothing fails the first wait, at the shared wait's give-up.
// A mark that wakes nothing is shown so by a marker notified after it committed, which the listener
// then receives first (notifiedBeforeMarker).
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

// linkTestPull is GitHub's answer to the REST read of open pull request acme/widgets#number,
// titled title, from a branch of acme/widgets.
func linkTestPull(number int, title string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "body": "", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"state": "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": fmt.Sprintf("branch-%d", number), "sha": fmt.Sprintf("head-%d", number), "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main"},
	}
}

// windowRESTReads is how many REST reads of each pull request the window test's fake GitHub has
// answered, keyed by "owner/repo#number".
func windowRESTReads(fake *windowTestGitHub) map[string]int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return maps.Clone(fake.restRead)
}

// The window reads a head row a link changed, through the App, once, and no other: not #7 and
// #19, which are unread but no link asked for their read, #19 numbered below #20; not #21, which a
// read has decided; and not acme/gadgets#22, of a repository the window does not read. The
// delivery reconcile reads those. A second mark of #20 before its read asks for no second read. A
// read GitHub refuses leaves #20 with the issue of its last read and its read owed, and a second
// refresh at once does not ask GitHub again: a refused read waits, and is no busy retry. The
// window's complete pass reads it again and applies the link.
//
// Negative control: a window that reads every unread head row reads #7 and #19 at its first
// complete pass; one that reads none leaves #20 unread, with no read of it; one that offers a
// refused read to the next refresh reads #20 twice before the complete pass.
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

// A head write that stamps the row read between a link and the window's read of it leaves that
// read owed. Here the writer is UpsertPullRequestHead with the issue an attribution from before
// the link reached, LINK-1, as an event's write whose attribution ran before the link committed
// stores it: the link asked the window for a read, and no stamp of the row answers that.
//
// Negative control: a window that reads only the rows no read has stamped reads nothing once the
// write stamps #20, which keeps LINK-1.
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

// A link that changes while the window's read of the pull request runs, after that read's
// attribution read the links and before its write, leaves the read owed: the older read cannot
// answer the newer link. The read writes LINK-2, the issue its attribution reached, and leaves the
// row unread; the next refresh reads #20 again and applies LINK-3, and the one after reads nothing.
//
// Negative control: a read that answers every link marked before it ended leaves #20 LINK-2, read.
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

	tracer := &pauseAfterQuery{sql: r.attributor.candidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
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
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-2, unread" {
		t.Fatalf("#20 after a read LINK-3's link overtook = %s, want LINK-2, unread", got)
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

// pauseAfterQuery pauses after the first matching SQL statement answers, whether it was sent
// alone or in a batch. Closing release lets the caller continue.
type pauseAfterQuery struct {
	sql     string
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
	p.once.Do(func() {
		close(p.paused)
		<-p.release
	})
}

// The event has read the title's P3 issue when it pauses. A link then gives the pull request a
// P1 issue, and the window completes that link's targeted read before the event writes its row.
// Both copies have the same GitHub updated_at: a Dispatch link does not change GitHub's clock.
// The completed link attribution must survive, and the conflicting P2 must get no new success
// from the event's old P3 attribution. No later GitHub event or periodic pass repairs this case.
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
			for key, priority := range map[string]int{"LINK-1": 1, "LINK-2": 2, "LINK-3": 3} {
				setIssuePriority(t, ctx, pool, key, priority)
			}
			seedReadyPull(t, ctx, pool, 20, "LINK-3")
			seedReadyPull(t, ctx, pool, 30, "LINK-2")
			const updated = "2026-03-01T00:00:00Z"
			payload := map[string]string{
				"kind": "pr", "action": "edited", "repo": "acme/widgets", "number": "20",
				"title": "LINK-3: the work", "body": "", "head_ref": "branch-20",
				"head_repo": "acme/widgets", "head_sha": "head-20", "base_ref": "main",
				"state": "open", "merged": "false", "url": "https://github.com/acme/widgets/pull/20",
				"updated_at": updated,
			}
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, payload["title"])
			fake.rest[20]["updated_at"] = updated
			fake.mu.Unlock()
			requireVerdicts(t, "the title's P3 attribution before the link", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": "failure Held by #30", "head-30": windowFree(30)})

			tracer := &pauseAfterQuery{sql: r.attributor.candidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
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
			requireVerdicts(t, "the link's P1 attribution before the older event resumes", windowVerdicts(t, ctx, pool),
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
				t.Errorf("the conflicting P2 got a new success from the older event's P3 attribution: %s", got)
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

	// The results route can finish its GitHub read before the newer link is written.
	pulls, err := r.attributor.ReadCommitPulls(ctx, pool, r.github, repo, "head-20", time.Now())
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

// The final attribution check must read after the event acquires the head row's lock, not
// before it waits for that lock. The link commits while the event waits, without touching the
// locked head row (the API can die before its post-commit mark). The event must leave its
// overtaken attribution unread, keep a read owed, and never end the newer link generation.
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
		_, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "edited", "repo": "acme/widgets", "number": "20",
			"title": "LINK-3: the work", "body": "", "head_ref": "branch-20",
			"head_repo": "acme/widgets", "head_sha": "head-20", "base_ref": "main",
			"state": "open", "merged": "false", "url": "https://github.com/acme/widgets/pull/20",
			"updated_at": "2026-03-01T00:00:00Z",
		}, 20)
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

// A link that changes while a read of the pull request runs, after its attribution read the links
// and before its write, leaves the row unread once the write is in: the write keeps the issue its
// attribution reached, LINK-2, and the next read applies LINK-3's link. The mark of the second
// link found the row unread already, so without the read's own check after its write the row would
// stay credited to LINK-2, read, until the pull request's next event.
//
// Negative control: a read that stamps what its attribution reached leaves #40 LINK-2, read.
func TestALinkChangeDuringAHeadReadLeavesTheRowForAnotherRead(t *testing.T) {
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
			"number": 40, "title": "LINK-1: the work", "body": "", "html_url": url,
			"state": "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
			"head": map[string]any{"ref": "branch-40", "sha": "head-40", "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/40/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	attributor := unrenamed()
	linkPull(t, ctx, pool, "LINK-2", url)

	tracer := &pauseAfterQuery{sql: attributor.candidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(tracer.release) })
	t.Cleanup(release)
	traced := storetest.Traced(t, pool, tracer, nil)
	done := make(chan error, 1)
	go func() {
		done <- attributor.RefreshPullRequestHead(ctx, traced, client, nil, "acme/widgets", 40, time.Now())
	}()
	testwait.Receive(t, "the read's attribution of #40", tracer.paused)
	linkPull(t, ctx, pool, "LINK-3", url)
	release()
	if err := testwait.Receive(t, "the read of #40", done); err != nil {
		t.Fatalf("the read of #40: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 40)); got != "LINK-2, unread" {
		t.Fatalf("#40 after a read LINK-3's link overtook = %s, want LINK-2, unread: the next read applies LINK-3", got)
	}
	if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, "acme/widgets", 40, time.Now()); err != nil {
		t.Fatalf("the next read of #40: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 40)); got != "LINK-3, read" {
		t.Fatalf("#40 after the next read = %s, want LINK-3, read", got)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times for #40, want 2", got)
	}
}

// seedSeenIssues writes project SEEN, which has no default repository, and its issues SEEN-1 to
// SEEN-<count>, none of which names a repository: seenViewer reads each of them, and no repository
// by the repository rule.
func seedSeenIssues(t *testing.T, ctx context.Context, pool *store.Pool, count int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('SEEN', 'Seen', 'alice') on conflict do nothing`); err != nil {
		t.Fatalf("seed project SEEN: %v", err)
	}
	for number := 1; number <= count; number++ {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'SEEN', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
		`, fmt.Sprintf("SEEN-%d", number), number); err != nil {
			t.Fatalf("seed SEEN-%d: %v", number, err)
		}
	}
}

// seenViewer is a limited member whose list names SEEN alone: a request of hers reads SEEN's
// issues and a head row by the SEEN issue it names, and no repository by the repository rule,
// which passes a limited member only the repositories of the projects she sees.
var seenViewer = model.Viewer{Person: "lena@example.com", Restricted: true, Sees: []string{"SEEN"}}

// A results read's head write runs under its caller's viewer, on the request pool: the
// read-through's (Attributor.ReadThroughCommitPulls, UpsertPullRequestHead) and the refresh's
// (api's refreshMerge, Attributor.RefreshPullRequestHead, which checks the read again after its
// write, leaveUnreadIfOvertaken). Where the links overtook the read's attribution, the write leaves
// the row unread and owes the merge window a new read of the pull request (oweWindowReads): a row
// of pull_request_link_reads keyed by the repository in lower case, acme/widgets. Here GitHub
// spells the head Acme/Widgets and the row credits SEEN-1, as a row an earlier rule judged can, so
// seenViewer reads the head by its issue, acme/widgets by no rule, and the owed read's row by
// neither arm of the table's policy, since the rule of its pull request finds no head row of the
// lower-case spelling. The read credited SEEN-2 and its facts name no issue, so the check after
// the write tells them apart. The owed read is written as the owner, so the write owes it as with
// every project public.
func TestAnOvertakenAttributionOfARequestsHeadWriteOwesTheWindowItsRead(t *testing.T) {
	t.Parallel()
	const repo, number, url = "Acme/Widgets", 40, "https://github.com/Acme/Widgets/pull/40"
	facts := attributionFacts{Repo: repo, URL: url, Title: "the work", HeadRef: "branch-40"}
	for _, row := range []struct {
		name  string
		write func(ctx context.Context, request *store.Pool, a *Attributor, credited *string) error
	}{
		{"in_the_head_writes_transaction", func(ctx context.Context, request *store.Pool, a *Attributor, credited *string) error {
			read := time.Now()
			return UpsertPullRequestHead(ctx, request, nil, PullRequestHead{
				Repo: repo, Number: number, HeadSHA: "head-40", HeadRef: "branch-40", BaseRef: "main", State: "open",
				IssueKey: credited, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
				Title: *credited + ": the work", URL: url, CheckedAt: &read,
				attributionCheck: &headAttributionCheck{attributor: a, facts: facts, headRepo: repo},
			})
		}},
		{"after_the_reads_commit", func(ctx context.Context, request *store.Pool, a *Attributor, credited *string) error {
			return a.leaveUnreadIfOvertaken(ctx, request, &headRead{
				head:  PullRequestHead{Repo: repo, Number: number, IssueKey: credited, AttributionSource: string(sourceTitleBody)},
				facts: facts, headRepo: repo,
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			seedSeenIssues(t, ctx, pool, 2)
			seedReadHead(t, ctx, pool, repo, number, "open", "SEEN-1")
			request := storetest.Request(t, database)
			asLena := store.WithViewer(ctx, seenViewer)
			var byRepository, byPullRequest bool
			var heads int
			if err := request.Pool.QueryRow(asLena, `
				select dispatch_repo_visible('acme/widgets'), dispatch_pull_request_visible('acme/widgets', $2),
					(select count(*) from pull_request_heads where repo = $1 and number = $2)`, repo, number).Scan(&byRepository, &byPullRequest, &heads); err != nil {
				t.Fatal(err)
			}
			if byRepository || byPullRequest || heads != 1 {
				t.Fatalf("seenViewer passes acme/widgets by the repository rule (%t) or acme/widgets#%d by its pull request's rule (%t), or reads the head of %s#%d %d times (want 1), so her write proves nothing",
					byRepository, number, byPullRequest, repo, number, heads)
			}
			credited := "SEEN-2"
			if err := row.write(asLena, request.Pool, windowAttributor(), &credited); err != nil {
				t.Fatalf("seenViewer's write of %s#%d: %v; want no refusal of the read it owes the window", repo, number, err)
			}
			if got := headIssue(readHead(t, ctx, pool, repo, number)); got != "SEEN-1, unread" {
				t.Fatalf("%s#%d after a write whose attribution the links overtook = %s, want SEEN-1, unread", repo, number, got)
			}
			if !linkReadOwed(t, ctx, pool, repo, number) {
				t.Fatalf("the write whose attribution the links overtook owes the merge window no read of %s#%d, where with every project public it owes one", repo, number)
			}
		})
	}
}

// linkReadOwed is whether the merge window owes repo#number the read an issue link asked for
// (pull_request_link_reads).
func linkReadOwed(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) bool {
	t.Helper()
	var owed bool
	if err := pool.QueryRow(ctx, `
		select exists (select from pull_request_link_reads where repo = lower($1) and number = $2)`, repo, number).Scan(&owed); err != nil {
		t.Fatalf("read whether %s#%d owes a link read: %v", repo, number, err)
	}
	return owed
}

// seedWindowRepository records the window's last complete read of acme/widgets as just now, at
// main's head "base", with ci-ok required.
func seedWindowRepository(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{ci-ok}', now())`); err != nil {
		t.Fatal(err)
	}
}

// setIssuePriority gives issue key priority.
func setIssuePriority(t *testing.T, ctx context.Context, pool *store.Pool, key string, priority int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update issues set priority = $2 where key = $1`, key, priority); err != nil {
		t.Fatalf("give %s priority %d: %v", key, priority, err)
	}
}

// seedReadyPull writes acme/widgets#number as a ready pull request of the window: open at
// head-<number> on main, read and credited to issue by its title, alice's approval at that head as
// a writers-only read returns one, and a settlement of its checks there in which each check the
// window's repository requires passed (recordGreenSettlement).
func seedReadyPull(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
	t.Helper()
	head := fmt.Sprintf("head-%d", number)
	seedReadHead(t, ctx, pool, "acme/widgets", number, "open", issue)
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number), "head_sha": head, "base_ref": "main", "draft": "false"})
	seedWriterApproval(t, ctx, pool, number, "alice", head)
	recordGreenSettlement(t, ctx, pool, number, head)
}

// windowSnapshotNow is the moment a test hands LoadWindowSnapshot: the database's clock, which
// stamps the repository's last complete read (merge_window_repositories.read_at,
// seedWindowRepository and the pass's windowClock), so the snapshot's bound on that read's age
// (mergewindow.GitHubReadBound) compares two readings of one clock, never the process's clock
// against the database's.
func windowSnapshotNow(t testing.TB, ctx context.Context, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// windowVerdicts is each head of acme/widgets as the merge window judges it now, from the snapshot
// the evaluator loads (Attributor.LoadWindowSnapshot) through the Attributor of a process with no
// rename pairs, at the database's clock (windowSnapshotNow), with every conflict question answered
// a conflict: its conclusion and its title.
func windowVerdicts(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	return windowVerdictsBy(t, ctx, pool, windowAttributor())
}

// windowVerdictsBy is windowVerdicts from the snapshot a loads.
func windowVerdictsBy(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor) map[string]string {
	t.Helper()
	s, err := a.LoadWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	// These attribution fixtures have no Git graph. Supply their independent head proofs
	// explicitly; the evaluator/real-worker approval tests establish those proofs in production.
	for i := range s.PullRequests {
		for j := range s.PullRequests[i].Approvals {
			approval := &s.PullRequests[i].Approvals[j]
			approval.Proof = mergewindow.Readiness{Ready: approval.Commit == s.PullRequests[i].Head}
		}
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

// requireVerdicts fails the test unless got is want.
func requireVerdicts(t *testing.T, step string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the window judges %v, want %v", step, got, want)
	}
}

// windowFree is the conclusion and title of a merge-window pass of pull request n.
func windowFree(n int) string {
	return fmt.Sprintf("success No ready pull request of higher delivery rank conflicts with #%d", n)
}

// A read the window owes for a link that a later link change overtook stores the issue its
// attribution reached, which is no longer the issue of the links, and leaves the read owed
// (TestALinkThatOvertakesTheWindowsReadIsReadAgain). Until a read answers the links as they stand,
// the window takes Q's rank as not read: no head gets a new success from the stored issue,
// whether it ranks Q lower or higher than Q's links do, and each head Q's rank decides is Not
// judged. Once the next read applies the links, the verdicts are those of the links again.
//
// Q (#20) and P (#30, LINK-2 at P2) are ready, and their changes conflict. Q's links change from
// its stored issue to the other, and back while the window's read of Q waits after its
// attribution (pauseAfterQuery), so the read stores the issue Q's links no longer name.
//
// Negative control: a window that takes the stored issue as read while a link's read is owed
// gives P a new success when the stale issue is P3, and Q one when it is P1.
func TestAStaleRankFromAnOvertakenReadGivesNoNewSuccess(t *testing.T) {
	t.Parallel()
	const (
		q, p    = "head-20", "head-30"
		qURL    = "https://github.com/acme/widgets/pull/20"
		pending = "failure Not judged: the Dispatch issue of #20"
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
			for key, priority := range map[string]int{"LINK-1": 1, "LINK-2": 2, "LINK-3": 3} {
				setIssuePriority(t, ctx, pool, key, priority)
			}
			seedReadyPull(t, ctx, pool, 20, row.stored)
			seedReadyPull(t, ctx, pool, 30, "LINK-2")
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, "the work")
			fake.mu.Unlock()
			requireVerdicts(t, "before the links", windowVerdicts(t, ctx, pool), row.before)

			linkPull(t, ctx, pool, row.overtaken, qURL)
			tracer := &pauseAfterQuery{sql: r.attributor.candidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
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
				windowVerdicts(t, ctx, pool), map[string]string{q: pending, p: pending})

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
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != 2 {
				t.Fatalf("the refreshes read #20 over REST %d times, want 2", got)
			}
		})
	}
}

// A queued pull request keeps its verdict while a link's read of it is owed, and holds a
// conflicting pull request whatever its rank: queued work lands. Once it leaves the queue, the
// conflicting pull request is Not judged until the read, since the rank that would decide the hold
// is not read.
//
// Negative control: a window that takes the stored issue as read while the link's read is owed
// keeps #30 held by #20 after #20 leaves the queue, at the rank #20's links no longer give it.
func TestAQueuedPullRequestKeepsItsVerdictWhileItsLinkReadIsOwed(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	for key, priority := range map[string]int{"LINK-1": 1, "LINK-2": 2, "LINK-3": 3} {
		setIssuePriority(t, ctx, r.pool, key, priority)
	}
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
		map[string]string{"head-20": "failure Not judged: the Dispatch issue of #20", "head-30": "failure Not judged: the Dispatch issue of #20"})
}

// The window's evaluator judges a head's rank from whether a link's read is owed, so it is woken
// when the read becomes owed, by the link's mark, and when the read ends, by the statement that
// ends it, also where the read answers the issue the row already held and no other write tells the
// evaluator anything changed. A refused read ends nothing and wakes nothing.
//
// Negative control: a mark or an end of the read that notifies only the refresh leaves the
// evaluator unwoken.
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
	// wakes is how often the evaluator was woken since the last count: what the listener receives
	// before a marker notified after the test's writes committed (notificationsBeforeMarker).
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
	// The refused read's wait has passed.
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

// One issue write can change more links than one refresh reads (windowHeadReads). Its one wake
// still has every read it owes made before the window's next complete pass: a refresh that leaves
// reads it was owed when it began and did not attempt asks for another, a windowWakeGap later, and
// each pull request is read once. Run's woken loop, woken by a hub on MergeWindowRefreshChannel,
// runs on the reconcile's fake clock (startWokenWindowRun), which takes the hub's own wake after
// its LISTEN before Run starts and returns once the loop waits for the next period with no wake
// owed: so the links' notification is the only cause of the loop's first gap, and the first
// refresh's own request the only possible cause of its second. The row moves the fake to each gap
// the loop waits before a refresh a wake asks for, and never as far as the next period's pass.
//
// Negative control: a refresh that asks for no other leaves the read past the bound to the
// periodic pass, five minutes later, and the wait for the loop's second gap fails naming it.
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
	// The links' one wake: the loop's gap, then a refresh that reads windowHeadReads of them and
	// asks for another; the loop's next gap, then the refresh that reads the last.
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

// windowRepositoryRead is whether the window has recorded a complete read of repo
// (merge_window_repositories).
func windowRepositoryRead(t *testing.T, ctx context.Context, pool *store.Pool, repo string) bool {
	t.Helper()
	var read bool
	if err := pool.QueryRow(ctx, `select exists (select from merge_window_repositories where repo = $1)`, repo).Scan(&read); err != nil {
		t.Fatal(err)
	}
	return read
}

// A link changed in a repository the window runs for owes the window its read before the window's
// first complete read of that repository has succeeded: the window's runs, not its record of a
// read, say which repositories a link owes. The mark wakes the refresh. The first complete pass
// then reads the linked pull request once, applies the link and ends the read, and reads no other
// unread head row.
//
// Negative control: a mark that owes a read only to a repository the window has recorded a read
// of owes nothing here, and the first complete pass leaves #20 with LINK-1, unread, for the
// delivery reconcile.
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

// A link owes the window nothing in a repository the window does not run for, though the window
// read it before (merge_window_repositories keeps a row for good), and nothing in any repository
// of a process whose window is off: no mark, no wake of the refresh or of the evaluator. The head
// row is left unread for the delivery reconcile, as without the window.
//
// Negative control: a mark that owes a read to every repository the window has recorded a read of
// marks acme/gadgets#22, and, with the window off, acme/widgets#20.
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
		{"a process whose window is off", unrenamed(), "acme/widgets", 20},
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

// A read of a pull request that a link owes the window, and that GitHub answers with nothing to
// attribute, is no answer to the link: a 403 that is no rate limit (the installation may not read
// the pull request), no installation for the repository, and a 404 for the pull request each leave
// the delivery reconcile's head row stamped as it was, and leave the window's read owed, put
// ahead as a refused read is, so a second refresh at once asks GitHub nothing more. Until a read
// attributes the pull request, the window takes its rank as not read: Q (#20), whose stored issue
// is P1 and whose link is now a P3 issue's, and P (#30, P2), whose change conflicts with Q's, are
// each Not judged, and neither gets a new success. Once GitHub answers again and the read's wait
// has passed, a refresh reads Q once more, applies the link, and the verdicts follow it: Q held by
// P, P free.
//
// Negative control: a read that ends the link's read on any answer GitHub gives, as one that took
// the stamp for a read does, owes the window nothing after the refusal, and the step that wants
// the read owed fails.
func TestAStampOnlyAnswerLeavesTheLinkReadOwed(t *testing.T) {
	t.Parallel()
	const (
		q, p    = "head-20", "head-30"
		pending = "failure Not judged: the Dispatch issue of #20"
	)
	for _, row := range []struct {
		name    string
		refuse  func(*windowTestGitHub)
		restore func(*windowTestGitHub)
		reads   int  // the REST reads of #20 that the refused refreshes make
		noToken bool // no installation token is minted while GitHub refuses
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
			// The window's last complete read of acme/widgets, as the window's records hold it, with
			// no read of GitHub: the reconcile's client asks GitHub for nothing before the refreshes
			// below, so the installation lookup the "no installation" row answers 404 is the first.
			seedWindowRepository(t, ctx, r.pool)
			seedLinkIssues(t, ctx, r.pool, 3)
			for key, priority := range map[string]int{"LINK-1": 1, "LINK-2": 2, "LINK-3": 3} {
				setIssuePriority(t, ctx, r.pool, key, priority)
			}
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
			requireVerdicts(t, "while GitHub answers the read of #20 with "+row.name, windowVerdicts(t, ctx, r.pool), map[string]string{q: pending, p: pending})

			fake.mu.Lock()
			row.restore(fake)
			fake.mu.Unlock()
			// The refused read's wait has passed.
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

	const want = "failure Not judged: the Dispatch issue of #20"
	if got := windowVerdicts(t, ctx, r.pool)["head-30"]; got != want {
		t.Fatalf("before any read of #20: %q, want %q", got, want)
	}
	if err := r.attributor.RefreshPullRequestHead(ctx, r.pool, r.github, r.broker, "acme/widgets", 20, time.Now()); err != nil {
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
	setIssuePriority(t, ctx, r.pool, "LINK-1", 3)
	setIssuePriority(t, ctx, r.pool, "LINK-2", 2)
	setIssuePriority(t, ctx, r.pool, "LINK-3", 1)
	seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
	fake.rest[20] = linkTestPull(20, "the work")
	var refused atomic.Bool
	var commitReads atomic.Int32
	fake.app.handle("GET /repos/acme/widgets/pulls/20/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		if refused.Load() {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]string{"message": "Resource not accessible by integration"})
			return
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]string{"message": "LINK-3: the work"}}})
	})
	refresh := func() {
		t.Helper()
		if err := r.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	linkPull(t, ctx, r.pool, "LINK-1", url)
	refresh()
	requireVerdicts(t, "with #20 linked to P3", windowVerdicts(t, ctx, r.pool), map[string]string{q: "failure Held by #30", p: windowFree(30)})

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
	refresh()
	if reads := commitReads.Load(); reads != 1 {
		t.Fatalf("#20's commit messages were requested %d times, want 1", reads)
	}
	const pending = "failure Not judged: the Dispatch issue of #20"
	requireVerdicts(t, "when the only remaining attribution read is refused", windowVerdicts(t, ctx, r.pool), map[string]string{q: pending, p: pending})

	refused.Store(false)
	if _, err := r.pool.Exec(ctx, `update pull_request_link_reads set due_at = now() - interval '1 second' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	refresh()
	requireVerdicts(t, "when #20's commit names the P1 issue", windowVerdicts(t, ctx, r.pool), map[string]string{q: windowFree(20), p: "failure Held by #20"})
}
