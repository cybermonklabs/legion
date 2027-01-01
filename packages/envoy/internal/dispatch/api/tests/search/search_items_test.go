//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/searchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		searchItemsSQL(`select by_hand.write('person', 'alice', now(), $1, array[('person', 'alice', null, null)::by_hand.node], '{}')`, searchItemsAuthorJSON),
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
	return searchItemsSQL(`select by_hand.settle($1::uuid, 'answered', $2::jsonb)`,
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

var fillClockStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// The count fill's cursor survives a try that another process's lease turned away, and the next
// try resumes it.
func TestBM25CountFillSharesLeaseAndResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	searchItemsCommit(t, database, "second issue", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A second orchard"+strings.Repeat(" filler", 700))})
	apitest.DrainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "resume count fill", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_bm25_terms where kind = 'issue' and id = 'SRCH-2'`),
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = 'issue', id = 'SRCH-1', done = false`),
		searchItemsSQL(`insert into search_word_projects (project_key, listed) values ('LATER', true)`),
	})
	fake := clocktest.New(fillClockStart)
	leases := apitest.SweepLeases(t, database)
	holder, releaseHolder := holdSearchFillLease(t, database, search.BM25CountsFillLease, "BM25 counts lease test")
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	const interval = 2 * time.Second
	go func() {
		defer close(returned)
		search.RunSearchCountsOnForTest(fillCtx, fake, database, leases, nil, interval)
	}()
	armed := fake.AwaitArmed(t, "the wait after the look that finds the count fill held", 1)
	if wait := armed[0].Sub(fake.Now()); wait < interval || wait > interval+interval/10 {
		t.Fatalf("the count fill tries the held lease again after %v, want the given %v and at most a tenth more", wait, interval)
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
	var listed bool
	if err := database.Pool.QueryRow(ctx, `select listed from search_word_projects where project_key = 'LATER'`).Scan(&listed); err != nil || listed {
		t.Fatalf("LATER is listed %t (%v) after the first look beside a held count fill, want it walked and off the list", listed, err)
	}
	releaseHolder()
	if !testwait.Receive(t, "other holder releases lease", holder) {
		t.Fatal("negative control: the other process never held the lease")
	}
	t.Logf("control: another lease holder prevented the count fill from writing")
	fake.Set(armed[0])
	fake.AwaitArmed(t, "the wait after the look that finds the count fill's lease free", 1)
	cancel()
	testwait.Receive(t, "the search counts job to stop with its context", returned)
	var done bool
	if err := database.Pool.QueryRow(ctx, `select done from search_items_bm25_terms_fill`).Scan(&done); err != nil || !done {
		t.Fatalf("count fill completion = %v, %v", done, err)
	}
	if missing() {
		t.Fatal("count fill did not resume: SRCH-2 has no counts")
	}
}

type countedLeases struct {
	duty.Leases
	taken atomic.Int32
}

func (l *countedLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	l.taken.Add(1)
	return l.Leases.Acquire(ctx)
}

func TestBM25CountFillDoneTakesNoLease(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	searchItemsCommit(t, database, "a finished count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = '', id = '', done = true, completed_at = now()`),
	})
	leases := &countedLeases{Leases: apitest.SweepLeases(t, database)}
	fake := clocktest.New(fillClockStart)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		search.RunSearchCountsOnForTest(runCtx, fake, database, leases, nil, 0)
	}()
	armed := fake.AwaitArmed(t, "the wait after the look that finds the count fill done", 1)
	if taken := leases.taken.Load(); taken != 0 {
		t.Fatalf("a look at a finished count fill asked for %d leases, want none", taken)
	}
	searchItemsCommit(t, database, "reopen the count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_terms_fill set done = false, completed_at = null`),
	})
	fake.Set(armed[0])
	fake.AwaitArmed(t, "control: the wait after the look that finds the count fill reopened", 1)
	if taken := leases.taken.Load(); taken != 1 {
		t.Fatalf("control: a look at a reopened count fill asked for %d leases, want one", taken)
	}
	cancel()
	testwait.Receive(t, "the search counts job to stop with its context", returned)
}

func TestAProcessInTheWalkFinishesABM25CountFillReopenedLater(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	searchItemsCommit(t, database, "second issue", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A second orchard"+strings.Repeat(" filler", 700))})
	apitest.DrainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "a finished count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = '', id = '', done = true, completed_at = now()`),
	})
	leases := apitest.SweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		search.RunSearchCountsOnForTest(runCtx, fake, database, leases, nil, 0)
	}()
	armed := fake.AwaitArmed(t, "the walk's wait after its first look", 1)
	searchItemsCommit(t, database, "a later boot reopens the count fill and stops at a cursor, and a project is listed", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_bm25_terms where kind = 'issue' and id = 'SRCH-2'`),
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = 'issue', id = 'SRCH-1', done = false, completed_at = null`),
		searchItemsSQL(`insert into search_word_projects (project_key, listed) values ('LATER', true)`),
	})
	type state struct{ done, counted, listed bool }
	afterNextLook := func(what string) state {
		t.Helper()
		fake.Set(armed[0])
		armed = fake.AwaitArmed(t, what, 1)
		var after state
		if err := database.Pool.QueryRow(ctx, `
			select done, exists (select from search_items_bm25_terms where kind = 'issue' and id = 'SRCH-2'),
			       (select listed from search_word_projects where project_key = 'LATER')
			from search_items_bm25_terms_fill`).Scan(&after.done, &after.counted, &after.listed); err != nil {
			t.Fatal(err)
		}
		return after
	}
	holder, releaseHolder := holdSearchFillLease(t, database, search.BM25CountsFillLease, "the later boot")
	if after := afterNextLook("a wait after the look that finds the fill held"); after != (state{}) {
		t.Fatalf("after a look while the later boot holds the reopened fill: %+v, want the fill as it was and LATER walked and off the list", after)
	}
	releaseHolder()
	if !testwait.Receive(t, "the later boot to end", holder) {
		t.Fatal("the later boot never held the lease")
	}
	if after := afterNextLook("the walk's wait after the look that finds the fill free"); after != (state{done: true, counted: true}) {
		t.Errorf("after the first look once the later boot ended: %+v, want the fill done and SRCH-2 counted", after)
	}
	cancel()
	testwait.Receive(t, "the search counts job to stop with its context", returned)
}

type pausedCountFill struct {
	database *store.Store
	clock    *clocktest.Fake
	leases   *countedLeases
	paused   <-chan struct{}
}

func startSearchCountsBesideAPausedFill(t *testing.T, before ...searchItemsStatement) pausedCountFill {
	t.Helper()
	database := storetest.Open(t)
	searchItemsCommit(t, database, "an open count fill", append([]searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`),
	}, before...))
	paused := make(chan struct{})
	pause := func(ctx context.Context) error {
		select {
		case paused <- struct{}{}:
			<-ctx.Done()
		case <-ctx.Done():
		}
		return ctx.Err()
	}
	fake, leases := clocktest.New(fillClockStart), &countedLeases{Leases: apitest.SweepLeases(t, database)}
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		search.RunSearchCountsOnForTest(ctx, fake, database, leases, pause, 0)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the search counts job to stop with its context", returned)
	})
	return pausedCountFill{database: database, clock: fake, leases: leases, paused: paused}
}

func (f pausedCountFill) requireWalked(t *testing.T, when string) {
	t.Helper()
	if apitest.SearchWordsListed(t, f.database, "LATER") {
		t.Fatalf("LATER is on the counts' list %s, want it walked and off the list", when)
	}
}

func TestTheWalkGoesBeforeABM25CountFillThatPausesForGood(t *testing.T) {
	t.Parallel()
	job := startSearchCountsBesideAPausedFill(t,
		searchItemsSQL(`insert into search_word_projects (project_key, listed) values ('LATER', true)`))
	testwait.Receive(t, "the count fill to pause", job.paused)
	job.requireWalked(t, "when the count fill pauses")
}

func TestAProjectListedWhileTheBM25CountFillPausesIsWalkedAtTheNextLook(t *testing.T) {
	t.Parallel()
	job := startSearchCountsBesideAPausedFill(t,
		searchItemsSQL(`insert into search_word_projects (project_key, listed) values ('LATER', false)`))
	testwait.Receive(t, "the count fill to pause", job.paused)
	taken := job.leases.taken.Load()
	nextLook := func(what string) {
		t.Helper()
		look := job.clock.AwaitArmed(t, what, 1)
		if wait := look[0].Sub(job.clock.Now()); wait < time.Minute || wait > time.Minute+6*time.Second {
			t.Fatalf("%s comes after %v, want a minute and at most a tenth more", what, wait)
		}
		job.clock.Set(look[0])
		testwait.Receive(t, "the count fill to pause again after "+what, job.paused)
	}
	nextLook("the look that finds no project listed")
	if again := job.leases.taken.Load(); again != taken {
		t.Errorf("a look that finds no project listed took %d leases, want the count fill's pass to go on under the one it holds", again-taken)
	}
	searchItemsCommit(t, job.database, "a project listed again", []searchItemsStatement{
		searchItemsSQL(`update search_word_projects set listed = true where project_key = 'LATER'`),
	})
	nextLook("the look that finds LATER listed")
	job.requireWalked(t, "after the look that follows its listing")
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

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which runSearchCountsOn writes its error lines to.
func TestTheWalkSaysOnceThatTheBM25CountFillsRecordIsGone(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, later string
	}{
		{"before the start", "delete from search_items_bm25_terms_fill", "select 1"},
		{"before the start, with its table", "drop table search_items_bm25_terms_fill", "select 1"},
		{"during the walk", "update search_items_bm25_terms_fill set kind = '', id = '', done = true, completed_at = now()", "delete from search_items_bm25_terms_fill"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			searchItemsCommit(t, database, "the count fill's record before the start", []searchItemsStatement{searchItemsSQL(tc.before)})
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			leases := apitest.SweepLeases(t, database)
			fake := clocktest.New(fillClockStart)
			runCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				search.RunSearchCountsOnForTest(runCtx, fake, database, leases, nil, 0)
			}()
			armed := fake.AwaitArmed(t, "the walk's wait after its first look", 1)
			searchItemsCommit(t, database, "the count fill's record during the walk", []searchItemsStatement{searchItemsSQL(tc.later)})
			nextLook := func() {
				t.Helper()
				fake.Set(armed[0])
				armed = fake.AwaitArmed(t, "the walk's wait after a later look", 1)
			}
			nextLook()
			nextLook()
			searchItemsCommit(t, database, "a project listed after the record is gone", []searchItemsStatement{
				searchItemsSQL(`insert into search_word_projects (project_key, listed) values ('LATER', true)`),
			})
			nextLook()
			var listed bool
			if err := database.Pool.QueryRow(t.Context(), `select listed from search_word_projects where project_key = 'LATER'`).Scan(&listed); err != nil || listed {
				t.Errorf("LATER is listed %t (%v) after the next look, want it walked and off the list", listed, err)
			}
			cancel()
			testwait.Receive(t, "the search counts job to stop with its context", returned)
			var failures []string
			for _, record := range records.Records() {
				if record.Level >= slog.LevelError {
					failures = append(failures, record.Message)
				}
			}
			if len(failures) != 1 || !strings.Contains(failures[0], "cannot read its progress row") {
				t.Errorf("a start and three later looks logged the errors %q, want the one line that says the record is gone", failures)
			}
		})
	}
}

func TestTheSearchWordCountsLoopWaitsOnAnEmptyListAndFillsALaterRelist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, step := range []struct{ what, statement string }{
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
	leases := apitest.SweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	walkCtx, stopWalk := context.WithCancel(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		search.RunSearchCountsOnForTest(walkCtx, fake, database, leases, nil, 0)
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

func TestASearchWordCountsWalkASiblingHoldsGoesOnFromItsCursorOnceTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	searchItemsCommit(t, database, "a walk stopped after its first batch", []searchItemsStatement{
		searchItemsSQL(`insert into search_word_projects (project_key, listed, cursor_kind, cursor_id) values ('HELDW', true, 'issue', 'HELDW-1')`),
		searchItemsSQL(`
			insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			values ('issue', 'HELDW-1', 'HELDW', now(), 'issue', 'HELDW-1', 'alpha beta', 'alpha beta'::tsvector),
			       ('issue', 'HELDW-2', 'HELDW', now(), 'issue', 'HELDW-2', 'beta', 'beta'::tsvector)`),
		searchItemsSQL(`update search_word_counts set items = 5 where project_key = 'HELDW' and word = 'alpha'`),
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
	committed := map[string]int64{"alpha": 5, "beta": 1}
	requireCounts("before the walk", true, committed)

	leases := apitest.SweepLeases(t, database)
	holder, releaseHolder := holdSearchFillLease(t, database, search.SearchWordCountsFillLease, "search word counts lease test")
	fake := clocktest.New(fillClockStart)
	walkCtx, stopWalk := context.WithCancel(ctx)
	returned := make(chan struct{})
	const interval = 2 * time.Second
	go func() {
		defer close(returned)
		search.RunSearchCountsOnForTest(walkCtx, fake, database, leases, nil, interval)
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
	requireCounts("after the lease is free", false, map[string]int64{"alpha": 5, "beta": 2})
}
