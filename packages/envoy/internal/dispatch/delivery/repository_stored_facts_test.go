package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// repositoryFactsRow is a row of repository_default_branches as SQL reads it: the branch main's
// readers read, and what GitHub named the repository beside it, each nil where the row holds none.
type repositoryFactsRow struct {
	branch       string
	readAt       time.Time
	fork         *bool
	fullName     *string
	namedAt      *time.Time
	repositoryID *int64
	observedFrom *time.Time
	// paired is named_at = read_at: the branch and the names come from one read.
	paired bool
}

func (r repositoryFactsRow) String() string {
	return fmt.Sprintf("branch %q read at %s, fork %s, full name %s, named at %s, id %s, observed from %s, named_at = read_at %t",
		r.branch, r.readAt.Format(time.RFC3339Nano), factsValue(r.fork), factsValue(r.fullName), factsValue(r.namedAt),
		factsValue(r.repositoryID), factsValue(r.observedFrom), r.paired)
}

func factsValue[T any](value *T) string {
	if value == nil {
		return "none"
	}
	return fmt.Sprint(*value)
}

func readRepositoryFactsRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string) (repositoryFactsRow, bool) {
	t.Helper()
	var row repositoryFactsRow
	err := pool.QueryRow(ctx, `select default_branch, read_at, fork, full_name, named_at, repository_id, observed_from,
		named_at is not distinct from read_at
		from repository_default_branches where repo = lower($1)`, repo).Scan(&row.branch, &row.readAt, &row.fork,
		&row.fullName, &row.namedAt, &row.repositoryID, &row.observedFrom, &row.paired)
	if errors.Is(err, pgx.ErrNoRows) {
		return repositoryFactsRow{}, false
	}
	if err != nil {
		t.Fatalf("read the stored facts of %s: %v", repo, err)
	}
	return row, true
}

// requireFactsRow reads repo's row and fails t where there is none.
func requireFactsRow(t *testing.T, ctx context.Context, pool *store.Pool, what, repo string) repositoryFactsRow {
	t.Helper()
	row, found := readRepositoryFactsRow(t, ctx, pool, repo)
	if !found {
		t.Fatalf("%s: repository_default_branches holds no row of %s", what, repo)
	}
	return row
}

// requireNamed fails t unless row holds the branch and the names of answer, from one read.
func requireNamed(t *testing.T, what string, row repositoryFactsRow, answer githubapp.RepositoryAnswer) {
	t.Helper()
	if !row.paired || row.branch != answer.DefaultBranch || row.fork == nil || *row.fork != answer.Fork ||
		row.fullName == nil || *row.fullName != answer.FullName || row.repositoryID == nil || *row.repositoryID != answer.ID ||
		row.observedFrom == nil {
		t.Fatalf("%s: the row holds %s; want the branch %q, fork %t, full name %q and id %d of one read, named at its read_at, with an observed_from",
			what, row, answer.DefaultBranch, answer.Fork, answer.FullName, answer.ID)
	}
}

// requireNoNames fails t unless row holds no names at all, as a row no read named.
func requireNoNames(t *testing.T, what string, row repositoryFactsRow) {
	t.Helper()
	if row.paired || row.fork != nil || row.fullName != nil || row.namedAt != nil || row.repositoryID != nil || row.observedFrom != nil {
		t.Fatalf("%s: the row holds %s; want its branch and no names", what, row)
	}
}

// storeRead stores what a read of GitHub at readAt answered as the repository pass does: the branch,
// then the names.
func storeRead(t *testing.T, ctx context.Context, pool *store.Pool, broker *events.Broker, repo string, answer githubapp.RepositoryAnswer, readAt time.Time) {
	t.Helper()
	if err := recordRepositoryBranch(ctx, pool, broker, repo, answer.DefaultBranch, readAt); err != nil {
		t.Fatalf("record the branch of the read at %s: %v", readAt.Format(time.RFC3339Nano), err)
	}
	if err := recordRepositoryNames(ctx, pool, repo, answer, readAt); err != nil {
		t.Fatalf("record the names of the read at %s: %v", readAt.Format(time.RFC3339Nano), err)
	}
}

// clearRepositoryFacts applies change in its own transaction, as the transaction that applies an
// authority event or a change of a default branch does.
func clearRepositoryFacts(t *testing.T, ctx context.Context, pool *store.Pool, change github.AuthorityChange) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("setup: begin the clear: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := forgetEndedRepositoryNames(ctx, tx, change); err != nil {
		t.Fatalf("clear the stored facts of %+v: %v", change, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the clear of %+v: %v", change, err)
	}
}

func databaseTime(t *testing.T, ctx context.Context, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `select statement_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("setup: read the database's time: %v", err)
	}
	return now
}

// afterDatabaseTime returns once the database's clock is 50 ms past at, so a read that begins then
// began after at on the database's clock by more than the time Go takes to measure it.
func afterDatabaseTime(t *testing.T, ctx context.Context, pool *store.Pool, at time.Time) {
	t.Helper()
	for databaseTime(t, ctx, pool).Before(at.Add(50 * time.Millisecond)) {
		time.Sleep(10 * time.Millisecond)
	}
}

func factClearTime(t *testing.T, ctx context.Context, pool *store.Pool, kind, key string) (time.Time, bool) {
	t.Helper()
	var at time.Time
	err := pool.QueryRow(ctx, `select cleared_at from repository_fact_clears where kind = $1 and key = $2`, kind, key).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatalf("read the clear of %s %q: %v", kind, key, err)
	}
	return at, true
}

// readFactClears lists each clear repository_fact_clears holds as "kind key".
func readFactClears(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select kind || ' ' || key from repository_fact_clears order by kind, key`)
	if err != nil {
		t.Fatalf("list the clears: %v", err)
	}
	clears, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the clears: %v", err)
	}
	return clears
}

// seedNamedRow stores a row of repo whose branch main and names come from one read now, with GitHub's
// id id (none where id is 0), as a read of GitHub through the pass stores them.
func seedNamedRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, id int64) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into repository_default_branches
		(repo, default_branch, read_at, fork, full_name, named_at, repository_id, observed_from)
		values (lower($1), 'main', now(), false, lower($1), now(), nullif($2::bigint, 0), now())`, repo, id); err != nil {
		t.Fatalf("setup: seed the named row of %s: %v", repo, err)
	}
}

// requireCleared fails t unless repo's seeded row (seedNamedRow) is cleared where cleared is set (no
// names, its named_at moved off its read_at, its branch kept) and kept whole where it is not.
func requireCleared(t *testing.T, ctx context.Context, pool *store.Pool, what, repo string, cleared bool) {
	t.Helper()
	row := requireFactsRow(t, ctx, pool, what, repo)
	switch {
	case row.branch != "main":
		t.Errorf("%s: the row of %s holds %s; want its branch main kept", what, repo, row)
	case cleared && (row.fork != nil || row.fullName != nil || row.paired):
		t.Errorf("%s: the row of %s holds %s; want its names cleared", what, repo, row)
	case !cleared && (row.fork == nil || row.fullName == nil || !row.paired):
		t.Errorf("%s: the row of %s holds %s; want its names kept, named at its read_at", what, repo, row)
	}
}

// heldRepositoryReads is a fake GitHub for one repository that answers each read of it with the
// answer its test last set, counts the reads, and holds the read numbered hold until release, so a
// test can apply a clear while that read is in flight.
type heldRepositoryReads struct {
	client  *githubapp.Client
	reads   atomic.Int32
	held    chan struct{}
	release func()

	mu     sync.Mutex
	answer githubapp.RepositoryAnswer
}

func newHeldRepositoryReads(t *testing.T, repo string, hold int32, answer githubapp.RepositoryAnswer) *heldRepositoryReads {
	t.Helper()
	h := &heldRepositoryReads{held: make(chan struct{}), answer: answer}
	released := make(chan struct{})
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, r *http.Request) {
		if h.reads.Add(1) == hold {
			close(h.held)
			select {
			case <-released:
			case <-r.Context().Done():
				return
			}
		}
		h.mu.Lock()
		answer := h.answer
		h.mu.Unlock()
		mustEncode(t, w, answer)
	})
	h.client = fake.newHoldingClient()
	// Registered after the client's server, so it runs before the server's close waits on a held read.
	h.release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(h.release)
	return h
}

func (h *heldRepositoryReads) setAnswer(answer githubapp.RepositoryAnswer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer = answer
}

// The hourly repository pass stores what GitHub's read named the repository (its fork, the name
// GitHub gave and its id) beside the branch, as one observation of that read, with an observed_from
// on the database's clock around the read.
func TestTheRepositoryPassStoresWhatGitHubNamedARepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "FACTS", "Stored facts", repo)
	answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: "acme/gadgets", Fork: true}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, answer) })
	databaseBefore, before := databaseTime(t, ctx, pool), time.Now()
	if err := refreshRepositoryBranches(ctx, pool, events.NewBroker(), fake.newTestClient(), ""); err != nil {
		t.Fatalf("the repository pass: %v", err)
	}
	after, databaseAfter := time.Now(), databaseTime(t, ctx, pool)
	row := requireFactsRow(t, ctx, pool, "after the pass", repo)
	requireNamed(t, "after the pass", row, answer)
	if row.namedAt.Before(before.Add(-time.Millisecond)) || row.namedAt.After(after) {
		t.Errorf("the row is named at %s; want the time of the pass's read, between %s and %s",
			row.namedAt.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
	if row.observedFrom.Before(databaseBefore.Add(-time.Second)) || row.observedFrom.After(databaseAfter) {
		t.Errorf("observed_from is %s; want a time on the database's clock within the pass, between %s and %s",
			row.observedFrom.Format(time.RFC3339Nano), databaseBefore.Format(time.RFC3339Nano), databaseAfter.Format(time.RFC3339Nano))
	}
}

// A writer's results read that reads GitHub stores what GitHub named the repository beside the
// branch it stores, as one observation; a read-only results read stores nothing.
func TestAWritersResultsReadStoresWhatGitHubNamed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: "Acme/Widgets", Fork: true}
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, answer)
	})
	client := fake.newTestClient()
	if branch, read := (&Branches{}).ReadDefaultBranchOf(ctx, client, &BranchCarry{}, repo, time.Now()); branch != "trunk" || read != RepositoryReadable {
		t.Fatalf("a read-only results read = %q, %v; want trunk, %v", branch, read, RepositoryReadable)
	}
	if sent := reads.Load(); sent != 1 {
		t.Fatalf("setup: the read-only results read sent %d reads of the repository, want the 1 that learns its names", sent)
	}
	if row, found := readRepositoryFactsRow(t, ctx, pool, repo); found {
		t.Fatalf("a read-only results read stored %s; want no row", row)
	}
	before := time.Now()
	write := &BranchWrite{Pool: pool, Broker: events.NewBroker()}
	if branch, read := (&Branches{}).DefaultBranchOf(ctx, client, write, repo, time.Now()); branch != "trunk" || read != RepositoryReadable {
		t.Fatalf("a writer's results read = %q, %v; want trunk, %v", branch, read, RepositoryReadable)
	}
	after := time.Now()
	if sent := reads.Load(); sent != 2 {
		t.Fatalf("setup: the writer's results read sent %d reads in all, want 2", sent)
	}
	row := requireFactsRow(t, ctx, pool, "after a writer's results read", repo)
	requireNamed(t, "after a writer's results read", row, answer)
	if row.namedAt.Before(before.Add(-time.Millisecond)) || row.namedAt.After(after) {
		t.Errorf("the row is named at %s; want the time of the writer's read, between %s and %s",
			row.namedAt.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
}

// A read of GitHub that begins after an authority event has cleared the repository stores what it
// names, named at the time of GitHub's read, not at the event's, and observed after the clear.
func TestNamesAReadStartedAfterAnAuthorityEventStandFromGitHubsRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	answer := githubapp.RepositoryAnswer{ID: 3130, DefaultBranch: "main", FullName: repo}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, answer) })
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if handled, failures := in.route(ctx, nil, authorityTestEnvelope(t, "privatized-before-the-read", "privatized")); handled || failures != nil {
		t.Fatalf("setup: route the authority event: handled=%t failures=%v", handled, failures)
	}
	clearedAt, found := factClearTime(t, ctx, pool, "name", repo)
	if !found {
		t.Fatalf("setup: the authority event recorded no clear of %s", repo)
	}
	afterDatabaseTime(t, ctx, pool, clearedAt)
	before := time.Now()
	write := &BranchWrite{Pool: pool, Broker: events.NewBroker()}
	if branch, read := (&Branches{}).DefaultBranchOf(ctx, fake.newTestClient(), write, repo, time.Now()); branch != "main" || read != RepositoryReadable {
		t.Fatalf("the read after the event = %q, %v; want main, %v", branch, read, RepositoryReadable)
	}
	after := time.Now()
	row := requireFactsRow(t, ctx, pool, "after a read that began after the event", repo)
	requireNamed(t, "after a read that began after the event", row, answer)
	if row.namedAt.Before(before.Add(-time.Millisecond)) || row.namedAt.After(after) {
		t.Errorf("the row is named at %s; want the time of GitHub's read, between %s and %s, not the event's",
			row.namedAt.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
	if !row.observedFrom.After(clearedAt) {
		t.Errorf("observed_from is %s; want a time after the clear at %s, since the read began after it",
			row.observedFrom.Format(time.RFC3339Nano), clearedAt.Format(time.RFC3339Nano))
	}
}

// Where the branch write of a read succeeds and its names UPDATE fails, the row keeps the new branch
// and no names, so named_at is not read_at and the row pairs no branch with names of another read.
// The database refuses the first write of the names columns, and lets any later statement through.
func TestAFailedNamesUpdateLeavesNoMixedObservation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "FACTS", "Stored facts", repo)
	if _, err := pool.Exec(ctx, `
		create sequence names_write_refusals;
		create function refuse_names_write() returns trigger language plpgsql as $$
		begin
			if nextval('names_write_refusals') = 1 then
				raise exception 'the test refuses the first write of what GitHub named a repository';
			end if;
			return new;
		end $$;
		create trigger refuse_names_write before update on repository_default_branches for each row
			when (new.full_name is distinct from old.full_name or new.observed_from is distinct from old.observed_from)
			execute function refuse_names_write();
	`); err != nil {
		t.Fatalf("setup: install the refusal of the names write: %v", err)
	}
	answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo, Fork: true}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, answer) })
	if err := refreshRepositoryBranches(ctx, pool, events.NewBroker(), fake.newTestClient(), ""); err != nil {
		t.Fatalf("the repository pass = %v; want the branch stored and the refused names write logged", err)
	}
	var refused int64
	var called bool
	if err := pool.QueryRow(ctx, `select last_value, is_called from names_write_refusals`).Scan(&refused, &called); err != nil {
		t.Fatalf("read the refusals of the names write: %v", err)
	}
	if !called || refused != 1 {
		t.Fatalf("setup: the database saw %d writes of the names (called=%t); want the pass's one, refused", refused, called)
	}
	row := requireFactsRow(t, ctx, pool, "after the refused names write", repo)
	if row.branch != "trunk" {
		t.Fatalf("setup: the row holds %s; want the branch trunk the read stored", row)
	}
	if row.paired || row.fork != nil || row.fullName != nil {
		t.Fatalf("after the refused names write the row holds %s; want no names, and named_at not read_at", row)
	}
}

// A clear changes nothing main's readers of the branch alone read: the branch, read_at, the
// effective branch beside the merge window's, and the pass's list of repositories due a read. The
// pass after the clear asks GitHub nothing, as main's does.
func TestAFencedRowStillAnswersMainsBranchRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "FACTS", "Stored facts", repo)
	answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo}
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, answer)
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	if err := refreshRepositoryBranches(ctx, pool, broker, client, ""); err != nil {
		t.Fatalf("setup: the repository pass: %v", err)
	}
	requireNamed(t, "setup: after the pass", requireFactsRow(t, ctx, pool, "setup: after the pass", repo), answer)
	type mainsRead struct {
		branch, effective string
		readAt            time.Time
		due               string
	}
	read := func(what string) mainsRead {
		t.Helper()
		var got mainsRead
		if err := pool.QueryRow(ctx, `select default_branch, read_at from repository_default_branches where repo = $1`, repo).
			Scan(&got.branch, &got.readAt); err != nil {
			t.Fatalf("%s: read the branch: %v", what, err)
		}
		if err := pool.QueryRow(ctx, `select coalesce(`+store.RepositoryDefaultBranch+`, '') from (values (lower($1))) h(repo) `+
			store.PullRequestDefaultBranchJoins, repo).Scan(&got.effective); err != nil {
			t.Fatalf("%s: read the effective branch: %v", what, err)
		}
		due, err := queryRepositories(ctx, pool, repositoryBranchesQuery, repositoryBranchStaleAfter, "")
		if err != nil {
			t.Fatalf("%s: list the repositories due a read: %v", what, err)
		}
		got.due = strings.Join(due, ",")
		return got
	}
	before := read("before the clear")
	if before.branch != "trunk" || before.effective != "trunk" || before.due != "" {
		t.Fatalf("setup: before the clear main's reads are %+v; want trunk, trunk and no repository due", before)
	}
	clearRepositoryFacts(t, ctx, pool, github.AuthorityChange{RepositoryIDs: []int64{7}, Repositories: []string{repo}, EveryRepository: true})
	if row := requireFactsRow(t, ctx, pool, "after the clear", repo); row.fullName != nil || row.paired {
		t.Fatalf("setup: after the clear the row holds %s; want its names cleared", row)
	}
	if after := read("after the clear"); after.branch != before.branch || after.effective != before.effective ||
		!after.readAt.Equal(before.readAt) || after.due != before.due {
		t.Fatalf("after a clear main's reads of the branch are %+v; want those before it, %+v", after, before)
	}
	if err := refreshRepositoryBranches(ctx, pool, broker, client, ""); err != nil {
		t.Fatalf("the pass after the clear: %v", err)
	}
	if sent := reads.Load(); sent != 1 {
		t.Fatalf("the pass after the clear read the repository; %d reads in all, want the first pass's 1", sent)
	}
}

// named_at never moves back: where the row names a time later than a read began (here the time of
// a clear of an id, which clears a row that holds no id), that read's names are refused and the row
// keeps the later named_at; and an older read's names that land after a newer read's change nothing.
func TestAnOlderReadNeverOverwritesNewerNames(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	// A write of the branch alone, as the merge window's or one of the release before this one, leaves
	// a row that holds no id.
	if err := recordRepositoryBranch(ctx, pool, broker, repo, "main", time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("setup: write the branch alone: %v", err)
	}
	older := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: repo}
	olderAt := time.Now().Add(-time.Minute)
	if err := recordRepositoryBranch(ctx, pool, broker, repo, older.DefaultBranch, olderAt); err != nil {
		t.Fatalf("setup: record the older read's branch: %v", err)
	}
	// An installation's removal of another repository names it by id alone; it records no clear that
	// matches id 7 or the name, and it clears this row, which holds no id, moving its named_at.
	clearRepositoryFacts(t, ctx, pool, github.AuthorityChange{RepositoryIDs: []int64{99}})
	cleared := requireFactsRow(t, ctx, pool, "after the clear", repo)
	if cleared.namedAt == nil || !cleared.namedAt.After(olderAt) || cleared.fullName != nil {
		t.Fatalf("setup: after the clear the row holds %s; want no names and a named_at after the older read at %s", cleared, olderAt.Format(time.RFC3339Nano))
	}
	if err := recordRepositoryNames(ctx, pool, repo, older, olderAt); err != nil {
		t.Fatalf("record the older read's names: %v", err)
	}
	if row := requireFactsRow(t, ctx, pool, "after the older read's names", repo); row.fullName != nil || row.paired || row.namedAt == nil ||
		!row.namedAt.Equal(*cleared.namedAt) {
		t.Fatalf("after the names of a read older than the row's named_at the row holds %s; want no names and the named_at %s the clear wrote",
			row, cleared.namedAt.Format(time.RFC3339Nano))
	}
	afterDatabaseTime(t, ctx, pool, *cleared.namedAt)
	newer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: "acme/gadgets", Fork: true}
	storeRead(t, ctx, pool, broker, repo, newer, time.Now())
	named := requireFactsRow(t, ctx, pool, "after a newer read", repo)
	requireNamed(t, "after a newer read", named, newer)
	if err := recordRepositoryNames(ctx, pool, repo, older, olderAt); err != nil {
		t.Fatalf("record the older read's names again: %v", err)
	}
	if row := requireFactsRow(t, ctx, pool, "after the older names landed late", repo); row.fullName == nil || *row.fullName != newer.FullName ||
		row.namedAt == nil || !row.namedAt.Equal(*named.namedAt) {
		t.Fatalf("after the older read's names landed past a newer read's the row holds %s; want the newer read's names, named at %s",
			row, named.namedAt.Format(time.RFC3339Nano))
	}
}

// The pass's read of a repository with no row is held; an authority event naming the repository
// applies while no row exists; then the read lands. Its branch is stored and its names are not,
// since the read began before the event. A read that begins after the event names the row.
func TestAClearBeforeTheRowExistsFencesAnOlderFirstWrite(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "FACTS", "Stored facts", repo)
	answer := githubapp.RepositoryAnswer{ID: 3130, DefaultBranch: "trunk", FullName: repo}
	reads := newHeldRepositoryReads(t, repo, 1, answer)
	broker := events.NewBroker()
	passed := make(chan error, 1)
	go func() { passed <- refreshRepositoryBranches(ctx, pool, broker, reads.client, "") }()
	select {
	case <-reads.held:
	case err := <-passed:
		t.Fatalf("setup: the pass ended (%v) before GitHub held its read", err)
	}
	if row, found := readRepositoryFactsRow(t, ctx, pool, repo); found {
		reads.release()
		t.Fatalf("setup: the row exists while the pass's first read of the repository is held: %s", row)
	}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if handled, failures := in.route(ctx, nil, authorityTestEnvelope(t, "privatized-while-the-pass-reads", "privatized")); handled || failures != nil {
		reads.release()
		t.Fatalf("route the authority event: handled=%t failures=%v", handled, failures)
	}
	reads.release()
	if err := <-passed; err != nil {
		t.Fatalf("the pass whose read was held: %v", err)
	}
	row := requireFactsRow(t, ctx, pool, "after the held read landed", repo)
	if row.branch != "trunk" {
		t.Fatalf("after the held read landed the row holds %s; want the branch trunk it read", row)
	}
	requireNoNames(t, "a first write of a read that began before the authority event", row)
	clearedAt, found := factClearTime(t, ctx, pool, "name", repo)
	if !found {
		t.Fatalf("the authority event recorded no clear of %s", repo)
	}
	afterDatabaseTime(t, ctx, pool, clearedAt)
	write := &BranchWrite{Pool: pool, Broker: broker}
	if _, read := (&Branches{}).DefaultBranchOf(ctx, reads.client, write, repo, time.Now()); read != RepositoryReadable {
		t.Fatalf("setup: a read after the event = %v, want %v", read, RepositoryReadable)
	}
	requireNamed(t, "a read that began after the event", requireFactsRow(t, ctx, pool, "a read after the event", repo), answer)
}

// The row exists; a writer's read of GitHub is held; a clear applies; the read lands. Its branch is
// stored and its names are not. Where the clear names the row's own name, the clear also clears the
// row; where it names only the name GitHub now answers (a rename), the row keeps the names of the
// read before, and only the recorded clear refuses the held read's names. A read that begins after
// the clear names the row.
func TestAnOldReadLandingAfterAClearStoresNoNames(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, variant := range []struct {
		name string
		// held is what the held read answers.
		held githubapp.RepositoryAnswer
		// cleared is the name the clear gives, and keeps the full name the row holds once the held read
		// lands ("" for none).
		cleared, keeps string
	}{
		{name: "a clear of the row's own name", held: githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo},
			cleared: repo},
		{name: "a clear of the name GitHub answers after a rename", held: githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: "acme/gadgets", Fork: true},
			cleared: "Acme/Gadgets", keeps: repo},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			first := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: repo}
			reads := newHeldRepositoryReads(t, repo, 2, first)
			write := &BranchWrite{Pool: pool, Broker: events.NewBroker()}
			if _, read := (&Branches{}).DefaultBranchOf(ctx, reads.client, write, repo, time.Now()); read != RepositoryReadable {
				t.Fatalf("setup: the first read = %v, want %v", read, RepositoryReadable)
			}
			requireNamed(t, "setup: after the first read", requireFactsRow(t, ctx, pool, "setup: after the first read", repo), first)
			reads.setAnswer(variant.held)
			landed := make(chan RepositoryRead, 1)
			go func() {
				_, read := (&Branches{}).DefaultBranchOf(ctx, reads.client, write, repo, time.Now())
				landed <- read
			}()
			select {
			case <-reads.held:
			case read := <-landed:
				t.Fatalf("setup: the second read ended (%v) before GitHub held it", read)
			}
			clearRepositoryFacts(t, ctx, pool, github.AuthorityChange{Repositories: []string{variant.cleared}})
			reads.release()
			if read := <-landed; read != RepositoryReadable {
				t.Fatalf("the held read = %v, want %v", read, RepositoryReadable)
			}
			row := requireFactsRow(t, ctx, pool, "after the held read landed", repo)
			if row.branch != variant.held.DefaultBranch {
				t.Fatalf("after the held read landed the row holds %s; want its branch %q", row, variant.held.DefaultBranch)
			}
			if row.paired || factsValue(row.fullName) != cmpOrNone(variant.keeps) {
				t.Fatalf("after a read that began before the clear landed the row holds %s; want no names of that read, named_at not read_at, and the full name %s",
					row, cmpOrNone(variant.keeps))
			}
			clearedAt, found := factClearTime(t, ctx, pool, "name", strings.ToLower(variant.cleared))
			if !found {
				t.Fatalf("the clear recorded no clear of %s", variant.cleared)
			}
			afterDatabaseTime(t, ctx, pool, clearedAt)
			if _, read := (&Branches{}).DefaultBranchOf(ctx, reads.client, write, repo, time.Now()); read != RepositoryReadable {
				t.Fatalf("setup: a read after the clear = %v, want %v", read, RepositoryReadable)
			}
			requireNamed(t, "a read that began after the clear", requireFactsRow(t, ctx, pool, "a read after the clear", repo), variant.held)
		})
	}
}

func cmpOrNone(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

// Read A's branch lands, then read B's newer branch, then A's names: they are refused, since the row's
// read_at is B's and A's names beside it would pair two reads. Both reads answer the branch main, so
// only read_at tells them apart. B's names then pair with B's branch.
func TestCrossedBranchAndNameWritesNeverPairTwoReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	readA := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: repo}
	readB := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: "acme/gadgets", Fork: true}
	atA, atB := time.Now().Add(-2*time.Second), time.Now().Add(-time.Second)
	if err := recordRepositoryBranch(ctx, pool, broker, repo, readA.DefaultBranch, atA); err != nil {
		t.Fatalf("record read A's branch: %v", err)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, repo, readB.DefaultBranch, atB); err != nil {
		t.Fatalf("record read B's branch: %v", err)
	}
	if err := recordRepositoryNames(ctx, pool, repo, readA, atA); err != nil {
		t.Fatalf("record read A's names: %v", err)
	}
	row := requireFactsRow(t, ctx, pool, "after read A's names", repo)
	if row.branch != "main" || row.readAt.Before(atB.Add(-time.Millisecond)) {
		t.Fatalf("setup: the row holds %s; want read B's branch, read at %s", row, atB.Format(time.RFC3339Nano))
	}
	requireNoNames(t, "read A's names beside read B's branch", row)
	if err := recordRepositoryNames(ctx, pool, repo, readB, atB); err != nil {
		t.Fatalf("record read B's names: %v", err)
	}
	requireNamed(t, "read B's names beside its own branch", requireFactsRow(t, ctx, pool, "after read B's names", repo), readB)
}

// After a read stores its branch and names, a write of the branch alone (the merge window's, or one
// of the release before this one) moves read_at and leaves the names, so named_at is no longer
// read_at and the row holds no coherent observation.
func TestABranchOnlyWriteLeavesNoCoherentObservation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: repo, Fork: true}
	readAt := time.Now().Add(-time.Minute)
	storeRead(t, ctx, pool, broker, repo, answer, readAt)
	named := requireFactsRow(t, ctx, pool, "setup: after a read", repo)
	requireNamed(t, "setup: after a read", named, answer)
	if err := recordRepositoryBranch(ctx, pool, broker, repo, "release", time.Now()); err != nil {
		t.Fatalf("write the branch alone: %v", err)
	}
	row := requireFactsRow(t, ctx, pool, "after a write of the branch alone", repo)
	if row.branch != "release" || row.paired || row.namedAt == nil || !row.namedAt.Equal(*named.namedAt) || !row.namedAt.Before(row.readAt) ||
		row.fullName == nil || *row.fullName != answer.FullName {
		t.Fatalf("after a write of the branch alone the row holds %s; want the branch release, the read's names left as they were, named at %s, before read_at",
			row, named.namedAt.Format(time.RFC3339Nano))
	}
}

// A clear by GitHub id, and a clear of every repository, each applied before any row exists, refuse
// the names of a read that began before it and lands later; a read that begins after it names the
// row.
func TestAClearByIDOrEveryRepositoryWithNoRowFencesALaterWrite(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, variant := range []struct {
		name      string
		change    github.AuthorityChange
		kind, key string
	}{
		{name: "by id", change: github.AuthorityChange{RepositoryIDs: []int64{7}}, kind: "id", key: "7"},
		{name: "every repository", change: github.AuthorityChange{EveryRepository: true}, kind: "every", key: ""},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			broker := events.NewBroker()
			answer := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo}
			// The read began a second before the clear.
			readAt := time.Now().Add(-time.Second)
			clearRepositoryFacts(t, ctx, pool, variant.change)
			if row, found := readRepositoryFactsRow(t, ctx, pool, repo); found {
				t.Fatalf("setup: the clear wrote a row: %s", row)
			}
			storeRead(t, ctx, pool, broker, repo, answer, readAt)
			row := requireFactsRow(t, ctx, pool, "after the older read landed", repo)
			if row.branch != "trunk" {
				t.Fatalf("after the older read landed the row holds %s; want its branch trunk", row)
			}
			requireNoNames(t, "a read that began before a clear "+variant.name, row)
			clearedAt, found := factClearTime(t, ctx, pool, variant.kind, variant.key)
			if !found {
				t.Fatalf("the clear %s recorded no clear of %s %q", variant.name, variant.kind, variant.key)
			}
			afterDatabaseTime(t, ctx, pool, clearedAt)
			later := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: repo, Fork: true}
			storeRead(t, ctx, pool, broker, repo, later, time.Now())
			requireNamed(t, "a read that began after the clear", requireFactsRow(t, ctx, pool, "after a later read", repo), later)
		})
	}
}

// A GitHub authority event clears, in the transaction that applies it, what GitHub named each
// repository it names, by id or by name, or every repository where it names all or, as an
// installation's suspension, none. A row stored with no id clears with any event that names
// repositories by id. A revocation of a user's authorization clears none. The branches stay.
func TestAGitHubAuthorityEventClearsTheStoredNamesOfItsRepositories(t *testing.T) {
	t.Parallel()
	installation := map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}}
	widgets, other, unnumbered := "acme/widgets", "acme/other", "acme/unnumbered"
	for _, row := range []struct {
		name, event string
		body        map[string]any
		payload     string
		cleared     []string
	}{
		{name: "a rename", event: "repository", body: map[string]any{"action": "renamed",
			"repository": map[string]any{"id": float64(3130), "full_name": widgets}}, cleared: []string{widgets, unnumbered}},
		{name: "a rename matched by its id alone", event: "repository", body: map[string]any{"action": "renamed",
			"repository": map[string]any{"id": float64(3130), "full_name": "acme/new-name"}}, cleared: []string{widgets, unnumbered}},
		{name: "a privatization matched by its name alone in another case", event: "repository", body: map[string]any{"action": "privatized",
			"repository": map[string]any{"id": float64(9999), "full_name": "Acme/Widgets"}}, cleared: []string{widgets, unnumbered}},
		{name: "a removal from the installation", event: "installation_repositories", body: map[string]any{"action": "removed",
			"installation": installation, "repositories_removed": []any{map[string]any{"id": float64(7), "full_name": other}}},
			cleared: []string{other, unnumbered}},
		{name: "a deletion past the field bound", payload: `{"kind":"installation","action":"deleted","installation_id":"2",` +
			`"repositories_truncated":"true"}`, cleared: []string{widgets, other, unnumbered}},
		{name: "a suspension", event: "installation", body: map[string]any{"action": "suspend", "installation": installation},
			cleared: []string{widgets, other, unnumbered}},
		{name: "a revocation", event: "github_app_authorization", body: map[string]any{"action": "revoked",
			"sender": map[string]any{"id": float64(1), "login": "octocat", "type": "User"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedNamedRow(t, ctx, pool, widgets, 3130)
			seedNamedRow(t, ctx, pool, other, 7)
			seedNamedRow(t, ctx, pool, unnumbered, 0)
			in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
			items := []contracts.Envelope{{Source: "github", SourceEventID: row.name, Payload: row.payload}}
			if row.payload == "" {
				items = contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: row.event, Delivery: row.name,
					EventID: "event-" + row.name, TraceID: "trace-" + row.name, Body: row.body}, "@legion")
			}
			if len(items) != 1 {
				t.Fatalf("setup: the normalizer published %d authority envelopes", len(items))
			}
			if handled, failures := in.route(ctx, nil, &items[0]); handled || failures != nil {
				t.Fatalf("route: handled=%t failures=%v", handled, failures)
			}
			for _, repo := range []string{widgets, other, unnumbered} {
				requireCleared(t, ctx, pool, "after "+row.name, repo, slices.Contains(row.cleared, repo))
			}
		})
	}
}

// An installation event that lists no repository (a suspension, or a deletion that lists none) can
// end the App's sight of any repository, so it clears every row and records a clear of every
// repository. One that lists a repository clears that one, and a grant clears nothing.
func TestAnInstallationEventThatNamesNoRepositoryClearsEveryRow(t *testing.T) {
	t.Parallel()
	installation := map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}}
	widgets, other := "acme/widgets", "acme/other"
	for _, row := range []struct {
		name    string
		body    map[string]any
		cleared []string
		clears  []string
	}{
		{name: "a suspension", body: map[string]any{"action": "suspend", "installation": installation},
			cleared: []string{widgets, other}, clears: []string{"every "}},
		{name: "a deletion that lists no repository", body: map[string]any{"action": "deleted", "installation": installation, "repositories": []any{}},
			cleared: []string{widgets, other}, clears: []string{"every "}},
		{name: "a deletion that lists one repository", body: map[string]any{"action": "deleted", "installation": installation,
			"repositories": []any{map[string]any{"id": float64(7), "full_name": other}}},
			cleared: []string{other}, clears: []string{"id 7"}},
		{name: "an unsuspension", body: map[string]any{"action": "unsuspend", "installation": installation}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedNamedRow(t, ctx, pool, widgets, 3130)
			seedNamedRow(t, ctx, pool, other, 7)
			in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
			items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "installation", Delivery: row.name,
				EventID: "event-" + row.name, TraceID: "trace-" + row.name, Body: row.body}, "@legion")
			if len(items) != 1 {
				t.Fatalf("setup: the normalizer published %d authority envelopes", len(items))
			}
			if handled, failures := in.route(ctx, nil, &items[0]); handled || failures != nil {
				t.Fatalf("route: handled=%t failures=%v", handled, failures)
			}
			for _, repo := range []string{widgets, other} {
				requireCleared(t, ctx, pool, "after "+row.name, repo, slices.Contains(row.cleared, repo))
			}
			if clears := readFactClears(t, ctx, pool); !slices.Equal(clears, row.clears) {
				t.Errorf("after %s repository_fact_clears holds %q; want %q", row.name, clears, row.clears)
			}
		})
	}
}

// A read whose answer names no GitHub id stores no names: a clear by id names no row of it, so the
// names could outlive a change that such a clear records. The row keeps the branch that read stored.
// The same schedule with a read that names an id stores its names, so the test can fail.
func TestAReadThatNamesNoIDStoresNoNames(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	t.Run("a read with no row and no clear", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		answer := githubapp.RepositoryAnswer{DefaultBranch: "trunk", FullName: repo}
		storeRead(t, ctx, pool, events.NewBroker(), repo, answer, time.Now())
		row := requireFactsRow(t, ctx, pool, "after a read that names no id", repo)
		if row.branch != "trunk" {
			t.Fatalf("after a read that names no id the row holds %s; want the branch trunk it read", row)
		}
		requireNoNames(t, "a read that names no id", row)
	})
	// A removal of another repository from the installation names that repository by id alone. A read
	// of this repository that began before it, and holds no id of its own, lands after it with no row
	// in place: no clear of this repository's name or id is recorded, so only the id of the read's own
	// answer can tell whether the removal names it.
	for _, variant := range []struct {
		name   string
		answer githubapp.RepositoryAnswer
		// removed is the GitHub id the removal names.
		removed int64
		named   bool
	}{
		{name: "a read that names no id, past a removal by id", answer: githubapp.RepositoryAnswer{DefaultBranch: "trunk", FullName: repo}, removed: 7},
		{name: "a read that names an id the removal does not name", answer: githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "trunk", FullName: repo, Fork: true}, removed: 99, named: true},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedProjectRepository(t, ctx, pool, "FACTS", "Stored facts", repo)
			reads := newHeldRepositoryReads(t, repo, 1, variant.answer)
			passed := make(chan error, 1)
			go func() { passed <- refreshRepositoryBranches(ctx, pool, events.NewBroker(), reads.client, "") }()
			select {
			case <-reads.held:
			case err := <-passed:
				t.Fatalf("setup: the pass ended (%v) before GitHub held its read", err)
			}
			if row, found := readRepositoryFactsRow(t, ctx, pool, repo); found {
				reads.release()
				t.Fatalf("setup: the row exists while the pass's read is held: %s", row)
			}
			in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
			items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "installation_repositories", Delivery: variant.name,
				EventID: "event-" + variant.name, TraceID: "trace-" + variant.name, Body: map[string]any{
					"action":       "removed",
					"installation": map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}},
					"repositories_removed": []any{map[string]any{"id": float64(variant.removed),
						"full_name": fmt.Sprintf("acme/repository-%d", variant.removed)}},
				}}, "@legion")
			if len(items) != 1 {
				reads.release()
				t.Fatalf("setup: the normalizer published %d authority envelopes", len(items))
			}
			if handled, failures := in.route(ctx, nil, &items[0]); handled || failures != nil {
				reads.release()
				t.Fatalf("route the removal: handled=%t failures=%v", handled, failures)
			}
			if clears, want := readFactClears(t, ctx, pool), []string{fmt.Sprintf("id %d", variant.removed)}; !slices.Equal(clears, want) {
				reads.release()
				t.Fatalf("setup: the removal recorded the clears %q; want %q, which names this repository neither by name nor by its own id", clears, want)
			}
			reads.release()
			if err := <-passed; err != nil {
				t.Fatalf("the pass whose read was held: %v", err)
			}
			row := requireFactsRow(t, ctx, pool, "after the held read landed", repo)
			if row.branch != variant.answer.DefaultBranch {
				t.Fatalf("after the held read landed the row holds %s; want its branch %q", row, variant.answer.DefaultBranch)
			}
			if variant.named {
				requireNamed(t, "a read that names an id no clear names", row, variant.answer)
				return
			}
			requireNoNames(t, "a read that names no id, landing past a removal by id", row)
		})
	}
}
