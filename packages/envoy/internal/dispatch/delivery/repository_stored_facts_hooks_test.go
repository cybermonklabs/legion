//go:build testhooks

package delivery

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// readStartClock is a repositoryFactsClock for a process whose wall clock is not the database's. It
// reads the database's time as production does, and measures the time a read has taken from
// readStart, the read's start on Go's monotonic clock, whatever wall-clock time the read carries as
// readAt. Go cannot make a time.Time whose wall clock is off and whose monotonic reading is true, so
// a test passes the wall-clock time as readAt and the true start here.
type readStartClock struct{ readStart time.Time }

func (readStartClock) databaseNow(ctx context.Context, pool *store.Pool) (time.Time, error) {
	return databaseFactsClock{}.databaseNow(ctx, pool)
}

func (c readStartClock) since(time.Time) time.Duration { return time.Since(c.readStart) }

func (readStartClock) clearTime() *time.Time { return nil }

// heldNamesClock holds recordRepositoryNames at its first step, the read of the database's time, until
// release, and closes entered when a write is there. Past the hold it reads the database's and Go's
// clocks as production does.
type heldNamesClock struct {
	entered, release chan struct{}
	enter            sync.Once
}

func (c *heldNamesClock) databaseNow(ctx context.Context, pool *store.Pool) (time.Time, error) {
	c.enter.Do(func() { close(c.entered) })
	select {
	case <-c.release:
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	}
	return databaseFactsClock{}.databaseNow(ctx, pool)
}

func (*heldNamesClock) since(readAt time.Time) time.Duration { return time.Since(readAt) }

func (*heldNamesClock) clearTime() *time.Time { return nil }

// observed_from is at or before the database's time at which the read began, whether the process's
// wall clock runs 30 s ahead of the database's or 30 s behind it: it comes from the database's clock
// and the read's duration on Go's monotonic clock (here 2 s), not from the wall-clock readAt.
func TestObservedFromIsNoLaterThanTheReadsStartOnTheDatabaseClock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	for _, c := range []struct {
		repo string
		skew time.Duration
	}{{"acme/ahead", 30 * time.Second}, {"acme/behind", -30 * time.Second}} {
		// The read began 2 s ago on Go's monotonic clock, and GitHub has just answered it.
		readStart := time.Now().Add(-2 * time.Second)
		// readStart was taken before this statement began, so on the database's clock the read began
		// before began.
		began := databaseTime(t, ctx, pool).Add(-2 * time.Second)
		readAt := readStart.Add(c.skew)
		answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: c.repo}
		if err := recordRepositoryBranch(ctx, pool, broker, c.repo, answer.DefaultBranch, readAt); err != nil {
			t.Fatalf("%s: record the branch: %v", c.repo, err)
		}
		if err := recordRepositoryNames(withFactsClock(ctx, readStartClock{readStart: readStart}), pool, c.repo, answer, readAt); err != nil {
			t.Fatalf("%s: record the names: %v", c.repo, err)
		}
		row := requireFactsRow(t, ctx, pool, c.repo, c.repo)
		requireNamed(t, c.repo, row, answer)
		if row.observedFrom.After(began) {
			t.Errorf("%s, the process's wall clock %s off the database's: observed_from is %s, later than %s, the database's time at which the read began at the latest",
				c.repo, c.skew, row.observedFrom.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano))
		}
		if row.observedFrom.Before(began.Add(-10 * time.Second)) {
			t.Errorf("%s, the process's wall clock %s off the database's: observed_from is %s, more than 10 s before %s: it follows the wall clock, not the database's",
				c.repo, c.skew, row.observedFrom.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano))
		}
	}
}

// In a process whose wall clock runs 30 s ahead of the database's, a read begins, a clear applies
// while it is in flight, and the read lands. The clear's named_at is before the read's wall-clock
// time, so only the recorded clear, compared with observed_from on the database's clock, can refuse
// the read's names; it does. A read that begins after the clear in the same process names the row.
func TestAClearWhileTheReadIsInFlightFencesItWhateverTheWallClockSays(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	earlier := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: repo}
	storeRead(t, ctx, pool, broker, repo, earlier, time.Now().Add(-time.Hour))
	requireNamed(t, "setup: an earlier read", requireFactsRow(t, ctx, pool, "setup: an earlier read", repo), earlier)
	// The read began 2 s before the clear on Go's monotonic clock; the process's wall clock said 30 s later.
	readStart := time.Now().Add(-2 * time.Second)
	readAt := readStart.Add(30 * time.Second)
	clearRepositoryFacts(t, ctx, pool, github.AuthorityChange{RepositoryIDs: []int64{7}, Repositories: []string{repo}})
	clearedAt, found := factClearTime(t, ctx, pool, "name", repo)
	if !found {
		t.Fatalf("the clear recorded no clear of %s", repo)
	}
	inFlight := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo, Fork: true}
	if err := recordRepositoryBranch(ctx, pool, broker, repo, inFlight.DefaultBranch, readAt); err != nil {
		t.Fatalf("record the in-flight read's branch: %v", err)
	}
	if landed := requireFactsRow(t, ctx, pool, "after the in-flight read's branch", repo); landed.branch != "trunk" ||
		landed.namedAt == nil || !landed.namedAt.Before(landed.readAt) {
		t.Fatalf("setup: the row holds %s; want the branch trunk and the clear's named_at before the read's wall-clock read_at", landed)
	}
	if err := recordRepositoryNames(withFactsClock(ctx, readStartClock{readStart: readStart}), pool, repo, inFlight, readAt); err != nil {
		t.Fatalf("record the in-flight read's names: %v", err)
	}
	if row := requireFactsRow(t, ctx, pool, "after the in-flight read's names", repo); row.paired || row.fork != nil || row.fullName != nil {
		t.Fatalf("a read that began before the clear, in a process whose wall clock runs 30 s ahead, left the row %s; want no names", row)
	}
	afterDatabaseTime(t, ctx, pool, clearedAt)
	laterStart := time.Now()
	laterAt := laterStart.Add(30 * time.Second)
	later := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo}
	if err := recordRepositoryBranch(ctx, pool, broker, repo, later.DefaultBranch, laterAt); err != nil {
		t.Fatalf("record the later read's branch: %v", err)
	}
	if err := recordRepositoryNames(withFactsClock(ctx, readStartClock{readStart: laterStart}), pool, repo, later, laterAt); err != nil {
		t.Fatalf("record the later read's names: %v", err)
	}
	requireNamed(t, "a read that began after the clear", requireFactsRow(t, ctx, pool, "after the later read", repo), later)
}

// The names are written after the process keeps its answer: while a writer's read holds at its names
// write, a second read of the repository in the same process takes the first read's answer from the
// process cache and sends GitHub nothing, as main's does.
func TestTheNamesAreWrittenAfterTheProcessAnswerLands(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo}
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, answer)
	})
	client := fake.newTestClient()
	clock := &heldNamesClock{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(clock.release) })
	t.Cleanup(release)
	branches, write, now := &Branches{}, &BranchWrite{Pool: pool, Broker: events.NewBroker()}, time.Now()
	type landing struct {
		branch string
		read   RepositoryRead
	}
	first := make(chan landing, 1)
	go func() {
		branch, read := branches.DefaultBranchOf(withFactsClock(ctx, clock), client, write, repo, now)
		first <- landing{branch, read}
	}()
	select {
	case <-clock.entered:
	case got := <-first:
		t.Fatalf("setup: the first read ended (%q, %v) without a write of what GitHub named the repository", got.branch, got.read)
	}
	branch, read := branches.DefaultBranchOf(ctx, client, write, repo, now)
	sent := reads.Load()
	release()
	got := <-first
	if branch != "trunk" || read != RepositoryReadable || sent != 1 {
		t.Fatalf("a second read while the first read's names write is held = %q, %v, with %d reads of GitHub in all; want the first read's trunk, %v, and its 1 read",
			branch, read, sent, RepositoryReadable)
	}
	if got.branch != "trunk" || got.read != RepositoryReadable {
		t.Fatalf("the first read = %q, %v; want trunk, %v", got.branch, got.read, RepositoryReadable)
	}
	requireNamed(t, "the first read once its names write was let go", requireFactsRow(t, ctx, pool, "after the first read", repo), answer)
}

// Two reads whose readAt fall in the same microsecond are one read_at to the database. Read A writes
// the old branch main alone at that microsecond; a clear applies; read B at the same microsecond
// answers trunk and new names. Main's upsert keeps A's branch, since B's read_at is not later, and
// B's names are refused: they would pair with A's branch. The process's wall clock runs a minute
// ahead of the database's, so the clear's named_at is before read_at, and B's read begins after the
// clear on the database's clock, so only the check of the branch refuses B's names.
func TestTwoReadsAtTheSameMicrosecondNeverPairTheNewNamesWithTheOldBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	microsecond := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	atA, atB := microsecond.Add(100*time.Nanosecond), microsecond.Add(400*time.Nanosecond)
	if err := recordRepositoryBranch(ctx, pool, broker, repo, "main", atA); err != nil {
		t.Fatalf("record read A's branch: %v", err)
	}
	clearRepositoryFacts(t, ctx, pool, github.AuthorityChange{RepositoryIDs: []int64{7}, Repositories: []string{repo}})
	clearedAt, found := factClearTime(t, ctx, pool, "name", repo)
	if !found {
		t.Fatalf("the clear recorded no clear of %s", repo)
	}
	readB := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: "acme/gadgets", Fork: true}
	if err := recordRepositoryBranch(ctx, pool, broker, repo, readB.DefaultBranch, atB); err != nil {
		t.Fatalf("record read B's branch: %v", err)
	}
	if row := requireFactsRow(t, ctx, pool, "after read B's branch", repo); row.branch != "main" || !row.readAt.Equal(microsecond) ||
		row.namedAt == nil || !row.namedAt.Before(row.readAt) {
		t.Fatalf("setup: after read B's branch the row holds %s; want read A's branch main read at %s, and the clear's named_at before it",
			row, microsecond.Format(time.RFC3339Nano))
	}
	afterDatabaseTime(t, ctx, pool, clearedAt)
	if err := recordRepositoryNames(withFactsClock(ctx, readStartClock{readStart: time.Now()}), pool, repo, readB, atB); err != nil {
		t.Fatalf("record read B's names: %v", err)
	}
	if row := requireFactsRow(t, ctx, pool, "after read B's names", repo); row.paired || row.fork != nil || row.fullName != nil {
		t.Fatalf("read B's names beside read A's branch at the same microsecond left the row %s; want no names", row)
	}
	atC := microsecond.Add(time.Microsecond + 100*time.Nanosecond)
	if err := recordRepositoryBranch(ctx, pool, broker, repo, readB.DefaultBranch, atC); err != nil {
		t.Fatalf("record the next microsecond's branch: %v", err)
	}
	if err := recordRepositoryNames(withFactsClock(ctx, readStartClock{readStart: time.Now()}), pool, repo, readB, atC); err != nil {
		t.Fatalf("record the next microsecond's names: %v", err)
	}
	requireNamed(t, "the same answer beside its own branch a microsecond later", requireFactsRow(t, ctx, pool, "after the next microsecond's read", repo), readB)
}

// Two forced reads of one repository's facts by writers of one process: the first is held in its
// names write while the second lands with another id, name and branch. Each returns the branch and
// facts of its own read. The first's caller looks for id 7 as the results read does (checkkit's
// currentName), so it reads no other name of the repository: GitHub is sent the two reads alone.
func TestAFreshFactsReadReturnsItsOwnReadWhileAnotherRefreshLands(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, alias = "acme/old", "acme/alias"
	first := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: "acme/new"}
	second := githubapp.RepositoryAnswer{ID: 8, DefaultBranch: "trunk", FullName: "acme/old"}
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	answer, sent := first, []string{}
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.Path)
		current := answer
		mu.Unlock()
		mustEncode(t, w, current)
	})
	// GitHub answers the other name with the repository that was renamed to acme/new.
	fake.handle("GET /repos/"+alias, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.Path)
		mu.Unlock()
		mustEncode(t, w, first)
	})
	client := fake.newTestClient()
	branches, write := &Branches{}, &BranchWrite{Pool: pool, Broker: events.NewBroker()}
	type freshRead struct {
		name, branch string
		read         RepositoryRead
		facts        RepositoryFacts
	}
	// findID reads each name in turn until one answers id, as currentName does.
	findID := func(ctx context.Context, id int64) freshRead {
		var got freshRead
		for _, name := range []string{repo, alias} {
			got = freshRead{name: name}
			got.branch, got.read, got.facts = branches.FreshRepositoryFacts(ctx, client, write, nil, name, time.Now())
			if got.read == RepositoryReadable && got.facts.ID == id {
				break
			}
		}
		return got
	}
	clock := &heldNamesClock{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(clock.release) })
	t.Cleanup(release)
	held := make(chan freshRead, 1)
	go func() { held <- findID(withFactsClock(ctx, clock), first.ID) }()
	select {
	case <-clock.entered:
	case got := <-held:
		t.Fatalf("setup: the first read ended (%+v) without a write of what GitHub named the repository", got)
	}
	mu.Lock()
	answer = second
	mu.Unlock()
	landed := freshRead{name: repo}
	landed.branch, landed.read, landed.facts = branches.FreshRepositoryFacts(ctx, client, write, nil, repo, time.Now())
	release()
	got := <-held
	if want := (freshRead{name: repo, branch: "main", read: RepositoryReadable, facts: RepositoryFacts{Renamed: true, FullName: "acme/new", ID: 7}}); got != want {
		t.Errorf("the held read returned %+v; want its own read, %+v", got, want)
	}
	if want := (freshRead{name: repo, branch: "trunk", read: RepositoryReadable, facts: RepositoryFacts{FullName: "acme/old", ID: 8}}); landed != want {
		t.Errorf("the read that landed while the first was held returned %+v; want its own read, %+v", landed, want)
	}
	mu.Lock()
	reads := slices.Clone(sent)
	mu.Unlock()
	if want := []string{"GET /repos/" + repo, "GET /repos/" + repo}; !slices.Equal(reads, want) {
		t.Errorf("GitHub was sent:\n\t%s\nwant:\n\t%s", strings.Join(reads, "\n\t"), strings.Join(want, "\n\t"))
	}
	requireNamed(t, "after both reads", requireFactsRow(t, ctx, pool, "after both reads", repo), second)
}

// The pass reads every due repository from GitHub before it stores what any read named: while the
// names write of the first repository is held, the pass has sent GitHub its read of the second and
// ended both repositories' waits, as main's pass has by then. Once the hold is let go, each row
// holds the names of its own read and no wait is left.
func TestAHeldNamesWriteMovesNoReadOfThePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	repos := []struct {
		key    string
		answer githubapp.RepositoryAnswer
	}{
		{key: "GADGETS", answer: githubapp.RepositoryAnswer{ID: 11, DefaultBranch: "trunk", FullName: "acme/gadgets"}},
		{key: "WIDGETS", answer: githubapp.RepositoryAnswer{ID: 12, DefaultBranch: "main", FullName: "acme/widgets", Fork: true}},
	}
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	var sent []string
	for index, repo := range repos {
		name := repo.answer.FullName
		seedProjectRepository(t, ctx, pool, repo.key, repo.key, name)
		// Each repository waits on a retry that is due, the first the earlier, so the pass reads them
		// in this order.
		retryAt := time.Now().Add(-time.Duration(len(repos)-index) * time.Minute)
		if _, err := pool.Exec(ctx, `insert into repository_default_branch_read_retries (repo, retry_at, write_failed)
			values (lower($1), $2, false)`, name, retryAt); err != nil {
			t.Fatalf("setup: seed the wait of %s: %v", name, err)
		}
		fake.handle("GET /repos/"+name, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			sent = append(sent, r.Method+" "+r.URL.Path)
			mu.Unlock()
			mustEncode(t, w, repo.answer)
		})
	}
	waits := func() []string {
		t.Helper()
		left, err := queryRepositories(ctx, pool, `select repo from repository_default_branch_read_retries order by repo`)
		if err != nil {
			t.Fatalf("read the waits: %v", err)
		}
		return left
	}
	if left := waits(); len(left) != len(repos) {
		t.Fatalf("setup: the waits are %q; want one of each repository", left)
	}
	clock := &heldNamesClock{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(clock.release) })
	t.Cleanup(release)
	passed := make(chan error, 1)
	go func() {
		passed <- refreshRepositoryBranches(withFactsClock(ctx, clock), pool, events.NewBroker(), fake.newTestClient(), "")
	}()
	select {
	case <-clock.entered:
	case err := <-passed:
		t.Fatalf("setup: the pass ended (%v) without a write of what GitHub named a repository", err)
	}
	mu.Lock()
	readsWhileHeld := slices.Clone(sent)
	mu.Unlock()
	waitsWhileHeld := waits()
	release()
	if err := <-passed; err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if want := []string{"GET /repos/acme/gadgets", "GET /repos/acme/widgets"}; !slices.Equal(readsWhileHeld, want) {
		t.Errorf("while the first names write was held, GitHub had been sent:\n\t%s\nwant both repositories' reads, as main's pass sends them:\n\t%s",
			strings.Join(readsWhileHeld, "\n\t"), strings.Join(want, "\n\t"))
	}
	if len(waitsWhileHeld) != 0 {
		t.Errorf("while the first names write was held, the waits of %q were left; want none, as main's pass has ended both by then", waitsWhileHeld)
	}
	for _, repo := range repos {
		requireNamed(t, "after the pass", requireFactsRow(t, ctx, pool, "after the pass", repo.answer.FullName), repo.answer)
	}
	if left := waits(); len(left) != 0 {
		t.Errorf("after the pass the waits of %q are left; want none", left)
	}
}
