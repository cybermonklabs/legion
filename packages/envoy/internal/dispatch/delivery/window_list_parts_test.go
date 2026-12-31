package delivery

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type partsFeed struct {
	late      bool
	starting  func()
	recording func()
}

func (f *partsFeed) Stream(context.Context) (WindowStream, error) {
	if f.starting != nil {
		f.starting()
	}
	return WindowStream{ID: "stream-1", LastSeq: 10, MaxAge: 72 * time.Hour}, nil
}

func (f *partsFeed) Consumer(context.Context) (WindowConsumer, error) {
	if f.recording != nil {
		f.recording()
	}
	if f.late {
		return WindowConsumer{Bound: true, AckFloor: 9, Pending: 1}, nil
	}
	return WindowConsumer{Bound: true, AckFloor: 10}, nil
}

type partsRig struct {
	r     *WindowReconcile
	fake  *windowTestGitHub
	in    *Intake
	clock *clocktest.Fake
	feed  *partsFeed
	lists []string
}

func newPartsRig(t *testing.T, open ...int) *partsRig {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	rig := &partsRig{r: r, fake: fake, clock: r.clock.(*clocktest.Fake), feed: &partsFeed{},
		in: &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{callsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}}
	r.WithEventFeed(rig.feed).WithEveryPullRequest([]string{callsRepo})
	r.list = windowListLimits{whole: 0, pages: 2, conflicts: windowApprovedMergeableReads, points: windowListPoints, time: windowListTime}
	rig.exec(t, `delete from pull_request_heads`)
	fake.pulls, fake.perPage, fake.listOrder = nil, 1, []int{}
	fake.asked = func(query string, variables map[string]any) {
		if strings.Contains(query, "pullRequests(states:OPEN") {
			cursor, _ := variables["cursor"].(string)
			rig.lists = append(rig.lists, cursor)
		}
	}
	for _, number := range open {
		rig.open(number)
	}
	return rig
}

func (rig *partsRig) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := rig.r.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func (rig *partsRig) now(t *testing.T) time.Time {
	t.Helper()
	now, err := rig.r.windowClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return now
}

func (rig *partsRig) route(t *testing.T, envelope *contracts.Envelope) {
	t.Helper()
	if _, err := rig.in.route(t.Context(), nil, envelope); err != nil {
		t.Fatalf("route %s: %v", envelope.SourceEventID, err)
	}
}

func (rig *partsRig) open(number int) map[string]any {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	pull := windowTestPull(number, "main")
	pull["mergeable"] = "MERGEABLE"
	rig.fake.pulls = append(rig.fake.pulls, pull)
	rig.fake.listOrder = append(rig.fake.listOrder, number)
	rig.fake.direct[number] = pull
	rig.fake.rest[number] = windowRESTPullAt(number, "a change", "main", pull["headRefOid"].(string))
	return pull
}

type partsState struct {
	recorded         bool
	readAt, complete time.Time
	base             string
	cursor           string
	started          time.Time
	owed             bool
}

func (rig *partsRig) state(t *testing.T) partsState {
	t.Helper()
	return rig.stateOf(t, callsRepo)
}

func (rig *partsRig) stateOf(t *testing.T, repo string) partsState {
	t.Helper()
	ctx := t.Context()
	var state partsState
	err := rig.r.pool.QueryRow(ctx, `select read_at, coalesce(complete_read_at, 'epoch'), base_sha from merge_window_repositories where repo = $1`, repo).
		Scan(&state.readAt, &state.complete, &state.base)
	if state.recorded = err == nil; err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if err := rig.r.pool.QueryRow(ctx, `select coalesce(max(list_cursor), ''), coalesce(max(list_started_at), 'epoch') from merge_window_reconcile_attempts where repo = $1`, repo).
		Scan(&state.cursor, &state.started); err != nil {
		t.Fatal(err)
	}
	if state.owed, err = rig.r.windowColdStartOwed(ctx, repo); err != nil {
		t.Fatal(err)
	}
	return state
}

type partsPull struct {
	number         int
	pull           map[string]any
	version        int
	open           bool
	changed, since time.Time
}

func (p *partsPull) label() string { return fmt.Sprintf("v%d", p.version) }

type partsWorld struct {
	*partsRig
	pulls             []*partsPull
	base              int
	bases             int
	round, ended      time.Time
	lastPush, lastGap time.Time
	pages             map[string]bool
	readAgain         bool
	path              []string
}

func (w *partsWorld) say(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Fatalf("%s\nafter %s", fmt.Sprintf(format, args...), strings.Join(w.path, " > "))
}

func (w *partsWorld) set(p *partsPull) {
	w.fake.mu.Lock()
	defer w.fake.mu.Unlock()
	p.pull["labels"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{map[string]any{"name": p.label()}}}
	p.pull["state"], w.fake.rest[p.number]["state"] = "OPEN", "open"
	if !p.open {
		p.pull["state"], w.fake.rest[p.number]["state"] = "CLOSED", "closed"
	}
	w.fake.rest[p.number]["updated_at"] = w.clock.Now().UTC().Format(time.RFC3339)
	w.fake.pulls = nil
	for _, each := range w.pulls {
		if each.open {
			w.fake.pulls = append(w.fake.pulls, each.pull)
		}
	}
}

func (w *partsWorld) add(t *testing.T, number int) {
	t.Helper()
	p := &partsPull{number: number, pull: w.open(number), open: true, changed: w.now(t)}
	p.since = p.changed
	w.pulls = append(w.pulls, p)
	w.set(p)
}

func (w *partsWorld) push(t *testing.T, to int, told bool) {
	t.Helper()
	before := fmt.Sprintf("base-%d", w.base)
	w.base, w.bases, w.lastPush = to, max(w.bases, to), w.now(t)
	after := fmt.Sprintf("base-%d", w.base)
	w.fake.mu.Lock()
	w.fake.base = after
	w.fake.mu.Unlock()
	if told {
		w.route(t, windowBodyEnvelope(t, fmt.Sprintf("push-%d", len(w.path)), "push.branch.main", "push", windowPushBody(before, after, "a.go")))
	}
}

func (w *partsWorld) gap(t *testing.T) {
	w.lastGap = w.now(t)
	if err := recordWindowGap(t.Context(), w.r.pool, callsRepo, "a test"); err != nil {
		t.Error(err)
	}
}

func (w *partsWorld) change(t *testing.T, random *rand.Rand) string {
	t.Helper()
	open := 0
	for _, p := range w.pulls {
		if p.open {
			open++
		}
	}
	at := w.now(t)
	numbers := []int{70, 200, 50, 400, 150, 600, 700, 800}
	p := w.pulls[random.IntN(len(w.pulls))]
	switch random.IntN(8) {
	case 0, 1:
		if !p.open {
			p.open, p.since = true, at
		}
		p.version, p.changed = p.version+1, at
		w.set(p)
		return fmt.Sprintf("changes #%d", p.number)
	case 2:
		if p.open && open == 1 {
			return "nothing"
		}
		p.open, p.since = !p.open, at
		p.version, p.changed = p.version+1, at
		w.set(p)
		return fmt.Sprintf("open=%t #%d", p.open, p.number)
	case 3:
		if len(w.pulls) == len(numbers) {
			return "nothing"
		}
		w.add(t, numbers[len(w.pulls)])
		return fmt.Sprintf("opens #%d", numbers[len(w.pulls)-1])
	case 4:
		w.push(t, w.bases+1, true)
		return "push"
	case 5:
		w.push(t, w.bases+1, false)
		return "push-lost"
	case 6:
		if w.base == 0 {
			return "nothing"
		}
		w.push(t, w.base-1, false)
		return "push-back-lost"
	default:
		w.gap(t)
		return "gap"
	}
}

func (w *partsWorld) pass(t *testing.T, kind string, random *rand.Rand) {
	t.Helper()
	w.path = append(w.path, kind)
	w.clock.Advance(time.Minute)
	before, gap := w.state(t), w.lastGap
	begin := w.now(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.fake.mu.Lock()
	switch kind {
	case "part-fails":
		p := w.pulls[random.IntN(len(w.pulls))]
		w.fake.nodeRefused = map[int]string{p.number: []string{".", "latestOpinionatedReviews"}[random.IntN(2)]}
	case "cursor-refused":
		w.fake.refuseCursor = true
	case "late":
		w.feed.late = true
	case "fails-after":
		w.feed.recording = cancel
	case "gap-in-pass":
		w.feed.recording = func() { w.gap(t); w.feed.recording = nil }
	}
	w.lists = nil
	w.fake.mu.Unlock()
	err := w.r.Repair(ctx)
	w.fake.mu.Lock()
	lists := slices.Clone(w.lists)
	w.fake.nodeRefused, w.fake.refuseCursor = nil, false
	w.fake.mu.Unlock()
	w.feed.late, w.feed.recording = false, nil
	after, end := w.state(t), w.now(t)
	if kind != "part-fails" && kind != "cursor-refused" && kind != "fails-after" && err != nil {
		w.say(t, "a pass failed: %v", err)
	}
	refused := kind == "cursor-refused" && err != nil

	if len(lists) != 0 {
		if before.cursor != "" && !gap.Before(before.started) && lists[0] != "" {
			w.say(t, "H: the pass after a gap goes on with the old round")
		}
		if before.cursor != "" && gap.Before(before.started) && lists[0] != before.cursor {
			w.say(t, "D: the pass read %q and not the place %q of its round", lists[0], before.cursor)
		}
		if lists[0] == "" {
			w.round, w.pages, w.readAgain = begin, map[string]bool{}, false
		}
		for _, cursor := range lists {
			if w.pages[cursor] && !w.readAgain {
				w.say(t, "the page behind %q was read twice in one round", cursor)
			}
			w.pages[cursor] = true
		}
		w.readAgain = err != nil
	} else if before.owed && kind != "fails-after" {
		w.say(t, "an owed read asked for no page")
	}

	ended := after.recorded && !after.complete.Equal(before.complete)
	if ended {
		w.ended = w.round
		w.checkRound(t)
	}
	moved := after.recorded && !after.readAt.Before(begin) && !after.readAt.After(end)
	stands := after.recorded == before.recorded && after.readAt.Equal(before.readAt)
	switch {
	case !ended && !before.recorded:
		if after.recorded {
			w.say(t, "E: the repository is recorded before its first round ended")
		}
	case err != nil:
		if !stands {
			w.say(t, "F: read_at moved from %s to %s in a pass that failed", before.readAt, after.readAt)
		}
	case kind == "late" && !before.recorded:
		if !after.readAt.Equal(after.complete) {
			w.say(t, "F: the first round ended late with read_at %s, not its start %s", after.readAt, after.complete)
		}
	case kind == "late":
		if !stands {
			w.say(t, "F: read_at moved from %s to %s while the events are late", before.readAt, after.readAt)
		}
	case kind != "part-fails" && !moved:
		w.say(t, "F: read_at is %s after a clean pass that ran from %s to %s", after.readAt, begin, end)
	}
	if before.cursor != "" && after.cursor == "" && !ended && !refused && gap.Before(before.started) {
		w.say(t, "D: an open round is lost")
	}
	w.checkOwed(t, after)
}

func (w *partsWorld) checkOwed(t *testing.T, state partsState) {
	t.Helper()
	owed := state.owed || state.base != fmt.Sprintf("base-%d", w.base)
	if !w.lastPush.Before(w.ended) && !owed {
		w.say(t, "C: a push is forgotten")
	}
	if !w.lastGap.Before(w.ended) && !w.lastGap.IsZero() && !owed {
		w.say(t, "C: a gap is forgotten")
	}
	if state.cursor != "" && !owed {
		w.say(t, "D: an open round is dropped")
	}
}

func (w *partsWorld) checkRound(t *testing.T) {
	t.Helper()
	for _, p := range w.pulls {
		var state string
		var labels []string
		var read time.Time
		if err := w.r.pool.QueryRow(t.Context(), `
			select coalesce(max(h.state), ''), coalesce(max(f.labels), '{}'), coalesce(max(f.mergeable_read_at), 'epoch')
			from (values ($1::text, $2::integer)) p(repo, number)
			left join pull_request_heads h using (repo, number) left join pull_request_window_facts f using (repo, number)`,
			callsRepo, p.number).Scan(&state, &labels, &read); err != nil {
			t.Fatal(err)
		}
		switch {
		case !p.since.Before(w.round):
		case !p.open:
			if state == "open" {
				w.say(t, "A: #%d is closed and still stored open", p.number)
			}
		case read.Before(w.round):
			w.say(t, "A: #%d was not read in the round", p.number)
		case p.changed.Before(w.round) && !slices.Contains(labels, p.label()):
			w.say(t, "B: the change of #%d is not stored: %v, not %s", p.number, labels, p.label())
		}
	}
}

// TestEachOpenPullRequestIsReadOnceInEachRound runs random changes of GitHub, lost events and passes that
// fail against the reconcile, and checks after each of them what a round promises:
//
//	A  at its end each pull request that was open during all of it was read in it, and each one that
//	   closed before it is stored closed;
//	B  at its end each change made before it began is stored;
//	C  a push or a gap that no ended round began after is still owed;
//	D  an open round goes on until it ends, or a gap or a refused cursor starts it again;
//	E  the repository is not recorded before its first round ended;
//	F  read_at is the time of the pass after a clean pass, and otherwise does not move;
//	G  with no further change or failure every owed read ends, and read_at moves again;
//	H  the pass after a gap begins a new round.
//
// #50 and #150 were made from older issues: their numbers are lower than those before them in the list.
func TestEachOpenPullRequestIsReadOnceInEachRound(t *testing.T) {
	t.Parallel()
	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 7))
			w := &partsWorld{partsRig: newPartsRig(t), pages: map[string]bool{}}
			w.fake.base = "base-0"
			for _, number := range []int{70, 200, 50} {
				w.add(t, number)
			}
			kinds := []string{"clean", "clean", "clean", "clean", "late", "part-fails", "part-fails", "fails-after", "gap-in-pass", "cursor-refused"}
			for range 60 {
				if random.IntN(10) < 7 {
					w.pass(t, kinds[random.IntN(len(kinds))], random)
					continue
				}
				w.path = append(w.path, w.change(t, random))
				w.checkOwed(t, w.state(t))
			}
			for range 40 {
				w.pass(t, "clean", random)
				if state := w.state(t); !state.owed && state.cursor == "" && state.base == fmt.Sprintf("base-%d", w.base) {
					return
				}
			}
			w.say(t, "G: the read never ends")
		})
	}
}

func (rig *partsRig) review(number int, state string, id int64) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	pull := rig.fake.direct[number]
	nodes := []any{}
	if state != "" {
		nodes = append(nodes, map[string]any{"databaseId": id, "state": state, "submittedAt": "2026-01-01T00:00:00Z",
			"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": pull["headRefOid"]}})
	}
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
}

func (rig *partsRig) approve(t *testing.T, number int, id int64) {
	t.Helper()
	rig.review(number, "APPROVED", id)
	head := fmt.Sprintf("head-%d", number)
	rig.route(t, windowBodyEnvelope(t, fmt.Sprintf("review-%d", id), fmt.Sprintf("pr.%d.review", number), "pull_request_review",
		windowReviewBody(number, id, "alice", "approved", head, head, "2026-01-01T00:00:00Z")))
}

func (rig *partsRig) shut(numbers ...int) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	for _, number := range numbers {
		rig.fake.direct[number]["state"], rig.fake.rest[number]["state"] = "CLOSED", "closed"
		rig.fake.pulls = slices.DeleteFunc(rig.fake.pulls, func(pull map[string]any) bool { return pull["number"] == number })
	}
}

func (rig *partsRig) pushLost(base string) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	rig.fake.base = base
}

func (rig *partsRig) refuse(number int) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	if rig.fake.nodeRefused = nil; number != 0 {
		rig.fake.nodeRefused = map[int]string{number: "latestOpinionatedReviews"}
	}
}

func (rig *partsRig) tryPass(t *testing.T) error {
	t.Helper()
	rig.clock.Advance(WindowReconcileInterval)
	rig.lists = nil
	return rig.r.Repair(t.Context())
}

func (rig *partsRig) pass(t *testing.T) partsState {
	t.Helper()
	if err := rig.tryPass(t); err != nil {
		t.Fatalf("a pass: %v", err)
	}
	return rig.state(t)
}

func (rig *partsRig) round(t *testing.T, most int) partsState {
	t.Helper()
	before := rig.state(t)
	for range most {
		if after := rig.pass(t); after.recorded && !after.complete.Equal(before.complete) {
			return after
		}
	}
	t.Fatalf("no round ended in %d passes: %+v", most, rig.state(t))
	return partsState{}
}

func (rig *partsRig) requireLists(t *testing.T, what string, want ...string) {
	t.Helper()
	if !slices.Equal(rig.lists, want) {
		t.Errorf("%s asked for the pages behind %q, want %q", what, rig.lists, want)
	}
}

func (rig *partsRig) ready(t *testing.T, number int) bool {
	t.Helper()
	read, err := ReadWindow(t.Context(), rig.r.pool, callsRepo)
	if err != nil {
		t.Fatal(err)
	}
	if read.Repository == nil {
		return false
	}
	reviews := windowReviewsOf(read)
	for _, p := range read.PullRequests {
		if p.Head.Number == number {
			return mergewindow.Ready(reviews(windowPullRequest(p), p), read.Repository.RequiredChecks, read.ApprovalCheck).Ready
		}
	}
	return false
}

func TestAReadThatBeganInPartsEndsInParts(t *testing.T) {
	t.Parallel()
	rig := newPartsRig(t, 1, 2, 3, 4, 5)
	rig.r.list.whole = 4
	begun := rig.pass(t)
	rig.requireLists(t, "the first pass", "", "1")
	rig.shut(3, 4, 5)
	ended := rig.pass(t)
	rig.requireLists(t, "the pass after the list became short", "2")
	if begun.cursor != "2" || ended.cursor != "" || !ended.complete.Equal(begun.started) {
		t.Errorf("the round that began at %s with the place %q ended with the complete read %s and the place %q; want it to end as it began",
			begun.started, begun.cursor, ended.complete, ended.cursor)
	}

	for _, number := range []int{13, 14, 15} {
		rig.open(number)
	}
	rig.pushLost("base-2")
	if place := rig.pass(t); place.cursor == "" {
		t.Fatalf("the read after the push has no place: %+v", place)
	}
	rig.exec(t, `update merge_window_repositories set complete_read_at = clock_timestamp(), read_at = clock_timestamp()`)
	if rig.state(t).owed {
		t.Error("the place of a round counts after a release that reads the list whole ended its read")
	}
	rig.pass(t)
	rig.requireLists(t, "the pass after that release")
	rig.pushLost("base-3")
	rig.pass(t)
	rig.requireLists(t, "the pass after the next push", "", "1")
}

func TestAGapStartsTheRoundAgainAndTheWindowKeepsJudging(t *testing.T) {
	t.Parallel()
	gap := func(t *testing.T, rig *partsRig) {
		if err := recordWindowGap(t.Context(), rig.r.pool, "", "a test"); err != nil {
			t.Error(err)
		}
		rig.review(2, "", 0)
	}
	for passes, name := range []string{"before the first part", "between two parts", "in the pass of the last part"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t, 1, 2, 3, 4, 5)
			rig.round(t, 3)
			rig.pushLost("base-2")
			for range passes {
				rig.pass(t)
			}
			if passes == 2 {
				rig.feed.recording = func() { rig.feed.recording = nil; gap(t, rig) }
				rig.pass(t)
			} else {
				gap(t, rig)
			}
			var at time.Time
			if err := rig.r.pool.QueryRow(t.Context(), `select max(recorded_at) from merge_window_event_gaps`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			if !rig.ready(t, 2) || !rig.state(t).owed {
				t.Fatal("control: the gap owes no read, or the window knows of the approval that it lost")
			}
			before := rig.state(t)
			after := rig.pass(t)
			rig.requireLists(t, "the pass after the gap", "", "1")
			for !after.complete.After(at) {
				if !after.readAt.After(before.readAt) || !rig.ready(t, 5) {
					t.Fatalf("read_at went from %s to %s, and #5 is ready: %t; want the window to go on judging", before.readAt, after.readAt, rig.ready(t, 5))
				}
				if rig.ready(t, 2) {
					t.Fatal("#2 is still ready after the pass that read it again")
				}
				before, after = after, rig.pass(t)
			}
		})
	}

	t.Run("the base moves away and back with no event", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5)
		rig.round(t, 3)
		rig.pushLost("base-2")
		rig.pass(t)
		rig.pushLost("base-3")
		rig.pass(t)
		rig.pushLost("base-2")
		if ended := rig.round(t, 1); !ended.owed || ended.base != "base-2" {
			t.Errorf("after the round the stored base is %q and a new read is owed: %t; want base-2 and true", ended.base, ended.owed)
		}
	})

	t.Run("the pass of the last part fails before it records", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5)
		rig.round(t, 3)
		rig.pushLost("base-2")
		rig.pass(t)
		before := rig.pass(t)
		ctx, cancel := context.WithCancel(t.Context())
		rig.feed.recording = cancel
		err := rig.r.Repair(ctx)
		rig.feed.recording = nil
		if after := rig.state(t); err == nil || after.cursor != before.cursor || !after.complete.Equal(before.complete) {
			t.Fatalf("the pass that failed answered %v and left %+v, want the place %+v", err, after, before)
		}
		if ended := rig.round(t, 1); !ended.complete.Equal(before.started) {
			t.Errorf("the round ended as %s, want its start %s", ended.complete, before.started)
		}
		rig.requireLists(t, "the pass after it", before.cursor)
	})

	t.Run("late events and a repair that is not read", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5)
		rig.round(t, 3)
		for _, late := range []bool{true, false} {
			rig.pushLost(fmt.Sprintf("base late=%t", late))
			rig.pass(t)
			before := rig.pass(t)
			if rig.feed.late = late; !late {
				rig.open(99)
				rig.shut(99)
				rig.refuse(99)
				if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 99, windowRepairMarker); err != nil {
					t.Fatal(err)
				}
			}
			ended := rig.round(t, 1)
			if !ended.readAt.Equal(before.readAt) {
				t.Errorf("late=%t: read_at moved from %s to %s in the pass that ended the round", late, before.readAt, ended.readAt)
			}
			rig.feed.late = false
			rig.refuse(0)
			if next := rig.pass(t); !next.readAt.After(ended.readAt) {
				t.Errorf("late=%t: read_at stays at %s in the clean pass after the round", late, next.readAt)
			}
		}
	})
}

func TestAFirstRoundLeavesTheRepositoryNotRead(t *testing.T) {
	t.Parallel()
	row := func(t *testing.T, rig *partsRig) string {
		t.Helper()
		var row string
		if err := rig.r.pool.QueryRow(t.Context(), `select coalesce(max(to_jsonb(w)::text), 'none') from merge_window_repositories w`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("an older row %t", older), func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t, 1, 2, 3, 4, 5)
			if older {
				rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', clock_timestamp() - interval '1 day')`, callsRepo)
			}
			before := row(t, rig)
			rig.pass(t)
			if after := row(t, rig); after != before {
				t.Errorf("the first part left the repository's row as %s, want %s", after, before)
			}
			rig.pushLost("base-2")
			rig.route(t, windowBodyEnvelope(t, "push-2", "push.branch.main", "push", windowPushBody("base", "base-2", "a.go")))
			before = row(t, rig)
			rig.pass(t)
			if after := row(t, rig); after != before {
				t.Errorf("the second part left the repository's row as %s, want %s", after, before)
			}
			if ended := rig.round(t, 1); !ended.owed || ended.base != "base-2" || !rig.ready(t, 5) {
				t.Errorf("after the first round: %+v, and #5 is ready: %t; want base-2, the next round owed for the push, and #5 ready", ended, rig.ready(t, 5))
			}
			rig.pass(t)
			rig.requireLists(t, "the pass after the first round", "", "1")
		})
	}
}

func TestTheFirstReadOfANewRepositoryKeepsItsPace(t *testing.T) {
	t.Parallel()
	const open = 250
	for _, row := range []struct {
		name   string
		most   int
		change func(t *testing.T, rig *partsRig)
	}{
		{"no head row", open * 15 / 100 / 5, func(t *testing.T, rig *partsRig) {
			rig.pass(t)
			pages := 0
			rig.fake.beforeList = func() {
				if pages++; pages == 2 {
					rig.clock.Advance(windowPassTimeout)
				}
			}
			if err := rig.tryPass(t); err == nil {
				t.Fatal("control: the pass that a deploy cuts succeeded")
			}
			rig.fake.beforeList = nil
		}},
		{"half of the head rows", 3, func(t *testing.T, rig *partsRig) {
			seedOpenHeads(t, t.Context(), rig.r.pool, open/2)
		}},
		{"no merge bot", 1, func(_ *testing.T, rig *partsRig) {
			rig.r.WithEveryPullRequest(nil)
			for number := 1; number <= open; number++ {
				if number%10 != 0 {
					rig.review(number, "", 0)
				}
			}
		}},
		{"60 that never answer by REST", open / (windowFirstRoundHeads - windowFirstRoundWaitingHeads), func(_ *testing.T, rig *partsRig) {
			for number := 1; number <= 60; number++ {
				delete(rig.fake.rest, number)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t)
			rig.r.list.pages, rig.fake.perPage = windowListPages, 40
			for number := 1; number <= open; number++ {
				rig.open(number)
			}
			before := map[string]int{}
			passes, most := 0, 0
			count := func() {
				rig.fake.mu.Lock()
				defer rig.fake.mu.Unlock()
				read := 0
				for key, reads := range rig.fake.restRead {
					read += reads - before[key]
					before[key] = reads
				}
				most = max(most, read)
			}
			rig.fake.beforeQueue = func() { count(); passes++ }
			row.change(t, rig)
			for state := rig.state(t); !state.recorded; state = rig.pass(t) {
				if passes == 2*row.most {
					break
				}
			}
			count()
			if state := rig.state(t); !state.recorded || passes > row.most {
				t.Errorf("the first round ended in %d passes: %t; want at most %d", passes, state.recorded, row.most)
			}
			if most > windowFirstRoundHeads || most == 0 {
				t.Errorf("a pass read %d pull requests by REST, want at most %d", most, windowFirstRoundHeads)
			}
			rig.fake.mu.Lock()
			defer rig.fake.mu.Unlock()
			twice := 0
			for number := range rig.fake.rest {
				if rig.fake.restRead[fmt.Sprintf("%s#%d", callsRepo, number)] > 1 {
					twice++
				}
			}
			if twice > 1 {
				t.Errorf("%d pull requests that answer were read more than once by REST, want at most the one that the cut pass read", twice)
			}
			t.Logf("%d passes, at most %d REST reads in one", passes, most)
		})
	}
}

func TestARefusedPullRequestHoldsItsPart(t *testing.T) {
	t.Parallel()
	t.Run("a pull request", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		before := rig.round(t, 3)
		rig.pushLost("base-2")
		place := rig.pass(t)
		rig.refuse(4)
		rig.fake.mu.Lock()
		rig.fake.direct[6]["isDraft"] = true
		rig.fake.mu.Unlock()
		if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 6, windowRepairMarker); err != nil {
			t.Fatal(err)
		}
		recordWindowView(t, t.Context(), rig.r.pool, 1, "head-1", windowRecord(2, windowRecordRun{"ci-ok", 9, "failure"}))
		for i := range 4 {
			if err := rig.tryPass(t); err == nil {
				t.Fatal("a pass whose part GitHub refused succeeded")
			}
			after := rig.state(t)
			if after.cursor != place.cursor || !after.readAt.Equal(place.readAt) || !after.complete.Equal(before.complete) {
				t.Errorf("after refused pass %d: %+v, want the place and read_at of %+v", i+1, after, place)
			}
			if got := windowHeadAndDraft(t, t.Context(), rig.r.pool, 6); got != "head=head-6 draft=true" || len(windowRepairNumbers(t, rig.r)) != 0 {
				t.Errorf("after refused pass %d the owed repair of #6 is not read: %s", i+1, got)
			}
			if !rig.ready(t, 1) {
				t.Errorf("after refused pass %d the CI view of #1 is not mended", i+1)
			}
		}
		rig.refuse(0)
		if ended := rig.round(t, 2); !ended.complete.Equal(place.started) {
			t.Errorf("the round ended as %s, want its start %s", ended.complete, place.started)
		}
	})
	t.Run("the cursor", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		rig.round(t, 3)
		rig.exec(t, `update merge_window_repositories set complete_read_at = complete_read_at - interval '61 minutes'`)
		rig.pass(t)
		rig.pushLost("base-2")
		if stored := rig.pass(t); stored.base != "base-2" || stored.cursor == "" {
			t.Fatalf("control: the second part left %+v, want base-2 and a place", stored)
		}
		rig.exec(t, `update merge_window_repositories set complete_read_at = (select list_started_at from merge_window_reconcile_attempts) - interval '1 microsecond'`)
		rig.fake.refuseCursor = true
		if err := rig.tryPass(t); err == nil {
			t.Fatal("a pass whose cursor GitHub refused succeeded")
		}
		rig.fake.refuseCursor = false
		if after := rig.state(t); after.cursor != "" || !after.owed {
			t.Errorf("after the refusal: %+v, want no place and the read for the push owed", after)
		}
		rig.pass(t)
		rig.requireLists(t, "the pass after the refusal", "", "1")
	})
}
