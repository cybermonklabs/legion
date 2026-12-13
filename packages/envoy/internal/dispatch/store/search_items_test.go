package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The actors the fixtures below write as.
const (
	searchItemsAlice   = `{"kind":"user","id":"alice"}`
	searchItemsBob     = `{"kind":"user","id":"bob"}`
	searchItemsSession = `{"kind":"session","id":"sess-1"}`
)

// searchItemsMarkdown is a document's markdown holding the two things its text must not keep as
// written: an ask block, which search_document_text removes, and a run of 17 underscore-joined
// segments, in which search_text puts a space after the sixteenth (LEGION-465).
var searchItemsMarkdown = "## Summary\n\nThe spec of the search table.\n\n" +
	":::ask{urgency=\"med\"}\nShould the hidden question stay out of the text?\n:::\n\n" +
	strings.Repeat("seg_", 16) + "end\n"

// searchItemsFixture is one item of each shape the five arms search or pass over, each by the id
// search_items keys it by.
type searchItemsFixture struct {
	issue                                                        string
	spec, projectDocument, issueDocument, image, sessionDocument string
	issueComment, documentComment, sessionComment                string
	issueAsk, blockAsk, issueMessage, directMessage              string
}

// seedSearchItemsExec runs one statement of a fixture, naming what it seeds when it fails.
func seedSearchItemsExec(t *testing.T, store *Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

// seedSearchItemsRow runs one insert of a fixture and answers the id it returns.
func seedSearchItemsRow(t *testing.T, store *Store, what, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := store.Pool.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
	return id
}

// seedSearchItemsProject stores the project every fixture's items belong to. A project is no
// item.
func seedSearchItemsProject(t *testing.T, store *Store) {
	t.Helper()
	seedSearchItemsExec(t, store, "the project",
		`insert into projects (key, name, default_assignee) values ('SRCH', 'Search', 'alice@d.example')`)
}

// seedSearchItemsIssue stores issue SRCH-<number> with title.
func seedSearchItemsIssue(t *testing.T, store *Store, number int, title string) string {
	t.Helper()
	return seedSearchItemsRow(t, store, "issue "+title, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'SRCH', $2, $3, $4, $5) returning key`,
		fmt.Sprintf("SRCH-%d", number), number, title, searchItemsAlice, fmt.Sprintf("%08d", number))
}

// seedSearchItemsVersion stores version number of artifact with markdown.
func seedSearchItemsVersion(t *testing.T, store *Store, artifact string, number int, markdown string) {
	t.Helper()
	seedSearchItemsExec(t, store, fmt.Sprintf("version %d of %s", number, artifact), `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifact, number, markdown)
}

// seedSearchItemsImage stores an image of the project with one version, which holds no markdown.
func seedSearchItemsImage(t *testing.T, store *Store) string {
	t.Helper()
	image := seedSearchItemsRow(t, store, "the image", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SRCH', 'diagram-png', 'diagram.png', 'image', $1) returning id::text`, searchItemsAlice)
	seedSearchItemsExec(t, store, "the image's version", `
		insert into artifact_versions (artifact_id, number, content, mime, size, authors)
		values ($1, 1, '\x89504e47'::bytea, 'image/png', 4, '[]')`, image)
	return image
}

// seedSearchItemsSessionDocument stores a session's document with one version of markdown: a
// document no project holds, which no arm searches.
func seedSearchItemsSessionDocument(t *testing.T, store *Store) string {
	t.Helper()
	document := seedSearchItemsRow(t, store, "the session's document", `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('sess-1', 'scratch', 'scratch.md', 'doc', $1) returning id::text`, searchItemsSession)
	seedSearchItemsVersion(t, store, document, 1, "Notes no project holds.")
	return document
}

// seedSearchItemsDirectMessage stores a message to a session on no issue, which no arm searches.
func seedSearchItemsDirectMessage(t *testing.T, store *Store) string {
	t.Helper()
	return seedSearchItemsRow(t, store, "the direct message", `
		insert into messages (author, body, target) values ($1, 'A direct message.', 'session:sess-1') returning id::text`,
		searchItemsAlice)
}

// seedSearchItems stores, by SQL, an item of every kind and every shape the arms pass over: an
// issue whose spec is a primary document's version, a project document with two versions, a
// document of the issue, an image, a session's document, a comment on the issue, on the project
// document and on the session's document, an answered ask with options on the issue and an ask
// on a block of the project document, a message on the issue and a direct message.
func seedSearchItems(t *testing.T, store *Store) searchItemsFixture {
	t.Helper()
	var f searchItemsFixture
	seedSearchItemsProject(t, store)
	f.issue = seedSearchItemsIssue(t, store, 1, "Search table")
	f.spec = seedSearchItemsRow(t, store, "the issue's spec", `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('SRCH-1', 'SRCH', 'spec', 'spec.md', 'doc', true, $1) returning id::text`, searchItemsAlice)
	seedSearchItemsVersion(t, store, f.spec, 1, searchItemsMarkdown)
	f.projectDocument = seedSearchItemsRow(t, store, "the project document", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SRCH', 'infra-controller-md', 'infra-controller.md', 'doc', $1) returning id::text`, searchItemsBob)
	seedSearchItemsVersion(t, store, f.projectDocument, 1, "The first version, which search no longer reads.")
	seedSearchItemsVersion(t, store, f.projectDocument, 2, searchItemsMarkdown)
	f.issueDocument = seedSearchItemsRow(t, store, "the issue's other document", `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('SRCH-1', 'SRCH', 'notes', 'Notes', 'doc', $1) returning id::text`, searchItemsAlice)
	seedSearchItemsVersion(t, store, f.issueDocument, 1, "Notes on the issue.")
	f.image = seedSearchItemsImage(t, store)
	f.sessionDocument = seedSearchItemsSessionDocument(t, store)
	f.issueComment = seedSearchItemsRow(t, store, "the issue's comment", `
		insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'A comment on the issue.') returning id::text`,
		searchItemsBob)
	f.documentComment = seedSearchItemsRow(t, store, "the project document's comment", `
		insert into comments (artifact_id, author, body) values ($1, $2, 'A comment on the project document.') returning id::text`,
		f.projectDocument, searchItemsAlice)
	f.sessionComment = seedSearchItemsRow(t, store, "the session document's comment", `
		insert into comments (artifact_id, author, body) values ($1, $2, 'A comment on a session''s document.') returning id::text`,
		f.sessionDocument, searchItemsSession)
	f.issueAsk = seedSearchItemsRow(t, store, "the issue's ask", `
		insert into asks (issue_key, author, question, options, state, answer)
		values ('SRCH-1', $1, 'Which index first?',
		        '[{"label":"bm25","description":"one index for every kind"},{"label":"gin"}]',
		        'answered', '{"user":"alice","selected":["bm25"],"text":"bm25 it is","at":"2026-12-01T00:00:00Z"}')
		returning id::text`, searchItemsSession)
	f.blockAsk = seedSearchItemsRow(t, store, "the project document's block ask", `
		insert into asks (artifact_id, block_artifact_id, block_id, author, question)
		values ($1, $1, 'b-decide', $2, 'Ship the table before its indexes?') returning id::text`,
		f.projectDocument, searchItemsBob)
	f.issueMessage = seedSearchItemsRow(t, store, "the issue's message", `
		insert into messages (issue_key, author, body) values ('SRCH-1', $1, 'A message on the issue.') returning id::text`,
		searchItemsSession)
	f.directMessage = seedSearchItemsDirectMessage(t, store)
	return f
}

// restartSearchItemsFill empties search_items and its queue and sets the fill's record back to a
// pass no batch has moved: a database whose items were stored before 20261201082432's triggers,
// which is the database the fill exists for.
func restartSearchItemsFill(t *testing.T, store *Store) {
	t.Helper()
	seedSearchItemsExec(t, store, "an empty search table", `delete from search_items`)
	seedSearchItemsExec(t, store, "an empty queue", `delete from search_items_queue`)
	seedSearchItemsExec(t, store, "a fill not begun",
		`update search_items_fill set kind = '', id = '', done = false, completed_at = null`)
}

// searchItemsFillRecord is the fill's record: its cursor, whether it is done, and whether it
// says when.
func searchItemsFillRecord(t *testing.T, store *Store) (kind, id string, done, completed bool) {
	t.Helper()
	if err := store.Pool.QueryRow(context.Background(),
		`select kind, id, done, completed_at is not null from search_items_fill`).Scan(&kind, &id, &done, &completed); err != nil {
		t.Fatalf("read the search items fill's record: %v", err)
	}
	return kind, id, done, completed
}

// drainSearchItems runs the worker's batch until the queue is empty.
func drainSearchItems(t *testing.T, store *Store) {
	t.Helper()
	for range 100 {
		taken, err := store.DrainSearchItemsQueue(context.Background())
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken == 0 {
			return
		}
	}
	t.Fatal("the search items queue was not empty after 100 batches")
}

// bm25StoredCountsQuery reads the stored counts of one search item as one text: no row where the
// item has none.
const bm25StoredCountsQuery = `select chunks::text || lens::text || stamp from search_items_bm25_counts where kind = $1 and id = $2`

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
		err := db.Pool.QueryRow(ctx, `select coalesce(sum(coalesce(array_length(u.positions, 1), 1)), 0)::int
			from search_items_bm25_counts c cross join lateral unnest(c.chunks) v
			cross join lateral unnest(v) u where c.kind = 'issue' and c.id = $1 and u.lexeme = $2`, id, word).Scan(&count)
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
	seedSearchItemsExec(t, db, "rows stored before the counts", `delete from search_items_bm25_counts`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_fill set kind = '', id = '', done = false, completed_at = null`)
	first, err := db.fillBM25CountsBatch(ctx, 1)
	if err != nil || first.finished {
		t.Fatalf("first batch = %+v, %v; want unfinished", first, err)
	}
	var filled int
	if err := db.Pool.QueryRow(ctx, `select count(*) from search_items_bm25_counts`).Scan(&filled); err != nil || filled != 1 {
		t.Fatalf("first batch filled %d, %v; want one", filled, err)
	}
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 1 {
		t.Fatalf("resumed fill wrote %d rows, error %v; want one", written, err)
	}
	var missing int
	var done bool
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from search_items s where octet_length(s.text) > 4096
		and not exists (select from search_items_bm25_counts c where (c.kind, c.id) = (s.kind, s.id))), done
		from search_items_bm25_fill`).Scan(&missing, &done); err != nil || missing != 0 || !done {
		t.Fatalf("resumed fill long rows missing %d, done %v, error %v", missing, done, err)
	}
	seedSearchItemsExec(t, db, "corrupt long counts without changing stamps", `update search_items_bm25_counts set chunks = array[''::tsvector], lens = array[0]`)
	seedSearchItemsExec(t, db, "restart ordinary fill", `update search_items_bm25_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 0 {
		t.Fatalf("ordinary fill wrote %d rows with current stamps, error %v; want zero", written, err)
	}
	t.Logf("control: ordinary fill did not rewrite corrupt counts with current stamps")
	seedSearchItemsExec(t, db, "force rebuild", `update search_items_bm25_fill set kind = '', id = '', done = false, force = true, completed_at = null`)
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
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from search_items_bm25_counts where lens = array[0]), force
		from search_items_bm25_fill`).Scan(&stale, &force); err != nil || stale != 0 || force {
		t.Fatalf("forced rebuild stale %d, force %v, error %v", stale, force, err)
	}
	var shortNone bool
	var lastKind, lastID string
	if err := db.Pool.QueryRow(ctx, `select not exists (select from search_items_bm25_counts where kind = 'message' and id = 'short'), f.kind, f.id
		from search_items_bm25_fill f`).Scan(&shortNone, &lastKind, &lastID); err != nil || !shortNone || lastKind != "message" || lastID != "short" {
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
	seedSearchItemsExec(t, db, "a finished fill", `update search_items_bm25_fill set kind = 'comment', id = 'z', done = true, completed_at = now()`)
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
	seedSearchItemsExec(t, db, "reopen the fill", `update search_items_bm25_fill set kind = '', id = '', done = false, completed_at = null`)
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
		if err := db.Pool.QueryRow(ctx, `select kind, id, done from search_items_bm25_fill`).Scan(&kind, &id, &done); err != nil {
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
			from search_items_bm25_counts where kind = 'comment' and id = $1`, id).Scan(&current); err != nil || !current {
			t.Fatalf("stamp of %s current=%v after the fill: %v", id, current, err)
		}
	}
	seedSearchItemsExec(t, db, "a finished fill", `update search_items_bm25_fill set kind = 'comment', id = 'b', done = true, completed_at = now()`)
	reopen(false, "no stored counts")
	insertBM25Comment(t, db, "a", "orchard "+strings.Repeat("padding ", 520))
	insertBM25Comment(t, db, "b", "harbor "+strings.Repeat("padding ", 520))
	reopen(false, "every stamp current")
	t.Log("control: with every stamp current the record stayed finished")
	seedSearchItemsExec(t, db, "a stamp below the current one", `update search_items_bm25_counts set stamp = '' where id = 'a'`)
	reopen(true, "a stamp below the current one")
	repair("a")
	reopen(false, "after the fill repaired the low stamp")
	seedSearchItemsExec(t, db, "a stamp above the current one", `update search_items_bm25_counts set stamp = 'zzzz' where id = 'b'`)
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
	seedSearchItemsExec(t, db, "counts lost", `delete from search_items_bm25_counts`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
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
	seedSearchItemsExec(t, db, "mark long counts missing", `delete from search_items_bm25_counts where kind = 'document'`)
	seedSearchItemsExec(t, db, "restart count fill", `update search_items_bm25_fill set kind = '', id = '', done = false, completed_at = null`)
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

// A stored row holds no NULL element in its chunks or lengths, and as many lengths as chunks
// (search_items_bm25_counts_elements). Negative control: with the check dropped, the same writes
// are stored. A junk stamp written straight into the table is repaired by the ordinary fill.
func TestBM25CountsRefuseNullElementsAndRepairJunkStamps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	id := seedSearchItemsIssue(t, db, 1, "Orchard orchard"+strings.Repeat(" filler", 700))
	drainSearchItems(t, db)
	malformed := []struct{ name, update string }{
		{"a NULL chunk", `update search_items_bm25_counts set chunks = array_fill(null::tsvector, array[cardinality(chunks)]) where kind = 'issue' and id = $1`},
		{"a NULL length", `update search_items_bm25_counts set lens = array_fill(null::integer, array[cardinality(lens)]) where kind = 'issue' and id = $1`},
		{"a length more than chunks", `update search_items_bm25_counts set lens = lens || 0 where kind = 'issue' and id = $1`},
	}
	for _, write := range malformed {
		_, err := db.Pool.Exec(ctx, write.update, id)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "search_items_bm25_counts_elements" {
			t.Fatalf("%s: error %v; want the check search_items_bm25_counts_elements to refuse it", write.name, err)
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `alter table search_items_bm25_counts drop constraint search_items_bm25_counts_elements`); err != nil {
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
	seedSearchItemsExec(t, db, "a junk stamp", `update search_items_bm25_counts set stamp = 'junk' where kind = 'issue' and id = $1`, id)
	var stamp string
	if err := db.Pool.QueryRow(ctx, `select stamp from search_items_bm25_counts where kind = 'issue' and id = $1`, id).Scan(&stamp); err != nil || stamp != "junk" {
		t.Fatalf("junk stamp control stamp=%q error=%v", stamp, err)
	}
	seedSearchItemsExec(t, db, "restart stale count fill", `update search_items_bm25_fill set kind = '', id = '', done = false, completed_at = null`)
	if _, err := db.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select stamp from search_items_bm25_counts where kind = 'issue' and id = $1`, id).Scan(&stamp); err != nil || stamp == "junk" {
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
			from search_items_bm25_counts where kind = 'issue' and id = $1`, id).Scan(&same); err != nil {
			t.Fatal(err)
		}
		return same
	}
	if current() {
		t.Fatal("mapping-change control: the stored stamp still equals the fingerprint")
	}
	t.Logf("control: changed mapping made the existing stamp stale")
	seedSearchItemsExec(t, db, "reset fill after parser change", `update search_items_bm25_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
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
		create or replace function search_items_bm25_counts_write() returns trigger language plpgsql as $$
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
	if _, err := tx.Exec(ctx, `create temporary table bm25_tokenize_calls (n integer);
		alter function search_items_bm25_chunks(text) rename to search_items_bm25_chunks_original;
		create function search_items_bm25_chunks(t text, out vecs tsvector[], out lens integer[])
		returns record language plpgsql volatile as $$
		begin
		  insert into pg_temp.bm25_tokenize_calls values (1);
		  select x.vecs, x.lens into vecs, lens from search_items_bm25_chunks_original(t) x;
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
	if _, err := tx.Exec(ctx, `drop trigger search_items_bm25_counts_update on search_items;
		create trigger search_items_bm25_counts_update after update of text on search_items
		for each row execute function search_items_bm25_counts_write()`); err != nil {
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
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from search_items_bm25_counts c cross join lateral unnest(c.chunks) v
			where c.kind = 'issue' and c.id = $1 and v @@ plainto_tsquery('english', $2))`, id, word).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	update("harbor harbor" + strings.Repeat(" filler", 700))
	if !contains("harbor") || contains("orchard") {
		t.Fatal("counts-unaware writer left old counts")
	}
	seedSearchItemsExec(t, db, "drop count trigger for control", `drop trigger search_items_bm25_counts_update on search_items`)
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
			exists (select from search_items_bm25_counts c where (c.kind, c.id) = (s.kind, s.id))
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
	seedSearchItemsExec(t, db, "counts written straight in for a short row", `insert into search_items_bm25_counts (kind, id, chunks, lens, stamp)
		values ('comment', 'ascii-short', array[''::tsvector], array[0], search_items_bm25_fingerprint(search_items_bm25_config()))`)
	check("ascii-short", 4096, true)
	t.Log("control: a short row's counts written straight into the table are stored")
	seedSearchItemsExec(t, db, "restart ordinary fill", `update search_items_bm25_fill set kind = '', id = '', done = false, force = false, completed_at = null`)
	if written, err := db.FillBM25CountsWhen(ctx, nil); err != nil || written != 1 {
		t.Fatalf("ordinary fill wrote %d rows: %v; want the one short row's counts cleared", written, err)
	}
	check("ascii-short", 4096, false)
	seedSearchItemsExec(t, db, "raise threshold", `create or replace function search_items_bm25_min_bytes() returns integer
		language sql immutable parallel safe as $$ select 8192 $$`)
	check("ascii-long", 4097, true)
	t.Log("control: raising the threshold alone left the stored counts")
	seedSearchItemsExec(t, db, "force threshold rebuild", `update search_items_bm25_fill set kind = '', id = '', done = false, force = true, completed_at = null`)
	if _, err := db.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	check("ascii-long", 4097, false)
	check("utf-long", 4097, false)
	t.Log("the fill cleared the stored counts of texts the raised threshold makes short")
}

// No-whitespace chunks end at a UTF-8 boundary, as the extension's tokenizer does.
func TestBM25ChunksCutAtUTF8BoundaryWithoutWhitespace(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	var chunks, lens int
	err := db.Pool.QueryRow(context.Background(), `select cardinality(vecs), cardinality(lens)
		from search_items_bm25_chunks(repeat('界', 90000))`).Scan(&chunks, &lens)
	if err != nil || chunks != 2 || lens != 2 {
		t.Fatalf("chunks %d, lengths %d, error %v; want two of each", chunks, lens, err)
	}
}

// searchItemRow is one row of search_items as text, column by column in
// searchItemColumns' order, so that two readings compare as arrays.
type searchItemRow [11]string

var searchItemColumns = [11]string{
	"kind", "id", "project_key", "issue_key", "author", "written_at", "node_kind", "node_id", "name", "text", "search",
}

// The places in searchItemRow of the columns a test reads by name.
const (
	searchItemProjectKey = 2
	searchItemName       = 8
	searchItemText       = 9
)

// storedSearchItems is every row of search_items, by its key.
func storedSearchItems(t *testing.T, store *Store) map[searchItemKey]searchItemRow {
	t.Helper()
	return searchItemRows(t, store, `
		select kind, id, project_key, issue_key, author::text, written_at, node_kind, node_id, '', name, text, search::text
		  from search_items`, func(kind, first, second string) string { return second })
}

// expectedSearchItems is the row every searchable item should have, read from the live tables
// apart from the store's own read (searchtest.ExpectedItemsQuery).
func expectedSearchItems(t *testing.T, store *Store) map[searchItemKey]searchItemRow {
	t.Helper()
	return searchItemRows(t, store, `
		select kind, id, project_key, issue_key, author, written_at, node_kind, node_id, first, second, text, search
		  from (`+searchtest.ExpectedItemsQuery+`) e`, func(kind, first, second string) string {
		switch kind {
		case "issue":
			return SearchNameOfIssue(first, second)
		case "document":
			return SearchNameOfDocument(first, second)
		}
		return ""
	})
}

// searchItemRows reads query's rows - kind, id, project_key, issue_key, author, written_at,
// node_kind, node_id, two name parts, text, search - making each one's name of its parts with
// name.
func searchItemRows(t *testing.T, store *Store, query string, name func(kind, first, second string) string) map[searchItemKey]searchItemRow {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read the search items: %v", err)
	}
	defer rows.Close()
	read := map[searchItemKey]searchItemRow{}
	for rows.Next() {
		var kind, id, nodeKind, nodeID, first, second, text, search string
		var projectKey, issueKey, author *string
		var writtenAt time.Time
		if err := rows.Scan(&kind, &id, &projectKey, &issueKey, &author, &writtenAt, &nodeKind, &nodeID,
			&first, &second, &text, &search); err != nil {
			t.Fatalf("read a search item: %v", err)
		}
		orNull := func(value *string) string {
			if value == nil {
				return "<null>"
			}
			return *value
		}
		key := searchItemKey{kind, id}
		if _, twice := read[key]; twice {
			t.Fatalf("%s %s is read twice", kind, id)
		}
		read[key] = searchItemRow{kind, id, orNull(projectKey), orNull(issueKey), orNull(author),
			writtenAt.UTC().Format(time.RFC3339Nano), nodeKind, nodeID, name(kind, first, second), text, search}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the search items: %v", err)
	}
	return read
}

// requireSearchItems holds the table to want, row for row and column for column.
func requireSearchItems(t *testing.T, got, want map[searchItemKey]searchItemRow) {
	t.Helper()
	for key, wanted := range want {
		row, held := got[key]
		if !held {
			t.Errorf("search_items holds no row for %s %s", key.kind, key.id)
			continue
		}
		for column := range searchItemColumns {
			if row[column] != wanted[column] {
				t.Errorf("%s %s: %s = %.200q, want %.200q", key.kind, key.id, searchItemColumns[column], row[column], wanted[column])
			}
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			t.Errorf("search_items holds a row for %s %s, where it should hold none", key.kind, key.id)
		}
	}
}

// The fill's record reads complete after the migrations alone on a database with nothing to
// fill, so a new database - CI's, testpg's, an issue pod's - is complete before any server boots
// or any pass runs. A database that holds one searchable item of any kind when 20261201082431
// applies reads not done, so the fill runs there; and one that holds only what no arm searches
// reads done, since the fill would find nothing. And on the migrated database the first item
// written is queued, once, by 20261201082432's trigger.
//
// Negative control: a migration that inserts the record `default values`, done false on every
// database, fails the first row; seen failing so.
func TestSearchTableFillCompleteFromTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a database with no item reads done after the migrations alone", func(t *testing.T) {
		t.Parallel()
		store := openMigratedTestStore(t, latestVersion)
		if kind, id, done, completed := searchItemsFillRecord(t, store); !done || !completed || kind != "" || id != "" {
			t.Fatalf("the fill's record = (%q, %q, done %v, completed_at set %v), want done with completed_at and no cursor",
				kind, id, done, completed)
		}
		if done, err := store.SearchItemsFillDone(ctx); err != nil || !done {
			t.Fatalf("SearchItemsFillDone = %v, %v; want true", done, err)
		}
		seedSearchItemsProject(t, store)
		issue := seedSearchItemsIssue(t, store, 1, "The first item")
		var queued int
		var kind, item string
		if err := store.Pool.QueryRow(ctx, `select count(*) over (), kind, item_id from search_items_queue`).
			Scan(&queued, &kind, &item); err != nil {
			t.Fatalf("read the queue after the first insert: %v", err)
		}
		if queued != 1 || kind != "issue" || item != issue {
			t.Fatalf("the first insert queued %d rows, the first (%s, %s); want one, (issue, %s)", queued, kind, item, issue)
		}
	})

	before := migrationBefore(t, searchItemsTableVersion)
	for _, row := range []struct {
		name string
		seed func(t *testing.T, store *Store)
	}{
		{"an issue", func(t *testing.T, store *Store) { seedSearchItemsIssue(t, store, 1, "Before the table") }},
		{"a project document", func(t *testing.T, store *Store) {
			document := seedSearchItemsRow(t, store, "the document", `
				insert into artifacts (project_key, slug, name, kind, created_by)
				values ('SRCH', 'plan', 'Plan', 'doc', $1) returning id::text`, searchItemsAlice)
			seedSearchItemsVersion(t, store, document, 1, "The plan.")
		}},
		{"a comment on an image", func(t *testing.T, store *Store) {
			seedSearchItemsExec(t, store, "the comment",
				`insert into comments (artifact_id, author, body) values ($1, $2, 'A comment on an image.')`,
				seedSearchItemsImage(t, store), searchItemsAlice)
		}},
		{"an ask on an image", func(t *testing.T, store *Store) {
			seedSearchItemsExec(t, store, "the ask",
				`insert into asks (artifact_id, author, question) values ($1, $2, 'Is the image current?')`,
				seedSearchItemsImage(t, store), searchItemsAlice)
		}},
	} {
		t.Run("a database holding only "+row.name+" reads not done", func(t *testing.T) {
			t.Parallel()
			store := openMigratedTestStore(t, before)
			seedSearchItemsProject(t, store)
			row.seed(t, store)
			migrateAbove(t, store, before, latestVersion)
			if _, _, done, completed := searchItemsFillRecord(t, store); done || completed {
				t.Fatalf("the fill's record reads done %v, completed_at set %v, with %s to fill; want neither", done, completed, row.name)
			}
		})
	}

	t.Run("a database holding only items no arm searches reads done", func(t *testing.T) {
		t.Parallel()
		store := openMigratedTestStore(t, before)
		seedSearchItemsProject(t, store)
		seedSearchItemsImage(t, store)
		unversioned := seedSearchItemsRow(t, store, "a document with no markdown", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('SRCH', 'blank', 'Blank', 'doc', $1) returning id::text`, searchItemsAlice)
		seedSearchItemsExec(t, store, "its version with no markdown", `
			insert into artifact_versions (artifact_id, number, content, mime, size, authors)
			values ($1, 1, '\x00'::bytea, 'application/octet-stream', 1, '[]')`, unversioned)
		seedSearchItemsSessionDocument(t, store)
		seedSearchItemsDirectMessage(t, store)
		migrateAbove(t, store, before, latestVersion)
		if _, _, done, completed := searchItemsFillRecord(t, store); !done || !completed {
			t.Fatalf("the fill's record reads done %v, completed_at set %v, with nothing to fill; want both", done, completed)
		}
	})
}

// The fill writes one row for every item each of the five arms searches, every column what the
// design's source of its kind gives, and none for what no arm searches - the image, the session's
// document, the direct message, the project document's first version - and then records itself
// done with the time. The expectation is read from the live tables apart from the store's own
// read (searchtest.ExpectedItemsQuery), and the names of four items are spelled out here as well.
//
// Negative control: a fill whose sources leave out a kind leaves that kind's items out; seen
// failing with the ask source taken out of searchItemSources.
func TestSearchTableFillFillsEveryItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	restartSearchItemsFill(t, store)

	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	stored := storedSearchItems(t, store)
	want := expectedSearchItems(t, store)
	if len(want) != 10 {
		t.Fatalf("the live tables hold %d searchable items, want the fixture's 10: the expectation reads the wrong rows", len(want))
	}
	requireSearchItems(t, stored, want)
	for key, name := range map[searchItemKey]string{
		{"issue", f.issue}:              "srch 1 search table",
		{"document", f.spec}:            "spec",
		{"document", f.projectDocument}: "infra controller",
		{"document", f.issueDocument}:   "notes",
		{"comment", f.issueComment}:     "",
		{"comment", f.sessionComment}:   "",
		{"ask", f.blockAsk}:             "",
		{"message", f.issueMessage}:     "",
		{"document", f.image}:           "<absent>",
		{"document", f.sessionDocument}: "<absent>",
		{"message", f.directMessage}:    "<absent>",
		{"comment", f.documentComment}:  "",
		{"ask", f.issueAsk}:             "",
	} {
		row, held := stored[key]
		switch {
		case name == "<absent>" && held:
			t.Errorf("%s %s has a row, and no arm searches it", key.kind, key.id)
		case name != "<absent>" && !held:
			t.Errorf("%s %s has no row", key.kind, key.id)
		case held && row[searchItemName] != name:
			t.Errorf("%s %s is named %q, want %q", key.kind, key.id, row[searchItemName], name)
		}
	}
	// A comment on a session's document belongs to no project, as today's arm reads it.
	if row := stored[searchItemKey{"comment", f.sessionComment}]; row[searchItemProjectKey] != "<null>" {
		t.Errorf("the session document's comment holds project %q, want none", row[searchItemProjectKey])
	}
	if _, _, done, completed := searchItemsFillRecord(t, store); !done || !completed {
		t.Errorf("after the fill its record reads done %v, completed_at set %v; want both", done, completed)
	}
}

// searchItemsWalkBatch is the limit the tests that walk seedSearchItemsToWalk's items in several
// batches hand fillSearchItemsBatch: two, a few items a batch.
const searchItemsWalkBatch = 2

// seedSearchItemsToWalk is the fixture with two more issues, so that a batch of
// searchItemsWalkBatch leaves the issue kind part-walked, and the fixture's three comments let one
// batch end inside the comment kind.
func seedSearchItemsToWalk(t *testing.T, store *Store) searchItemsFixture {
	t.Helper()
	f := seedSearchItems(t, store)
	seedSearchItemsIssue(t, store, 2, "The second issue")
	seedSearchItemsIssue(t, store, 3, "The third issue")
	restartSearchItemsFill(t, store)
	return f
}

// A fill a process stopped resumes from the key its last batch committed rather than from the
// first key: interrupted after one batch, the cursor holds the last key that batch wrote, and
// the pass that runs next never writes again what that batch wrote. The record stays not done
// until the last kind, the message, is read to its end. And the pass that resumes begins with a
// batch of one item, not with its most, as every pass does (nextSearchItemsFillBatch says why).
//
// Negative control: a fill that restarts from the first key writes the deleted row again. Seen
// failing both ways it can restart: a pass that sets the cursor back to its start before its
// first batch fails on the deleted row, and a batch that reads its kind from the first key
// whatever the cursor says (afterQuery replaced by firstQuery) fails on the bound of batches
// below, since such a fill never leaves the issue kind. A pass that begins at its most logs a
// first batch of SearchItemsFillBatch and fails the began line's check; seen failing so.
func TestSearchTableFillResumesFromItsKey(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the line the resumed fill logs as it begins.
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsToWalk(t, store)

	if first, err := store.fillSearchItemsBatch(ctx, searchItemsWalkBatch); err != nil || first.finished {
		t.Fatalf("the first batch = finished %v, %v; want a batch that leaves the pass running", first.finished, err)
	}
	kind, id, done, completed := searchItemsFillRecord(t, store)
	if kind != "issue" || id != "SRCH-2" || done || completed {
		t.Fatalf("after one batch of two the record reads (%q, %q, done %v, completed_at set %v), want (issue, SRCH-2) and not done",
			kind, id, done, completed)
	}
	written := storedSearchItems(t, store)
	if _, held := written[searchItemKey{"issue", "SRCH-1"}]; !held || len(written) != 2 {
		t.Fatalf("the first batch wrote %v, want SRCH-1 and SRCH-2", written)
	}
	seedSearchItemsExec(t, store, "the removal of a row the first batch wrote",
		`delete from search_items where kind = 'issue' and id = 'SRCH-1'`)

	insideComments := false
	for batch := 0; !insideComments; batch++ {
		if batch == 50 {
			t.Fatal("50 batches of two never reached the comment kind: the fill is not moving past its cursor")
		}
		if next, err := store.fillSearchItemsBatch(ctx, searchItemsWalkBatch); err != nil || next.finished {
			t.Fatalf("batch %d = finished %v, %v; want a pass still running", batch+2, next.finished, err)
		}
		kind, id, done, completed = searchItemsFillRecord(t, store)
		if done || completed {
			t.Fatalf("the record reads done at (%q, %q), before the message kind was read", kind, id)
		}
		insideComments = kind == "comment" && id != ""
	}

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill to the end: %v", err)
	}
	if batch := loggedAttr(t, oneLine(t, records, searchItemsFillBeganLine), "batch").Int64(); batch != 1 {
		t.Errorf("the resumed pass began with a batch of %d items, want 1", batch)
	}
	want := expectedSearchItems(t, store)
	delete(want, searchItemKey{"issue", "SRCH-1"})
	requireSearchItems(t, storedSearchItems(t, store), want)
	if _, _, done, completed := searchItemsFillRecord(t, store); !done || !completed {
		t.Errorf("after the fill its record reads done %v, completed_at set %v; want both", done, completed)
	}
}

// A write made while the fill runs is in the table once, holding its newest text, wherever it
// stands from the fill's cursor: a change of an item the fill has passed, a new item behind the
// cursor, which the fill will never read, and a change of an item ahead of it, which the fill and
// the worker both write. The triggers queue each write, the worker writes it, and the shared lock
// keeps either writer from landing an older read over a newer one.
//
// Negative control: a worker that takes the queue and writes nothing loses the change behind the
// cursor and the new item; seen failing with the upsert in DrainSearchItemsQueue taken out.
func TestSearchTableFillKeepsWritesDuringTheFill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItemsToWalk(t, store)

	if _, err := store.fillSearchItemsBatch(ctx, searchItemsWalkBatch); err != nil {
		t.Fatalf("the first batch: %v", err)
	}
	if kind, id, _, _ := searchItemsFillRecord(t, store); kind != "issue" || id != "SRCH-2" {
		t.Fatalf("after one batch the cursor is (%q, %q), want (issue, SRCH-2): past SRCH-1 and before SRCH-3", kind, id)
	}
	seedSearchItemsExec(t, store, "a change behind the cursor",
		`update issues set title = 'Search table, renamed behind the fill' where key = 'SRCH-1'`)
	behind := seedSearchItemsIssue(t, store, 10, "Written behind the fill")
	if behind >= "SRCH-2" {
		t.Fatalf("the new issue %s sorts after the cursor SRCH-2; the test needs one behind it", behind)
	}
	seedSearchItemsExec(t, store, "a change ahead of the cursor",
		`update issues set title = 'The third issue, renamed ahead of the fill' where key = 'SRCH-3'`)
	seedSearchItemsExec(t, store, "a change of a kind the fill has not reached",
		`update comments set body = 'A comment on the issue, edited.', edited_at = now() where id = $1`, f.issueComment)
	drainSearchItems(t, store)

	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("finish the fill: %v", err)
	}
	stored := storedSearchItems(t, store)
	requireSearchItems(t, stored, expectedSearchItems(t, store))
	for key, text := range map[searchItemKey]string{
		{"issue", "SRCH-1"}:         "renamed behind the fill",
		{"issue", behind}:           "Written behind the fill",
		{"issue", "SRCH-3"}:         "renamed ahead of the fill",
		{"comment", f.issueComment}: "edited",
	} {
		if !strings.Contains(stored[key][searchItemText], text) {
			t.Errorf("%s %s holds the text %.200q, want its newest, holding %q", key.kind, key.id, stored[key][searchItemText], text)
		}
	}
}

// The fill sizes each batch by how long the batch before it held the search items lock
// (nextSearchItemsFillBatch): a batch past SearchItemsFillBatchTarget sets the next to its size
// scaled down by the target over the time it held, down to one item, a batch under half the
// target doubles it, up to the pass's most, and a batch in between leaves it as it was. So a
// pass, which starts at one item, climbs 2, 4, ... 128 and then SearchItemsFillBatch on fast
// batches and no higher; a batch of SearchItemsFillBatch that held the lock 8 s, as the first
// batch of issues of a dispatch-seed --scale 0.1 database did, is followed by one of 6 at once,
// and slow batches after it bring the size to one item and no lower; and under a most of two the
// size stays within two. A batch that moved the cursor to the next kind sets the next to one item
// however fast it was, so each kind starts as a pass does.
//
// Negative control: a rule that halves the size after a long batch follows the 8 s batch with
// one of 100 and fails that row and the one-second row; a rule that scales with no floor reaches
// zero, a batch that reads nothing and never moves the cursor, and fails the 8 s row; a rule that
// reads no kind boundary doubles the size after a fast batch that ended a kind and fails the two
// rows of batches that each end one. Seen failing all three.
func TestSearchTableFillSizesItsBatchesByTheirTime(t *testing.T) {
	t.Parallel()
	slow := SearchItemsFillBatchTarget + time.Millisecond
	fast := SearchItemsFillBatchTarget/2 - time.Millisecond
	for _, row := range []struct {
		name       string
		from, most int
		held       time.Duration
		newKind    bool
		want       []int
	}{
		{"fast batches from one", 1, SearchItemsFillBatch, fast, false, []int{2, 4, 8, 16, 32, 64, 128, 200, 200}},
		{"batches that held the lock 8 s from the most", SearchItemsFillBatch, SearchItemsFillBatch, 8 * time.Second, false, []int{6, 1, 1}},
		{"batches that held the lock one second", 100, SearchItemsFillBatch, time.Second, false, []int{25, 6, 1, 1}},
		{"batches that hold the lock for the target", 50, SearchItemsFillBatch, SearchItemsFillBatchTarget, false, []int{50, 50}},
		{"batches that hold the lock for half the target", 50, SearchItemsFillBatch, SearchItemsFillBatchTarget / 2, false, []int{50, 50}},
		{"fast batches under a most of two", 1, 2, fast, false, []int{2, 2}},
		{"slow batches under a most of two", 2, 2, slow, false, []int{1, 1}},
		{"fast batches that each end a kind", 128, SearchItemsFillBatch, fast, true, []int{1, 1}},
		{"batches that each end a kind and hold the lock for the target", 50, SearchItemsFillBatch, SearchItemsFillBatchTarget, true, []int{1, 1}},
	} {
		size := row.from
		sizes := make([]int, 0, len(row.want))
		for range row.want {
			size = nextSearchItemsFillBatch(size, row.most, row.held, row.newKind)
			sizes = append(sizes, size)
		}
		if fmt.Sprint(sizes) != fmt.Sprint(row.want) {
			t.Errorf("%s: from %d, batches that held the lock for %s (a new kind after each: %v) are sized %v, want %v",
				row.name, row.from, row.held, row.newKind, sizes, row.want)
		}
	}
}

// A fill batch answers how long it held the search items lock on the store's clock, from the
// moment it had it to its commit, so a batch the clock ran past under the lock makes the next one
// smaller. In both rows another transaction holds the cursor's row, which the batch reads
// `for update` once it holds the shared lock, and the batch's answer is what the store's clock, a
// clocktest.Fake, moved while it waited, and nothing of how long the machine took. Where the test
// moves that clock past SearchItemsFillBatchTarget the batch answers exactly that move, which is
// past the target, and the size it leaves the pass is SearchItemsFillBatch scaled down by the
// target over that time: the most items that, at the batch's time per item, hold the lock for the
// target at most. Where the test leaves the clock where it is the batch answers that it held the
// lock for no time at all, although it waited real time under it, and the pass keeps its size.
//
// Negative control: a batch timed on the wall clock the time package reads, rather than on the
// store's clock, answers the real wait, a few milliseconds and short of the target, and the first
// row fails; seen failing so.
func TestSearchTableFillShrinksAfterABatchThatHeldTheLockLong(t *testing.T) {
	t.Parallel()
	type batch struct {
		held time.Duration
		err  error
	}
	for _, row := range []struct {
		name    string
		advance time.Duration
		check   func(t *testing.T, held time.Duration)
	}{
		{
			"a batch that held the lock past the target shrinks the next",
			SearchItemsFillBatchTarget + 50*time.Millisecond,
			func(t *testing.T, held time.Duration) {
				if want := SearchItemsFillBatchTarget + 50*time.Millisecond; held != want {
					t.Errorf("the batch answers that it held the lock for %s, want %s, the one move the test made of the store's clock", held, want)
				}
				if held <= SearchItemsFillBatchTarget {
					t.Fatalf("the batch answers that it held the lock for %s, after the store's clock moved more than %s under it", held, SearchItemsFillBatchTarget)
				}
				next := nextSearchItemsFillBatch(SearchItemsFillBatch, SearchItemsFillBatch, held, false)
				budget := SearchItemsFillBatch * SearchItemsFillBatchTarget
				if time.Duration(next)*held > budget || time.Duration(next+1)*held <= budget {
					t.Errorf("after a batch of %d that held the lock for %s the next reads %d, want the most items that at its time per item hold the lock for %s at most",
						SearchItemsFillBatch, held, next, SearchItemsFillBatchTarget)
				}
			},
		},
		{
			"a batch whose clock did not move keeps its size",
			0,
			func(t *testing.T, held time.Duration) {
				if held != 0 {
					t.Fatalf("the batch answers that it held the lock for %s, want none: it waited real time under the lock, which the store's clock does not count", held)
				}
				if next := nextSearchItemsFillBatch(SearchItemsFillBatch, SearchItemsFillBatch, held, false); next != SearchItemsFillBatch {
					t.Errorf("after a batch of %d that held the lock for %s the next reads %d, want %d, the size it had and the most a pass reads",
						SearchItemsFillBatch, held, next, SearchItemsFillBatch)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, latestVersion)
			seedSearchItems(t, store)
			restartSearchItemsFill(t, store)
			// The clock the batch reads its held time off, set before the batch begins and moved,
			// or left where it is, only by the row.
			fake := clocktest.New(time.Unix(0, 0).UTC())
			store.locking.Clock = fake

			holder, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the cursor's row: %v", err)
			}
			defer holder.Rollback(ctx)
			var holderPID int
			if err := holder.QueryRow(ctx, `select pg_backend_pid() from search_items_fill for update`).Scan(&holderPID); err != nil {
				t.Fatalf("hold the cursor's row: %v", err)
			}
			ran := make(chan batch, 1)
			go func() {
				result, err := store.fillSearchItemsBatch(ctx, SearchItemsFillBatch)
				ran <- batch{result.held, err}
			}()
			testwait.Until(t, "the fill batch to wait on the cursor's row", func() (bool, bool) {
				var waiting bool
				if err := store.Pool.QueryRow(ctx, `
					select exists (select 1 from pg_stat_activity
					                where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))`,
					holderPID).Scan(&waiting); err != nil {
					t.Fatalf("read whether the fill batch waits on the cursor's row: %v", err)
				}
				return waiting, waiting
			})
			fake.Advance(row.advance)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the cursor's row go: %v", err)
			}
			got := testwait.Receive(t, "the fill batch to commit", ran)
			if got.err != nil {
				t.Fatalf("the fill batch: %v", got.err)
			}
			row.check(t, got.held)
		})
	}
}

// The table holds the values that change only with an item's text or never, and nothing a
// search reads live: its columns are exactly the design's, with no issue status, no issue
// updated_at and no visibility, and an issue's status change and a bump of its updated_at queue
// nothing and leave its row as it was, the tuple too.
//
// Negative control: a `status` column on search_items fails the first check, and an issues
// trigger that fires on status fails the queue's count; seen failing both.
func TestSearchTableHoldsFixedValuesOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)

	rows, err := store.Pool.Query(ctx, `
		select column_name from information_schema.columns
		 where table_schema = current_schema() and table_name = 'search_items' order by ordinal_position`)
	if err != nil {
		t.Fatalf("read the table's columns: %v", err)
	}
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("read a column: %v", err)
		}
		columns = append(columns, column)
	}
	rows.Close()
	if fmt.Sprint(columns) != fmt.Sprint(searchItemColumns[:]) {
		t.Fatalf("search_items has the columns %v, want exactly %v", columns, searchItemColumns)
	}

	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 1, "A fixed row")
	drainSearchItems(t, store)
	row := func() (searchItemRow, string) {
		t.Helper()
		var tuple string
		if err := store.Pool.QueryRow(ctx, `select ctid::text from search_items where kind = 'issue' and id = $1`, issue).
			Scan(&tuple); err != nil {
			t.Fatalf("read the issue's row: %v", err)
		}
		return storedSearchItems(t, store)[searchItemKey{"issue", issue}], tuple
	}
	was, wasTuple := row()
	seedSearchItemsExec(t, store, "a status change", `update issues set status = 'in_progress' where key = $1`, issue)
	seedSearchItemsExec(t, store, "an updated_at bump", `update issues set updated_at = now() + interval '1 hour' where key = $1`, issue)
	var queued int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	if queued != 0 {
		t.Errorf("a status change and an updated_at bump queued %d rows, want none", queued)
	}
	drainSearchItems(t, store)
	if is, isTuple := row(); is != was || isTuple != wasTuple {
		t.Errorf("the issue's row moved from %v at %s to %v at %s, want it as it was", was, wasTuple, is, isTuple)
	}
}

// The messages trigger queues a message only where the message arm searches it or searched it: a
// message on no issue - a direct message, or a broadcast's copy to each recipient, which
// api/broadcasts.go inserts one per recipient in one transaction - queues nothing when it is
// written, edited or deleted, while a message on an issue queues its insert and its delete, a
// message moved off its issue queues the row that takes it out of search_items, and one moved back
// onto an issue the row that writes it again.
//
// Negative control: the trigger that queued every message's write fails the direct message's
// rows, and one that read only the new row's issue would fail the move off the issue; seen failing
// with the first.
func TestSearchTableQueuesOnlyMessagesOnAnIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	seedSearchItemsIssue(t, store, 1, "The messages' issue")
	drainSearchItems(t, store)

	direct, onIssue := uuid.NewString(), uuid.NewString()
	for _, row := range []struct {
		name      string
		id        string
		statement string
		args      []any
		// queued is how many queue rows the write leaves for the message, and held whether
		// search_items holds its row once the worker has drained the queue.
		queued int
		held   bool
	}{
		{"a direct message's insert", direct,
			`insert into messages (id, author, body, target) values ($1, $2, 'A direct message.', 'session:sess-1')`,
			[]any{direct, searchItemsAlice}, 0, false},
		{"a direct message's edit", direct,
			`update messages set body = 'A direct message, edited.', edited_at = now() where id = $1`, []any{direct}, 0, false},
		{"a direct message's delete", direct, `delete from messages where id = $1`, []any{direct}, 0, false},
		{"an issue's message's insert", onIssue,
			`insert into messages (id, issue_key, author, body) values ($1, 'SRCH-1', $2, 'A message on the issue.')`,
			[]any{onIssue, searchItemsAlice}, 1, true},
		{"the message moved off its issue", onIssue,
			`update messages set issue_key = null, target = 'session:sess-1' where id = $1`, []any{onIssue}, 1, false},
		{"the message's edit on no issue", onIssue,
			`update messages set body = 'A message on no issue, edited.', edited_at = now() where id = $1`, []any{onIssue}, 0, false},
		{"the message moved back onto its issue", onIssue,
			`update messages set issue_key = 'SRCH-1' where id = $1`, []any{onIssue}, 1, true},
		{"the issue's message's delete", onIssue, `delete from messages where id = $1`, []any{onIssue}, 1, false},
	} {
		seedSearchItemsExec(t, store, row.name, row.statement, row.args...)
		var queued int
		if err := store.Pool.QueryRow(ctx,
			`select count(*) from search_items_queue where kind = 'message' and item_id = $1`, row.id).Scan(&queued); err != nil {
			t.Fatalf("%s: read the queue: %v", row.name, err)
		}
		if queued != row.queued {
			t.Errorf("%s queued %d rows for the message, want %d", row.name, queued, row.queued)
		}
		drainSearchItems(t, store)
		if _, held := storedSearchItems(t, store)[searchItemKey{"message", row.id}]; held != row.held {
			t.Errorf("after %s search_items holds a row for the message: %v, want %v", row.name, held, row.held)
		}
	}
}

// The table reads each item's text as today's keyword vector of its kind reads it, and each
// item's vector as the vector today's arm of its kind matches. For an issue, a comment, an ask
// with options and an answer, and a message, a row's vector is the item's own search column; a
// document's is its document_search vector as it stands, and its text begins with its name and
// slug, which are in its text and its name and not in its vector, as they are not in the vector
// today's arm matches. Each text is the design's expression, which keeps an ask block out of a
// document's text and puts search_text's space into a run of 17 underscore-joined segments. And a
// comment whose vector would pass Postgres's 1 MB limit is written with the bounded vector
// search_vector makes: its write and the worker's drain of it do not fail.
//
// Negative control: to_tsvector of that comment's body alone raises 54000, which is asserted
// below, so the text does pass the limit. A document vector made from its name and slug beside
// its markdown (search_vector of the two) fails the document_search equality; seen failing so.
func TestSearchTableReadsTextAsTodaysVectors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	long := searchtest.DistinctWords(120_000, "\n")
	var pgErr *pgconn.PgError
	if _, err := store.Pool.Exec(ctx, `select to_tsvector('english', $1)`, long); !errors.As(err, &pgErr) || pgErr.Code != "54000" {
		t.Fatalf("to_tsvector of the long text = %v, want 54000 string is too long for tsvector: the text must pass the limit", err)
	}
	longComment := seedSearchItemsRow(t, store, "a comment past the vector limit",
		`insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`, searchItemsAlice, long)
	drainSearchItems(t, store)

	rows, err := store.Pool.Query(ctx, `
		select s.kind, s.id, s.search = x.search
		  from search_items s
		  join (select 'issue' as kind, key as id, coalesce(search, ''::tsvector) as search from issues
		        union all select 'comment', id::text, coalesce(search, ''::tsvector) from comments
		        union all select 'ask', id::text, coalesce(search, ''::tsvector) from asks
		        union all select 'message', id::text, coalesce(search, ''::tsvector) from messages) x
		    on x.kind = s.kind and x.id = s.id`)
	if err != nil {
		t.Fatalf("compare the vectors: %v", err)
	}
	compared := map[searchItemKey]bool{}
	for rows.Next() {
		var key searchItemKey
		var equal bool
		if err := rows.Scan(&key.kind, &key.id, &equal); err != nil {
			t.Fatalf("read a comparison: %v", err)
		}
		compared[key] = true
		if !equal {
			t.Errorf("%s %s: the row's vector is not the item's search column", key.kind, key.id)
		}
	}
	rows.Close()
	for _, key := range []searchItemKey{
		{"issue", f.issue}, {"comment", f.issueComment}, {"comment", longComment}, {"ask", f.issueAsk}, {"message", f.issueMessage},
	} {
		if !compared[key] {
			t.Errorf("%s %s has no row to compare", key.kind, key.id)
		}
	}

	for _, document := range []string{f.spec, f.projectDocument} {
		var whole, named bool
		if err := store.Pool.QueryRow(ctx, `
			select s.search = d.search,
			       starts_with(s.text, search_text(a.name) || ' ' || search_text(a.slug) || E'\n')
			  from search_items s
			  join document_search d on d.artifact_id::text = s.id
			  join artifacts a on a.id = d.artifact_id
			 where s.kind = 'document' and s.id = $1`, document).Scan(&whole, &named); err != nil {
			t.Fatalf("compare document %s's vector: %v", document, err)
		}
		if !whole {
			t.Errorf("document %s's vector is not its document_search vector", document)
		}
		if !named {
			t.Errorf("document %s's text does not begin with its name and slug", document)
		}
	}

	stored := storedSearchItems(t, store)
	want := expectedSearchItems(t, store)
	for key, wanted := range want {
		if got := stored[key][searchItemText]; got != wanted[searchItemText] {
			t.Errorf("%s %s: text = %.200q, want %.200q", key.kind, key.id, got, wanted[searchItemText])
		}
	}
	for _, key := range []searchItemKey{{"issue", f.issue}, {"document", f.spec}, {"document", f.projectDocument}} {
		text := stored[key][searchItemText]
		if strings.Contains(text, "hidden question") {
			t.Errorf("%s %s's text holds the ask block's question: %q", key.kind, key.id, text)
		}
		if !strings.Contains(text, strings.Repeat("seg_", 16)+" end") {
			t.Errorf("%s %s's text does not hold search_text's space after the sixteenth segment: %q", key.kind, key.id, text)
		}
	}
	if ask := stored[searchItemKey{"ask", f.issueAsk}][searchItemText]; !strings.Contains(ask, "one index for every kind") || !strings.Contains(ask, "bm25 it is") {
		t.Errorf("the ask's text %q holds neither its options nor its answer", ask)
	}
	var opening bool
	if err := store.Pool.QueryRow(ctx,
		`select search @@ to_tsquery('english', 'w000001') from search_items where kind = 'comment' and id = $1`, longComment).
		Scan(&opening); err != nil || !opening {
		t.Errorf("the long comment's vector holds w000001, the text's first word: %v, %v; want true", opening, err)
	}
}

// The name field's one normalization, and the two names made with it. Each `-`, `_` and `.` is
// a space, case is folded, white space runs to one space and the ends are trimmed. A document's
// extension is left out of its name and of its slug's end: `.md`, the last of `.tar.gz`, an
// extension in capitals; not `2` of `v1.2`, which holds no letter, not `env` of `.env`, which
// has no stem, and not a word longer than ten. And a file-named document and a word-named one
// give the one name.
//
// Negative control: a SearchNameOfDocument that keeps the extension fails the required equality;
// seen failing so.
func TestSearchTableNormalizesNames(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"Infra_Controller":                  "infra controller",
		"infra-controller.v2":               "infra controller v2",
		"  Many \t spaces\nand\u00a0lines ": "many spaces and lines",
		"__--..":                            "",
		"ÉTÉ-Plan":                          "été plan",
	} {
		if got := SearchNameWords(text); got != want {
			t.Errorf("SearchNameWords(%q) = %q, want %q", text, got, want)
		}
	}
	for _, row := range []struct{ name, slug, want string }{
		{"infra-controller.md", "infra-controller-md", "infra controller"},
		{"Infra_Controller", "infra-controller", "infra controller"},
		{"archive.tar.gz", "archive-tar-gz", "archive tar"},
		{"README.MD", "readme-md", "readme"},
		{"v1.2", "v1-2", "v1 2"},
		{".env", "env", "env"},
		{"report.2024", "report-2024", "report 2024"},
		{"notes.abcdefghijk", "notes-abcdefghijk", "notes abcdefghijk"},
		{"Design notes.md", "plan", "design notes plan"},
		{"spec.md", "spec", "spec"},
	} {
		if got := SearchNameOfDocument(row.name, row.slug); got != row.want {
			t.Errorf("SearchNameOfDocument(%q, %q) = %q, want %q", row.name, row.slug, got, row.want)
		}
	}
	if file, words := SearchNameOfDocument("infra-controller.md", "infra-controller-md"),
		SearchNameOfDocument("Infra_Controller", "infra-controller"); file != words || file != "infra controller" {
		t.Errorf("a file-named document is named %q and a word-named one %q, want both \"infra controller\"", file, words)
	}
	if got := SearchNameOfIssue("ACME-7142", "Dispatch keeps a keyword search_table"); got != "acme 7142 dispatch keeps a keyword search table" {
		t.Errorf("SearchNameOfIssue = %q, want its key's and its title's words", got)
	}
}
