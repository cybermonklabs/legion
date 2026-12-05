package mergewindow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// capped is a window of acme/widgets whose queue cap is limit and whose merge queue holds
// entries, front first.
func capped(limit int, entries []mergewindow.QueueEntry, prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	s := window(prs...)
	s.QueueCap, s.Queue = limit, entries
	return s
}

// inQueue is a merge queue that holds pull requests numbers, front first, each at its head h<n>,
// with no merge group built for any of them.
func inQueue(numbers ...int) []mergewindow.QueueEntry {
	entries := make([]mergewindow.QueueEntry, len(numbers))
	for k, n := range numbers {
		entries[k] = mergewindow.QueueEntry{Number: n, Head: headOf(n)}
	}
	return entries
}

// queuedPulls is pull requests numbers, each in the merge queue at P2.
func queuedPulls(numbers ...int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, len(numbers))
	for k, n := range numbers {
		prs[k] = pull(n, issueRank(2, "ACME", "Q"), queued)
	}
	return prs
}

// approvedAt dates every approval of a pull request at.
func approvedAt(at time.Time) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		for k := range p.Approvals {
			p.Approvals[k].At = at
		}
	}
}

// evaluate is Evaluate of s with every conflict question answered clean but those edges name.
func evaluate(s mergewindow.Snapshot, edges ...edge) mergewindow.Evaluation {
	return mergewindow.Evaluate(s, answer(s, edges...))
}

// requireLine fails the test unless #n's line holds every phrase of says.
func requireLine(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, says ...string) {
	t.Helper()
	_, v := verdictOf(t, verdicts, n)
	for _, said := range says {
		if !strings.Contains(v.Line, said) {
			t.Fatalf("#%d's line %q does not say %q", n, v.Line, said)
		}
	}
}

// With a cap of 3 and two entries in the queue, one place is free: of three ready pull requests
// every other rule frees, the highest-ranked gets a success, and the other two wait, each naming
// the wait, the queue's length, the cap and how many pull requests wait above it. The two in the
// queue keep their success.
func TestQueueCapFreesTheHighestRankedReadyPullRequestForEachFreePlace(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2), pull(10, issueRank(2, "ACME", "M")), pull(11, issueRank(1, "ACME", "M")), pull(12, issueRank(3, "ACME", "M")))
	v := evaluate(capped(3, inQueue(1, 2), prs...)).Heads
	requireKind(t, v, 11, mergewindow.Free, freeTitle(11))
	requireKind(t, v, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and no pull request waits above #10")
	requireKind(t, v, 12, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and 1 pull request waits above #12")
	requireLine(t, v, 10, "waits for the queue cap", "the queue holds 2 entries", "its cap is 3", "no pull request waits above it")
	requireLine(t, v, 12, "waits for the queue cap", "the queue holds 2 entries", "its cap is 3", "1 pull request waits above it")
	requireKind(t, v, 1, mergewindow.Queued, queuedTitle(1))
	requireKind(t, v, 2, mergewindow.Queued, queuedTitle(2))
}

// A queue at its cap frees no ready pull request, however high its rank.
func TestQueueCapFreesNoReadyPullRequestWhileTheQueueIsAtItsCap(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2, 3), pull(10, issueRank(0, "ACME", "A")))
	v := evaluate(capped(3, inQueue(1, 2, 3), prs...)).Heads
	requireKind(t, v, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and no pull request waits above #10")
	_, wait := verdictOf(t, v, 10)
	if wait.Wait != (mergewindow.CapWait{Length: 3, Cap: 3}) {
		t.Fatalf("#10 waits on %+v, want the queue's 3 entries at a cap of 3 with none above it", wait.Wait)
	}
}

// When an entry leaves the queue, the next ready pull request by rank gets a success, and the
// others still wait, each counting the ones above it.
func TestQueueCapFreesTheNextByRankWhenAnEntryLeaves(t *testing.T) {
	t.Parallel()
	waiting := []mergewindow.PullRequest{pull(10, issueRank(2, "ACME", "M")), pull(11, issueRank(1, "ACME", "M")), pull(12, issueRank(3, "ACME", "M"))}
	full := evaluate(capped(3, inQueue(1, 2, 3), append(queuedPulls(1, 2, 3), waiting...)...)).Heads
	requireKind(t, full, 11, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and no pull request waits above #11")
	requireKind(t, full, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and 1 pull request waits above #10")
	requireKind(t, full, 12, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and 2 pull requests wait above #12")

	oneLeft := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), waiting...)...)).Heads
	requireKind(t, oneLeft, 11, mergewindow.Free, freeTitle(11))
	requireKind(t, oneLeft, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and no pull request waits above #10")
	requireKind(t, oneLeft, 12, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and 1 pull request waits above #12")

	twoLeft := evaluate(capped(3, inQueue(1), append(queuedPulls(1), waiting...)...)).Heads
	requireKind(t, twoLeft, 11, mergewindow.Free, freeTitle(11))
	requireKind(t, twoLeft, 10, mergewindow.Free, freeTitle(10))
	requireKind(t, twoLeft, 12, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 1 entry, its cap is 3, and no pull request waits above #12")
}

// A pull request already in the queue keeps its success, even when the queue holds more than its
// cap, as it may the first time a cap applies.
func TestQueueCapKeepsTheSuccessOfAPullRequestInTheQueue(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2, 3, 4, 5), pull(10, issueRank(0, "ACME", "A")))
	v := evaluate(capped(3, inQueue(1, 2, 3, 4, 5), prs...)).Heads
	for n := 1; n <= 5; n++ {
		requireKind(t, v, n, mergewindow.Queued, queuedTitle(n))
	}
	requireKind(t, v, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 5 entries, its cap is 3, and no pull request waits above #10")
}

// The cap frees by delivery rank, never by arrival: a lower-ranked pull request that became
// ready first waits while a higher-ranked one that became ready later takes the free place.
func TestQueueCapRanksByDeliveryRankNotByArrival(t *testing.T) {
	t.Parallel()
	early, late := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	prs := append(queuedPulls(1, 2), pull(20, issueRank(3, "ACME", "M"), approvedAt(early)), pull(21, issueRank(1, "ACME", "M"), approvedAt(late)))
	v := evaluate(capped(3, inQueue(1, 2), prs...)).Heads
	requireKind(t, v, 21, mergewindow.Free, freeTitle(21))
	requireKind(t, v, 20, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and no pull request waits above #20")
}

// At equal rank, the pull request that became ready first, by the time of the approval that
// makes it ready, takes the place; at the same time the lower number does; a time no record holds
// comes after every time one does.
func TestQueueCapBreaksATieAtEqualRankByReadySinceThenNumber(t *testing.T) {
	t.Parallel()
	nine, ten := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	same, otherProject := issueRank(1, "ACME", "M"), issueRank(1, "OTHER", "A")
	for _, row := range []struct {
		name       string
		a, b       mergewindow.PullRequest
		free, wait int
	}{
		{"the earlier approval", pull(30, same, approvedAt(ten)), pull(31, same, approvedAt(nine)), 31, 30},
		{"the earlier approval across projects", pull(30, same, approvedAt(ten)), pull(31, otherProject, approvedAt(nine)), 31, 30},
		{"the lower number at one time", pull(30, same, approvedAt(nine)), pull(31, same, approvedAt(nine)), 30, 31},
		{"a known time before an unknown one", pull(30, same), pull(31, same, approvedAt(ten)), 31, 30},
	} {
		t.Run(row.name, func(t *testing.T) {
			v := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), row.a, row.b)...)).Heads
			requireKind(t, v, row.free, mergewindow.Free, freeTitle(row.free))
			requireKind(t, v, row.wait, mergewindow.WaitsForCap, "")
		})
	}
}

// Every entry of the queue counts against the cap: one a client put in against a held verdict,
// and one GitHub names no pull request for, as much as one the window freed.
func TestQueueCapCountsAnEntryPutInAgainstAHeldVerdict(t *testing.T) {
	t.Parallel()
	entries := inQueue(1, 2, 3)
	entries[2].AgainstHeld = true
	prs := append(queuedPulls(1, 2, 3), pull(10, issueRank(0, "ACME", "A")))
	v := evaluate(capped(3, entries, prs...)).Heads
	requireKind(t, v, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and no pull request waits above #10")

	unnamed := append(inQueue(1, 2), mergewindow.QueueEntry{Head: "h99"})
	v = evaluate(capped(3, unnamed, append(queuedPulls(1, 2), pull(10, issueRank(0, "ACME", "A")))...)).Heads
	requireKind(t, v, 10, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and no pull request waits above #10")
}

// With a cap and no read of the queue recorded, the queue's length is not known, so no ready pull
// request is freed for it: each is Not judged, naming the queue.
func TestQueueCapNotJudgesWhileTheQueueWasNeverRead(t *testing.T) {
	t.Parallel()
	s := capped(3, nil, pull(10, issueRank(0, "ACME", "A")))
	s.QueueUnread = "the merge queue of acme/widgets"
	requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: the merge queue of acme/widgets")
}

// A snapshot holds the queue its last recorded read found, and names the queue as not read where
// no read of it is recorded, as before the first one: an empty queue read and a queue never read
// are not one fact. A recorded read older than the repository's last complete read, which a
// replica of an older release can make without recording the queue, or older than
// GitHubReadBound, is not read either.
func TestQueueCapReadsTheQueueTheSnapshotRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	in := mergewindow.SnapshotInput{Repo: "acme/widgets", ReadAt: &now, DefaultBranch: "main", BaseSHA: "base", Queue: inQueue(1, 2)}
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with no read of the queue recorded, QueueUnread = %q", s.QueueUnread)
	}
	in.QueueReadAt = &now
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "" || !slices.Equal(s.Queue, inQueue(1, 2)) {
		t.Fatalf("with a read of the queue recorded, the snapshot's queue is %+v, unread %q; want %+v", s.Queue, s.QueueUnread, inQueue(1, 2))
	}
	before := now.Add(-time.Second)
	in.QueueReadAt = &before
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with the queue read before the last complete read, QueueUnread = %q", s.QueueUnread)
	}
	old := now.Add(-mergewindow.GitHubReadBound - time.Second)
	in.ReadAt, in.QueueReadAt = &old, &old
	if s := mergewindow.BuildSnapshot(in, now.Add(-mergewindow.GitHubReadBound/2)); s.QueueUnread != "" {
		t.Fatalf("with the queue read within the bound, QueueUnread = %q", s.QueueUnread)
	}
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with the queue read past the bound, QueueUnread = %q", s.QueueUnread)
	}
	in.ReadAt, in.QueueReadAt, in.Queue = &now, &now, nil
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "" || len(s.Queue) != 0 {
		t.Fatalf("with an empty queue read, the snapshot's queue is %+v, unread %q; want none, read", s.Queue, s.QueueUnread)
	}
}

// A recorded queue read older than the repository's last complete read is a length the window
// cannot trust: under a cap, a ready pull request is Not judged rather than freed on it.
func TestQueueCapNotJudgesOnAQueueReadOlderThanTheLastCompleteRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	stale := now.Add(-time.Minute)
	s := mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: "acme/widgets", ReadAt: &now, DefaultBranch: "main", BaseSHA: "base",
		RequiredChecks: []string{"ci-ok"}, Queue: inQueue(), QueueReadAt: &stale,
		PullRequests: []mergewindow.SnapshotPullRequest{{PullRequest: pull(10, mergewindow.DeliveryRank{}), CheckedAt: &now}}}, now)
	s.QueueCap = 3
	requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: the merge queue of acme/widgets")
}

// A repository with no cap is judged as before the cap: every ready pull request the other rules
// free gets a success, however long its queue.
func TestQueueCapLeavesARepositoryWithNoCapAsItWas(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2, 3, 4), pull(10, issueRank(2, "ACME", "M")), pull(11, issueRank(1, "ACME", "M")))
	e := evaluate(capped(0, inQueue(1, 2, 3, 4), prs...))
	requireKind(t, e.Heads, 10, mergewindow.Free, freeTitle(10))
	requireKind(t, e.Heads, 11, mergewindow.Free, freeTitle(11))
	for _, a := range e.Admissions {
		if a.Kind != mergewindow.Free {
			t.Fatalf("admission %+v with no cap, want every candidate freed", a)
		}
	}
}

// The cap judges what every other rule leaves free: a held pull request stays held and takes no
// place, so the free place goes to the next ready one.
func TestQueueCapAppliesAfterEveryOtherRule(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2), pull(50, issueRank(1, "ACME", "M")), pull(51, issueRank(0, "ACME", "M")), pull(52, issueRank(2, "ACME", "M")))
	v := evaluate(capped(3, inQueue(1, 2), prs...), edge{headOf(50), headOf(51)}).Heads
	requireKind(t, v, 50, mergewindow.Held, "Held by #51", 51)
	requireKind(t, v, 51, mergewindow.Free, freeTitle(51))
	requireKind(t, v, 52, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and no pull request waits above #52")
}

// Under a cap, a pull request that is not ready but that every other rule frees takes a place
// only after every ready one has one, by rank, then number, and else waits: a success it held
// while a ready pull request waited would let it in the moment it turns ready, ahead of the ready
// one and past the cap.
func TestQueueCapGivesAPullRequestThatIsNotReadyOnlyAPlaceNoReadyOneTakes(t *testing.T) {
	t.Parallel()
	notReady := func(n, priority int) mergewindow.PullRequest {
		return pull(n, issueRank(priority, "ACME", "M"), approvedEarlier)
	}
	full := evaluate(capped(3, inQueue(1, 2, 3), append(queuedPulls(1, 2, 3), notReady(60, 0), pull(61, issueRank(2, "ACME", "M")))...)).Heads
	requireKind(t, full, 61, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and no pull request waits above #61")
	requireKind(t, full, 60, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 3 entries, its cap is 3, and 1 pull request waits above #60")

	one := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), notReady(60, 0), pull(61, issueRank(2, "ACME", "M")))...)).Heads
	requireKind(t, one, 61, mergewindow.Free, freeTitle(61))
	requireKind(t, one, 60, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and no pull request waits above #60")

	two := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), notReady(60, 2), notReady(62, 1), pull(61, issueRank(3, "ACME", "M")))...)).Heads
	requireKind(t, two, 61, mergewindow.Free, freeTitle(61))
	requireKind(t, two, 62, mergewindow.Free, freeTitle(62))
	requireKind(t, two, 60, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 4, and no pull request waits above #60")

	room := evaluate(capped(5, inQueue(1, 2), append(queuedPulls(1, 2), notReady(60, 0), pull(61, issueRank(2, "ACME", "M")))...)).Heads
	requireKind(t, room, 60, mergewindow.Free, freeTitle(60))
	requireKind(t, room, 61, mergewindow.Free, freeTitle(61))
}

// Two ready pull requests at one head share its check, so the head takes a place for each, and
// waits whole while fewer places are free; a lower-ranked head behind it waits too, though one
// place is free.
func TestQueueCapGivesASharedHeadAPlaceForEachReadyPullRequestAtIt(t *testing.T) {
	t.Parallel()
	shared := []mergewindow.PullRequest{pull(40, issueRank(1, "ACME", "M")), pull(41, issueRank(1, "ACME", "M"), atHead(headOf(40))), pull(42, issueRank(2, "ACME", "M"))}
	short := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), shared...)...)).Heads
	requireKind(t, short, 40, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and no pull request waits above #40")
	requireKind(t, short, 41, mergewindow.WaitsForCap, "")
	requireKind(t, short, 42, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 3, and 2 pull requests wait above #42")

	room := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), shared...)...)).Heads
	requireKind(t, room, 40, mergewindow.Free, freeTitle(40))
	requireKind(t, room, 41, mergewindow.Free, "")
	requireKind(t, room, 42, mergewindow.WaitsForCap, "Waiting for the queue cap: the queue holds 2 entries, its cap is 4, and no pull request waits above #42")
}

// A rank not read is above none and below none. While the places are fewer than the ready pull
// requests, one whose effective rank holds a rank not read, here the rank a ready upper layer
// lends its lower layer, is Not judged, naming that rank: it takes no place and displaces no one.
// With a place for each, every one is freed and no rank is compared.
func TestQueueCapNotJudgesARankNotReadOnlyWhilePlacesAreShort(t *testing.T) {
	t.Parallel()
	lower := pull(30, issueRank(2, "ACME", "M"), layerOf(7, "main"))
	upper := pull(31, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #31"}, layerOf(7, "b30"))
	other := pull(40, issueRank(3, "ACME", "M"))
	short := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...)).Heads
	requireKind(t, short, 30, mergewindow.NotJudged, "Not judged: the Dispatch issue of #31")
	requireKind(t, short, 40, mergewindow.Free, freeTitle(40))

	room := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...)).Heads
	requireKind(t, room, 30, mergewindow.Free, freeTitle(30))
	requireKind(t, room, 40, mergewindow.Free, freeTitle(40))
}

// Evaluate answers the admission list beside the verdicts: every pull request the other rules
// free, freed ones first, in the order the cap gives places, each with its reason, and none
// already in the queue.
func TestQueueCapAnswersTheRankedAdmissionList(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2), pull(10, issueRank(2, "ACME", "M")), pull(11, issueRank(1, "ACME", "M")), pull(12, issueRank(3, "ACME", "M")))
	got := evaluate(capped(3, inQueue(1, 2), prs...)).Admissions
	want := []struct {
		number int
		kind   mergewindow.VerdictKind
		reason string
	}{
		{11, mergewindow.Free, "the queue holds 2 entries and its cap is 3"},
		{10, mergewindow.WaitsForCap, "no pull request waits above it"},
		{12, mergewindow.WaitsForCap, "1 pull request waits above it"},
	}
	if len(got) != len(want) {
		t.Fatalf("admissions %+v, want %d of them", got, len(want))
	}
	for k, w := range want {
		if got[k].Number != w.number || got[k].Kind != w.kind || got[k].Head != headOf(w.number) || !strings.Contains(got[k].Reason, w.reason) {
			t.Fatalf("admission %d = %+v, want #%d kind %d at %s, its reason saying %q", k, got[k], w.number, w.kind, headOf(w.number), w.reason)
		}
	}
	if slices.ContainsFunc(got, func(a mergewindow.Admission) bool { return a.Number == 1 || a.Number == 2 }) {
		t.Fatalf("admissions %+v name a pull request already in the queue", got)
	}
}
