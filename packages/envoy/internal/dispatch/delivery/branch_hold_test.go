package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	reaskRepo   = "acme/widgets"
	reaskBranch = "main"
	reaskRepoID = 3130
)

var (
	reaskCommit = strings.Repeat("c", 40)
	reaskStart  = time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
)

func reaskAt(minute int) time.Time { return reaskStart.Add(time.Duration(minute) * time.Minute) }

// reaskWorld is one Dispatch that reads whether main of acme/widgets carries one commit: its own
// database, its own fake GitHub and its own process cache (Branches). GitHub's main moves at each push
// that the test makes, whether or not the world's intake applies the push.
type reaskWorld struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	fake     *fakeGitHub
	client   *githubapp.Client
	branches *Branches
	in       *Intake
	lookups  *installationLookups
	logs     func() []map[string]any

	mu                sync.Mutex
	head              int
	landed            bool
	during            func()
	compares, charged int64
}

// newReaskWorld makes a world. holds false is main: the same code with holds switched off.
func newReaskWorld(t *testing.T, holds bool) *reaskWorld {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	w := &reaskWorld{t: t, ctx: ctx, pool: pool, fake: newFakeGitHub(t)}
	var buffer lockedBuffer
	w.branches = &Branches{log: slog.New(slog.NewJSONHandler(&buffer, nil)), noHolds: !holds}
	w.logs = func() []map[string]any { return loggedRecords(&buffer) }
	w.lookups = countLookups(t, w.fake, reaskRepo)
	w.fake.handle("GET /repos/acme/widgets/compare/{basehead}", w.compare)
	w.client = w.fake.newTestClient()
	w.in = &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	return w
}

// compare answers GitHub's comparison of main with the commit. Its ETag names GitHub's main and
// whether the commit landed, so a conditional request that names it gets 304, which GitHub does not
// charge.
func (w *reaskWorld) compare(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	during := w.during
	w.during = nil
	w.mu.Unlock()
	if during != nil {
		during()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.compares++
	etag := fmt.Sprintf(`"main-%d-%t"`, w.head, w.landed)
	if r.Header.Get("If-None-Match") == etag {
		rw.WriteHeader(http.StatusNotModified)
		return
	}
	w.charged++
	rw.Header().Set("ETag", etag)
	status := "diverged"
	if w.landed {
		status = "behind"
	}
	mustEncode(w.t, rw, map[string]any{"status": status})
}

// duringAsk runs do inside the next comparison, before GitHub answers it.
func (w *reaskWorld) duringAsk(do func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.during = do
}

func (w *reaskWorld) asked() (total, charged int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.compares, w.charged
}

func (w *reaskWorld) total() int64 {
	total, _ := w.asked()
	return total
}

// push moves GitHub's main, and lands the commit on it where lands says so. apply has the world's
// intake apply the push too, as its delivery would.
func (w *reaskWorld) push(apply, lands bool) error {
	w.mu.Lock()
	w.head++
	head := w.head
	w.landed = w.landed || lands
	w.mu.Unlock()
	if !apply {
		return nil
	}
	return w.applyPush(fmt.Sprintf("reask-push-%d", head), head)
}

func (w *reaskWorld) mustPush(apply, lands bool) {
	w.t.Helper()
	if err := w.push(apply, lands); err != nil {
		w.t.Fatal(err)
	}
}

func (w *reaskWorld) applyPush(delivery string, head int) error {
	if _, failures := w.in.eventApply().push(withDeliveryID(w.ctx, delivery), nil, map[string]string{
		"ref": "refs/heads/" + reaskBranch, "repo": reaskRepo, "after": fmt.Sprintf("%040x", head),
	}); failures != nil {
		return fmt.Errorf("apply the push %s: %v", delivery, failures)
	}
	return nil
}

func (w *reaskWorld) endAuthority(delivery string, change dispatchgithub.AuthorityChange) error {
	applied, _, err := w.in.endGitHubAuthority(withDeliveryID(w.ctx, delivery), change)
	if err == nil && !applied {
		err = fmt.Errorf("the authority event %s was not applied", delivery)
	}
	return err
}

// read is a writer's read where writer says so, and a read-only caller's otherwise.
func (w *reaskWorld) read(at time.Time, writer bool) (BranchAnswer, StoredBranchObservation) {
	var carry *BranchCarry
	if !writer {
		carry = &BranchCarry{}
	}
	return w.branches.ObserveCommitOnBranch(w.ctx, nil, w.pool, w.client, HeadAnswers{}, carry, reaskRepo, reaskBranch, reaskCommit, at, nil)
}

type reaskRow struct {
	found, onBranch bool
	checkedAt       time.Time
}

func (w *reaskWorld) row() reaskRow {
	w.t.Helper()
	stored, found, err := readBranchCommit(w.ctx, w.pool, reaskRepo, reaskBranch, reaskCommit)
	if err != nil {
		w.t.Fatal(err)
	}
	return reaskRow{found: found, onBranch: stored.OnBranch, checkedAt: stored.CheckedAt.UTC()}
}

// generation reads one generation, found false where it has no row. It reports an error rather than
// failing the test, so a fake GitHub's handler can call it too.
func (w *reaskWorld) generation(query string, args ...any) (int64, bool, error) {
	var generation int64
	err := w.pool.QueryRow(w.ctx, query, args...).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return generation, err == nil, err
}

func (w *reaskWorld) mustGeneration(query string, args ...any) (int64, bool) {
	w.t.Helper()
	generation, found, err := w.generation(query, args...)
	if err != nil {
		w.t.Fatal(err)
	}
	return generation, found
}

const (
	reaskPushGeneration       = `select generation from branch_push_generations where repo = $1 and branch = $2`
	reaskRepositoryGeneration = `select generation from github_repository_generations where repository = $1`
)

func (w *reaskWorld) pushGeneration() (int64, bool) {
	return w.mustGeneration(reaskPushGeneration, reaskRepo, reaskBranch)
}

func (w *reaskWorld) repositoryGeneration() (int64, bool) {
	return w.mustGeneration(reaskRepositoryGeneration, reaskRepo)
}

// decisions are the compare decision lines the world's Branches wrote.
func (w *reaskWorld) decisions() []map[string]any {
	var lines []map[string]any
	for _, record := range w.logs() {
		if record["msg"] == "dispatch: compare decision" {
			lines = append(lines, record)
		}
	}
	return lines
}

func (w *reaskWorld) lastDecision() map[string]any {
	w.t.Helper()
	lines := w.decisions()
	if len(lines) == 0 {
		w.t.Fatal("the world wrote no compare decision line")
	}
	return lines[len(lines)-1]
}

func (w *reaskWorld) cacheDefaultBranch(at time.Time) {
	w.branches.put(nil, reaskRepo, githubapp.RepositoryAnswer{DefaultBranch: reaskBranch, FullName: reaskRepo, ID: reaskRepoID}, RepositoryReadable, at)
}

// reaskBusyPushes are the times of GitHub's pushes in the busy test: one to two minutes apart, and none
// in the quiet stretches, each from its first minute up to its last.
func reaskBusyPushes(quiet [][2]int) []time.Duration {
	var pushes []time.Duration
	gap := 2 * time.Minute
	for at := 30 * time.Second; at < 120*time.Minute; at += gap {
		gap = 3*time.Minute - gap
		if !slices.ContainsFunc(quiet, func(stretch [2]int) bool {
			return at >= time.Duration(stretch[0])*time.Minute && at < time.Duration(stretch[1])*time.Minute
		}) {
			pushes = append(pushes, at)
		}
	}
	return pushes
}

// TestABusyRepositoryAsksGitHubNoMoreThanMain runs two worlds over two hours of the same GitHub: head,
// and main (the same code with holds switched off, Branches.noHolds). GitHub's main moves every one to
// two minutes, but for quiet stretches of 8, 12 and 20 minutes: a stretch of pushes alone lets no
// answer hold, since every five minutes hold a push, and in a quiet stretch an answer holds and then
// ends at the push that ends the stretch. The commit lands on main at the push that ends the last one.
// A writer reads every minute, and a read-only caller half a minute later every other minute. Main's
// reads do not depend on pushes, so the main world's intake applies none; head's applies each. At
// every read head has sent GitHub no more compare requests than main, both answer the same, and
// after each writer's read head's row has main's on_branch and checked_at, since a held writer's read
// moves checked_at as main's ask did.
func TestABusyRepositoryAsksGitHubNoMoreThanMain(t *testing.T) {
	t.Parallel()
	head, main := newReaskWorld(t, true), newReaskWorld(t, false)
	head.mustPush(true, false)
	main.mustPush(false, false)
	pushes := reaskBusyPushes([][2]int{{20, 28}, {50, 62}, {80, 100}})
	landing := slices.IndexFunc(pushes, func(at time.Duration) bool { return at >= 100*time.Minute })
	next := 0
	for step := time.Duration(0); step < 120*time.Minute; step += 30 * time.Second {
		for ; next < len(pushes) && pushes[next] <= step; next++ {
			head.mustPush(true, next == landing)
			main.mustPush(false, next == landing)
		}
		writer := step%time.Minute == 0
		if !writer && int(step/time.Minute)%2 == 1 {
			continue
		}
		at := reaskStart.Add(step)
		headAnswer, _ := head.read(at, writer)
		mainAnswer, _ := main.read(at, writer)
		if headAnswer != mainAnswer {
			t.Fatalf("at %s (writer %t) head answered %s and main %s, want the same", step, writer, headAnswer, mainAnswer)
		}
		if h, m := head.total(), main.total(); h > m {
			t.Fatalf("at %s (writer %t) head has sent %d compare requests in all and main %d, want no more than main", step, writer, h, m)
		}
		if writer {
			if h, m := head.row(), main.row(); h != m {
				t.Fatalf("at %s head's row is %+v and main's %+v, want main's on_branch and checked_at", step, h, m)
			}
		}
	}
	headTotal, headCharged := head.asked()
	mainTotal, mainCharged := main.asked()
	for _, count := range []struct {
		what       string
		head, main int64
	}{
		{"compare requests", headTotal, mainTotal},
		{"charged compare requests (not 304)", headCharged, mainCharged},
		{"installation token mints", head.fake.tokenMints.Load(), main.fake.tokenMints.Load()},
		{"installation lookups", int64(head.lookups.of(reaskRepo)), int64(main.lookups.of(reaskRepo))},
	} {
		t.Logf("%s: head %d, main %d", count.what, count.head, count.main)
		if count.head > count.main {
			t.Errorf("head sent %d %s over the two hours and main %d, want no more than main", count.head, count.what, count.main)
		}
	}
	held := 0
	for _, line := range head.decisions() {
		if line["decision"] == "held" {
			held++
		}
	}
	if held == 0 || headTotal >= mainTotal {
		t.Errorf("head held %d reads and sent %d compare requests to main's %d: the schedule let no answer hold", held, headTotal, mainTotal)
	}
	if answer, _ := head.read(reaskAt(120), true); answer != BranchCarries {
		t.Errorf("at the end head answers %s, want carries: the commit landed", answer)
	}
}

// TestAQuietRepositoryAsksOnceUntil55MinutesAfterTheAsk: Dispatch applied a push of main before the
// reads, and none comes in the hour of reads, one a minute. Head asks at the first read and at the one
// 55 minutes later, and holds between them; main asks every five minutes. Both answer that main does
// not carry the commit.
func TestAQuietRepositoryAsksOnceUntil55MinutesAfterTheAsk(t *testing.T) {
	t.Parallel()
	head, main := newReaskWorld(t, true), newReaskWorld(t, false)
	head.mustPush(true, false)
	main.mustPush(false, false)
	var headAsks, mainAsks []int
	for minute := range 60 {
		headBefore, mainBefore := head.total(), main.total()
		headAnswer, _ := head.read(reaskAt(minute), true)
		mainAnswer, _ := main.read(reaskAt(minute), true)
		if headAnswer != BranchDoesNotCarry || mainAnswer != BranchDoesNotCarry {
			t.Fatalf("at minute %d head answered %s and main %s, want does not carry from both", minute, headAnswer, mainAnswer)
		}
		if head.total() > headBefore {
			headAsks = append(headAsks, minute)
		}
		if main.total() > mainBefore {
			mainAsks = append(mainAsks, minute)
		}
		if head.total() > main.total() {
			t.Fatalf("at minute %d head has sent %d compare requests and main %d, want no more than main", minute, head.total(), main.total())
		}
	}
	if want := []int{0, 55}; !slices.Equal(headAsks, want) {
		t.Errorf("head asked GitHub at minutes %v, want %v", headAsks, want)
	}
	if want := []int{0, 5, 10, 15, 20, 25, 30, 35, 40, 45, 50, 55}; !slices.Equal(mainAsks, want) {
		t.Errorf("main asked GitHub at minutes %v, want %v", mainAsks, want)
	}
}

// TestAnAppliedPushEndsTheHold: a push that lands the commit ends the hold, and the first read past
// five minutes asks and answers carries, as main's read at that minute does.
func TestAnAppliedPushEndsTheHold(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	w.mustPush(true, false)
	w.read(reaskAt(0), true)
	w.read(reaskAt(5), true)
	if asked := w.total(); asked != 1 {
		t.Fatalf("the reads at minutes 0 and 5 sent %d compare requests, want one: the read at minute 5 holds", asked)
	}
	w.mustPush(true, true)
	if answer, _ := w.read(reaskAt(6), true); answer != BranchDoesNotCarry || w.total() != 1 {
		t.Fatalf("the read at minute 6 answered %s with %d compare requests in all, want does not carry from the row refreshed at minute 5", answer, w.total())
	}
	answer, _ := w.read(reaskAt(10), true)
	if asked := w.total(); asked != 2 || answer != BranchCarries {
		t.Fatalf("once the push was applied the read at minute 10 answered %s with %d compare requests in all, want carries from a second request", answer, asked)
	}
	if reason := w.lastDecision()["reason"]; reason != holdPushMoved {
		t.Errorf("the read at minute 10 logged the reason %v, want %q", reason, holdPushMoved)
	}
}

// TestAnAuthorityEventEndsTheHold: an authority event that the intake applies for the repository, by
// name (a rename or a transfer) or by its GitHub id (the shape of an installation's repositories
// removed), ends a hold that started before it.
func TestAnAuthorityEventEndsTheHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change dispatchgithub.AuthorityChange
	}{
		{"by name", dispatchgithub.AuthorityChange{Repositories: []string{reaskRepo}}},
		{"an access removal by repository id", dispatchgithub.AuthorityChange{RepositoryIDs: []int64{reaskRepoID}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newReaskWorld(t, true)
			githubtest.SeedGeneration(t, w.pool, reaskRepo, reaskRepoID)
			w.mustPush(true, false)
			w.read(reaskAt(0), true)
			w.read(reaskAt(5), true)
			if asked := w.total(); asked != 1 {
				t.Fatalf("the reads at minutes 0 and 5 sent %d compare requests, want one: the read at minute 5 holds", asked)
			}
			if err := w.endAuthority("reask-authority", row.change); err != nil {
				t.Fatal(err)
			}
			w.read(reaskAt(10), true)
			if asked := w.total(); asked != 2 {
				t.Fatalf("once the authority event was applied the read at minute 10 left %d compare requests in all, want 2", asked)
			}
			if reason := w.lastDecision()["reason"]; reason != holdRepositoryMoved {
				t.Errorf("the read at minute 10 logged the reason %v, want %q", reason, holdRepositoryMoved)
			}
		})
	}
}

// TestABranchWithNoAppliedPushAsksAsMainDoes: where Dispatch has applied no push of the branch, no
// answer holds, and head asks every five minutes as main does.
func TestABranchWithNoAppliedPushAsksAsMainDoes(t *testing.T) {
	t.Parallel()
	head, main := newReaskWorld(t, true), newReaskWorld(t, false)
	for minute := range 20 {
		head.read(reaskAt(minute), true)
		main.read(reaskAt(minute), true)
		if h, m := head.total(), main.total(); h != m {
			t.Fatalf("at minute %d head has sent %d compare requests and main %d, want the same", minute, h, m)
		}
	}
	if asked := head.total(); asked != 4 {
		t.Errorf("head sent %d compare requests over 20 minutes, want 4", asked)
	}
	if reason := head.lastDecision()["reason"]; reason != holdNoPushGeneration {
		t.Errorf("head's last decision logged the reason %v, want %q", reason, holdNoPushGeneration)
	}
}

// TestTheHoldEndsFiftyFiveMinutesAfterTheAsk is limit 1: a read-only read a second before 55 minutes
// past the ask holds, and the one at 55 minutes asks.
func TestTheHoldEndsFiftyFiveMinutesAfterTheAsk(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	w.mustPush(true, false)
	w.read(reaskAt(0), true)
	w.read(reaskStart.Add(55*time.Minute-time.Second), false)
	if asked := w.total(); asked != 1 {
		t.Fatalf("the read-only read a second before minute 55 left %d compare requests in all, want one: it holds", asked)
	}
	w.read(reaskStart.Add(55*time.Minute), false)
	if asked := w.total(); asked != 2 {
		t.Fatalf("the read-only read at minute 55 left %d compare requests in all, want 2: the hold ends 55 minutes past the ask", asked)
	}
	if reason := w.lastDecision()["reason"]; reason != holdPastItsBound {
		t.Errorf("the read at minute 55 logged the reason %v, want %q", reason, holdPastItsBound)
	}
}

// TestAPushDuringTheAskEndsTheHold: the intake applies a push while the ask runs. The row keeps the
// push generation read before the ask, so the next read past five minutes asks.
func TestAPushDuringTheAskEndsTheHold(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	w.mustPush(true, false)
	w.duringAsk(func() {
		if err := w.push(true, false); err != nil {
			t.Error(err)
		}
	})
	w.read(reaskAt(0), true)
	w.read(reaskAt(5), true)
	if asked := w.total(); asked != 2 {
		t.Fatalf("the reads at minutes 0 and 5 sent %d compare requests, want 2: the push during the first ask ends the hold", asked)
	}
	if reason := w.lastDecision()["reason"]; reason != holdPushMoved {
		t.Errorf("the read at minute 5 logged the reason %v, want %q", reason, holdPushMoved)
	}
}

// TestAnAuthorityEventDuringTheAskEndsTheHold: the repository has no generation row before the first
// ask, so the ask starts one, and the intake applies a rename or transfer (by name) or an event by
// GitHub id between that moment and GitHub's answer. A row that no read has given an id is moved by
// every event that names ids. The next read past five minutes asks.
func TestAnAuthorityEventDuringTheAskEndsTheHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change dispatchgithub.AuthorityChange
	}{
		{"a rename by name", dispatchgithub.AuthorityChange{Repositories: []string{reaskRepo}}},
		{"an event by repository id", dispatchgithub.AuthorityChange{RepositoryIDs: []int64{reaskRepoID}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newReaskWorld(t, true)
			w.mustPush(true, false)
			w.duringAsk(func() {
				if err := w.endAuthority("reask-authority", row.change); err != nil {
					t.Error(err)
				}
			})
			w.read(reaskAt(0), true)
			if generation, found := w.repositoryGeneration(); !found || generation != 1 {
				t.Fatalf("the repository's generation is %d (row %t), want 1: started at the ask and moved once", generation, found)
			}
			w.read(reaskAt(5), true)
			if asked := w.total(); asked != 2 {
				t.Fatalf("the reads at minutes 0 and 5 sent %d compare requests, want 2: the event during the first ask ends the hold", asked)
			}
			if reason := w.lastDecision()["reason"]; reason != holdRepositoryMoved {
				t.Errorf("the read at minute 5 logged the reason %v, want %q", reason, holdRepositoryMoved)
			}
		})
	}
}

// TestTheFirstAskStartsTheRepositoryGeneration: a repository with no generation row gets one at a
// writer's first ask, before GitHub answers, and the next read past five minutes holds. A read-only
// caller's ask records no answer, so it starts none.
func TestTheFirstAskStartsTheRepositoryGeneration(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	w.mustPush(true, false)
	if _, found := w.repositoryGeneration(); found {
		t.Fatal("the test's database holds a generation of acme/widgets before any ask")
	}
	var started atomic.Bool
	w.duringAsk(func() {
		_, found, err := w.generation(reaskRepositoryGeneration, reaskRepo)
		if err != nil {
			t.Error(err)
		}
		started.Store(found)
	})
	w.read(reaskAt(0), true)
	if !started.Load() {
		t.Fatal("GitHub was asked before the repository had a generation row")
	}
	w.read(reaskAt(5), true)
	if asked := w.total(); asked != 1 {
		t.Fatalf("the reads at minutes 0 and 5 sent %d compare requests, want one: the read at minute 5 holds on the generation the ask started", asked)
	}
	if decision := w.lastDecision()["decision"]; decision != "held" {
		t.Errorf("the read at minute 5 logged the decision %v, want held", decision)
	}

	reader := newReaskWorld(t, true)
	reader.mustPush(true, false)
	reader.read(reaskAt(0), false)
	if asked := reader.total(); asked != 1 {
		t.Fatalf("the read-only read sent %d compare requests, want one", asked)
	}
	if _, found := reader.repositoryGeneration(); found {
		t.Error("a read-only caller's ask made a generation row of acme/widgets")
	}
}

// TestThePrefetchHoldsWhereTheReadHolds: the prefetch of a results read asks GitHub nothing where the
// read would hold, and the read then answers the held answer without a request. After a push, a
// prefetch past five minutes asks.
func TestThePrefetchHoldsWhereTheReadHolds(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	w.mustPush(true, false)
	w.read(reaskAt(0), true)
	prefetch := func(at time.Time) *BranchComparison {
		w.cacheDefaultBranch(at)
		return w.branches.PrefetchDefaultBranchCommit(w.ctx, w.pool, w.client, HeadAnswers{}, nil, reaskRepo, reaskBranch, reaskCommit, at)
	}
	fetched := prefetch(reaskAt(5))
	if fetched == nil || !fetched.held || w.total() != 1 {
		t.Fatalf("the prefetch at minute 5 answered %+v with %d compare requests in all, want a held answer and one request", fetched, w.total())
	}
	answer, _ := w.branches.ObserveCommitOnBranch(w.ctx, nil, w.pool, w.client, HeadAnswers{}, nil, reaskRepo, reaskBranch, reaskCommit, reaskAt(5), fetched)
	if answer != BranchDoesNotCarry || w.total() != 1 {
		t.Fatalf("the read with the held prefetch answered %s with %d compare requests in all, want does not carry and one request", answer, w.total())
	}
	w.mustPush(true, false)
	fetched = prefetch(reaskAt(10))
	if fetched == nil || fetched.held || w.total() != 2 {
		t.Fatalf("the prefetch at minute 10 answered %+v with %d compare requests in all, want an asked answer and 2 requests", fetched, w.total())
	}
}

// TestStillCurrentHoldsAcrossAHoldAndEndsAtAPush: a read-only read's held answer is still current past
// five minutes while it holds, and not once an applied push ends the hold.
func TestStillCurrentHoldsAcrossAHoldAndEndsAtAPush(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	w.mustPush(true, false)
	w.read(reaskAt(0), true)
	answer, observed := w.read(reaskAt(7), false)
	if answer != BranchDoesNotCarry || w.total() != 1 {
		t.Fatalf("the read-only read at minute 7 answered %s with %d compare requests in all, want a held does not carry", answer, w.total())
	}
	if current, err := observed.StillCurrent(w.ctx, w.pool, reaskRepo, reaskCommit, reaskAt(8)); err != nil || !current {
		t.Fatalf("at minute 8 the held answer is current %t (%v), want current while it holds", current, err)
	}
	w.mustPush(true, false)
	if current, err := observed.StillCurrent(w.ctx, w.pool, reaskRepo, reaskCommit, reaskAt(9)); err != nil || current {
		t.Fatalf("at minute 9 the held answer is current %t (%v), want not current once a push ended the hold", current, err)
	}
}

// TestTheHoldLinesNameTheirFields: the intake's line for an applied push and the line of each compare
// decision, asked and held, with their fields.
func TestTheHoldLinesNameTheirFields(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	w := newReaskWorld(t, true)
	w.branches.log = logger
	w.mustPush(true, false)
	w.read(reaskAt(0), true)
	w.read(reaskAt(5), true)
	var pushes, decisions []map[string]any
	for _, record := range logs() {
		switch record["msg"] {
		case "dispatch delivery: applied a push":
			pushes = append(pushes, record)
		case "dispatch: compare decision":
			decisions = append(decisions, record)
		}
	}
	if len(pushes) != 1 {
		t.Fatalf("the intake wrote %d lines of an applied push, want one: %v", len(pushes), pushes)
	}
	for field, want := range map[string]any{"delivery_guid": "reask-push-1", "repo": reaskRepo, "branch": reaskBranch, "generation": float64(1)} {
		if got := pushes[0][field]; got != want {
			t.Errorf("the line of the applied push has %s %v, want %v", field, got, want)
		}
	}
	if len(decisions) != 2 {
		t.Fatalf("the reads wrote %d compare decision lines, want 2: %v", len(decisions), decisions)
	}
	for index, want := range []map[string]any{
		{"decision": "asked", "reason": holdNoRow, "repo": reaskRepo, "branch": reaskBranch, "commit": reaskCommit, "push_generation": float64(1), "repository_generation": float64(0)},
		{"decision": "held", "repo": reaskRepo, "branch": reaskBranch, "commit": reaskCommit, "push_generation": float64(1), "repository_generation": float64(0), "asked_at": reaskStart.Format(time.RFC3339)},
	} {
		for field, value := range want {
			if got := decisions[index][field]; got != value {
				t.Errorf("compare decision line %d has %s %v, want %v", index+1, field, got, value)
			}
		}
	}
	if _, reason := decisions[1]["reason"]; reason {
		t.Errorf("the held line names a reason: %v", decisions[1])
	}
}

// TestARepeatedPushDeliveryCountsOnce: a delivery that the intake receives again claims nothing, so
// it adds nothing to the branch's push generation.
func TestARepeatedPushDeliveryCountsOnce(t *testing.T) {
	t.Parallel()
	w := newReaskWorld(t, true)
	for range 2 {
		if err := w.applyPush("reask-repeated", 1); err != nil {
			t.Fatal(err)
		}
	}
	if generation, found := w.pushGeneration(); !found || generation != 1 {
		t.Fatalf("the branch's push generation is %d (row %t) after one delivery received twice, want 1", generation, found)
	}
	if err := w.applyPush("reask-next", 2); err != nil {
		t.Fatal(err)
	}
	if generation, _ := w.pushGeneration(); generation != 2 {
		t.Errorf("the branch's push generation is %d once another delivery was applied, want 2", generation)
	}
}
