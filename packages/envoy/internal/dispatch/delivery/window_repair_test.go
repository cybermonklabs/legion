package delivery

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
	passes := 1
	for {
		at := run.next(t, "the loop's wait for its next period")
		if at.After(hour) {
			break
		}
		run.clock.Set(at)
		passes++
	}
	if passes != 13 {
		t.Fatalf("control: Run made %d attempts in the hour, want its first and one each of the twelve periods", passes)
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
			third := run.next(t, "the loop's wait after the repair pass")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + 1}); got != want {
				t.Errorf("the repair pass read %+v of GitHub in all, want %+v: its one read of the merge queue, one direct read of #7 and no list", got, want)
			}
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7b draft=false" {
				t.Errorf("#7's facts after the repair pass = %s, want head-7b", got)
			}

			repaired := windowGitHubReadsOf(fake)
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
// the pass fails, the stored base stays, and the next pass asks again.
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

// A base rewrite that GitHub proves, where the repair pass finds the base moved with no push event,
// drops the base's file lists as a confirmed rewrite, so the regular file step reads them again, as
// it does after a push whose event says it was forced. Only a move nobody can judge waits for the
// catch-up allowance. The allowance is spent before the pass, and the files of #7 and #8 are still
// read again in that pass.
//
// Fails where a proven rewrite counts as uncertain: both lists wait up to an hour for the allowance,
// and a busy repository's lists for several hours.
func TestARewriteGitHubProvesIsReadPastASpentCatchUpAllowance(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, comparison string
		lost, bootstrap  bool
	}{
		{name: "a force push", comparison: "diverged"},
		{name: "an old base GitHub no longer holds", comparison: "gone", lost: true},
		{name: "a force push with bootstrap lists pending", comparison: "diverged", bootstrap: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := codeOwnersRepairRig(t)
			ctx := t.Context()
			if row.bootstrap {
				migrateSavedWindowLists(t, r.pool)
			}
			spendWindowCatchUpAllowance(t, r)
			g.mu.Lock()
			g.base, g.comparison, g.lostCommits = "base-2", row.comparison, row.lost
			g.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the pass that finds the base rewritten: %v", err)
			}
			var records int
			var uncertain bool
			if err := r.pool.QueryRow(ctx, `select count(*), coalesce(bool_or(uncertain), false) from merge_window_base_force_pushes
				where repo = 'acme/widgets'`).Scan(&records, &uncertain); err != nil {
				t.Fatal(err)
			}
			if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) || records != 1 || uncertain {
				t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times and %d force pushes are recorded (uncertain %t); want [2 2] and one confirmed rewrite",
					got, records, uncertain)
			}
		})
	}
}

// A confirmed rewrite that an uncertain move follows before the next pass still leaves the lists
// the rewrite dropped to the regular file step: the uncertain move holds back, under the catch-up
// allowance, only the lists read after the rewrite. The allowance is spent before both passes, so
// the first pass reads the files of #7 and #8 again, and the pass after a second uncertain move
// does not.
//
// Fails where the uncertain move's mark makes every stale list of the branch a catch-up list: both
// lists then wait for the allowance in the first pass, up to an hour.
func TestAnUncertainMoveLeavesAConfirmedRewritesListsToTheRegularStep(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	markWindowMove(t, r, false, nil)
	markWindowMove(t, r, true, nil)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the rewrite and the uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("after a confirmed rewrite and then an uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 2]: the rewrite dropped both lists", got)
	}
	markWindowMove(t, r, true, nil)
	var current int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_current_file_lists where repo = 'acme/widgets' and number in (7, 8)`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != 0 {
		t.Fatalf("after the second uncertain move, %d of the lists of #7 and #8 are current; want both stale", current)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the second uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("after a second uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 2]: lists read after the rewrite wait for the allowance", got)
	}
}

// A forced push that the window applies after a later push with no force flag still confirms the
// rewrite of the lists read before its push time. The later push's mark left the lists of #7 and #8
// stale. #7's list was read before the forced push, so the regular file step reads it again; #8's
// list was read between the two pushes, so only the uncertain move dropped it, and it waits for the
// catch-up allowance, which is spent before the pass.
//
// Fails where the earlier push time makes the window skip the forced push's mark, so #7's list
// waits for the allowance too, or where the mark takes the later move's time as the rewrite's, so
// #8's list is read past the allowance.
func TestAForcePushAppliedAfterALaterUncertainMoveStillConfirmsTheRewrite(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	var now time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files
		set read_at = case number when 7 then $1::timestamptz else $2::timestamptz end
		where repo = 'acme/widgets' and number in (7, 8)`, now.Add(-10*time.Minute), now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	forced, later := now.Add(-5*time.Minute), now.Add(-time.Minute)
	markWindowMove(t, r, true, &later)
	var invalidated time.Time
	if err := r.pool.QueryRow(ctx, `select invalidated_at from merge_window_base_force_pushes
		where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&invalidated); err != nil {
		t.Fatal(err)
	}
	markWindowMove(t, r, false, &forced)
	var after time.Time
	var rewritten *time.Time
	var uncertain bool
	if err := r.pool.QueryRow(ctx, `select invalidated_at, rewritten_at, uncertain from merge_window_base_force_pushes
		where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&after, &rewritten, &uncertain); err != nil {
		t.Fatal(err)
	}
	if !after.Equal(invalidated) || rewritten == nil || !rewritten.Equal(forced) || !uncertain {
		t.Fatalf("after the earlier forced push, main is invalidated at %v (was %v), rewritten at %v, uncertain %t; want the invalidation kept, rewritten at the forced push's time %v and the later move still uncertain",
			after, invalidated, rewritten, uncertain, forced)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after both pushes: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times after the earlier forced push was applied last; want [2 1]", got)
	}
}

// A confirmed rewrite that an earlier release recorded, before the rewrite's time had a column or
// during a roll, still sends the lists read before it to the regular file step: the lists of #7
// and #8, which the upgrade to saved file lists left to the catch-up allowance, are read again with
// the allowance spent.
//
// Fails where the reads take a confirmed rewrite's time only from its own column, so both lists
// wait for the allowance, up to an hour.
func TestAConfirmedRewriteAnEarlierReleaseRecordedSendsSavedListsToTheRegularStep(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	migrateSavedWindowLists(t, r.pool)
	spendWindowCatchUpAllowance(t, r)
	tag, err := r.pool.Exec(ctx, `update merge_window_base_force_pushes
		set invalidated_at = clock_timestamp(), uncertain = false, rewritten_at = null
		where repo = 'acme/widgets' and base_ref = 'main' and bootstrap_at is not null`)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("the upgrade to saved file lists left %d records of main; want 1", tag.RowsAffected())
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the earlier release's rewrite: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times after a confirmed rewrite an earlier release recorded; want [2 2]", got)
	}
}

// An uncertain move after a confirmed rewrite holds back, under the catch-up allowance, only the
// lists read since the rewrite, and a second uncertain move keeps the rewrite's time: #8's list,
// read again between the rewrite and the first uncertain move, waits, while #7's list, which the
// rewrite dropped, is read again; after the second uncertain move both wait.
//
// Fails where an uncertain move takes its own time as the branch's last rewrite, or forgets the
// rewrite: #7's list then waits for the allowance in the first pass, or #7 and #8 are both read.
func TestAnUncertainMoveHoldsBackOnlyTheListsReadSinceTheRewrite(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	markWindowMove(t, r, false, nil)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set read_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 8`); err != nil {
		t.Fatal(err)
	}
	markWindowMove(t, r, true, nil)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the first uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("after a rewrite, a read of #8 and an uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 1]", got)
	}
	markWindowMove(t, r, true, nil)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the second uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("after a second uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 1]: both lists were read since the rewrite", got)
	}
}

func markWindowMove(t *testing.T, r *WindowReconcile, uncertain bool, pushedAt *time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	wrote, err := markWindowBaseForcePush(ctx, tx, "acme/widgets", "main", pushedAt, uncertain)
	if err != nil {
		t.Fatalf("mark main moved (uncertain %t): %v", uncertain, err)
	}
	if !wrote {
		t.Fatalf("the mark of main moved (uncertain %t) wrote no record", uncertain)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// The regular file step reads heads with no outstanding failure first, then reads the oldest list first among equal failures.
// A failed read followed by a successful one no longer moves a head back in the order.
func TestTheFileStepReadsTheListReadLongestAgoFirst(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	head := func(number int, base string) PullRequestHead {
		return PullRequestHead{Repo: "acme/widgets", Number: number, HeadSHA: "head-" + strconv.Itoa(number), BaseRef: base}
	}
	heads := []PullRequestHead{head(1, "main"), head(2, "main"), head(3, "release"), head(4, "release"), head(5, "main")}
	failed := map[windowFileKey]time.Time{
		windowFileKeyOf(heads[0]): at,
		windowFileKeyOf(heads[2]): at.Add(-2 * time.Hour),
	}
	read := map[windowFileKey]time.Time{
		windowFileKeyOf(heads[1]): at.Add(time.Hour),
		windowFileKeyOf(heads[2]): at.Add(-time.Hour),
		windowFileKeyOf(heads[4]): at.Add(2 * time.Hour),
	}
	slices.SortStableFunc(heads, windowFileReadOrder(failed, read))
	var got []int
	for _, h := range heads {
		got = append(got, h.Number)
	}
	if want := []int{4, 3, 2, 5, 1}; !slices.Equal(got, want) {
		t.Errorf("the file step orders the heads %v; want %v: #4 has no list, #3's list is the oldest and its retry succeeded, then #2 and #5, and #1's read failed", got, want)
	}
}

// A push moves the base as a confirmed rewrite where its event says it was forced, or where it
// creates or deletes the branch. Only a changed tip whose push names no force flag is a move the
// window cannot judge, and an ordinary push that names its flag moves no base.
//
// Fails where a push that creates or deletes the branch with no force flag counts as uncertain, so
// its lists wait for the catch-up allowance.
func TestABaseMoveIsUncertainOnlyWhereItsPushNamesNoForceFlag(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	for _, row := range []struct {
		name, before, after, forced string
		moved, uncertain            bool
	}{
		{name: "a force push", before: "base", after: "base-2", forced: "true", moved: true},
		{name: "an ordinary push", before: "base", after: "base-2", forced: "false"},
		{name: "a changed tip with no force flag", before: "base", after: "base-2", moved: true, uncertain: true},
		{name: "a branch created with no force flag", before: zero, after: "base-2", moved: true},
		{name: "a branch deleted with no force flag", before: "base", after: zero, moved: true},
		{name: "a branch created by a push that says it was not forced", before: zero, after: "base-2", forced: "false", moved: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := map[string]string{"ref": "refs/heads/main", "before": row.before, "after": row.after}
			if row.forced != "" {
				p[contracts.GithubPushForcedField] = row.forced
			}
			_, moved := windowPushMovesBase(p)
			if uncertain := moved && windowPushMoveUncertain(p); moved != row.moved || uncertain != row.uncertain {
				t.Errorf("a push from %s to %s with force flag %q moves the base %t (uncertain %t); want %t (uncertain %t)",
					row.before, row.after, row.forced, moved, uncertain, row.moved, row.uncertain)
			}
		})
	}
}

func spendWindowCatchUpAllowance(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_window_file_bootstrap_budget (singleton, used, last_admitted_at) values (true, $1, clock_timestamp())
		on conflict (singleton) do update set used = excluded.used, last_admitted_at = excluded.last_admitted_at`, windowFileBootstrapRequests); err != nil {
		t.Fatal(err)
	}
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
