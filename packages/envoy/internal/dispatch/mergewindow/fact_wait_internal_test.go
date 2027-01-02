package mergewindow

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

func TestAHeadWaitsOnlyWhileEveryFactItLacksIsYoung(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0).UTC()
	lacks := func(facts ...string) PullRequestVerdict { return PullRequestVerdict{Kind: NotJudged, Unread: facts} }
	head := func(conclusion string, prs ...PullRequestVerdict) HeadVerdict {
		return HeadVerdict{Head: "h", Conclusion: conclusion, PullRequests: prs}
	}
	const old, young = "the checks of #1", "the reviews of #2"
	for _, row := range []struct {
		name     string
		head     HeadVerdict
		required []string
		waitsFor []string
		wake     time.Duration
	}{
		{name: "a fact missing for a minute", head: head("action_required", lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a fact missing for the bound", head: head("action_required", lacks(old))},
		{name: "one of two facts missing for the bound", head: head("action_required", lacks(young, old))},
		{name: "one fact named by two pull requests of the head", head: head("action_required", lacks(young), lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a hold beside a missing fact", head: head("failure", PullRequestVerdict{Kind: Held}, lacks(young))},
		{name: "a hold known beside an unanswered question", head: head("failure", PullRequestVerdict{Kind: NotJudged, Unread: []string{young}, confirmed: []Holder{{Number: 3}}})},
		{name: "a wait for a queue place beside a missing fact", head: head("failure", PullRequestVerdict{Kind: WaitsForCap}, lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a pass beside a missing fact", head: head("action_required", PullRequestVerdict{Kind: Free}, lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a queued pull request at the head", head: head("success", PullRequestVerdict{Kind: Queued}, lacks(young))},
		{name: "no fact named", head: head("action_required", lacks())},
		{name: "the window's check required", head: head("action_required", lacks(young)), required: []string{"ci-ok", checknames.MergeWindowCheck}, waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "the old name of the window's check required", head: head("action_required", lacks(young)), required: []string{checknames.MergeOrderCheck}, waitsFor: []string{young}, wake: 15 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := Snapshot{Repo: "o/r", RequiredChecks: row.required}
			now := start.Add(GitHubReadBound)
			v := Evaluation{Heads: []HeadVerdict{{Head: "other", Conclusion: "action_required", PullRequests: []PullRequestVerdict{lacks(old)}}, row.head}}
			wake := v.waitForFacts(missingSince(s, v, map[string]time.Time{old: start}, now), now, GitHubReadBound)
			var want time.Time
			if row.wake > 0 {
				want = now.Add(row.wake)
			}
			if got := v.Heads[1].waitsFor; !slices.Equal(got, row.waitsFor) || !wake.Equal(want) {
				t.Errorf("the head waits for %q until %s, want %q until %s", got, wake, row.waitsFor, want)
			}
		})
	}
}

func TestAFactIsMissingFromTheFirstJudgementOfAnUnbrokenRun(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0).UTC()
	const checks, reviews, owners, bot = "the checks of #1", "the reviews of #2", "changed files or CODEOWNERS data for #3", "the merge bot's groups"
	lacking := func(facts ...string) Evaluation {
		return Evaluation{Heads: []HeadVerdict{{Head: "h", Conclusion: "action_required", PullRequests: []PullRequestVerdict{{Kind: NotJudged, Unread: facts}}}}}
	}
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	prior := map[string]time.Time{checks: at(0), reviews: at(4)}
	for _, row := range []struct {
		name string
		s    Snapshot
		v    Evaluation
		want map[string]time.Time
	}{
		{"still missing", Snapshot{}, lacking(checks, reviews), prior},
		{"one read since", Snapshot{}, lacking(checks), map[string]time.Time{checks: at(0)}},
		{"one new", Snapshot{}, lacking(checks, bot), map[string]time.Time{checks: at(0), bot: at(10)}},
		{"every fact read", Snapshot{}, lacking(), map[string]time.Time{}},
		{"the bot's facts unread, which hides the others", Snapshot{Bot: &BotFacts{Unread: bot}}, lacking(bot), map[string]time.Time{checks: at(0), reviews: at(4), bot: at(10)}},
		{"the repository unread, which hides the others", Snapshot{Unread: bot}, lacking(bot), map[string]time.Time{checks: at(0), reviews: at(4), bot: at(10)}},
		{"the bot's facts unread, beside facts a verdict still names", Snapshot{Bot: &BotFacts{Unread: bot}}, lacking(checks, owners),
			map[string]time.Time{checks: at(0), reviews: at(4), bot: at(10), owners: at(10)}},
		{"the repository given way, with the bot's facts unread too", Snapshot{Unread: "GitHub", GiveWay: true, Bot: &BotFacts{Unread: bot}}, lacking("GitHub", owners),
			map[string]time.Time{checks: at(0), reviews: at(4), "GitHub": at(10), bot: at(10)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := missingSince(row.s, row.v, prior, at(10)); !maps.EqualFunc(got, row.want, time.Time.Equal) {
				t.Errorf("missing since %v, want %v", got, row.want)
			}
		})
	}
}

func TestTheWindowWakesWhenAnOwedReadPassesTheBound(t *testing.T) {
	t.Parallel()
	read := time.Unix(1_700_000_000, 0).UTC()
	now := read.Add(time.Minute)
	pull := func(number int, owed *time.Time) SnapshotPullRequest {
		return SnapshotPullRequest{PullRequest: PullRequest{Number: number}, ReadOwedAt: owed}
	}
	early, late := read.Add(-5*time.Minute), read.Add(-2*time.Minute)
	past := now.Add(-GitHubReadBound - time.Second)
	for _, row := range []struct {
		name  string
		pulls []SnapshotPullRequest
		wake  time.Time
		since []int
	}{
		{name: "no read owed", pulls: []SnapshotPullRequest{pull(1, nil)}, wake: read.Add(GitHubReadBound + time.Nanosecond)},
		{name: "a read owed since before the window's read", pulls: []SnapshotPullRequest{pull(1, &late)}, wake: late.Add(GitHubReadBound + time.Nanosecond)},
		{name: "two reads owed", pulls: []SnapshotPullRequest{pull(1, &late), pull(2, &early)}, wake: early.Add(GitHubReadBound + time.Nanosecond)},
		{name: "a read owed past the bound", pulls: []SnapshotPullRequest{pull(1, &past), pull(2, nil)}, wake: read.Add(GitHubReadBound + time.Nanosecond), since: []int{1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := BuildSnapshot(SnapshotInput{Repo: "o/r", ReadAt: &read, GitHubReadinessCompleteAt: &read, PullRequests: row.pulls}, now)
			var since []int
			for _, p := range s.PullRequests {
				if p.ReadOwedSince != nil {
					since = append(since, p.Number)
				}
			}
			if got := giveWayAt(s, time.Time{}); s.GiveWay || !got.Equal(row.wake) || !slices.Equal(since, row.since) {
				t.Errorf("the window gives way %t, wakes at %s, owes reads past the bound of %v; want a wake at %s and %v",
					s.GiveWay, got, since, row.wake, row.since)
			}
		})
	}
}

// A head waits from the first pass of an unbroken run of passes that found it lacking facts,
// whichever facts; a pass that lacks the repository's or the merge bot's facts keeps every time. A
// queue stay's head waits so too, whatever its verdict, since its queue place is unread, also where
// it is first found while the repository gives way. A head the queue cap keeps (HeadVerdict.Kept)
// does not: the cap keeps only a head whose run is published (keptAsRecorded).
func TestAHeadWaitsFromTheFirstPassThatFoundItWaiting(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0).UTC()
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	lacking := func(facts ...string) HeadVerdict {
		return HeadVerdict{Head: "h", Conclusion: "action_required", PullRequests: []PullRequestVerdict{{Kind: NotJudged, Unread: facts}}}
	}
	prior := map[string]time.Time{"h": at(0), "gone": at(2)}
	staying := Snapshot{PullRequests: []PullRequest{{Number: 1, Head: "h", QueueStay: true}}}
	free := HeadVerdict{Head: "h", Conclusion: "success", PullRequests: []PullRequestVerdict{{Number: 1, Kind: Free}}}
	kept := free
	kept.Kept = true
	for _, row := range []struct {
		name string
		s    Snapshot
		head HeadVerdict
		want map[string]time.Time
	}{
		{"another fact missing now", Snapshot{}, lacking("the GitHub facts of #3"), map[string]time.Time{"h": at(0)}},
		{"every fact read", Snapshot{}, lacking(), map[string]time.Time{}},
		{"a hold known", Snapshot{}, HeadVerdict{Head: "h", Conclusion: "failure", PullRequests: []PullRequestVerdict{{Kind: Held}}}, map[string]time.Time{}},
		{"the bot's facts unread", Snapshot{Bot: &BotFacts{Unread: "the merge bot's groups"}}, lacking(), prior},
		{"the repository given way", Snapshot{Unread: "GitHub", GiveWay: true}, lacking("GitHub"), prior},
		{"a queue stay that lacks no fact", staying, free, map[string]time.Time{"h": at(0)}},
		{"a head the queue cap keeps, lacking no fact", Snapshot{}, kept, map[string]time.Time{}},
		{"a head with no queue stay, lacking no fact", Snapshot{PullRequests: []PullRequest{{Number: 1, Head: "other", QueueStay: true}}}, free, map[string]time.Time{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v := Evaluation{Heads: []HeadVerdict{row.head}}
			if got := waitingSince(row.s, v, prior, at(10)); !maps.EqualFunc(got, row.want, time.Time.Equal) {
				t.Errorf("waiting since %v, want %v", got, row.want)
			}
		})
	}
	fresh := waitingSince(Snapshot{}, Evaluation{Heads: []HeadVerdict{lacking("the GitHub facts of #2")}}, nil, at(10))
	if want := map[string]time.Time{"h": at(10)}; !maps.EqualFunc(fresh, want, time.Time.Equal) {
		t.Errorf("a head first found waiting waits since %v, want %v", fresh, want)
	}
	givingWay := staying
	givingWay.Unread, givingWay.GiveWay = "GitHub", true
	gives := HeadVerdict{Head: "h", Conclusion: "action_required", PullRequests: []PullRequestVerdict{{Number: 1, Kind: GivesWay, Unread: []string{"GitHub"}}}}
	if got, want := waitingSince(givingWay, Evaluation{Heads: []HeadVerdict{gives}}, nil, at(10)), map[string]time.Time{"h": at(10)}; !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("a queue stay first found while the repository gives way waits since %v, want %v", got, want)
	}
}

// A head that waits for young facts and has waited the bound in a row, whichever facts, is marked
// so; the window wakes when the next one reaches the bound. A queue stay's head is marked and woken
// for so too, though it waits for no fact, so that where no run is published there it gets one at
// the bound (TestAQueueStayWithNoRunPostsNotJudgedOnceItHasWaitedTheBound).
func TestAHeadThatWaitsReachesTheBoundWhicheverFacts(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0).UTC()
	now := start.Add(GitHubReadBound)
	young := "the GitHub facts of #3"
	for _, row := range []struct {
		name      string
		since     time.Time
		waits     bool
		stay      bool
		reached   bool
		wakeAfter time.Duration
	}{
		{name: "waited the bound", since: start, waits: true, reached: true},
		{name: "waited ten minutes", since: now.Add(-10 * time.Minute), waits: true, wakeAfter: 5 * time.Minute},
		{name: "no young fact left to wait for", since: start},
		{name: "a queue stay, the bound waited", since: start, stay: true, reached: true},
		{name: "a queue stay, ten minutes waited", since: now.Add(-10 * time.Minute), stay: true, wakeAfter: 5 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := HeadVerdict{Head: "h", Conclusion: "action_required", PullRequests: []PullRequestVerdict{{Kind: NotJudged, Unread: []string{young}}}}
			var stays map[string][]int
			if row.stay {
				h = HeadVerdict{Head: "h", Conclusion: "success", PullRequests: []PullRequestVerdict{{Number: 1, Kind: Free}}}
				stays = map[string][]int{"h": {1}}
			}
			if row.waits {
				h.waitsFor = []string{young}
			}
			v := Evaluation{Heads: []HeadVerdict{h}}
			wake := v.boundHeadWaits(map[string]time.Time{"h": row.since}, stays, now, GitHubReadBound)
			var want time.Time
			if row.wakeAfter > 0 {
				want = now.Add(row.wakeAfter)
			}
			if v.Heads[0].waitedBound != row.reached || !wake.Equal(want) {
				t.Errorf("the head has waited the bound %t, wakes at %s; want %t and %s", v.Heads[0].waitedBound, wake, row.reached, want)
			}
		})
	}
}

// A head that waits for facts posts nothing while a run is posted there, while a run GitHub may
// hold there is unread, or while it has waited less than the bound; a head with no run that has
// waited the bound gets its Not judged run.
func TestAHeadWithNoRunPostsOnceItHasWaitedTheBound(t *testing.T) {
	t.Parallel()
	const fact = "the GitHub facts of #3"
	for _, tc := range []struct {
		name                  string
		posted, unread, bound bool
		create                bool
	}{
		{name: "no run, a young wait"},
		{name: "no run, the bound waited", bound: true, create: true},
		{name: "a posted run, a young wait", posted: true},
		{name: "a posted run, the bound waited", posted: true, bound: true},
		{name: "a run GitHub may hold unread, the bound waited", unread: true, bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := HeadVerdict{Head: "head", Conclusion: unreadConclusion, Title: notJudgedPrefix + "#1 waits for whether #3 holds it; " + fact,
				PullRequests: []PullRequestVerdict{{Number: 1, Kind: NotJudged, Unread: []string{fact}}}, waitsFor: []string{fact}, waitedBound: tc.bound}
			rows := map[string]verdictRow{}
			if tc.posted {
				rows[v.Head] = verdictRow{id: 17, conclusion: "success", title: "No ready pull request of higher delivery rank conflicts with #1", confirmed: true}
			}
			creates, patches, _, _, waiting := planPosts([]HeadVerdict{v}, rows, map[string]bool{v.Head: tc.unread}, nil)
			if tc.create {
				if len(creates) != 1 || len(patches) != 0 || waiting != 0 || creates[0].verdict.Conclusion != unreadConclusion || creates[0].verdict.Title != v.Title {
					t.Fatalf("the plan creates %+v, patches %+v, waits for %d heads; want one Not judged run", creates, patches, waiting)
				}
				return
			}
			if len(creates)+len(patches) != 0 || waiting != 1 {
				t.Fatalf("the plan creates %+v, patches %+v, waits for %d heads; want the head to wait", creates, patches, waiting)
			}
		})
	}
}

// A queue stay's head posts nothing while it has a run, while a run GitHub may hold there is
// unread, or while it has waited less than the bound. With no run and the bound waited, it gets a
// Not judged run: a pass or a hold judged without its queue place becomes "Not judged: #N waits for
// its place in the merge queue", since that place decides it; a verdict that names a missing fact
// already posts as it is, and so does the success of a head where a pull request is confirmed in
// the queue, which no unread place changes. A head the queue cap keeps (HeadVerdict.Kept) with no
// run stays withheld, as before: the cap keeps only a head whose run is published, so the next
// pass, which reads that no run is, does not keep it.
//
// Fails where the plan withholds a run from a queue stay's head for as long as its queue place is
// unread.
func TestAQueueStayWithNoRunPostsNotJudgedOnceItHasWaitedTheBound(t *testing.T) {
	t.Parallel()
	const place = notJudgedPrefix + "#1 waits for its place in the merge queue"
	free := HeadVerdict{Head: "head", Conclusion: "success", Title: "No ready pull request of higher delivery rank conflicts with #1", Summary: "#1: free.",
		PullRequests: []PullRequestVerdict{{Number: 1, Kind: Free}}}
	held := HeadVerdict{Head: "head", Conclusion: "failure", Title: heldPrefix + "#2", Summary: "#1: held by #2.",
		PullRequests: []PullRequestVerdict{{Number: 1, Kind: Held, Holders: []Holder{{Number: 2}}}}}
	lacking := HeadVerdict{Head: "head", Conclusion: unreadConclusion, Title: notJudgedPrefix + "#1 waits for its queue", Summary: "#1: not judged.",
		PullRequests: []PullRequestVerdict{{Number: 1, Kind: NotJudged, Unread: []string{"the queue of #1"}}}, waitsFor: []string{"the queue of #1"}}
	queued := HeadVerdict{Head: "head", Conclusion: "success", Title: "In the merge queue: #3 lands", Summary: "#3: queued.",
		PullRequests: []PullRequestVerdict{{Number: 1, Kind: Free}, {Number: 3, Kind: Queued}}}
	keptFree := free
	keptFree.Kept = true
	staying := map[string][]int{"head": {1}}
	for _, tc := range []struct {
		name           string
		v              HeadVerdict
		stays          map[string][]int
		posted, unread bool
		bound          bool
		conclusion     string
		title          string
	}{
		{name: "a queue stay, no run, a young wait", v: free, stays: staying},
		{name: "a queue stay, no run, the bound waited, a pass", v: free, stays: staying, bound: true, conclusion: unreadConclusion, title: place},
		{name: "a queue stay, no run, the bound waited, a hold", v: held, stays: staying, bound: true, conclusion: unreadConclusion, title: place},
		{name: "a queue stay, no run, the bound waited, a missing fact", v: lacking, stays: staying, bound: true, conclusion: unreadConclusion, title: lacking.Title},
		{name: "a queue stay, no run, the bound waited, a confirmed queue entry", v: queued, stays: staying, bound: true, conclusion: "success", title: queued.Title},
		{name: "a queue stay, a posted run, the bound waited", v: free, stays: staying, posted: true, bound: true},
		{name: "a queue stay, a run GitHub may hold unread, the bound waited", v: free, stays: staying, unread: true, bound: true},
		{name: "kept by the queue cap, no run, the bound waited", v: keptFree, bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := tc.v
			v.waitedBound = tc.bound
			rows := map[string]verdictRow{}
			if tc.posted {
				rows[v.Head] = verdictRow{id: 17, conclusion: "success", title: "In the merge queue: #1 lands", confirmed: true}
			}
			creates, _, _, withheld, _ := planPosts([]HeadVerdict{v}, rows, map[string]bool{v.Head: tc.unread}, tc.stays)
			if tc.title == "" {
				wantWithheld := 1
				if tc.posted {
					wantWithheld = 0
				}
				if len(creates) != 0 || withheld != wantWithheld {
					t.Fatalf("the plan creates %+v and withholds %d heads' runs; want no run created, and %d withheld", creates, withheld, wantWithheld)
				}
				return
			}
			if len(creates) != 1 || withheld != 0 {
				t.Fatalf("the plan creates %+v and withholds %d heads' runs; want one %s run titled %q", creates, withheld, tc.conclusion, tc.title)
			}
			got := creates[0].verdict
			if got.Conclusion != tc.conclusion || got.Title != tc.title {
				t.Fatalf("the plan creates %s %q, want %s %q", got.Conclusion, got.Title, tc.conclusion, tc.title)
			}
			if tc.title == place && (!strings.HasPrefix(got.Summary, settlementNotice) || !strings.Contains(got.Summary, "No check was posted at this commit")) {
				t.Fatalf("the Not judged run's summary is %q, want one that says no check was posted at this commit", got.Summary)
			}
		})
	}
}
