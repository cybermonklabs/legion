package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// bm25StoredCountsQuery reads the stored counts of one search item as one text: no row where the
// item has none.
const bm25StoredCountsQuery = `select lexemes::text || counts::text || length::text || stamp from search_items_bm25_terms where kind = $1 and id = $2`

// insertBM25Comment inserts one comment row of search_items with text, as a writer that holds no
// search items lock does; its trigger writes the counts where text is long.
func insertBM25Comment(t *testing.T, db *Store, id, text string) {
	t.Helper()
	seedSearchItemsExec(t, db, "comment "+id, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', $1, now(), 'comment', $1, $2, ''::tsvector)`, id, text)
}

// Counts must follow the same committed text as the worker's upsert, including an edit.
func TestSearchItemBM25CountsFollowWorkerUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	id := seedSearchItemsIssue(t, db, 1, "Orchard orchard"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	check := func(word string, want int) {
		t.Helper()
		var count int
		err := db.Pool.QueryRow(ctx, `select coalesce(sum(w.count), 0)::int
			from search_items_bm25_terms c cross join lateral unnest(c.lexemes, c.counts) w(lexeme, count)
			where c.kind = 'issue' and c.id = $1 and w.lexeme = $2`, id, word).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("count of %s = %d, %v; want %d", word, count, err, want)
		}
	}
	check("orchard", 2)
	seedSearchItemsExec(t, db, "edit issue", `update issues set title = $2 where key = $1`, id, "Harbor harbor harbor"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	check("orchard", 0)
	check("harbor", 3)
}

// A writer that holds no search items lock and changes a long text while the fill waits on that
// item's row leaves the counts of the text it committed, not of the text the fill first read. The
// writer's transaction changes the text and holds; the fill's batch reads the old text and waits
// on the row; the writer commits; the fill's write must then count the committed text. A fill that
// counted the text in the same statement that waits for the row kept the old text's counts under
// the current stamp (PostgreSQL re-checks the newest row version for the lock but not the counts a
// function of the row already computed), which no later fill repairs.
func TestBM25CountsFillCountsTheTextAWriterCommittedWhileItWaited(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	insertBM25Comment(t, db, "a", "orchard "+strings.Repeat("padding ", 520))
	seedSearchItemsExec(t, db, "counts the fill must write", `delete from search_items_bm25_terms`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`)

	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := writer.Exec(ctx, `update search_items set text = 'harbor ' || repeat('padding ', 520) where kind = 'comment' and id = 'a'`); err != nil {
		t.Fatalf("the writer's update: %v", err)
	}
	var writerPID int32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	filled := make(chan error, 1)
	go func() {
		_, err := db.fillBM25CountsBatch(ctx, 1)
		filled <- err
	}()
	testwait.Until(t, "the fill's batch to wait on the writer's row", func() (bool, bool) {
		select {
		case err := <-filled:
			t.Fatalf("the fill's batch ended (%v) before it waited on the writer's row", err)
		default:
		}
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))`, writerPID).Scan(&waiting); err != nil {
			t.Fatalf("read whether the fill's batch waits on the writer's row: %v", err)
		}
		return waiting, waiting
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the fill's batch to commit", filled); err != nil {
		t.Fatalf("the fill's batch: %v", err)
	}
	var lexemes []string
	var current bool
	if err := db.Pool.QueryRow(ctx, `select lexemes, stamp = search_items_bm25_fingerprint(search_items_bm25_config())
		from search_items_bm25_terms where kind = 'comment' and id = 'a'`).Scan(&lexemes, &current); err != nil {
		t.Fatal(err)
	}
	if !current || !slices.Contains(lexemes, "harbor") || slices.Contains(lexemes, "orchard") {
		t.Errorf("the counts after the fill hold %v (stamp current %v), want the committed text's: harbor and no orchard", lexemes, current)
	}
}

// A committed batch advances its cursor with its counts; an interrupted pass resumes after it.
func TestBM25CountsBackfillResumesCommittedBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	seedSearchItemsIssue(t, db, 1, "First orchard"+strings.Repeat(" filler", 700))
	seedSearchItemsIssue(t, db, 2, "Second orchard"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	seedSearchItemsExec(t, db, "short row after long rows", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search) values ('message', 'short', now(), 'message', 'short', 'small', ''::tsvector)`)
	seedSearchItemsExec(t, db, "rows stored before the counts", `delete from search_items_bm25_terms`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`)
	first, err := db.fillBM25CountsBatch(ctx, 1)
	if err != nil || first.finished {
		t.Fatalf("first batch = %+v, %v; want unfinished", first, err)
	}
	var filled int
	if err := db.Pool.QueryRow(ctx, `select count(*) from search_items_bm25_terms`).Scan(&filled); err != nil || filled != 1 {
		t.Fatalf("first batch filled %d, %v; want one", filled, err)
	}
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 1 {
		t.Fatalf("resumed fill wrote %d rows, error %v; want one", written, err)
	}
	var missing int
	var done bool
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from search_items s where octet_length(s.text) > 4096
		and not exists (select from search_items_bm25_terms c where (c.kind, c.id) = (s.kind, s.id))), done
		from search_items_bm25_terms_fill`).Scan(&missing, &done); err != nil || missing != 0 || !done {
		t.Fatalf("resumed fill long rows missing %d, done %v, error %v", missing, done, err)
	}
	seedSearchItemsExec(t, db, "corrupt long counts without changing stamps", `update search_items_bm25_terms set lexemes = '{}', counts = '{}', length = 0`)
	seedSearchItemsExec(t, db, "restart ordinary fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 0 {
		t.Fatalf("ordinary fill wrote %d rows with current stamps, error %v; want zero", written, err)
	}
	t.Logf("control: ordinary fill did not rewrite corrupt counts with current stamps")
	seedSearchItemsExec(t, db, "force rebuild", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = true, completed_at = null`)
	stop := errors.New("load is high")
	if _, err := db.FillBM25CountsWhen(ctx, func(context.Context) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("pause error = %v; want %v", err, stop)
	}
	t.Logf("control: busy signal stopped the fill before its next batch")
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 2 {
		t.Fatalf("forced fill wrote %d rows, error %v; want two", written, err)
	}
	var stale int
	var force bool
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from search_items_bm25_terms where length = 0), force
		from search_items_bm25_terms_fill`).Scan(&stale, &force); err != nil || stale != 0 || force {
		t.Fatalf("forced rebuild stale %d, force %v, error %v", stale, force, err)
	}
	var shortNone bool
	var lastKind, lastID string
	if err := db.Pool.QueryRow(ctx, `select not exists (select from search_items_bm25_terms where kind = 'message' and id = 'short'), f.kind, f.id
		from search_items_bm25_terms_fill f`).Scan(&shortNone, &lastKind, &lastID); err != nil || !shortNone || lastKind != "message" || lastID != "short" {
		t.Fatalf("short row without counts=%v cursor=(%q,%q) error=%v", shortNone, lastKind, lastID, err)
	}
}

// A finished fill costs one read of its record and writes no line, and does not run a batch.
// Negative control: the same fill reopened writes its began and finished lines.
func TestBM25CountsFillDoneWritesNothing(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the lines the fill writes.
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	seedSearchItemsExec(t, db, "a finished fill", `update search_items_bm25_terms_fill set kind = 'comment', id = 'z', done = true, completed_at = now()`)
	if written, err := db.FillBM25CountsWhen(ctx, func(context.Context) error {
		t.Fatal("a finished fill asked whether to pause before a batch")
		return nil
	}); err != nil || written != 0 {
		t.Fatalf("finished fill wrote %d rows: %v; want none", written, err)
	}
	fillLines := func() []string {
		var lines []string
		for _, record := range records.Records() {
			if strings.HasPrefix(record.Message, "dispatch: BM25 count fill") {
				lines = append(lines, record.Message)
			}
		}
		return lines
	}
	if lines := fillLines(); len(lines) != 0 {
		t.Fatalf("finished fill wrote the lines %q; want none", lines)
	}
	seedSearchItemsExec(t, db, "reopen the fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`)
	if _, err := db.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var began, finished bool
	for _, line := range fillLines() {
		began = began || line == bm25CountsFillBeganLine
		finished = finished || line == bm25CountsFillFinishedLine
	}
	if !began || !finished {
		t.Fatalf("control: reopened fill began=%v finished=%v; want both lines, so the empty log above could not have read them", began, finished)
	}
	t.Log("control: the reopened fill wrote its began and finished lines")
}

// A boot reopens a finished fill when any stored row carries a stamp other than the current
// fingerprint, on either side of it, and the ordinary fill then repairs that row. Negative
// control: with every stamp current, or no counts at all, the record stays finished.
func TestBM25CountsFillReopensForAnotherFingerprint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	reopen := func(want bool, what string) {
		t.Helper()
		reopened, err := db.ReopenStaleBM25CountsFill(ctx)
		if err != nil || reopened != want {
			t.Fatalf("%s: reopened=%v error=%v; want %v", what, reopened, err, want)
		}
		var kind, id string
		var done bool
		if err := db.Pool.QueryRow(ctx, `select kind, id, done from search_items_bm25_terms_fill`).Scan(&kind, &id, &done); err != nil {
			t.Fatal(err)
		}
		if want && (kind != "" || id != "" || done) {
			t.Fatalf("%s: reopened record (%q, %q) done=%v; want the first key, not done", what, kind, id, done)
		}
		if !want && !done {
			t.Fatalf("%s: the record is not done", what)
		}
	}
	repair := func(id string) {
		t.Helper()
		if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 1 {
			t.Fatalf("fill after a stale stamp on %s wrote %d rows: %v; want one", id, written, err)
		}
		var current bool
		if err := db.Pool.QueryRow(ctx, `select stamp = search_items_bm25_fingerprint(search_items_bm25_config())
			from search_items_bm25_terms where kind = 'comment' and id = $1`, id).Scan(&current); err != nil || !current {
			t.Fatalf("stamp of %s current=%v after the fill: %v", id, current, err)
		}
	}
	seedSearchItemsExec(t, db, "a finished fill", `update search_items_bm25_terms_fill set kind = 'comment', id = 'b', done = true, completed_at = now()`)
	reopen(false, "no stored counts")
	insertBM25Comment(t, db, "a", "orchard "+strings.Repeat("padding ", 520))
	insertBM25Comment(t, db, "b", "harbor "+strings.Repeat("padding ", 520))
	reopen(false, "every stamp current")
	t.Log("control: with every stamp current the record stayed finished")
	seedSearchItemsExec(t, db, "a stamp below the current one", `update search_items_bm25_terms set stamp = '' where id = 'a'`)
	reopen(true, "a stamp below the current one")
	repair("a")
	reopen(false, "after the fill repaired the low stamp")
	seedSearchItemsExec(t, db, "a stamp above the current one", `update search_items_bm25_terms set stamp = 'zzzz' where id = 'b'`)
	reopen(true, "a stamp above the current one")
	repair("b")
	reopen(false, "after the fill repaired the high stamp")
}

// The fill writes the counts table alone, so the scores the read computes from text on the bm25
// index over every kind do not move: they are bit for bit those before. Negative control: a write
// of each long row's own search_items row (written_at, a column of an index, so no HOT update)
// moves them, which is what writing the counts in search_items would have done.
func TestBM25CountsFillLeavesTextScoresBitEqual(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsExec(t, db, "long and short comments", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', lpad(i::text, 2, '0'), '2026-01-01 00:00:00+00'::timestamptz, 'comment', i::text,
		       repeat('orchard ', i) || repeat('filler words here ', case when i % 2 = 0 then 10 else 400 end), ''::tsvector
		  from generate_series(1, 6) i`)
	scores := func() string {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `select encode(float8send(bm25_text_bm25query_score(s.text, to_bm25query('orchard', 'search_items_bm25'))), 'hex')
			from search_items s where s.kind = 'comment' order by s.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var read []string
		for rows.Next() {
			var score string
			if err := rows.Scan(&score); err != nil {
				t.Fatal(err)
			}
			read = append(read, score)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(read) != 6 {
			t.Fatalf("scored %d comments, want 6", len(read))
		}
		return strings.Join(read, ",")
	}
	before := scores()
	seedSearchItemsExec(t, db, "counts lost", `delete from search_items_bm25_terms`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 3 {
		t.Fatalf("fill wrote %d rows: %v; want the three long ones", written, err)
	}
	if after := scores(); after != before {
		t.Fatalf("the fill moved the text scores: before %s, after %s", before, after)
	}
	seedSearchItemsExec(t, db, "rewrite the long rows", `update search_items set written_at = written_at + interval '1 microsecond'
		where kind = 'comment' and octet_length(text) > search_items_bm25_min_bytes()`)
	if moved := scores(); moved == before {
		t.Fatalf("control: rewriting the long rows left the scores %s, so the equality above cannot see a rewritten row", moved)
	}
	t.Log("control: rewriting the long search_items rows moved the text scores")
}

// A run of cheap rows must not make the first batch of a new kind tokenize 200 documents.
func TestBM25CountsFillStartsNewKindWithOneLongRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsExec(t, db, "short comments", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', lpad(i::text, 4, '0'), now(), 'comment', i::text, 'small', ''::tsvector from generate_series(1, 200) i`)
	seedSearchItemsExec(t, db, "long documents", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'document', i::text, now(), 'document', i::text, repeat('orchard ', 600), ''::tsvector from generate_series(1, 2) i`)
	seedSearchItemsExec(t, db, "mark long counts missing", `delete from search_items_bm25_terms where kind = 'document'`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`)
	first, err := db.fillBM25CountsBatch(ctx, 200)
	if err != nil || first.written != 0 || first.finished {
		t.Fatalf("short batch = %+v, error %v; want no writes and unfinished", first, err)
	}
	next, err := db.fillBM25CountsBatch(ctx, 200)
	if err != nil || next.written != 1 || next.finished {
		t.Fatalf("first document batch = %+v, error %v; want one write and unfinished", next, err)
	}
}

func TestNextBM25CountsFillBatchUsesActualWrites(t *testing.T) {
	t.Parallel()
	cheap := searchItemsFillBatchResult{held: time.Millisecond}
	if got := nextBM25CountsFillBatch(200, cheap); got != 1 {
		t.Fatalf("no writes: next batch = %d, want 1", got)
	}
	if old := nextSearchItemsFillBatch(200, SearchItemsFillBatch, cheap.held, false); old != 200 {
		t.Fatalf("control: original sizing = %d, want 200", old)
	}
	sparse := searchItemsFillBatchResult{written: 1, held: time.Millisecond}
	if got := nextBM25CountsFillBatch(200, sparse); got != 2 {
		t.Fatalf("one write: next batch = %d, want 2", got)
	}
	boundary := searchItemsFillBatchResult{written: 20, held: time.Millisecond, newKind: true}
	if got := nextBM25CountsFillBatch(20, boundary); got != 1 {
		t.Fatalf("new kind: next batch = %d, want 1", got)
	}
	t.Log("control: original sizing kept 200 after a short-only batch; new sizing reset to one")
}

// A stored row holds no NULL lexeme or count, and as many counts as lexemes
// (search_items_bm25_terms_elements). Negative control: with the check dropped, the same writes
// are stored. A junk stamp written straight into the table is repaired by the ordinary fill.
func TestBM25CountsRefuseNullElementsAndRepairJunkStamps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	id := seedSearchItemsIssue(t, db, 1, "Orchard orchard"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	malformed := []struct{ name, update string }{
		{"a NULL lexeme", `update search_items_bm25_terms set lexemes = array_fill(null::text, array[cardinality(lexemes)]) where kind = 'issue' and id = $1`},
		{"a NULL count", `update search_items_bm25_terms set counts = array_fill(null::integer, array[cardinality(counts)]) where kind = 'issue' and id = $1`},
		{"a count more than lexemes", `update search_items_bm25_terms set counts = counts || 0 where kind = 'issue' and id = $1`},
	}
	for _, write := range malformed {
		_, err := db.Pool.Exec(ctx, write.update, id)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "search_items_bm25_terms_elements" {
			t.Fatalf("%s: error %v; want the check search_items_bm25_terms_elements to refuse it", write.name, err)
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `alter table search_items_bm25_terms drop constraint search_items_bm25_terms_elements`); err != nil {
		t.Fatal(err)
	}
	for _, write := range malformed {
		if tag, err := tx.Exec(ctx, write.update, id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("control: %s without the check wrote %d rows: %v; want one", write.name, tag.RowsAffected(), err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("control: without the check each malformed write was stored")
	seedSearchItemsExec(t, db, "a junk stamp", `update search_items_bm25_terms set stamp = 'junk' where kind = 'issue' and id = $1`, id)
	var stamp string
	if err := db.Pool.QueryRow(ctx, `select stamp from search_items_bm25_terms where kind = 'issue' and id = $1`, id).Scan(&stamp); err != nil || stamp != "junk" {
		t.Fatalf("junk stamp control stamp=%q error=%v", stamp, err)
	}
	seedSearchItemsExec(t, db, "restart stale count fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`)
	if _, err := db.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select stamp from search_items_bm25_terms where kind = 'issue' and id = $1`, id).Scan(&stamp); err != nil || stamp == "junk" {
		t.Fatalf("stale stamp was not repaired: stamp=%q error=%v", stamp, err)
	}
}

// A reset fill repairs rows stamped before a parser mapping changed.
func TestBM25CountsBackfillRepairsChangedMapping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsExec(t, db, "copy configuration for fill", `create text search configuration bm25_fill_mapping (copy = pg_catalog.english)`)
	seedSearchItemsExec(t, db, "select copied configuration", `create or replace function search_items_bm25_config() returns regconfig language sql immutable parallel safe as $$ select 'public.bm25_fill_mapping'::regconfig $$`)
	seedSearchItemsProject(t, db)
	id := seedSearchItemsIssue(t, db, 1, "running orchard"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	seedSearchItemsExec(t, db, "change parser mapping", `alter text search configuration bm25_fill_mapping alter mapping for asciiword with pg_catalog.simple`)
	current := func() bool {
		t.Helper()
		var same bool
		if err := db.Pool.QueryRow(ctx, `select stamp = search_items_bm25_fingerprint(search_items_bm25_config())
			from search_items_bm25_terms where kind = 'issue' and id = $1`, id).Scan(&same); err != nil {
			t.Fatal(err)
		}
		return same
	}
	if current() {
		t.Fatal("mapping-change control: the stored stamp still equals the fingerprint")
	}
	t.Logf("control: changed mapping made the existing stamp stale")
	seedSearchItemsExec(t, db, "reset fill after parser change", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
	if _, err := db.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !current() {
		t.Fatal("mapping-change repair: the stored stamp differs from the fingerprint after the fill")
	}
}

// A mapping change invalidates a stamp even when the configuration OID stays the same.
func TestBM25FingerprintTracksConfigurationMapping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsExec(t, db, "copy text configuration", `create text search configuration bm25_fingerprint_test (copy = pg_catalog.english)`)
	seedSearchItemsExec(t, db, "empty text configuration", `create text search configuration bm25_fingerprint_empty (parser = pg_catalog.default)`)
	var emptyOK, missingClosed bool
	if err := db.Pool.QueryRow(ctx, `select search_items_bm25_fingerprint('bm25_fingerprint_empty'::regconfig) is not null, search_items_bm25_fingerprint(0::oid::regconfig) is null`).Scan(&emptyOK, &missingClosed); err != nil || !emptyOK || !missingClosed {
		t.Fatalf("empty configuration=%v missing configuration closed=%v error=%v", emptyOK, missingClosed, err)
	}
	t.Logf("control: missing configuration has no fingerprint; empty configuration has one")
	var before, after, unchanged string
	if err := db.Pool.QueryRow(ctx, `select search_items_bm25_fingerprint('bm25_fingerprint_test'::regconfig), search_items_bm25_fingerprint('pg_catalog.english'::regconfig)`).Scan(&before, &unchanged); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, db, "change mapping", `alter text search configuration bm25_fingerprint_test alter mapping for asciiword with pg_catalog.simple`)
	var control string
	if err := db.Pool.QueryRow(ctx, `select search_items_bm25_fingerprint('bm25_fingerprint_test'::regconfig), search_items_bm25_fingerprint('pg_catalog.english'::regconfig)`).Scan(&after, &control); err != nil {
		t.Fatal(err)
	}
	if before == after || unchanged != control {
		t.Fatalf("mapping change fingerprint before=%q after=%q untouched before=%q after=%q", before, after, unchanged, control)
	}
	t.Logf("control: mapping change altered the fingerprint while the unrelated configuration stayed unchanged")
}

// Neither trigger fires on a write that leaves the text as it was: a no-op UPDATE fails the update
// trigger's WHEN, and an unchanged worker upsert inserts nothing and updates nothing, so neither
// AFTER trigger runs. Changing the text fires the update trigger once.
func TestBM25CountTriggersSkipUnchangedRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	text := "orchard " + strings.Repeat("padding ", 520)
	written := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(ctx, `insert into search_items (kind,id,written_at,node_kind,node_id,text,search)
		values ('comment','spy',$1,'comment','spy',$2,''::tsvector)`, written, text); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `create temporary table bm25_trigger_calls (operation text);
		create or replace function search_items_bm25_terms_write() returns trigger language plpgsql as $$
		begin insert into pg_temp.bm25_trigger_calls values (tg_op); return null; end $$`); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := tx.QueryRow(ctx, bm25StoredCountsQuery, "comment", "spy").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update search_items set text = text where kind='comment' and id='spy'`); err != nil {
		t.Fatal(err)
	}
	var inserts, updates int
	readCalls := func() {
		t.Helper()
		if err := tx.QueryRow(ctx, `select count(*) filter (where operation='INSERT'), count(*) filter (where operation='UPDATE') from pg_temp.bm25_trigger_calls`).Scan(&inserts, &updates); err != nil {
			t.Fatal(err)
		}
	}
	readCalls()
	if inserts != 0 || updates != 0 {
		t.Fatalf("no-op update invoked trigger: inserts=%d updates=%d", inserts, updates)
	}
	item := searchItem{kind: "comment", id: "spy", writtenAt: written, nodeKind: "comment", nodeID: "spy", text: text}
	if count, err := upsertSearchItems(ctx, tx, []searchItem{item}); err != nil || count != 0 {
		t.Fatalf("unchanged worker upsert wrote %d rows: %v", count, err)
	}
	readCalls()
	if err := tx.QueryRow(ctx, bm25StoredCountsQuery, "comment", "spy").Scan(&after); err != nil || before != after {
		t.Fatalf("unchanged upsert altered counts: %v", err)
	}
	if inserts != 0 || updates != 0 {
		t.Fatalf("unchanged upsert trigger calls: inserts=%d updates=%d, want 0 and 0", inserts, updates)
	}
	if _, err := tx.Exec(ctx, `update search_items set text = text || ' changed' where kind='comment' and id='spy'`); err != nil {
		t.Fatal(err)
	}
	readCalls()
	if inserts != 0 || updates != 1 {
		t.Fatalf("changed-text control calls: inserts=%d updates=%d, want 0 and 1", inserts, updates)
	}
	t.Log("control: an unchanged upsert and a no-op update fired no trigger; changing text fired UPDATE once")
}

// The text of a search item is tokenized exactly once when the row is inserted, exactly once when
// its text changes, and never for an upsert that leaves it as it was. Negative control: with the
// update trigger's WHEN taken off, a no-op update tokenizes the text, so the spy sees a
// tokenization the WHEN is what prevents.
func TestBM25TokenizesOncePerTextWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	text := "orchard " + strings.Repeat("padding ", 520)
	written := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// The trigger runs with search_path pg_catalog, so the stand-in names each function by schema.
	if _, err := tx.Exec(ctx, `create temporary table bm25_tokenize_calls (n integer);
		alter function public.search_items_bm25_terms_of(text) rename to search_items_bm25_terms_of_original;
		create function public.search_items_bm25_terms_of(t text, out lexemes text[], out counts int[], out length int)
		returns record language plpgsql volatile as $$
		begin
		  insert into pg_temp.bm25_tokenize_calls values (1);
		  select x.lexemes, x.counts, x.length into lexemes, counts, length from public.search_items_bm25_terms_of_original(t) x;
		end $$`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	requireCalls := func(want int, what string) {
		t.Helper()
		var total int
		if err := tx.QueryRow(ctx, `select count(*) from pg_temp.bm25_tokenize_calls`).Scan(&total); err != nil {
			t.Fatal(err)
		}
		if total-calls != want {
			t.Fatalf("%s tokenized %d times, want exactly %d", what, total-calls, want)
		}
		calls = total
	}
	item := searchItem{kind: "comment", id: "probe", writtenAt: written, nodeKind: "comment", nodeID: "probe", text: text}
	if count, err := upsertSearchItems(ctx, tx, []searchItem{item}); err != nil || count != 1 {
		t.Fatalf("new row upsert wrote %d rows: %v", count, err)
	}
	requireCalls(1, "a new long row")
	var before, after string
	if err := tx.QueryRow(ctx, bm25StoredCountsQuery, "comment", "probe").Scan(&before); err != nil {
		t.Fatalf("the new row has no counts: %v", err)
	}
	if count, err := upsertSearchItems(ctx, tx, []searchItem{item}); err != nil || count != 0 {
		t.Fatalf("unchanged upsert wrote %d rows: %v", count, err)
	}
	requireCalls(0, "an unchanged upsert")
	if err := tx.QueryRow(ctx, bm25StoredCountsQuery, "comment", "probe").Scan(&after); err != nil || before != after {
		t.Fatalf("unchanged conflict changed counts: %v", err)
	}
	item.text = text + " harbor"
	if count, err := upsertSearchItems(ctx, tx, []searchItem{item}); err != nil || count != 1 {
		t.Fatalf("changed upsert wrote %d rows: %v", count, err)
	}
	requireCalls(1, "a changed text")
	if _, err := tx.Exec(ctx, `update search_items set text = text where kind = 'comment' and id = 'probe'`); err != nil {
		t.Fatal(err)
	}
	requireCalls(0, "a no-op update")
	if _, err := tx.Exec(ctx, `drop trigger search_items_bm25_terms_update on search_items;
		create trigger search_items_bm25_terms_update after update of text on search_items
		for each row execute function search_items_bm25_terms_write()`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update search_items set text = text where kind = 'comment' and id = 'probe'`); err != nil {
		t.Fatal(err)
	}
	requireCalls(1, "control: a no-op update without the update trigger's WHEN")
	t.Log("control: without the WHEN a no-op update tokenized once; with it, none")
}

// An old worker's update writes no count columns. Dropping the trigger is the
// negative control: the old values then remain after its text changes.
func TestBM25CountsFollowCountsUnawareWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	id := seedSearchItemsIssue(t, db, 1, "Old orchard"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	update := func(text string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `update search_items set text = $2 where kind = 'issue' and id = $1`, id, text); err != nil {
			t.Fatal(err)
		}
	}
	contains := func(word string) bool {
		t.Helper()
		var ok bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from search_items_bm25_terms c
			where c.kind = 'issue' and c.id = $1 and c.lexemes && array(select x.lexeme from unnest(to_tsvector('english', $2)) x))`, id, word).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	update("harbor harbor" + strings.Repeat(" filler", 700))
	if !contains("harbor") || contains("orchard") {
		t.Fatal("counts-unaware writer left old counts")
	}
	seedSearchItemsExec(t, db, "drop count trigger for control", `drop trigger search_items_bm25_terms_update on search_items`)
	update("zebra" + strings.Repeat(" filler", 700))
	if contains("zebra") || !contains("harbor") {
		t.Fatal("negative control did not preserve stale counts")
	}
	t.Logf("control: dropped trigger left harbor counts after text changed to zebra")
}

// Threshold decisions use bytes and follow text transitions, and the fill clears the counts of a
// text at or below the threshold.
func TestBM25CountsThresholdAndTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	check := func(id string, bytes int, wantCounts bool) {
		t.Helper()
		var size int
		var stored bool
		err := db.Pool.QueryRow(ctx, `select octet_length(s.text),
			exists (select from search_items_bm25_terms c where (c.kind, c.id) = (s.kind, s.id))
			from search_items s where s.kind = 'comment' and s.id = $1`, id).Scan(&size, &stored)
		if err != nil || size != bytes || stored != wantCounts {
			t.Fatalf("%s: bytes=%d counts=%v error=%v; want bytes=%d counts=%v", id, size, stored, err, bytes, wantCounts)
		}
	}
	insertBM25Comment(t, db, "ascii-short", strings.Repeat("x", 4096))
	insertBM25Comment(t, db, "ascii-long", strings.Repeat("x", 4097))
	insertBM25Comment(t, db, "utf-short", strings.Repeat("界", 1365)+"x")
	insertBM25Comment(t, db, "utf-long", strings.Repeat("界", 1365)+"xy")
	check("ascii-short", 4096, false)
	check("ascii-long", 4097, true)
	check("utf-short", 4096, false)
	check("utf-long", 4097, true)
	seedSearchItemsExec(t, db, "short to long", `update search_items set text = text || 'x' where id = 'ascii-short'`)
	check("ascii-short", 4097, true)
	seedSearchItemsExec(t, db, "long to short", `update search_items set text = left(text, 4096) where id = 'ascii-short'`)
	check("ascii-short", 4096, false)
	seedSearchItemsExec(t, db, "counts written straight in for a short row", `insert into search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
		values ('comment', 'ascii-short', '{}', '{}', 0, search_items_bm25_fingerprint(search_items_bm25_config()))`)
	check("ascii-short", 4096, true)
	t.Log("control: a short row's counts written straight into the table are stored")
	seedSearchItemsExec(t, db, "restart ordinary fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 1 {
		t.Fatalf("ordinary fill wrote %d rows: %v; want the one short row's counts cleared", written, err)
	}
	check("ascii-short", 4096, false)
	seedSearchItemsExec(t, db, "raise threshold", `create or replace function search_items_bm25_min_bytes() returns integer
		language sql immutable parallel safe as $$ select 8192 $$`)
	check("ascii-long", 4097, true)
	t.Log("control: raising the threshold alone left the stored counts")
	seedSearchItemsExec(t, db, "force threshold rebuild", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = true, completed_at = null`)
	if _, err := db.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	check("ascii-long", 4097, false)
	check("utf-long", 4097, false)
	t.Log("the fill cleared the stored counts of texts the raised threshold makes short")
}

// The counts of a text past 262,144 bytes are taken over the chunks pg_textsearch 1.5.1 cuts it into
// (tp_find_chunk_boundary): after the last ASCII whitespace at or before 262,144 bytes, so a word
// across that byte stays whole; and, where the window holds no whitespace, at its last character
// boundary, so no character is split. Controls: the same texts cut at 262,144 bytes split the word
// into two lexemes, and split the character, which the server refuses.
func TestBM25TermsAreCountedOverTheExtensionsChunks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	// 131,070 stop words "a " end at byte 262,140, so "orchard " spans bytes 262,141 to 262,148.
	across := `repeat('a ', 131070) || 'orchard tail'`
	// 87,382 three-byte characters end at byte 262,146, with no whitespace before.
	unbroken := `repeat('界', 87382) || ' orchard tail'`
	count := func(text, lexeme string) (int, error) {
		var n int
		err := db.Pool.QueryRow(ctx, `select coalesce((select w.count from search_items_bm25_terms_of(`+text+`) t
			cross join lateral unnest(t.lexemes, t.counts) w(lexeme, count) where w.lexeme = $1), 0)`, lexeme).Scan(&n)
		return n, err
	}
	for _, text := range []string{across, unbroken} {
		if n, err := count(text, "orchard"); err != nil || n != 1 {
			t.Fatalf("%s counts orchard %d times, %v; want once", text, n, err)
		}
	}
	var split bool
	if err := db.Pool.QueryRow(ctx, `select to_tsvector('english', substring(`+across+` from 1 for 262144)) @@ 'orch'::tsquery`).Scan(&split); err != nil || !split {
		t.Fatalf("control: a cut at byte 262,144 does not split orchard (holds orch=%v, %v)", split, err)
	}
	_, err := db.Pool.Exec(ctx, `select convert_from(substring(convert_to(`+unbroken+`, 'UTF8') from 1 for 262144), 'UTF8')`)
	if err == nil {
		t.Fatal("control: a cut at byte 262,144 of the unbroken text split no character")
	}
	t.Logf("control: a cut at byte 262,144 splits orchard and refuses the unbroken text (%v)", err)
}
