package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowGitHubReads struct{ lists, queues, direct int }

func windowGitHubReadsOf(fake *windowTestGitHub) windowGitHubReads {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return windowGitHubReads{lists: fake.listReads, queues: fake.queueReads, direct: fake.directReads}
}

// A repository's complete read happens at its cold start and then once an hour, never at each
// period, while GitHub's events keep the window's state: over the hour after Run's first attempt,
// which reads acme/widgets whole because no complete read of it is recorded, each period's repair
// pass reads no list of open pull requests and no pull request either, since none owes a repair,
// until the attempt an hour after the cold start, the slow reconcile, which reads it whole again
// (windowColdReadPeriods): so no event lost without a trace leaves a pull request's state wrong
// longer than an hour. The repair pass's one fixed read is the merge queue (which also answers the
// default branch and its head, the one repair of a lost push to the base and of a lost queue
// move): one a period. Today's Run reads the repository whole at its first attempt and at each of
// the twelve periods after it. The test logs every request the hour made of GitHub, the figure
// the pull request's body gives.
//
// Fails at the base: 13 list reads in the hour. Fails without the slow reconcile: 1.
func TestARepositorysFullReadsAnHourFallToTheRepairPassBound(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	run := startWindowRun(t, r, nil)
	hour := windowTestStart.Add(time.Hour)
	attempts := 1
	for {
		at := run.next(t, "the loop's wait for its next attempt")
		if at.After(hour) {
			break
		}
		run.clock.Set(at)
		attempts++
	}
	if attempts != 24 {
		t.Fatalf("Run made %d attempts in the hour, want 13 scheduled passes and 11 refreshes", attempts)
	}
	if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: 2, queues: 13}); got != want {
		t.Errorf("over the hour the window read %+v of GitHub, want %+v: the cold start's complete read and the slow reconcile's an hour later, one queue read a period, and no named read since nothing owes one", got, want)
	}
	t.Logf("GitHub requests of the hour, for one repository with nothing owed: %d in all, %+v", fake.requests.Load(), windowGitHubReadsOf(fake))
}

// A window event lost after the listener answered GitHub is caught at the first repair pass after
// the evidence of it, by one read of the pull request it names, never by a read of everything: the
// pass reads no list of open pull requests, and reads #7 alone, once, beside its one queue read.
//
//   - A lost synchronize, the head row having learned of #7's head-7b (a read of it through the
//     App), while the window's facts still hold head-7, as no event moved them.
//   - A lost synchronize no read has learned of: the head row and the facts both hold head-7, and a
//     settlement of #7's checks at head-7b arrives, which no head the window holds explains.
//   - A marker: the body of #7's synchronize was too large for one message, and the window owes the
//     pull request one read for it.
//
// The repair pass comes one period after Run's first attempt, which reads acme/widgets whole as its
// cold start, so a lost event is repaired within one period (WindowReconcileInterval). After the
// read, the facts hold head-7b, and the next period reads #7 no more.
//
// Fails at the base: the period's pass reads the repository's list of open pull requests.
func TestALostEventIsCaughtByTheRepairPassWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *WindowReconcile)
	}{
		{"a lost synchronize", func(t *testing.T, r *WindowReconcile) {
			if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b",
				HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
				t.Fatalf("move #7's head row: %v", err)
			}
		}},
		{"a marker", func(t *testing.T, r *WindowReconcile) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			marker := &contracts.Envelope{EventID: "delivery-marker-7", Source: "github", SourceEventID: "delivery-marker-7",
				Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.7", GithubEvent: "pull_request",
				GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", BodyBytes: 2 << 20, Event: "pull_request",
					Action: "synchronize", Delivery: "delivery-marker-7", Repository: "acme/widgets", Number: "7", HeadSha: "head-7b"}}
			if _, err := in.route(t.Context(), nil, marker); err != nil {
				t.Fatalf("route the marker: %v", err)
			}
		}},
		{"a settlement at a head the window does not hold", func(t *testing.T, r *WindowReconcile) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			settlement := &contracts.Envelope{EventID: "settlement-7b", Source: "github", SourceEventID: "settlement-7b",
				Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
				Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7b","failed":{"checks":["ci-ok"]}}`}
			if _, err := in.route(t.Context(), nil, settlement); err != nil {
				t.Fatalf("route the settlement: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.WithEventFeed(caughtUpFeed())
			run := startWindowRun(t, r, nil)
			second := run.next(t, "the loop's wait after its cold start")
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7 draft=false" {
				t.Fatalf("control: #7's facts after the cold start = %s, want head-7", got)
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
			fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
			fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
			fake.mu.Unlock()
			row.lose(t, r)
			before := windowGitHubReadsOf(fake)

			run.clock.Set(second)
			refresh := run.next(t, "the loop's wait after the repair pass")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + 1}); got != want {
				t.Errorf("the repair pass read %+v of GitHub in all, want %+v: its one read of the merge queue, one direct read of #7 and no list", got, want)
			}
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7b draft=false" {
				t.Errorf("#7's facts after the repair pass = %s, want head-7b", got)
			}

			repaired := windowGitHubReadsOf(fake)
			run.clock.Set(refresh)
			third := run.next(t, "the loop's wait after the refresh")
			if got := windowGitHubReadsOf(fake); got != repaired {
				t.Fatalf("the refresh after the repair changed GitHub reads from %+v to %+v with nothing owed", repaired, got)
			}
			run.clock.Set(third)
			run.next(t, "the loop's wait after the period after the repair")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: repaired.lists, queues: repaired.queues + 1, direct: repaired.direct}); got != want {
				t.Errorf("the period after the repair read %+v of GitHub in all, want %+v: its queue read alone, since nothing owes a read any more", got, want)
			}
		})
	}
}

func windowRepairTestRig(t *testing.T) (*WindowReconcile, *windowTestGitHub, *Intake) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(t.Context()); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	return r, fake, in
}

func windowMergeableOf(t *testing.T, r *WindowReconcile, number int) string {
	t.Helper()
	var head string
	if err := r.pool.QueryRow(t.Context(), `select coalesce(mergeable_head, '-') from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).Scan(&head); err != nil {
		t.Fatal(err)
	}
	return head
}

// A push to a pull request has its mergeable answer read for the new head at the next repair pass:
// the merge bot takes a pull request only where GitHub reads it mergeable at its head
// (mergebot.Ready), and no event carries that answer. #7 is read MERGEABLE at head-7; a
// synchronize moves it to head-7b, which leaves no answer at the new head, and owes one read; the
// next pass reads #7 alone (no list) and holds GitHub's MERGEABLE at head-7b. An UNKNOWN while
// GitHub computes keeps the debt: the pass after reads #7 again, and the one after that, with
// GitHub's answer in, reads nothing.
//
// Fails without the debt: the pass reads nothing, and #7 stays with no answer at head-7b.
func TestAPushToAPullRequestHasItsMergeableReadAtTheNextRepairPass(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7")}
	fake.direct[7] = windowTestPullAt(7, "main", "head-7")
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the read that answers MERGEABLE at head-7: %v", err)
	}
	if got := windowMergeableOf(t, r, 7); got != "head-7" {
		t.Fatalf("control: #7's mergeable answer after its read = %s, want head-7", got)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
	fake.direct[7]["mergeable"] = "UNKNOWN"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-push-7", "pr.7", "pull_request",
		windowPullRequestBody("synchronize", 7, "head-7b", "2026-12-31T12:00:00Z", 1, 1, 0))); err != nil {
		t.Fatalf("route #7's synchronize: %v", err)
	}
	pass := func(step string, direct int) {
		t.Helper()
		before := windowGitHubReadsOf(fake)
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + direct}); got != want {
			t.Errorf("%s read %+v of GitHub in all, want %+v", step, got, want)
		}
	}
	pass("the pass after the push, GitHub computing", 1)
	if got := windowMergeableOf(t, r, 7); got != "-" {
		t.Errorf("#7's mergeable answer after GitHub answered UNKNOWN = %s, want none", got)
	}
	fake.mu.Lock()
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	pass("the pass after the UNKNOWN", 1)
	if got := windowMergeableOf(t, r, 7); got != "head-7b" {
		t.Errorf("#7's mergeable answer after the repair read = %s, want head-7b", got)
	}
	pass("the pass after the answer", 0)
}

func TestAnOverdueHeadCannotEraseAnUnansweredMergeabilityRepair(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("read the repository before the overlapping events: %v", err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	var originalGeneration, generation time.Time
	readGeneration := func(out *time.Time) {
		t.Helper()
		if err := r.pool.QueryRow(ctx, `
			select owed_at from merge_window_repairs where repo = 'acme/widgets' and number = 7`).Scan(out); err != nil {
			t.Fatal(err)
		}
	}
	readGeneration(&originalGeneration)
	event := &contracts.Envelope{
		EventID: "settlement-7b", Source: "github", SourceEventID: "settlement-7b",
		Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
		Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7b","failed":{"checks":["ci-ok"]}}`,
	}
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatalf("route checks at the new head before its synchronize: %v", err)
	}
	readGeneration(&generation)
	if !generation.After(originalGeneration) {
		t.Fatalf("the check at the new head did not renew the debt: before %s, after %s", originalGeneration, generation)
	}
	var oldHead, oldFacts string
	if err := r.pool.QueryRow(ctx, `
		select h.head_sha, f.head_sha
		from pull_request_heads h join pull_request_window_facts f using (repo, number)
		where h.repo = 'acme/widgets' and h.number = 7`).Scan(&oldHead, &oldFacts); err != nil || oldHead != "head-7" || oldFacts != "head-7" {
		t.Fatalf("the new-head check changed the stored heads before the direct read: head=%q facts=%q err=%v", oldHead, oldFacts, err)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
	fake.direct[7]["mergeable"] = "UNKNOWN"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fake.mu.Unlock()
	before := windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("bounded read of the new head: %v", err)
	}
	if reads := windowGitHubReadsOf(fake); reads.direct != before.direct+1 || reads.lists != before.lists {
		t.Fatalf("the UNKNOWN answer did not come from a bounded read: before %+v, after %+v", before, reads)
	}
	if head := windowHeadAndDraft(t, ctx, r.pool, 7); head != "head=head-7b draft=false" {
		t.Fatalf("the bounded read did not record the new head: %s", head)
	}
	var factsHead, stackHead, base string
	var unreadStackOrReviews bool
	var readAt time.Time
	if err := r.pool.QueryRow(ctx, `
		select head_sha, stack_head, stack_base, unread && $1::text[], mergeable_read_at
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`,
		[]string{mergewindow.UnreadStack, mergewindow.UnreadReviews}).
		Scan(&factsHead, &stackHead, &base, &unreadStackOrReviews, &readAt); err != nil ||
		factsHead != "head-7b" || stackHead != "head-7b" || base != "main" || unreadStackOrReviews || !readAt.After(generation) {
		t.Fatalf("the direct read did not store all facts around the UNKNOWN answer: head=%q stack=%q base=%q unread=%t at=%v err=%v",
			factsHead, stackHead, base, unreadStackOrReviews, readAt, err)
	}
	if got := windowRepairNumbers(t, r); !slices.Equal(got, []int{7}) {
		t.Fatalf("after the UNKNOWN answer the owed repairs = %v, want #7's mergeability still owed", got)
	}
	var afterUnknown time.Time
	readGeneration(&afterUnknown)
	if !afterUnknown.Equal(generation) || windowMergeableOf(t, r, 7) == "head-7b" {
		t.Fatalf("the incomplete answer changed the repair generation or supplied mergeability: want %s and no answer for head-7b", generation)
	}
	fake.mu.Lock()
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "pullRequest(number:$n0)") {
			return false
		}
		mustEncode(t, w, map[string]any{
			"data": map[string]any{
				"repository": map[string]any{"nameWithOwner": "acme/widgets", "p0": fake.direct[7]},
				"rateLimit":  map[string]any{"cost": 1},
			},
			"errors": []any{fake.refusal("repository", "p0", "stack")},
		})
		return true
	}
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("bounded read with a definite mergeability answer and a refused stack: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `
		select $1 = any(unread) from pull_request_window_facts where repo = 'acme/widgets' and number = 7`,
		mergewindow.UnreadStack).Scan(&unreadStackOrReviews); err != nil || !unreadStackOrReviews || windowMergeableOf(t, r, 7) != "head-7b" {
		t.Fatalf("the direct read did not record both mergeability and the stack refusal: stack unread=%t err=%v", unreadStackOrReviews, err)
	}
	var afterRefusal time.Time
	readGeneration(&afterRefusal)
	if !afterRefusal.Equal(generation) {
		t.Fatalf("the refused stack changed the mixed repair generation: got %s, want %s", afterRefusal, generation)
	}
	fake.mu.Lock()
	fake.reply = nil
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("bounded read with a definite answer: %v", err)
	}
	if reads := windowGitHubReadsOf(fake); reads.direct != before.direct+2 || reads.lists != before.lists {
		t.Fatalf("the definite answer did not come from the next bounded read: before both passes %+v, after %+v", before, reads)
	}
	if got := windowMergeableOf(t, r, 7); got != "head-7b" {
		t.Fatalf("the definite read stored mergeability for %q, want head-7b", got)
	}
	if got := windowRepairNumbers(t, r); len(got) != 0 {
		t.Fatalf("after the definite answer the owed repairs = %v, want none", got)
	}
}

// A push to the base has every open pull request's mergeable read at the new base by the next
// repair pass: the window keys an answer by head and base branch name, so each answer it holds was
// GitHub's at the old base. A push event that moves the base owes the repository a complete read,
// whose list answers each pull request's mergeable; a base the queue read finds moved with no push
// event the window applied (a lost push) does the same in the pass that finds it.
//
// Fails without the base move's complete read: the passes read no list.
func TestAPushToTheBaseHasEveryMergeableReadAtTheNextRepairPass(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	lists := windowGitHubReadsOf(fake).lists
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-push-main", "push.branch.main", "push", windowPushBody("base", "base-2", "a.go"))); err != nil {
		t.Fatalf("route the push to main: %v", err)
	}
	fake.mu.Lock()
	fake.base = "base-2"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the push event: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != lists+1 {
		t.Errorf("the pass after a push event moved the base read the list %d times, want once", got-lists)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after that: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != lists+1 {
		t.Errorf("the pass after the complete read read the list %d more times, want none", got-lists-1)
	}

	fake.mu.Lock()
	fake.base = "base-3"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass that finds the base moved with no event: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != lists+2 {
		t.Errorf("the pass that found the base moved with no event read the list %d times, want once", got-lists-1)
	}
}

// A repair read that moves a pull request's head forgets the change counts of the old head, which
// key the head's files (windowFilesCounted): a body gave #7's counts at head-7; its synchronize is
// lost, and a read through the App moves the head row to head-7b; the repair pass reads #7, and the
// facts hold head-7b with no counts, so the files listed at head-7b count, whatever their counts.
//
// Fails where writePull keeps the counts: the facts hold head-7b with head-7's counts.
func TestARepairReadThatMovesTheHeadForgetsTheOldCounts(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-labeled-7", "pr.7", "pull_request",
		windowPullRequestBody("labeled", 7, "head-7", "2026-12-31T12:00:00Z", 3, 40, 2))); err != nil {
		t.Fatalf("route #7's labeled: %v", err)
	}
	if got := windowFactsCounts(t, ctx, r.pool, 7); got != "head=head-7 files=3 +40 -2" {
		t.Fatalf("control: #7's facts after its body = %s, want head-7's counts", got)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fake.mu.Unlock()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b",
		HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
		t.Fatalf("move #7's head row: %v", err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if got := windowFactsCounts(t, ctx, r.pool, 7); got != "head=head-7b files=- +- --" {
		t.Errorf("#7's facts after the read moved its head = %s, want head-7b with no counts", got)
	}
}

// A repair read that an event fences off, the event reaching #7's facts while the read is in
// flight, writes nothing, so it ends no debt: the marker's read stays owed for the next pass, which
// reads #7 again and ends it.
//
// Fails where the event's write passes for the read's: the debt ends unread.
func TestARepairReadAnEventFencedOffKeepsItsDebt(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7")
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","state":"open","updated_at":"2026-12-31T12:00:00Z"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	owed := func() int {
		t.Helper()
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = 'acme/widgets' and number = 7`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the fenced repair pass: %v", err)
	}
	if got := owed(); got != 1 {
		t.Fatalf("after a read an event fenced off, #7 owes %d reads, want its marker's still owed", got)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := owed(); got != 0 {
		t.Errorf("after an unfenced read, #7 owes %d reads, want none", got)
	}
}

// An event that only owes a read fences nothing off, so a repair read already under way can hold
// an answer older than the event. That debt outlasts the read, and a debt made again keeps its
// place in the line, or a busy pull request would never have its turn.
func TestARepairOwedAgainDuringItsReadIsStillOwed(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	owe := func(delivery string, number int) {
		if _, err := in.route(ctx, nil, &contracts.Envelope{EventID: delivery, Source: "github", SourceEventID: delivery,
			Topic: fmt.Sprintf("%sacme.widgets.pr.%d", contracts.GithubTopicPrefix, number), GithubEvent: "pull_request",
			GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", BodyBytes: 2 << 20, Event: "pull_request",
				Action: "synchronize", Delivery: delivery, Repository: "acme/widgets", Number: strconv.Itoa(number)}}); err != nil {
			t.Errorf("route %s: %v", delivery, err)
		}
	}
	requireOwed := func(when string, want ...int) {
		t.Helper()
		var owed []int
		if err := r.pool.QueryRow(ctx, `select coalesce(array_agg(number order by owed_at), '{}') from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(owed, want) {
			t.Fatalf("%s the reads owed, longest first, are of %v, want %v", when, owed, want)
		}
	}
	owe("delivery-7", 7)
	owe("delivery-8", 8)
	owe("delivery-7-again", 7)
	requireOwed("after a second event of #7", 7, 8)

	fake.mu.Lock()
	fake.direct[7], fake.direct[8] = windowTestPull(7, "main"), windowTestPull(8, "main")
	fake.beforeDirect = sync.OnceFunc(func() { owe("delivery-7-during", 7) })
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass with an event of #7 during its read: %v", err)
	}
	requireOwed("after a read of #7 and #8 with an event of #7 during it", 7)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	requireOwed("after a read of #7 with no event during it")
}

func codeOwnersRepairRig(t *testing.T) (*WindowReconcile, *codeOwnersGitHub) {
	t.Helper()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(t.Context()); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fileReads[7] != 1 || g.fileReads[8] != 1 {
		t.Fatalf("control: the cold start read the files of #7 %d and #8 %d times, want once each", g.fileReads[7], g.fileReads[8])
	}
	return r, g
}

// A push to a pull request already approved, which the repair pass reads by name with no complete
// read, has its changed files, and so its code owners, read at its new head in that same pass: the
// pass reads files in one step for every pull request any of its reads read, a repair's among them.
// #7 is approved at head-7 with its files read; its synchronize is lost, a read through the App
// moves its head row to head-7b, and the repair pass reads #7 alone. Its files at head-7b are read
// in that pass, once, and #8's not again.
//
// Fails where only a complete read's pull requests reach the file step: #7's files wait for the
// next complete read, an hour away.
func TestARepairedPushHasItsCodeOwnersReadInTheSamePass(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	g.mu.Lock()
	for _, pull := range g.pulls {
		if pull["number"] == 7 {
			pull["headRefOid"] = "head-7b"
			pull["latestOpinionatedReviews"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["commit"] = map[string]any{"oid": "head-7b"}
		}
	}
	g.moved = map[int]string{7: "head-7b"}
	g.mu.Unlock()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b",
		HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
		t.Fatalf("move #7's head row: %v", err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if got := windowHeadAndDraft(t, ctx, r.pool, 7); got != "head=head-7b draft=false" {
		t.Fatalf("control: #7's facts after the repair pass = %s, want head-7b: the pass repaired it", got)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fileReads[7] != 2 || g.fileReads[8] != 1 {
		t.Errorf("after the repair pass the files of #7 were read %d times and #8's %d, want #7's once more at its new head and #8's not again", g.fileReads[7], g.fileReads[8])
	}
}

// A repair pass whose queue read finds the base moved with no push event the window applied reads
// the repository whole, and the pass's file step reads the files of every pull request that read
// recorded: #9, opened while no event reached the window, is recorded by that complete read, and
// its files are read in the same pass.
//
// Fails where the read's promotion to a complete read stays inside it: the pass reads #9's files
// at no point before the next complete read.
func TestAPromotedCompleteReadReadsTheFiles(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 9, "main")
	g.mu.Lock()
	g.pulls = append(g.pulls, windowTestPull(9, "main"))
	g.files[9] = []any{file("skills/y/SKILL.md", "")}
	g.base = "base-2"
	g.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass that finds the base moved: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fileReads[9] != 1 {
		t.Errorf("the pass whose read the base move made complete read #9's files %d times, want once", g.fileReads[9])
	}
}

// A repair pass whose queue read finds the base moved, before the push event that moved it, drops
// the file lists of the base's pull requests only where GitHub answers that the new base does not
// contain the old one. An ordinary merge leaves every list good, and dropping them all left the
// code owners of a busy repository unread for an hour. A comparison GitHub fails decides nothing:
// the pass fails, the stored base stays, and the next pass asks again. The stored base moved two
// minutes before the pass, longer ago than GitHub's lag after a push, so an older tip is a reset.
//
// Fails where every move the window has no event of counts as a force push: the merge drops both
// lists.
func TestARepairDropsFileListsOnlyWhereTheBaseWasRewritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, comparison string
		lost             bool
		reads            []int
		records          int
		base             string
		fails            bool
	}{
		{name: "an ordinary merge", comparison: "behind", reads: []int{1, 1}, base: "base-2"},
		{name: "a force push", comparison: "diverged", reads: []int{2, 2}, records: 1, base: "base-2"},
		{name: "a base reset to an older commit", comparison: "ahead", reads: []int{2, 2}, records: 1, base: "base-2"},
		{name: "a base with an unrelated history", comparison: "unrelated", reads: []int{2, 2}, records: 1, base: "base-2"},
		{name: "an old base GitHub no longer holds", comparison: "gone", lost: true, reads: []int{2, 2}, records: 1, base: "base-2"},
		{name: "a new base GitHub does not compare yet", comparison: "gone", reads: []int{1, 1}, base: "base", fails: true},
		{name: "a comparison GitHub fails", comparison: "refused", reads: []int{1, 1}, base: "base", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := codeOwnersRepairRig(t)
			ctx := t.Context()
			g.mu.Lock()
			g.base, g.comparison, g.lostCommits = "base-2", row.comparison, row.lost
			g.mu.Unlock()
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_moved_at = clock_timestamp() - interval '2 minutes'
				where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); (err != nil) != row.fails {
				t.Fatalf("the pass that finds the base moved: %v, want a failure %t", err, row.fails)
			}
			var base string
			var records int
			if err := r.pool.QueryRow(ctx, `select base_sha, (select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets')
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records); err != nil {
				t.Fatal(err)
			}
			if got := fileReadsOf(g, 7, 8); !slices.Equal(got, row.reads) || records != row.records || base != row.base {
				t.Errorf("the files of #7 and #8 were read %v times, %d force pushes are recorded and the stored base is %q; want %v, %d and %q",
					got, records, base, row.reads, row.records, row.base)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.comparisons) == 0 || g.comparisons[0] != "base-2...base" {
				t.Errorf("GitHub was asked to compare %q, want base-2...base", g.comparisons)
			}
		})
	}
}

// A push whose body was too large for one message reaches the window as a marker, and the
// marker's envelope still holds the listener's fields of that push. The window reads the push from
// those fields, as it reads a push with its body: an ordinary push keeps every file list of the
// base, a force push or a branch deletion drops a branch's lists as a confirmed rewrite, and a tag
// push moves no branch. Only a marker whose envelope names no force flag counts as a move the
// window cannot judge.
//
// Fails where the window reads the push from the marker alone: an ordinary push drops both lists
// as an uncertain move, which the catch-up allowance of 360 requests an hour then reads again, and
// a tag push records a move of a branch named after the tag.
func TestAPushMarkerMovesTheBaseByItsForceFlag(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	for _, row := range []struct {
		name, ref, before, after, forced string
		reads                            []int
		records                          int
		uncertain                        bool
	}{
		{name: "an ordinary push", ref: "refs/heads/main", before: "base", after: "base-2", forced: "false", reads: []int{1, 1}},
		{name: "a force push", ref: "refs/heads/main", before: "base", after: "base-2", forced: "true", reads: []int{2, 2}, records: 1},
		{name: "a marker that names no force flag", ref: "refs/heads/main", before: "base", after: "base-2", reads: []int{2, 2}, records: 1, uncertain: true},
		{name: "a branch deletion", ref: "refs/heads/release", before: strings.Repeat("1", 40), after: zero, forced: "false", reads: []int{1, 1}, records: 1},
		{name: "a tag push", ref: "refs/tags/v1", before: "tag-1", after: "tag-2", forced: "true", reads: []int{1, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := codeOwnersRepairRig(t)
			ctx := t.Context()
			wantBase := "base"
			if row.ref == "refs/heads/main" {
				wantBase = row.after
			}
			g.mu.Lock()
			g.base = wantBase
			g.mu.Unlock()
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			marker := windowTestPushMarker(t, row.ref, windowTestPush(row.before, row.after, row.forced, windowTestPushTime))
			if _, err := in.route(ctx, nil, &marker); err != nil {
				t.Fatalf("route the marker: %v", err)
			}
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the repair pass after the marker: %v", err)
			}
			var base string
			var records int
			var uncertain bool
			if err := r.pool.QueryRow(ctx, `select base_sha,
					(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets'),
					(select coalesce(bool_or(uncertain), false) from merge_window_base_force_pushes where repo = 'acme/widgets')
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records, &uncertain); err != nil {
				t.Fatal(err)
			}
			if got := fileReadsOf(g, 7, 8); !slices.Equal(got, row.reads) || records != row.records || uncertain != row.uncertain || base != wantBase {
				t.Errorf("the files of #7 and #8 were read %v times, %d force pushes are recorded (uncertain %t) and the stored base is %q; want %v, %d (uncertain %t) and %s",
					got, records, uncertain, base, row.reads, row.records, row.uncertain, wantBase)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.comparisons) != 0 {
				t.Errorf("GitHub was asked to compare %q, want no comparison: the stored base is GitHub's", g.comparisons)
			}
		})
	}
}

// A push time more than envelopeClockLead past the time the listener received the push counts as
// no time, for a push with its body, for a marker and for a push the window parks, as a push time
// at the epoch does. A time that far ahead orders every later push of the branch before it, so the
// window would take none of them as the branch's newest move.
//
// Fails where the window keeps a push time an hour ahead: the branch's record holds that time.
func TestAPushTimeFarAheadOfTheClockCountsAsNoTime(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	for _, row := range []struct {
		name           string
		marker, parked bool
		pushedAt       time.Time
		kept           bool
	}{
		{name: "a push with its body an hour ahead", pushedAt: now.Add(time.Hour)},
		{name: "a marker an hour ahead", marker: true, pushedAt: now.Add(time.Hour)},
		{name: "a parked push an hour ahead", parked: true, pushedAt: now.Add(time.Hour)},
		{name: "a marker at the epoch", marker: true, pushedAt: time.Unix(0, 0)},
		{name: "a push with its body a minute ago", pushedAt: now.Add(-time.Minute), kept: true},
		{name: "a marker a minute ago", marker: true, pushedAt: now.Add(-time.Minute), kept: true},
		{name: "a parked push a minute ago", parked: true, pushedAt: now.Add(-time.Minute), kept: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			envelope, input := pushEnvelopeOf(t, "acme", "widgets", "refs/heads/release", windowTestPush("release-1", "release-2", "true", row.pushedAt))
			if row.marker {
				envelope = contracts.GithubBodyMarker(envelope, input, 2<<20, "past max_payload")
			} else {
				projection, err := json.Marshal(input.Body)
				if err != nil {
					t.Fatal(err)
				}
				input.BodyProjection = string(projection)
				envelope = contracts.GithubEnvelopes(input, "@legion")[0]
			}
			in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			record := `select nullif(pushed_at, '-infinity') from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'release'`
			if row.parked {
				if _, err := pool.Exec(ctx, `
					create function refuse_force_push() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
					create trigger refused before insert on merge_window_base_force_pushes for each row execute function refuse_force_push()`); err != nil {
					t.Fatal(err)
				}
				_, failures := in.route(ctx, nil, &envelope)
				err := joined(failures)
				var window *windowDeliveryError
				if !errors.As(err, &window) {
					t.Fatalf("route the push while its record is refused: %v; want the window's delivery error", err)
				}
				if _, err := in.parkPastCap(ctx, envelope.Topic, window); err != nil {
					t.Fatalf("park the push: %v", err)
				}
				record = `select case when pushed_owed_at = owed_at then nullif(rewrite_pushed_at, '-infinity') end from merge_window_base_moves_owed
					where repo = 'acme/widgets' and base_ref = 'release'`
			} else if _, err := in.route(ctx, nil, &envelope); err != nil {
				t.Fatalf("route the push: %v", err)
			}
			var pushedAt *time.Time
			if err := pool.QueryRow(ctx, record).Scan(&pushedAt); err != nil {
				t.Fatalf("read the record of the push to release: %v", err)
			}
			if row.kept != (pushedAt != nil) || pushedAt != nil && !pushedAt.Equal(row.pushedAt) {
				t.Errorf("the push to release at %v is recorded at push time %v; want the push time kept %t", row.pushedAt, pushedAt, row.kept)
			}
		})
	}
}

// A push marker takes the force flag, the push time and a deleted branch's zero tip from its
// envelope's fields only where those fields are the same push's: the same repository, branch, and
// old and new tips. The listener's marker keeps no zero tip of either object format, so a deletion
// matches a zero tip of its fields as wide as its old tip, and its force flag counts only as true or
// false. A marker that names no new tip and takes no fields stays a move the window cannot judge.
//
// Fails where the window takes the flag from the fields of another push, or drops a deletion's zero
// tip, of either object format, and so records the deletion as a move it cannot judge.
func TestAPushMarkerTakesOnlyItsOwnPushsFields(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	zero256 := strings.Repeat("0", 64)
	pushedAt := windowTestPushTime.Format(time.RFC3339)
	for _, row := range []struct {
		name, before, after, forced, wantAfter, wantForced, wantPushedAt string
		edit                                                             func(map[string]string)
		wantMoved                                                        bool
	}{
		{name: "an ordinary push", before: "base", after: "base-2", forced: "false", wantAfter: "base-2", wantForced: "false", wantPushedAt: pushedAt},
		{name: "a branch deletion", before: strings.Repeat("b", 40), after: zero, forced: "false", wantAfter: zero, wantForced: "false", wantPushedAt: pushedAt, wantMoved: true},
		{name: "a SHA-256 branch deletion", before: strings.Repeat("a", 64), after: zero256, forced: "false",
			wantAfter: zero256, wantForced: "false", wantPushedAt: pushedAt, wantMoved: true},
		{name: "neither marker nor payload names the old tip", after: "base-2", forced: "true", wantAfter: "base-2"},
		{name: "neither marker nor payload names the new tip", before: "base", forced: "true", wantMoved: true},
		{name: "the marker omits the new tip and the payload names a nonzero tip", before: strings.Repeat("b", 40), forced: "true", wantMoved: true,
			edit: func(p map[string]string) { p["after"] = strings.Repeat("c", 40) }},
		{name: "the payload names a zero tip of the other object format", before: strings.Repeat("b", 40), forced: "true", wantMoved: true,
			edit: func(p map[string]string) { p["after"] = zero256 }},
		{name: "the fields of a push to another tip", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["after"] = "base-3" }},
		{name: "the fields of another repository", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["repo"] = "acme/gadgets" }},
		{name: "the fields of a push to another branch", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["ref"] = "refs/heads/main" }},
		{name: "the fields of a push from another tip", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["before"] = "base-1" }},
		{name: "the fields of another event", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["kind"] = "pr" }},
		{name: "a zero timestamp", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantForced: "true", wantMoved: true,
			edit: func(p map[string]string) { p["pushed_at"] = "1970-01-01T00:00:00Z" }},
		{name: "a force flag that is neither true nor false", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantPushedAt: pushedAt, wantMoved: true,
			edit: func(p map[string]string) { p[contracts.GithubPushForcedField] = "yes" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			marker := windowTestPushMarker(t, "refs/heads/release", windowTestPush(row.before, row.after, row.forced, windowTestPushTime))
			var payload map[string]string
			if err := json.Unmarshal([]byte(marker.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			if row.edit != nil {
				row.edit(payload)
			}
			source, err := windowSourceOf([]string{"acme/widgets", "acme/gadgets"}, &marker, payload, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, moved, _ := windowPushMovesBase(source.p)
			if source.p["after"] != row.wantAfter || source.p[contracts.GithubPushForcedField] != row.wantForced ||
				source.p["pushed_at"] != row.wantPushedAt || moved != row.wantMoved {
				t.Errorf("the marker's push has new tip %q, force flag %q and push time %q, and moves the base %t; want %q, %q, %q, and %t",
					source.p["after"], source.p[contracts.GithubPushForcedField], source.p["pushed_at"], moved, row.wantAfter, row.wantForced, row.wantPushedAt, row.wantMoved)
			}
		})
	}
}

// A push time counts from the first instant after the epoch up to envelopeClockLead after the
// listener received the push.
//
// Fails where the epoch bound reads the time in whole seconds: half a second after the epoch counts
// as no time.
func TestAPushTimeCountsAfterTheEpochAndWithinTheClockLead(t *testing.T) {
	t.Parallel()
	received := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		value string
		kept  bool
	}{
		{"", false},
		{"1970-01-01T00:00:00Z", false},
		{"1969-12-31T23:59:59Z", false},
		{"1970-01-01T00:00:00.5Z", true},
		{received.Add(envelopeClockLead).Format(time.RFC3339), true},
		{received.Add(envelopeClockLead + time.Second).Format(time.RFC3339), false},
	} {
		if got := windowPushTime(row.value, received); (got != nil) != row.kept {
			t.Errorf("the push time %q, received at %v, counts as %v; want it kept %t", row.value, received, got, row.kept)
		}
	}
}

var windowTestPushTime = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func windowTestPushMarker(t *testing.T, ref string, edit func(map[string]any)) contracts.Envelope {
	t.Helper()
	envelope, input := pushEnvelopeOf(t, "acme", "widgets", ref, edit)
	marker := contracts.GithubBodyMarker(envelope, input, 2<<20, "past max_payload")
	if err := marker.Validate(); err != nil {
		t.Fatalf("the marker of a push to %s: %v", ref, err)
	}
	return marker
}

func moveSevenTo(t *testing.T, r *WindowReconcile, g *codeOwnersGitHub, head string) {
	t.Helper()
	g.mu.Lock()
	for _, pull := range g.pulls {
		if pull["number"] == 7 {
			pull["headRefOid"] = head
			pull["latestOpinionatedReviews"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["commit"] = map[string]any{"oid": head}
		}
	}
	g.moved = map[int]string{7: head}
	g.mu.Unlock()
	if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: head,
		HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
		t.Fatalf("move #7's head row: %v", err)
	}
}

func fileReadsOf(g *codeOwnersGitHub, numbers ...int) []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := make([]int, len(numbers))
	for i, n := range numbers {
		reads[i] = g.fileReads[n]
	}
	return reads
}

// A file read that fails is read again by the next pass, quiet or not: the pass's file step reads
// what the files' own state owes (passFileHeads), not what the pass's reads read. #7's push is
// repaired and its file read at the new head fails once; the repair's debt has ended, so the next
// pass owes #7 no read, and still reads its files, once. The pass after it reads them no more.
//
// Fails where the file step reads only what the pass read: the quiet pass reads #7's files at no
// point before the next complete read.
func TestAFailedFileReadIsReadAgainByTheNextQuietPass(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	moveSevenTo(t, r, g, "head-7b")
	g.mu.Lock()
	g.failOnce = map[int][]byte{7: []byte(`{"message":"Validation Failed"}`)}
	g.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); got[0] != 2 || got[1] != 1 {
		t.Fatalf("control: after the repair pass the files of #7 and #8 were read %v times, want #7's once more (and refused) and #8's not again", got)
	}
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed != 0 {
		t.Fatalf("control: %d reads owed after the repair, want none: the next pass is quiet", owed)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the quiet pass: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); got[0] != 3 || got[1] != 1 {
		t.Errorf("after the quiet pass the files of #7 and #8 were read %v times, want #7's once more and #8's not again", got)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := fileReadsOf(g, 7); got[0] != 3 {
		t.Errorf("the pass after the files were recorded read #7's %d times in all, want 3: a recorded read is not read again", got[0])
	}
}

// A files row a release before this one wrote, with no counts, is read again once a body gives the
// pull request's counts at the same head, which is every pull request's first body after the
// deploy: the files count as read only at the counts the facts hold (windowFilesCounted), and the
// next pass reads them, though no repair owes the pull request a read and its head has not moved.
// The read records the counts GitHub gives, so the pass after reads them no more.
//
// Fails where the file step reads only what the pass read: no pass reads #7's files.
func TestAFilesRowWithNoCountsIsReadAgainOnceABodyGivesThem(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set changed_files = null, additions = null, deletions = null
		where repo = 'acme/widgets'`); err != nil {
		t.Fatalf("write the files rows as the release before wrote them: %v", err)
	}
	g.mu.Lock()
	for _, pull := range g.pulls {
		if pull["number"] == 7 {
			pull["changed_files"], pull["additions"], pull["deletions"] = 3, 40, 2
		}
	}
	g.files[7] = append(g.files[7], file("go.mod", ""), file("go.sum", ""))
	g.mu.Unlock()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-labeled-7", "pr.7", "pull_request",
		windowPullRequestBody("labeled", 7, "head-7", "2026-12-31T12:00:00Z", 3, 40, 2))); err != nil {
		t.Fatalf("route #7's labeled: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repairs where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if got := windowFactsCounts(t, ctx, r.pool, 7); got != "head=head-7 files=3 +40 -2" {
		t.Fatalf("control: #7's facts after its body = %s, want the counts at head-7", got)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the body: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); got[0] != 2 || got[1] != 1 {
		t.Errorf("after the pass the files of #7 and #8 were read %v times, want #7's once more at its counts and #8's not again", got)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := fileReadsOf(g, 7); got[0] != 2 {
		t.Errorf("the pass after the files were recorded at their counts read #7's %d times in all, want 2", got[0])
	}
}

// More pull requests owing a file read than one pass reads (windowFileReads) are read across the
// passes that follow, quiet ones included: the cold start reads windowFileReads of the 102 pull
// requests' files, and the next pass, which owes no pull request a read, reads the other two. The
// pass after reads none.
//
// Fails where the file step reads only what the pass read: the quiet pass reads none.
func TestAFileBacklogPastOnePassDrainsAcrossPasses(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}, files: map[int][]any{}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	for n := 9; n <= 108; n++ {
		seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	for _, pull := range g.pulls {
		g.files[pull["number"].(int)] = []any{file("README.md", "")}
	}
	r.WithEventFeed(caughtUpFeed())
	total := func() int {
		g.mu.Lock()
		defer g.mu.Unlock()
		sum := 0
		for _, n := range g.fileReads {
			sum += n
		}
		return sum
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	if got := total(); got != windowFileReads {
		t.Fatalf("control: the cold start read %d pull requests' files, want the bound's %d of 102", got, windowFileReads)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the quiet pass: %v", err)
	}
	if got := total(); got != 102 {
		t.Errorf("after the quiet pass %d pull requests' files were read in all, want all 102", got)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := total(); got != 102 {
		t.Errorf("the pass after the backlog drained read %d files lists in all, want 102", got)
	}
}

// A complete read owes another for an unknown mergeable answer only where it answered that pull
// request itself: one the list records nothing of, unapproved in a repository that is not
// WithEveryPullRequest's, keeps no answer however many complete reads come, so a base move costs
// its own complete read and no more. #9 opens with no review and no event the list can answer; #7
// is answered MERGEABLE; a push moves the base, the next pass reads acme/widgets whole, and the
// pass after reads no list.
//
// Fails where every open pull request with no answer counts: the pass after the base move's read
// reads the list again.
func TestAnAnswerTheListCannotGiveOwesNoRetry(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.direct[7] = windowTestPull(7, "main")
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 9, "main")
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-opened-9", "pr.9", "pull_request",
		windowPullRequestBody("opened", 9, "head-9", "2026-12-31T12:00:00Z", 1, 1, 0))); err != nil {
		t.Fatalf("route #9's opened: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repairs where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if got := windowMergeableOf(t, r, 9); got != "-" {
		t.Fatalf("control: #9's mergeable answer = %s, want none", got)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_moved_at = clock_timestamp() where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	before := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the base move's read: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != before+1 {
		t.Fatalf("control: the pass after the base move read the list %d times, want once", got-before)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != before+1 {
		t.Errorf("the pass after the base move's read read the list %d more times, want none: no answer of this read is missing", got-before-1)
	}
}
