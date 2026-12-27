package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	searchItemsAuthor = model.Actor{Kind: "user", ID: "alice"}
	searchItemsReader = model.Actor{Kind: "user", ID: "bob"}
)

const searchItemsAuthorJSON = `{"kind":"user","id":"alice"}`

type searchItemsStatement struct {
	sql  string
	args []any
}

func searchItemsSQL(sql string, args ...any) searchItemsStatement {
	return searchItemsStatement{sql: sql, args: args}
}

func searchItemsRun(ctx context.Context, tx pgx.Tx, statements []searchItemsStatement) error {
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement.sql), " "), err)
		}
	}
	return nil
}

func searchItemsCommit(t *testing.T, database *store.Store, what string, statements []searchItemsStatement) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return searchItemsRun(context.Background(), tx, statements)
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func seedSearchItemsParent(t *testing.T, database *store.Store) {
	t.Helper()
	searchItemsCommit(t, database, "seed the project and the posts' issue", []searchItemsStatement{
		searchItemsSQL(`insert into projects (key, name, default_assignee) values ('SRCH', 'Search', 'alice@d.example')`),
		insertSearchIssue("SRCH-1", 1, "The posts' issue"),
	})
}

func insertSearchIssue(key string, number int, title string) searchItemsStatement {
	return searchItemsSQL(`
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'SRCH', $2, $3, $4, $5)`, key, number, title, searchItemsAuthorJSON, fmt.Sprintf("%08d", number))
}

func insertSearchDocument(id, issueKey, slug, name, markdown string) []searchItemsStatement {
	var issue *string
	if issueKey != "" {
		issue = &issueKey
	}
	return []searchItemsStatement{
		searchItemsSQL(`
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, 'SRCH', $3, $4, 'doc', $2::text is not null, $5)`, id, issue, slug, name, searchItemsAuthorJSON),
		insertSearchVersion(id, 1, markdown),
	}
}

func insertSearchVersion(artifact string, number int, markdown string) searchItemsStatement {
	return searchItemsSQL(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifact, number, markdown)
}

func deleteSearchDocument(id string) []searchItemsStatement {
	return []searchItemsStatement{
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, id),
		searchItemsSQL(`delete from document_search where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifacts where id = $1`, id),
	}
}

func insertSearchComment(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into comments (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

func insertSearchAsk(id, question string) searchItemsStatement {
	return searchItemsSQL(`insert into asks (id, issue_key, author, question) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, question)
}

func settleSearchAsk(id, text string) searchItemsStatement {
	return searchItemsSQL(`update asks set state = 'answered', answer = $2::jsonb, resolution = null where id = $1::uuid`,
		id, fmt.Sprintf(`{"user":"alice","selected":[],"text":%q,"at":"2026-12-01T00:00:00Z"}`, text))
}

func insertSearchMessage(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into messages (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

type searchItemState struct {
	nodeKind, nodeID, name, text, search string
}

type searchItemKey struct{ kind, id string }

func expectedSearchItems(t *testing.T, database *store.Store, where string, args ...any) map[searchItemKey]searchItemState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, node_kind, node_id, first, second, text, search from (`+searchtest.ExpectedItemsQuery+`) e `+where, args...)
	if err != nil {
		t.Fatalf("read the items the design expects: %v", err)
	}
	defer rows.Close()
	expected := map[searchItemKey]searchItemState{}
	for rows.Next() {
		var key searchItemKey
		var first, second string
		var state searchItemState
		if err := rows.Scan(&key.kind, &key.id, &state.nodeKind, &state.nodeID, &first, &second, &state.text, &state.search); err != nil {
			t.Fatalf("read an item the design expects: %v", err)
		}
		switch key.kind {
		case "issue":
			state.name = store.SearchNameOfIssue(first, second)
		case "document":
			state.name = store.SearchNameOfDocument(first, second)
		}
		expected[key] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the items the design expects: %v", err)
	}
	return expected
}

func storedSearchItems(t *testing.T, database *store.Store, where string, args ...any) map[searchItemKey]searchItemState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, node_kind, node_id, name, text, search::text from search_items `+where, args...)
	if err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	defer rows.Close()
	stored := map[searchItemKey]searchItemState{}
	for rows.Next() {
		var key searchItemKey
		var state searchItemState
		if err := rows.Scan(&key.kind, &key.id, &state.nodeKind, &state.nodeID, &state.name, &state.text, &state.search); err != nil {
			t.Fatalf("read a row of search_items: %v", err)
		}
		stored[key] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	return stored
}

// The fill is one pass over every searchable item, and the two processes of a roll must not both
// make it: it holds a connection of the lease pool for the whole of it, and the second would walk
// the same keyset behind the first. So this is two server processes on one database, each with a
// lease pool of its own. With items of every kind stored and the fill's record not done, the other
// process takes the lease search-items-fill, as the server takes it, and stands inside its pass.
// While it stands there this process writes no row of search_items and leaves the cursor where it
// was, however many times it tries. Once the holder lets go, this process takes the lease at its
// next try, writes the row of every item as the design gives it, records the fill done, and the
// fill returns. It runs on a clock the test moves try by try, so twenty tries cost no wall clock.
//
// Negative control: a fill that took no lease (database.FillSearchItems called without
// duty.Exclusive) fills under the held lease and fails the first check; seen failing so.
func TestSearchTableFillHoldsItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	spec := uuid.NewString()
	searchItemsCommit(t, database, "seed an issue with its spec", append([]searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A leased fill")},
		insertSearchDocument(spec, "SRCH-2", "spec", "spec.md", "The spec of the fill.")...))
	searchItemsCommit(t, database, "seed a project document",
		insertSearchDocument(uuid.NewString(), "", "notes-md", "notes.md", "Notes to fill."))
	searchItemsCommit(t, database, "seed a comment, an ask and a message", []searchItemsStatement{
		insertSearchComment(uuid.NewString(), "A comment to fill."),
		insertSearchAsk(uuid.NewString(), "An ask to fill?"),
		insertSearchMessage(uuid.NewString(), "A message to fill."),
	})
	searchItemsCommit(t, database, "set the fill back to a pass not begun", []searchItemsStatement{
		searchItemsSQL(`delete from search_items`),
		searchItemsSQL(`delete from search_items_queue`),
		searchItemsSQL(`update search_items_fill set kind = '', id = '', done = false, completed_at = null`),
	})
	want := expectedSearchItems(t, database, "")
	kinds := map[string]bool{}
	for key := range want {
		kinds[key.kind] = true
	}
	if held := slices.Sorted(maps.Keys(kinds)); !slices.Equal(held, []string{"ask", "comment", "document", "issue", "message"}) {
		t.Fatalf("the fixture holds items of the kinds %v, want all five", held)
	}
	fake := clocktest.New(fillClockStart)

	other := storetest.SecondProcess(t, database)
	otherCallers, err := other.Pool.Leases()
	if err != nil {
		t.Fatalf("open the other process's lease pool: %v", err)
	}
	otherLeases, err := otherCallers.For("search items fill test hold")
	if err != nil {
		t.Fatalf("reserve a caller of the other process's lease pool: %v", err)
	}
	taken, release := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, otherLeases, searchItemsFillLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other process's take of the search-items-fill lease", taken)

	leases := sweepLeases(t, database)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases, 0)
	}()

	firstTryReturned := testwait.Until(t, "the fill's first try to arm its wait before the next, or to return (whether it returned)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})

	var afterTheLastSkip []time.Time
	if !firstTryReturned {
		for range 20 {
			anotherFillTry(t, fake)
		}
		afterTheLastSkip = fake.AwaitArmed(t, "the fill's wait after the last try the held lease turned away", 1)
	}
	if written := countRows(t, database, `select count(*) from search_items`); written != 0 {
		t.Errorf("the fill wrote %d rows of search_items under a lease held elsewhere; want none", written)
	}
	var kind, id string
	var done bool
	if err := database.Pool.QueryRow(ctx, `select kind, id, done from search_items_fill`).Scan(&kind, &id, &done); err != nil {
		t.Fatalf("read the fill's record: %v", err)
	}
	if kind != "" || id != "" || done {
		t.Errorf("the skipped fill left the cursor at (%q, %q) done=%v; want it where it was and the pass not done", kind, id, done)
	}
	select {
	case <-returned:
		t.Fatal("the fill gave up while another process held the lease")
	default:
	}

	releaseHolder()
	if !testwait.Receive(t, "the other process's pass to return once the test released it", held) {
		t.Fatal("the other process never held the lease, so the tries above were free to fill and this test proves nothing")
	}

	fake.Set(afterTheLastSkip[0])
	testwait.Receive(t, "the fill to take the lease the other process let go, fill every item and return", returned)
	got := storedSearchItems(t, database, "")
	for key, wanted := range want {
		if row, filled := got[key]; !filled {
			t.Errorf("the fill wrote no row for %s %s", key.kind, key.id)
		} else if row != wanted {
			t.Errorf("the fill wrote %s %s as %v, want %v", key.kind, key.id, row, wanted)
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			t.Errorf("the fill wrote a row for %s %s, which no arm searches", key.kind, key.id)
		}
	}
	if err := database.Pool.QueryRow(ctx, `select done from search_items_fill`).Scan(&done); err != nil {
		t.Fatalf("read the fill's record: %v", err)
	}
	if !done {
		t.Error("the fill that took the lease did not record itself done, so every process would keep trying for the lease")
	}
}

// A completed original fill does not skip the count fill. Its existing cursor
// survives a skipped lease attempt and the next holder resumes it.
func TestBM25CountFillSharesLeaseAndResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	searchItemsCommit(t, database, "second issue", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A second orchard"+strings.Repeat(" filler", 700))})
	drainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "resume count fill", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_bm25_terms where kind = 'issue' and id = 'SRCH-2'`),
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = 'issue', id = 'SRCH-1', done = false`),
	})
	fake := clocktest.New(fillClockStart)
	leases := sweepLeases(t, database)
	runSearchItemsFillOn(ctx, fake, database, leases, 0)

	holder, releaseHolder := holdSearchFillLease(t, database, searchItemsFillLease, "BM25 counts lease test")
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	const retry = 2 * time.Second
	go func() {
		defer close(returned)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil, retry)
	}()
	armed := fake.AwaitArmed(t, "count fill retry after held lease", 1)
	if wait := armed[0].Sub(fake.Now()); wait < retry || wait > retry+retry/10 {
		t.Fatalf("the count fill tries the held lease again after %v, want the given %v and at most a tenth more", wait, retry)
	}
	missing := func() bool {
		t.Helper()
		var none bool
		if err := database.Pool.QueryRow(ctx, `select not exists (select from search_items_bm25_terms where kind = 'issue' and id = 'SRCH-2')`).Scan(&none); err != nil {
			t.Fatal(err)
		}
		return none
	}
	if !missing() {
		t.Fatal("count fill ran under another holder")
	}
	releaseHolder()
	if !testwait.Receive(t, "other holder releases lease", holder) {
		t.Fatal("negative control: the other process never held the lease")
	}
	t.Logf("control: another lease holder prevented the count fill from writing")
	fake.Set(armed[0])
	testwait.Receive(t, "count fill resumes after lease release", returned)
	var done bool
	if err := database.Pool.QueryRow(ctx, `select done from search_items_bm25_terms_fill`).Scan(&done); err != nil || !done {
		t.Fatalf("count fill completion = %v, %v", done, err)
	}
	if missing() {
		t.Fatal("count fill did not resume: SRCH-2 has no counts")
	}
}

// A finished count fill takes no lease: the loop reads the record done and returns before it
// tries, so a lease another process holds neither turns it away nor arms a wait for another try.
// Negative control: the same loop with the record reopened tries the held lease and arms its wait.
func TestBM25CountFillDoneTakesNoLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	searchItemsCommit(t, database, "a finished count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = '', id = '', done = true, completed_at = now()`),
	})
	leases := sweepLeases(t, database)
	holder, releaseHolder := holdSearchFillLease(t, database, searchItemsFillLease, "BM25 counts done test")
	fake := clocktest.New(fillClockStart)
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil, 0)
	}()
	testwait.Receive(t, "the finished count fill to return without trying for the lease", returned)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the finished count fill armed %v, a wait for another try at the lease", armed)
	}
	searchItemsCommit(t, database, "reopen the count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_terms_fill set done = false, completed_at = null`),
	})
	reopened := make(chan struct{})
	go func() {
		defer close(reopened)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil, 0)
	}()
	fake.AwaitArmed(t, "control: the reopened count fill's wait after the held lease turned it away", 1)
	cancel()
	testwait.Receive(t, "the reopened count fill to stop with its context", reopened)
	releaseHolder()
	if !testwait.Receive(t, "other holder releases lease", holder) {
		t.Fatal("negative control: the other process never held the lease")
	}
	t.Log("control: the reopened count fill tried the held lease and armed its wait")
}

// The BM25 count fill tries the lease it shares with the search items fill only once that fill's
// record reads done (awaitSearchItemsFill). A record that reads not done keeps it reading again
// after each retry until ctx ends. A record that is gone stops it for good, at once: the search
// items fill stops on the same gone record without recording itself done
// (TestSearchTableFillStopsWhenItsRecordRowIsGone), and waiting brings neither the row nor its
// table back.
//
// Negative control: awaitSearchItemsFill reading the gone record as done (`case done,
// errors.Is(err, store.ErrSearchItemsFillGone)`) answers true there.
func TestBM25CountFillTriesTheLeaseOnlyOnceTheSearchItemsFillReadsDone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const retry = 2 * time.Second
	start := func(ctx context.Context, fake *clocktest.Fake) <-chan bool {
		answer := make(chan bool, 1)
		go func() { answer <- awaitSearchItemsFill(ctx, fake, database, retry) }()
		return answer
	}
	type reading struct {
		answered, ready bool
		armed           []time.Time
	}
	next := func(what string, fake *clocktest.Fake, answer <-chan bool) reading {
		t.Helper()
		return testwait.Until(t, what+" (whether it answered, and its answer)", func() (reading, bool) {
			select {
			case ready := <-answer:
				return reading{answered: true, ready: ready}, true
			default:
				armed := fake.Armed()
				return reading{armed: armed}, len(armed) > 0
			}
		})
	}

	searchItemsCommit(t, database, "a search items fill not done", []searchItemsStatement{
		searchItemsSQL(`update search_items_fill set kind = '', id = '', done = false, completed_at = null`),
	})
	waiting, stopWaiting := context.WithCancel(context.Background())
	defer stopWaiting()
	fake := clocktest.New(fillClockStart)
	answer := start(waiting, fake)
	for read := 1; read <= 3; read++ {
		got := next(fmt.Sprintf("read %d of a search items fill not done to answer or arm the wait before the next", read), fake, answer)
		if got.answered {
			t.Fatalf("the wait answered %t at read %d of a search items fill not done; want it to read again after each retry until its context ends",
				got.ready, read)
		}
		fake.Set(got.armed[0])
	}
	stopWaiting()
	if testwait.Receive(t, "the wait on a search items fill not done to end with its context", answer) {
		t.Fatal("the wait answered true when its context ended with the search items fill not done")
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	searchItemsCommit(t, database, "a search items fill done", []searchItemsStatement{
		searchItemsSQL(`update search_items_fill set done = true, completed_at = now()`),
	})
	fake = clocktest.New(fillClockStart)
	if got := next("the wait on a finished search items fill to answer", fake, start(ctx, fake)); !got.answered || !got.ready {
		t.Fatalf("the wait on a finished search items fill answered=%t ready=%t and armed %v; want it to answer true without waiting",
			got.answered, got.ready, got.armed)
	}

	searchItemsCommit(t, database, "take the search items fill's record away", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_fill`),
	})
	fake = clocktest.New(fillClockStart)
	got := next("the wait on a deleted search items fill record to answer, or to arm its wait before another read", fake, start(ctx, fake))
	switch {
	case !got.answered:
		t.Fatalf("the wait armed %v to read the deleted search items fill record again; want it to stop for good at once", got.armed)
	case got.ready:
		t.Fatal("the wait answered true with the search items fill's record deleted, so the BM25 count fill would take the lease " +
			"that the search items fill, which stops on the same gone record, never records itself done under")
	}
}

func holdSearchFillLease(t *testing.T, database *store.Store, lease, caller string) (<-chan bool, func()) {
	t.Helper()
	ctx := context.Background()
	other := storetest.SecondProcess(t, database)
	callers, err := other.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	holder, err := callers.For(caller)
	if err != nil {
		t.Fatal(err)
	}
	taken, release := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, holder, lease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "other holder takes "+lease, taken)
	return held, releaseHolder
}

// The fill's loop stops on the one row that says the fill is over (store.SearchItemsFillDone),
// and a database without that row answers neither the pass nor the loop's own check: nothing in
// this release deletes it - 20261201082431 creates the table and inserts the row - so such a
// database was repaired by hand or restored from a dump taken before that migration, and the loop
// says so once and stops, as the embeddings fill's does
// (TestTheEmbeddingProjectKeyFillStopsWhenItsProgressRowIsGone).
//
// Negative control: a loop that does not read store.ErrSearchItemsFillGone as the record gone
// (runSearchItemsFillOn's gone set to nil) arms its wait for another try; seen failing so.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
func TestSearchTableFillStopsWhenItsRecordRowIsGone(t *testing.T) {
	searchItemsFillStopsWhenItsRecordIsGone(t, "delete from search_items_fill")
}

// The same stop for the same reason, the table gone rather than the row in it: Postgres answers
// the whole statement 42P01 there where it answers no row here, and the store names both with one
// sentinel (store.ErrSearchItemsFillGone).
//
// Negative control: as the row's above; seen failing so.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
func TestSearchTableFillStopsWhenItsRecordTableIsGone(t *testing.T) {
	searchItemsFillStopsWhenItsRecordIsGone(t, "drop table search_items_fill")
}

func searchItemsFillStopsWhenItsRecordIsGone(t *testing.T, gone string) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, gone); err != nil {
		t.Fatalf("take the fill's record away with %q: %v", gone, err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	leases := sweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases, 0)
	}()
	errorLines := func() []string {
		var failures []string
		for _, record := range records.Records() {
			if record.Level >= slog.LevelError {
				failures = append(failures, record.Message)
			}
		}
		return failures
	}
	stopped := testwait.Until(t, fmt.Sprintf("the fill to return after %q, or to arm its wait before another try (whether it returned)", gone), func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})
	if !stopped {
		t.Fatalf("the fill wrote the error lines %v after %q and armed its wait for another try at %v rather than return, so it takes the lease every interval for the life of the process",
			errorLines(), gone, fake.Armed())
	}

	if failures := errorLines(); len(failures) != 1 {
		t.Errorf("the fill logged %d errors after %q, want the one line that says so: %v", len(failures), gone, failures)
	}
}

func TestTheSearchWordCountsLoopWaitsOnAnEmptyListAndFillsALaterRelist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, step := range []struct{ what, statement string }{
		{"record the search items fill done", `update search_items_fill set done = true, completed_at = now()`},
		{"a project listed with no counts, as the migration lists one", `insert into search_word_projects (project_key, listed) values ('EMPTYA', true)`},
		{"two rows of the project", `
			insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			values ('issue', 'EMPTYA-1', 'EMPTYA', now(), 'issue', 'EMPTYA-1', 'alpha beta', 'alpha beta'::tsvector),
			       ('issue', 'EMPTYA-2', 'EMPTYA', now(), 'issue', 'EMPTYA-2', 'beta', 'beta'::tsvector)`},
	} {
		if _, err := database.Pool.Exec(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	type projectState struct {
		listed       bool
		items        int64
		relists      int64
		cursorKind   string
		cursorID     string
		relistedWord string
	}
	readState := func() (projectState, map[string]int64) {
		t.Helper()
		var state projectState
		var words map[string]int64
		if err := database.Pool.QueryRow(ctx, `
			select p.listed, p.items, p.relists, p.cursor_kind, p.cursor_id,
			       coalesce(p.relisted_word, ''),
			       coalesce((select jsonb_object_agg(c.word, c.items) from search_word_counts c
			                  where c.project_key = p.project_key), '{}'::jsonb)
			  from search_word_projects p where p.project_key = 'EMPTYA'`).
			Scan(&state.listed, &state.items, &state.relists, &state.cursorKind, &state.cursorID, &state.relistedWord, &words); err != nil {
			t.Fatalf("read EMPTYA's counts and walk state: %v", err)
		}
		return state, words
	}
	if owed, words := readState(); owed != (projectState{listed: true}) || len(words) != 0 {
		t.Fatalf("before the loop EMPTYA has state %+v and counts %v, want on the list at the start of the table with no counts", owed, words)
	}
	leases := sweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	walkCtx, stopWalk := context.WithCancel(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchWordCountsFillOn(walkCtx, fake, database, leases, 0)
	}()
	defer func() {
		stopWalk()
		testwait.Receive(t, "the walk's loop to return once its context ends", returned)
	}()
	wait := fake.AwaitArmed(t, "the walk loop's wait after its first look", 1)
	lookAgain := func(what string) {
		t.Helper()
		fake.Set(wait[0])
		wait = fake.AwaitArmed(t, "the walk loop's wait after "+what, 1)
	}

	filled, filledWords := readState()
	if filled.listed || filled.items != 2 || filled.relists != 0 || !maps.Equal(filledWords, map[string]int64{"alpha": 1, "beta": 2}) {
		t.Fatalf("after its first look EMPTYA has state %+v and counts %v, want off the list with two items, alpha counted once and beta twice", filled, filledWords)
	}
	lookAgain("its second look")
	after, afterWords := readState()
	if after != filled || !maps.Equal(afterWords, filledWords) {
		t.Fatalf("a later look at an empty list changed EMPTYA from %+v, %v to %+v, %v", filled, filledWords, after, afterWords)
	}

	for _, step := range []struct{ what, statement string }{
		{"the project's count of alpha deleted by hand", `delete from search_word_counts where project_key = 'EMPTYA' and word = 'alpha'`},
		{"a delete that takes that count below zero, which relists the project", `delete from search_items where kind = 'issue' and id = 'EMPTYA-1'`},
	} {
		if _, err := database.Pool.Exec(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	lookAgain("the look that walks the relisted project")
	after, afterWords = readState()
	if after.listed || after.items != 1 || !maps.Equal(afterWords, map[string]int64{"beta": 1}) {
		t.Fatalf("after the later relist EMPTYA has state %+v and counts %v, want off the list with one item and beta counted once", after, afterWords)
	}
	if listed, relists, err := database.SearchWordCountsOwed(ctx); err != nil || listed || relists != 1 {
		t.Fatalf("SearchWordCountsOwed = %v, %d, %v after the walk, want no walk owed and 1 relist", listed, relists, err)
	}
	lookAgain("the look after the walk")
	lookAgain("a later look at the same empty list")
	stable, stableWords := readState()
	if stable != after || !maps.Equal(stableWords, afterWords) {
		t.Errorf("later looks at the empty list changed EMPTYA from %+v, %v to %+v, %v", after, afterWords, stable, stableWords)
	}
}

// The row before the cursor stands for the batch that the holder committed.
func TestASearchWordCountsWalkASiblingHoldsGoesOnFromItsCursorOnceTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	searchItemsCommit(t, database, "a walk stopped after its first batch", []searchItemsStatement{
		searchItemsSQL(`update search_items_fill set done = true, completed_at = now()`),
		searchItemsSQL(`insert into search_word_projects (project_key, listed, cursor_kind, cursor_id) values ('HELDW', true, 'issue', 'HELDW-1')`),
		searchItemsSQL(`
			insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			values ('issue', 'HELDW-1', 'HELDW', now(), 'issue', 'HELDW-1', 'alpha beta', 'alpha beta'::tsvector),
			       ('issue', 'HELDW-2', 'HELDW', now(), 'issue', 'HELDW-2', 'beta', 'beta'::tsvector)`),
	})
	requireCounts := func(when string, wantListed bool, want map[string]int64) {
		t.Helper()
		var listed bool
		var words map[string]int64
		if err := database.Pool.QueryRow(ctx, `
			select p.listed, (select jsonb_object_agg(c.word, c.items) from search_word_counts c where c.project_key = p.project_key)
			from search_word_projects p where p.project_key = 'HELDW'`).Scan(&listed, &words); err != nil {
			t.Fatalf("read HELDW's counts %s: %v", when, err)
		}
		if listed != wantListed || !maps.Equal(words, want) {
			t.Fatalf("%s HELDW has listed=%v and counts %v, want listed=%v and %v", when, listed, words, wantListed, want)
		}
	}
	committed := map[string]int64{"alpha": 1, "beta": 1}
	requireCounts("before the walk", true, committed)

	leases := sweepLeases(t, database)
	holder, releaseHolder := holdSearchFillLease(t, database, searchWordCountsFillLease, "search word counts lease test")
	fake := clocktest.New(fillClockStart)
	walkCtx, stopWalk := context.WithCancel(ctx)
	returned := make(chan struct{})
	const interval = 2 * time.Second
	go func() {
		defer close(returned)
		runSearchWordCountsFillOn(walkCtx, fake, database, leases, interval)
	}()
	defer func() {
		stopWalk()
		testwait.Receive(t, "the walk's loop to return once its context ends", returned)
	}()
	armed := fake.AwaitArmed(t, "the walk's wait after the held lease", 1)
	if wait := armed[0].Sub(fake.Now()); wait < interval || wait > interval+interval/10 {
		t.Fatalf("the walk looks again after %v, want the given %v and at most a tenth more", wait, interval)
	}
	requireCounts("while a sibling holds the lease", true, committed)

	releaseHolder()
	if !testwait.Receive(t, "the sibling to release the lease", holder) {
		t.Fatal("the sibling never held the lease")
	}
	fake.Set(armed[0])
	fake.AwaitArmed(t, "the walk's wait after its walk", 1)
	requireCounts("after the lease is free", false, map[string]int64{"alpha": 1, "beta": 2})
}
