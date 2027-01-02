package delivery

import (
	"fmt"
	"slices"
	"strconv"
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
