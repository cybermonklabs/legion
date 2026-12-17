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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchItemsAuthor writes every item below and is the person a visibility row reserves an item's
// node for; searchItemsReader is anybody else.
var (
	searchItemsAuthor = model.Actor{Kind: "user", ID: "alice"}
	searchItemsReader = model.Actor{Kind: "user", ID: "bob"}
)

// searchItemsAuthorJSON is searchItemsAuthor as an item's author column holds it.
const searchItemsAuthorJSON = `{"kind":"user","id":"alice"}`

// searchItemsStatement is one statement of a write, run in the write's transaction.
type searchItemsStatement struct {
	sql  string
	args []any
}

func searchItemsSQL(sql string, args ...any) searchItemsStatement {
	return searchItemsStatement{sql: sql, args: args}
}

// searchItemsRun runs statements, in order, in tx.
func searchItemsRun(ctx context.Context, tx pgx.Tx, statements []searchItemsStatement) error {
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement.sql), " "), err)
		}
	}
	return nil
}

// searchItemsCommit runs statements as one transaction of their own, as a person's write is.
func searchItemsCommit(t *testing.T, database *store.Store, what string, statements []searchItemsStatement) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return searchItemsRun(context.Background(), tx, statements)
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// seedSearchItemsParent stores the project every item below belongs to and SRCH-1, the issue the
// comments, asks and messages are written on. Neither is an item a row below writes.
func seedSearchItemsParent(t *testing.T, database *store.Store) {
	t.Helper()
	searchItemsCommit(t, database, "seed the project and the posts' issue", []searchItemsStatement{
		searchItemsSQL(`insert into projects (key, name, default_assignee) values ('SRCH', 'Search', 'alice@d.example')`),
		insertSearchIssue("SRCH-1", 1, "The posts' issue"),
	})
}

// The writes of each kind, each the statements an item's write sends.

func insertSearchIssue(key string, number int, title string) searchItemsStatement {
	return searchItemsSQL(`
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'SRCH', $2, $3, $4, $5)`, key, number, title, searchItemsAuthorJSON, fmt.Sprintf("%08d", number))
}

// insertSearchDocument stores a document of the project with one version holding markdown: the
// issue's primary document where issueKey is not empty, a project document otherwise.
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

// deleteSearchDocument removes a document as the removal route does (api/artifact_removal.go): its
// versions and its document_search row, then the artifact.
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

// settleSearchAsk answers the ask through the one row write asks.Settle sends, which names state,
// answer and resolution.
func settleSearchAsk(id, text string) searchItemsStatement {
	return searchItemsSQL(`update asks set state = 'answered', answer = $2::jsonb, resolution = null where id = $1::uuid`,
		id, fmt.Sprintf(`{"user":"alice","selected":[],"text":%q,"at":"2026-12-01T00:00:00Z"}`, text))
}

func insertSearchMessage(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into messages (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

// searchItemState is the columns of an item's row a reader of the table compares: the node it
// names, its name, its text and its vector.
type searchItemState struct {
	nodeKind, nodeID, name, text, search string
}

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// expectedSearchItems is the row every searchable item should have, by its key, its name made as
// the design makes it: read from the live tables apart from the store's own read
// (searchtest.ExpectedItemsQuery).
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

// storedSearchItems is every row search_items holds, by its key, that where admits.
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
	// The items were stored before the triggers, as far as the fill can tell: no worker runs here,
	// the queue the triggers filled is emptied, and the record says no batch has moved.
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

	// The other process, with a pool of its own on the same database, takes the lease through the
	// machinery the server takes it through and stands inside its pass.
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
	// A failure above the release calls it too, so the holder's goroutine does not outlive the test.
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

	// This process, as the boot starts it, on a clock the test moves try by try.
	leases := sweepLeases(t, database)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases)
	}()

	// Its first try is made as the loop starts, with no move of the clock. A try that finds the
	// lease held arms its wait for the next; a fill that took the lease it should not have returns
	// there instead, arming nothing, and the test goes straight to the checks below, which read
	// the rows it wrote, since a wait for its next try would wait for an arm that never comes.
	firstTryReturned := testwait.Until(t, "the fill's first try to arm its wait before the next, or to return (whether it returned)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})

	// Twenty of its retries pass while the lease is held elsewhere, and it writes nothing in any
	// of them. Each move is made once the try before it has armed its wait, so that try found the
	// lease held. The last move starts a twenty-first try, and the absence below is read only once
	// that try has armed its own wait in turn (afterTheLastSkip): every try the loop made by then
	// found the lease held and is over, and the next one waits for the test to move the clock.
	// That try has to find the lease held before the holder lets go, too: let go while that try
	// was still on its way to the lease, the holder would hand the lease to it rather than to the
	// next one, the fill would finish and return there, and no wait would ever be armed again for
	// the move after the release to find.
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

	// Its next try takes the lease the other process let go.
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
		searchItemsSQL(`delete from search_items_bm25_counts where kind = 'issue' and id = 'SRCH-2'`),
		searchItemsSQL(`update search_items_bm25_fill set kind = 'issue', id = 'SRCH-1', done = false`),
	})
	fake := clocktest.New(fillClockStart)
	leases := sweepLeases(t, database)
	runSearchItemsFillOn(ctx, fake, database, leases)

	holder, releaseHolder := holdSearchItemsFillLease(t, database, "BM25 counts lease test")
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil)
	}()
	armed := fake.AwaitArmed(t, "count fill retry after held lease", 1)
	missing := func() bool {
		t.Helper()
		var none bool
		if err := database.Pool.QueryRow(ctx, `select not exists (select from search_items_bm25_counts where kind = 'issue' and id = 'SRCH-2')`).Scan(&none); err != nil {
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
	if err := database.Pool.QueryRow(ctx, `select done from search_items_bm25_fill`).Scan(&done); err != nil || !done {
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
		searchItemsSQL(`update search_items_bm25_fill set kind = '', id = '', done = true, completed_at = now()`),
	})
	leases := sweepLeases(t, database)
	holder, releaseHolder := holdSearchItemsFillLease(t, database, "BM25 counts done test")
	fake := clocktest.New(fillClockStart)
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil)
	}()
	testwait.Receive(t, "the finished count fill to return without trying for the lease", returned)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the finished count fill armed %v, a wait for another try at the lease", armed)
	}
	searchItemsCommit(t, database, "reopen the count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_fill set done = false, completed_at = null`),
	})
	reopened := make(chan struct{})
	go func() {
		defer close(reopened)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil)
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

// holdSearchItemsFillLease takes searchItemsFillLease from a second process of database and holds
// it until release is called (or the test ends), answering a channel that receives whether that
// process held it once it lets go.
func holdSearchItemsFillLease(t *testing.T, database *store.Store, caller string) (<-chan bool, func()) {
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
		held <- duty.Exclusive(ctx, nil, holder, searchItemsFillLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "other holder takes search items lease", taken)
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
func TestSearchTableFillStopsWhenItsRecordRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
	searchItemsFillStopsWhenItsRecordIsGone(t, "delete from search_items_fill")
}

// The same stop for the same reason, the table gone rather than the row in it: Postgres answers
// the whole statement 42P01 there where it answers no row here, and the store names both with one
// sentinel (store.ErrSearchItemsFillGone).
//
// Negative control: as the row's above; seen failing so.
func TestSearchTableFillStopsWhenItsRecordTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
	searchItemsFillStopsWhenItsRecordIsGone(t, "drop table search_items_fill")
}

// searchItemsFillStopsWhenItsRecordIsGone runs the fill's loop on a database the statement gone
// has taken the fill's record from, and holds it to the two properties above: it returns, and it
// writes one error line. Its wait between tries runs on a fake clock the test never moves, so the
// loop either returns or arms that wait to try again, and the test waits for whichever comes
// first: an armed wait is the fact that it went on. Once it has returned it writes nothing more,
// so the lines it wrote by then are every line it writes.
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
	// Cancelled when the test ends, so a loop that did not stop stops with it rather than logging
	// on against a closed pool for the rest of the package's run.
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases)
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

	// The loop has returned, so no later interval brings another line of it.
	if failures := errorLines(); len(failures) != 1 {
		t.Errorf("the fill logged %d errors after %q, want the one line that says so: %v", len(failures), gone, failures)
	}
}
