package delivery

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowTestPullAt is GitHub's answer to the window's read of open pull request #number on base
// at head, approved there by alice: windowTestPull's pull request at the head a push moved it to,
// which no event reached.
func windowTestPullAt(number int, base, head string) map[string]any {
	pull := windowTestPull(number, base)
	pull["headRefOid"] = head
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
		map[string]any{"databaseId": number, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z",
			"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": head}},
	}}
	return pull
}

// windowRESTPullAt is GitHub's answer to the REST read of acme/widgets#number that a repair of
// its head row makes (Attributor.RefreshPullRequestHead): linkTestPull's open pull request,
// titled title, at the head and base GitHub holds now.
func windowRESTPullAt(number int, title, base, head string) map[string]any {
	pull := linkTestPull(number, title)
	pull["head"] = map[string]any{"ref": fmt.Sprintf("branch-%d", number), "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}}
	pull["base"] = map[string]any{"ref": base}
	return pull
}

// seedWindowSubject writes acme/widgets#number at head on base, with a read head row, window
// facts at that head, alice's approval and a checks settlement there in which each check the
// window's repository requires passed (recordGreenSettlement). With an issue it credits the pull
// request to that issue by title. A test can then move GitHub past the row as a lost event would.
func seedWindowSubject(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue, base, head string) {
	t.Helper()
	read := time.Now()
	row := PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: base,
		State: "open", IssueKey: &issue, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		Title: issue + ": the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), CheckedAt: &read,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
		t.Fatalf("seed the head row of #%d: %v", number, err)
	}
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number),
		"head_sha": head, "base_ref": base, "draft": "false"})
	seedWriterApproval(t, ctx, pool, number, "alice", head)
	recordGreenSettlement(t, ctx, pool, number, head)
}

// seedRankedWindowPair seeds the window of two ready pull requests whose changes conflict: high,
// of LINK-1, and low, of LINK-2, below it on the board, which the window holds behind it.
// Both are read at head-<number>, high on base and low on main, as their last event left them.
func seedRankedWindowPair(t *testing.T, ctx context.Context, pool *store.Pool, high, low int, base string) {
	t.Helper()
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 2)
	seedWindowSubject(t, ctx, pool, high, "LINK-1", base, fmt.Sprintf("head-%d", high))
	seedWindowSubject(t, ctx, pool, low, "LINK-2", "main", fmt.Sprintf("head-%d", low))
}

// A push no event reached: GitHub holds #40 at head-40b, and the pass reads that head, the
// approval there and the checks there into the window's facts, but #40's head row stands at
// head-40, which no write of those facts moves (writePull). ReadWindow starts from the head row,
// so the window judges #40 at a head it no longer has: its state is unread (FactsHead is not
// Head, ApprovalReadiness), it holds nothing, and #41, which conflicts with it and ranks below
// it, is judged on nothing. No later pass repairs that by itself, since the row is open and read
// (ListStalePullRequestHeads passes over it) and the facts agree with GitHub already.
//
// The pass repairs the row from a read of the pull request through the App, as the delivery
// reconcile writes one (Attributor.RefreshPullRequestHead), so the window judges #40 at the head
// GitHub holds, at the rank that read gives it, and holds #41 again. It reads over REST the head
// it found stale and no other: #41, whose row agrees with the read, costs no read of GitHub.
func TestAPushNoEventReachedRepairsTheHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-40b": windowFree(40), "head-41": "failure Held by #40"})
	if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#40": 1}; !maps.Equal(got, want) {
		t.Fatalf("the pass read %v over REST, want %v: the head it found stale and no other", got, want)
	}
}

// A newly discovered head's unread commit attribution cannot free a conflicting pull request.
func TestAnIncompleteHeadRepairDoesNotFreeTheWindow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
			mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "LINK-1: the work"}}})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		mustEncode(t, w, map[string]any{"message": "commit messages unavailable"})
	})

	// GitHub answers each try of #40's commit messages 502, so the read asks again after a wait
	// on the reconcile's clock, githubPageRetryWait times the try just made (githubPageBackoff),
	// until its last try.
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
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Not judged: the Dispatch issue of #40"; got != want {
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
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Held by #40"; got != want {
		t.Fatalf("#41 after #40's attribution was read: %q, want %q", got, want)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 2 {
		t.Fatalf("the two passes and one refresh read #40 %d times, want twice", got)
	}
}

func TestAHeadRepairWakesTheWindowAfterItsNewHeadIsReadable(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 40, 41, "main")
	recordWindowApproval(t, r, "bob", 40, 70)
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
	go func() { done <- r.Refresh(ctx) }()
	testwait.Receive(t, "GitHub REST repair after the partial window write", entered)
	if got := windowFactsOf(t, r, 40); got.Head.HeadSHA != "head-40" {
		t.Fatalf("the window at its first wake reads head %s, want the old head-40", got.Head.HeadSHA)
	}
	// The marker's barrier: every notification the window's first write made comes before it, so
	// what conn receives after it the repair notified.
	notificationsBeforeMarker(t, ctx, r.pool, conn, mergewindow.MergeWindowChannel)
	resume()
	if err := testwait.Receive(t, "completed refresh", done); err != nil {
		t.Fatal(err)
	}
	if got := windowFactsOf(t, r, 40); got.Head.HeadSHA != "head-40b" {
		t.Fatalf("the window after the repair reads head %s, want head-40b", got.Head.HeadSHA)
	}
	nextNotification(t, conn, "the window's wake once its repair made the new head readable")
}

// A retarget no event reached, at the same head: GitHub holds #42 on main, and the pass reads
// that base into the window's facts, while #42's head row stands on release. ReadWindow reads the
// base from the head row, so the window cannot place #42's stack (its facts' stack_base is not
// the row's base_ref, windowPullRequest) and judges neither #42 nor #43 below it. The repaired
// row puts #42 on main, where the read found it, and the window holds #43 by #42 again.
func TestARetargetNoEventReachedRepairsTheHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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

// An open head row the read agrees with costs the window no read of GitHub: the pass reads #7's
// head, head branch and base in the same GraphQL fields as its reviews (windowPullSelection), and
// asks GitHub for nothing more while they are the row's.
//
// The control is the same pass once GitHub has moved #7's head with no event: it then reads #7
// over REST once, and once only, since the repaired row agrees with the next pass's read.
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

// A repair GitHub does not answer leaves the row as it stands and the window says so, rather than
// judging #44 at a head nothing read whole: its facts are at head-44b and its row at head-44, so
// its state is unread, #44 is Not judged on it, posting no success from a state nothing read, and
// #45 below it is Not judged. A repair GitHub answers at a third head leaves the row and the facts
// apart in the same way, and the window says so too: a repaired row is no licence to mix one
// read's head with another's facts.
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
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
			requireVerdicts(t, "after a repair "+row.name, windowVerdicts(t, ctx, r.pool),
				map[string]string{row.head: "failure Not judged: the state of #44 at " + row.head[:7], "head-45": "failure Not judged: the state of #44 at " + row.head[:7]})
			if got := windowRESTReads(fake)["acme/widgets#44"]; got != 1 {
				t.Fatalf("the pass read #44 over REST %d times, want once: a read GitHub did not answer is no busy retry", got)
			}
		})
	}
}

// A stale head row of a pull request whose issue link owes the window a read is read once in the
// pass, by that owed read (readLinkedHeads), which writes the row from the same read of the App:
// a repair of its own would be a second read of GitHub for one row in one pass, and the window
// takes the pull request's rank as not read until the owed read answers anyway
// (WindowPullRequest.LinkReadOwed), so a repair before it could not have given a verdict either.
func TestAStaleHeadAnIssueLinkOwesIsReadOnce(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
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
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool), map[string]string{"head-46b": windowFree(46)})
}

// A read an event fenced off repairs no head row: #47's direct read answers head-47, the head
// GitHub held when the read began, while a push to head-47b reaches #47's facts and its head row
// during it. The read writes no fact (writePull), and it reads nothing of GitHub for the row
// either: its answer is older than the event, so a repair from it would read GitHub to write back
// a head the event has already moved past.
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

// windowSelection is the numbers of the pull requests ReadWindow answers for acme/widgets: the
// subjects and every layer their chains step onto.
func windowSelection(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	numbers := make([]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		numbers[i] = p.Head.Number
	}
	return numbers
}

// seedStackedLayers is a window whose #51 is stacked on #50's branch, in GitHub stack 3 of trunk
// main, both ready and read by a complete pass, which passes both. It answers the reconcile, its
// fake GitHub, and GitHub's answer for #51, which GitHub keeps giving while #51 is not retargeted.
func seedStackedLayers(t *testing.T) (*WindowReconcile, *windowTestGitHub, map[string]any) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 50, "LINK-1", "main", "head-50")
	seedWindowSubject(t, ctx, r.pool, 51, "LINK-2", "branch-50", "head-51")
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

// A lower layer that closed or merged with no event: #51 is stacked on #50's branch, in GitHub
// stack 3 of trunk main, and both are ready, so the window passes both. #50 then merges (or
// closes), and neither its close event nor a retarget of #51 reaches Dispatch: GitHub still
// answers #51 on branch-50, and #50's head row stays open. The pass reads #50 directly, as a
// retained approval (readRetained), and GitHub answers it MERGED (or CLOSED): that read drops
// #50's reviews, but leaves its head row open, and ReadWindow walks #51's chain onto every open
// head row whose branch is #51's base. So the window still lands #51 through #50, a layer that
// can land nothing, and passes #51: a success from a chain that reaches no open pull request,
// which the window answers Not judged (a broken chain, mergewindow.window.walk) once the row says
// what GitHub said.
//
// The pass repairs the row from a read of the pull request through the App
// (Attributor.RefreshPullRequestHead), which stores GitHub's state and its own attribution. It
// makes that read once, and only where its own read found the pull request no longer open over an
// open row: a read of #50 that an issue link already owes makes it instead (readLinkedHeads), and
// a read a close event fenced off makes none, since the event wrote the row. A second pass reads
// nothing more: the row is closed, so #50 leaves the retained set.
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
			// Each pass reports the verdicts, the selection, the row and the reads together, so a
			// failure shows the window's judgement beside the row that caused it.
			for pass := range 2 {
				step := fmt.Sprintf("pass %d after #50 closed", pass+1)
				if err := r.Pass(ctx); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				want := map[string]string{"head-51": "failure Not judged: the stack of #51"}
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

// A lower layer GitHub answers closed whose repair GitHub does not settle: the window's read of
// #50 answers MERGED, but the read of the pull request through the App that would close its head
// row is refused (a 403 that is no rate limit), finds no pull request (404), fails (500), or
// answers it open. The row stays open: the window makes no canonical write from its GraphQL
// state, which carries neither the merge nor the attribution. The read drops #50's reviews, so no
// later pass reads #50 again, and nothing mends the chain: #51 passes on a layer GitHub says is
// closed.
//
// The window keeps its own read instead: #50's facts hold the head GitHub answered it merged at,
// and no chain steps onto a pull request so read. So #51 is Not judged at every pass, as it is
// once the row is closed, with one read of #50 over REST and no retry: the window asks GitHub
// nothing more of a pull request it holds no approval or queue place of. The record ends only on
// an event that says open and is newer than the newest event or read applied. Four events keep
// it: a late open event older than the read, a newer closed event, an open event tied with that
// closed event, and an open event with no time to order it by.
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
			// Each step reports the verdicts, the selection, the row and the reads together, so a
			// failure shows the window's judgement beside the row that caused it.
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
			unjudged := map[string]string{"head-51": "failure Not judged: the stack of #51"}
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
			judge("after an event newer than the read that says #50 is open again", map[string]string{"head-51": windowFree(51)}, []int{50, 51})
		})
	}
}

// testWindowHeadRepairReasons is c-named-cause's rows of a repair of #44's head row that GitHub
// refuses on every pass while the head row and the facts hold different heads. The state keeps
// the refusal's reason in every version of the facts row a later pass commits, so a reader
// between that pass's writes, the evaluator its writes wake, never sees the state without it. And
// a pass that leaves the repair to the read an issue link owes the row, which GitHub refuses too,
// keeps the reason the last repair gave. GitHub's text in the reason is kept with each lone
// carriage return a line feed, and the window judges #44 on the reason as kept. A reason stored
// with GitHub's lone carriage return is the same failure's reason but not the text kept for it:
// the next refusal writes the line feed once, and that write is the one change of what the
// evaluator loads. A reason stored with the line feed is that text, and the next refusal writes
// no mark.
func testWindowHeadRepairReasons(t *testing.T) {
	const refused = "the read of its head row failed: fetch acme/widgets PR #44: the GitHub App cannot read the repository: acme/widgets: status 403: {\"message\":\"Resource not accessible by integration\"}\n"
	start := func(t *testing.T, refuse func(*windowTestGitHub)) *WindowReconcile {
		t.Helper()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedRankedWindowPair(t, t.Context(), r.pool, 44, 45, "main")
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
		refuse(fake)
		fake.mu.Unlock()
		return r
	}
	forbidden := func(fake *windowTestGitHub) { fake.restForbidden = true }
	// refusedWith has GitHub answer the REST read of #44 at status with body.
	refusedWith := func(status int, body string) func(*windowTestGitHub) {
		return func(fake *windowTestGitHub) {
			fake.app.handle("GET /repos/acme/widgets/pulls/44", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			})
		}
	}
	apart := func(t *testing.T, r *WindowReconcile, step string) {
		t.Helper()
		if pull := windowFactsOf(t, r, 44); pull.Head.HeadSHA != "head-44" || pull.Facts.HeadSHA != "head-44b" {
			t.Fatalf("%s: head row %s, facts %s; want the refused repair to leave head-44 and head-44b apart", step, pull.Head.HeadSHA, pull.Facts.HeadSHA)
		}
	}
	t.Run("a refused head repair's reason stands in each version of the facts a later pass commits", func(t *testing.T) {
		t.Parallel()
		r := start(t, forbidden)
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
			// The pass's own write keeps the reason; the same refusal again writes nothing more.
			t.Errorf("the second pass committed %d versions of #44's facts, want one: the same refusal wrote its mark again", n)
		}
	})
	t.Run("a refused head repair's reason stands while an issue link owes the row a read", func(t *testing.T) {
		t.Parallel()
		r := start(t, forbidden)
		ctx := t.Context()
		// A refused repair of a row with no issue owes the row the read of an issue link
		// (stampRefusedWindowHead), which the next pass makes in place of the repair.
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
	t.Run("a refused head repair's reason shows GitHub's text with line feeds", func(t *testing.T) {
		t.Parallel()
		refusals := map[int]string{
			http.StatusForbidden: "the GitHub App cannot read the repository: acme/widgets: ",
			http.StatusNotFound:  "pull request not found or gone: ",
			http.StatusGone:      "pull request not found or gone: ",
		}
		cut := strings.Repeat("a", 511)
		for _, row := range []struct {
			name   string
			status int
			body   string
			// stored is the body as the reason keeps it, where that is not the body itself.
			stored string
		}{
			{"403-interior", http.StatusForbidden, `{"message":"Resource not` + "\r" + `accessible"}`, `{"message":"Resource not` + "\n" + `accessible"}`},
			{"404-interior", http.StatusNotFound, `{"message":"Not` + "\r" + `Found"}`, `{"message":"Not` + "\n" + `Found"}`},
			{"410-interior", http.StatusGone, `{"message":"Gone` + "\r" + `away"}`, `{"message":"Gone` + "\n" + `away"}`},
			{"410-crlf-split-by-the-cut", http.StatusGone, cut + "\r\ntail", cut + "\n… (517 bytes)"},
			{"404-ordinary", http.StatusNotFound, `{"message":"Not Found"}`, ""},
			{"404-lf", http.StatusNotFound, "Not\nFound", ""},
			{"403-crlf", http.StatusForbidden, "Resource not\r\naccessible", ""},
			{"410-mixed", http.StatusGone, "Gone\nfor\r\ngood", ""},
			{"403-literal-backslash-r", http.StatusForbidden, `{"message":"Resource \r not accessible"}`, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := start(t, refusedWith(row.status, row.body))
				_ = r.Pass(t.Context())
				apart(t, r, "after the pass")
				want := fmt.Sprintf("the read of its head row failed: fetch acme/widgets PR #44: %sstatus %d: %s",
					refusals[row.status], row.status, cmp.Or(row.stored, row.body))
				if cause := storedUnreadCause(t, r, 44, mergewindow.UnreadState); cause == nil || *cause != want {
					t.Errorf("#44's state reason = %q, want %q", windowValue(cause), want)
				}
				requireJudgedOn(t, r, 44, "the state of #44", want)
			})
		}
	})

	// factsVersion is one transaction's last update of #44's facts: its state reason, and whether
	// the transaction woke the window.
	type factsVersion struct {
		cause string
		woke  bool
	}
	// recordVersions has each later update of #44's facts record its state reason, and notify the
	// window's channel as the update begins and as its transaction commits: the window's own wake
	// carries no payload, so only these markers tell the update's wake from another transaction's.
	recordVersions := func(t *testing.T, r *WindowReconcile) {
		t.Helper()
		notify := func(word string) string {
			return fmt.Sprintf(`perform pg_notify('%s', '%s ' || txid_current());`, mergewindow.MergeWindowChannel, word)
		}
		for _, statement := range []string{
			`create table facts_versions (seq bigserial, xid bigint, cause text)`,
			`create function facts_began() returns trigger language plpgsql as $$ begin ` + notify("began") + ` return new; end $$`,
			`create trigger facts_began before update on pull_request_window_facts
				for each row when (new.number = 44) execute function facts_began()`,
			`create function facts_version() returns trigger language plpgsql as $$
			begin
				insert into facts_versions (xid, cause) values (txid_current(), new.unread_causes->>'state');
				return null;
			end $$`,
			`create trigger facts_version after update on pull_request_window_facts
				for each row when (new.number = 44) execute function facts_version()`,
			`create function facts_committed() returns trigger language plpgsql as $$ begin ` + notify("committed") + ` return null; end $$`,
			`create constraint trigger facts_committed after update on pull_request_window_facts deferrable initially deferred
				for each row when (new.number = 44) execute function facts_committed()`,
		} {
			if _, err := r.pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	// passVersions runs a pass and answers each transaction of it that updated #44's facts, in the
	// order they began.
	passVersions := func(t *testing.T, r *WindowReconcile) []factsVersion {
		t.Helper()
		ctx := t.Context()
		var from int64
		if err := r.pool.QueryRow(ctx, `select coalesce(max(seq), 0) from facts_versions`).Scan(&from); err != nil {
			t.Fatal(err)
		}
		conn := listenConn(t, ctx, r.pool, mergewindow.MergeWindowChannel)
		_ = r.Pass(ctx)
		woke := map[string]bool{}
		open := ""
		for _, n := range notificationsBeforeMarker(t, ctx, r.pool, conn, mergewindow.MergeWindowChannel) {
			switch word, xid, _ := strings.Cut(n.Payload, " "); {
			case word == "began":
				open = xid
			case word == "committed":
				open = ""
			case n.Payload == "" && open != "":
				woke[open] = true
			}
		}
		rows, err := r.pool.Query(ctx, `
			select distinct on (xid) xid, coalesce(cause, '') from facts_versions where seq > $1 order by xid, seq desc`, from)
		if err != nil {
			t.Fatal(err)
		}
		var versions []factsVersion
		var xid int64
		var cause string
		if _, err := pgx.ForEachRow(rows, []any{&xid, &cause}, func() error {
			versions = append(versions, factsVersion{cause: cause, woke: woke[strconv.FormatInt(xid, 10)]})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	refusal := `{"message":"Resource not` + "\r" + `accessible"}`
	raw := "the read of its head row failed: fetch acme/widgets PR #44: the GitHub App cannot read the repository: acme/widgets: status 403: " + refusal
	kept := strings.ReplaceAll(raw, "\r", "\n")
	// A reason stored with GitHub's lone carriage return is written once with the line feed whether
	// GitHub's refusal still holds the lone carriage return or now holds the line feed: either way
	// the reason kept differs from the one stored.
	t.Run("a refused head repair's reason stored with a lone carriage return is written again with a line feed once", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct{ name, body string }{
			{"github-answers-the-lone-cr", refusal},
			{"github-answers-a-line-feed", strings.ReplaceAll(refusal, "\r", "\n")},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := start(t, refusedWith(http.StatusForbidden, row.body))
				_ = r.Pass(t.Context())
				apart(t, r, "after the first pass")
				storeWindowCause(t, r, 44, mergewindow.UnreadState, raw)
				recordVersions(t, r)
				before := windowSnapshotOf(t, r)
				versions := passVersions(t, r)
				var rewrites []factsVersion
				for _, v := range versions {
					if v.cause == kept {
						rewrites = append(rewrites, v)
					}
				}
				if len(rewrites) != 1 || versions[len(versions)-1] != rewrites[0] || !rewrites[0].woke {
					t.Errorf("the pass that met the refusal again committed #44's facts as %#v; want its last version alone to hold the reason with a line feed, waking the window", versions)
				}
				requireWindowInput(t, "after the pass that met the refusal again", before, windowSnapshotOf(t, r), 44, mergewindow.UnreadState, kept)
				requireJudgedOn(t, r, 44, "the state of #44", kept)
				before = windowSnapshotOf(t, r)
				if again := passVersions(t, r); len(again) != 1 || again[0].cause != kept {
					t.Errorf("the pass after it committed #44's facts as %#v; want its own write alone, keeping the reason with a line feed", again)
				}
				requireWindowInput(t, "after the pass after it", before, windowSnapshotOf(t, r), 44, "", "")
			})
		}
	})
	t.Run("a refused head repair's reason stored with a line feed is the reason of GitHub's lone carriage return", func(t *testing.T) {
		t.Parallel()
		r := start(t, refusedWith(http.StatusForbidden, refusal))
		_ = r.Pass(t.Context())
		apart(t, r, "after the first pass")
		storeWindowCause(t, r, 44, mergewindow.UnreadState, kept)
		recordVersions(t, r)
		before := windowSnapshotOf(t, r)
		if versions := passVersions(t, r); len(versions) != 1 || versions[0].cause != kept {
			t.Errorf("the pass that met the refusal again committed #44's facts as %#v; want its own write alone, keeping the reason with a line feed", versions)
		}
		requireWindowInput(t, "after the pass that met the refusal again", before, windowSnapshotOf(t, r), 44, "", "")
		requireJudgedOn(t, r, 44, "the state of #44", kept)
	})
}
