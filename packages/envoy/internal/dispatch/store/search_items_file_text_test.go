package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readSearchItemOf(t *testing.T, store *Store, artifactID string) (text, vector string, ok bool) {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(),
		`select text, search::text from search_items where kind = 'document' and id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the search item of %s: %v", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&text, &vector); err != nil {
			t.Fatalf("read the search item of %s: %v", artifactID, err)
		}
		ok = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the search item of %s: %v", artifactID, err)
	}
	return text, vector, ok
}

// TestATextFilesTextIsADocumentItemOfTheSearchTable: a text file's file text reaches the search
// table as the item of a document: its text the file's name, its slug and its file text, and its
// vector the vector a document's text gets, search_vector over search_document_text. A new version
// that is not text takes the item out, and the oracle the table is held to
// (searchtest.ExpectedItemsQuery) expects the same rows.
func TestATextFilesTextIsADocumentItemOfTheSearchTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "audit.sql")
	body := "select key from issues -- whose project label differs from its owner\n"
	storeFileVersion(t, store, objects, file, 1, []byte(body), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "the text file", file, 1, "text", body)
	drainSearchItems(t, store)

	text, vector, ok := readSearchItemOf(t, store, file)
	if !ok {
		t.Fatal("the text file has no search item")
	}
	var wantText, wantVector string
	if err := store.Pool.QueryRow(ctx, `
		select search_text('audit.sql') || ' ' || search_text('audit.sql') || E'\n' || search_document_text($1),
		       search_vector('', search_document_text($1))::text`, body).Scan(&wantText, &wantVector); err != nil {
		t.Fatal(err)
	}
	if text != wantText || vector != wantVector {
		t.Fatalf("the text file's search item holds text %q and vector %q, want %q and %q", text, vector, wantText, wantVector)
	}
	if stored, expected := storedSearchItems(t, store), expectedSearchItems(t, store); len(stored) != len(expected) {
		t.Fatalf("the search table holds %d items and its oracle expects %d", len(stored), len(expected))
	} else {
		for key, row := range expected {
			if stored[key] != row {
				t.Fatalf("the search table's item %v is %v, and its oracle expects %v", key, stored[key], row)
			}
		}
	}

	storeFileVersion(t, store, objects, file, 2, []byte("binary\x00bytes"), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "the file's binary version", file, 2, "not_text", "")
	drainSearchItems(t, store)
	if text, _, ok := readSearchItemOf(t, store, file); ok {
		t.Fatalf("the file whose latest version is not text keeps the search item %q", text)
	}
}

// TestTheSearchItemOfALongFileHoldsItsFirst64KiB: the search item of a file holds the first 65,536
// bytes of its file text, cut back to the end of the last whole character, and a text of no more bytes
// whole. file_text keeps the longer text, and the oracle expects the same rows.
func TestTheSearchItemOfALongFileHoldsItsFirst64KiB(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	ids := map[string]string{}
	rows := []struct{ name, held, rest string }{
		{"whole.log", strings.Repeat("wombat ", 9362) + "ab", ""},
		{"one-past.log", strings.Repeat("wombat ", 9362) + "ab", "c"},
		{"two-bytes.log", strings.Repeat("wombat ", 9362) + "a", "é and the numbat"},
		{"three-bytes.log", strings.Repeat("wombat ", 9362), "€ and the numbat"},
		{"four-bytes.log", strings.Repeat("wombat ", 9361) + "quoll ", "🦘 and the numbat"},
		{"ends-with-four-bytes.log", strings.Repeat("wombat ", 9361) + "quol 🦘", " and the numbat"},
	}
	for _, row := range rows {
		ids[row.name] = seedFileTextArtifact(t, store, "file", row.name)
		storeFileVersion(t, store, nil, ids[row.name], 1, []byte(row.held+row.rest), true)
	}
	for extractFileTexts(t, store, nil) > 0 {
	}
	drainSearchItems(t, store)
	for _, row := range rows {
		requireFileText(t, store, row.name, ids[row.name], 1, "text", row.held+row.rest)
		var want string
		if err := store.Pool.QueryRow(context.Background(),
			`select search_text($1) || ' ' || search_text($1) || E'\n' || search_document_text($2)`, row.name, row.held).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if text, _, ok := readSearchItemOf(t, store, ids[row.name]); !ok || text != want {
			t.Errorf("the search item of %s (there: %v) holds %d bytes that end with %q, want %d that end with %q", row.name, ok,
				len(text), text[max(0, len(text)-20):], len(want), want[len(want)-20:])
		}
	}
	stored, expected := storedSearchItems(t, store), expectedSearchItems(t, store)
	if !maps.Equal(stored, expected) {
		t.Errorf("the search table holds %d items and its oracle expects %d, or one of them differs", len(stored), len(expected))
	}
}

// TestAWorkerThatSearchesNoFileFinishesTheirQueueRows: at off one drain takes the queue rows of a
// file, of a document and of a comment, writes the items of the last two, and deletes the item that
// the file had, so that no row stays queued and no old text of a file stays found.
func TestAWorkerThatSearchesNoFileFinishesTheirQueueRows(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	facts.LoadHandWrittenRows(t, store.Pool)
	file := seedQueuedTextFiles(t, store, "audit.log")[0]
	drainSearchItems(t, store)
	if _, _, ok := readSearchItemOf(t, store, file); !ok {
		t.Fatal("the file has no search item while every file is searched")
	}

	store.FileSearch = FileSearchOff
	storeFileVersion(t, store, nil, file, 2, []byte("the numbat of audit.log\n"), true)
	extractFileTexts(t, store, nil)
	document := seedFileTextArtifact(t, store, "doc", "notes.md")
	seedSearchItemsExec(t, store, "the document's version", `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'Notes on the quokka.', '[]')`, document)
	seedSearchItemsExec(t, store, "the comment", quokkaComment)
	drainSearchItems(t, store)
	requireFileText(t, store, "the file's second version", file, 2, "text", "the numbat of audit.log\n")
	if text, _, ok := readSearchItemOf(t, store, file); ok {
		t.Errorf("the file keeps the search item %q, want none", text)
	}
	if text, _, ok := readSearchItemOf(t, store, document); !ok || !strings.Contains(text, "quokka") {
		t.Errorf("the document's search item is %q (there: %v), want its text", text, ok)
	}
	var comments, queued int
	if err := store.Pool.QueryRow(context.Background(), `select
		(select count(*) from search_items where kind = 'comment' and text like '%quokka%'),
		(select count(*) from search_items_queue)`).Scan(&comments, &queued); err != nil {
		t.Fatal(err)
	}
	if comments != 1 || queued != 0 {
		t.Errorf("the drain wrote %d comments and left %d queue rows, want 1 and none", comments, queued)
	}
}

func seedQueuedTextFiles(t *testing.T, store *Store, names ...string) []string {
	t.Helper()
	files := make([]string, len(names))
	for at, name := range names {
		files[at] = seedFileTextArtifact(t, store, "file", name)
		storeFileVersion(t, store, nil, files[at], 1, []byte("the wombat of "+name+"\n"), true)
	}
	if read := extractFileTexts(t, store, nil); read != len(names) {
		t.Fatalf("the extractor read %d files, want %d", read, len(names))
	}
	return files
}

const quokkaComment = `insert into comments (issue_key, author, body) values ('FT-1', '{"kind":"user","id":"alice@d.example"}', 'About the quokka.')`

// TestOtherRowsPassTheTextFilesThatWait: three text files wait in the queue, with a Markdown document
// and a comment behind them. The first batch writes the document and the comment and no file, and each
// batch after it one file, all that it was asked for. No queue row of an item that the table holds is
// left after a batch, so each file is written once. Each batch says that more rows may wait until one
// finds none.
//
// Negative control: a batch that takes the oldest rows whatever they name writes the files first.
func TestOtherRowsPassTheTextFilesThatWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	facts.LoadHandWrittenRows(t, store.Pool)
	files := seedQueuedTextFiles(t, store, "first.log", "second.log", "third.log")
	document := seedFileTextArtifact(t, store, "doc", "notes.md")
	seedSearchItemsExec(t, store, "the document's version", `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'Notes on the quokka.', '[]')`, document)
	seedSearchItemsExec(t, store, "a comment", quokkaComment)

	for wrote := range len(files) + 2 {
		var batch SearchItemsBatch
		if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) (err error) {
			batch, err = DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, true, SearchItemsAsk{Rows: SearchItemsQueueBatch, Files: 1})
			return err
		}); err != nil {
			t.Fatalf("batch %d: %v", wrote+1, err)
		}
		if wrote > len(files) {
			if batch.Taken != 0 || batch.More {
				t.Errorf("the batch over an empty queue answers %+v, want no row and none behind it", batch)
			}
			break
		}
		var others, again int
		var written []string
		if err := store.Pool.QueryRow(ctx, `
			select (select count(*) from search_items where kind = 'comment' or id = $1),
			       (select coalesce(array_agg(f.id::text order by f.name), '{}') from artifacts f join search_items s on s.kind = 'document' and s.id = f.id::text where f.kind = 'file'),
			       (select count(*) from search_items_queue q join search_items s on s.kind = q.kind and s.id = q.item_id)`, document).Scan(&others, &written, &again); err != nil {
			t.Fatal(err)
		}
		if others != 2 || again != 0 || !slices.Equal(written, files[:wrote]) {
			t.Fatalf("after batch %d the table holds %d of the document and the comment and the files %v, and the queue %d rows of items it holds; want 2, %v and 0",
				wrote+1, others, written, again, files[:wrote])
		}
		if !batch.More {
			t.Errorf("batch %d says that no row waits behind it", wrote+1)
		}
	}
}

// TestABatchOfTextFilesIsSizedByItsTimeInFiles: the store's clock stands still, so each batch holds the
// lock for no time and the next may be twice as large. Seven files go in batches of one, two and four,
// each with its three queue rows. Files that come later start at one again, since a larger size says
// nothing of them, and the size of the other rows stays as it was.
//
// Negative control: a size of files kept from one wait to the next writes the later three in one batch.
func TestABatchOfTextFilesIsSizedByItsTimeInFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	store.locking.Clock = clocktest.New(time.Unix(0, 0).UTC())
	seedFileTextIssue(t, store)
	drainSearchItems(t, store)
	store.searchItemsQueueRows.Store(64)
	for _, wait := range []struct {
		names   []string
		batches []int
	}{
		{[]string{"a.log", "b.log", "c.log", "d.log", "e.log", "f.log", "g.log"}, []int{1, 2, 4}},
		{[]string{"h.log", "i.log", "j.log"}, []int{1, 2}},
	} {
		files := seedQueuedTextFiles(t, store, wait.names...)
		drainSearchItems(t, store)
		var batches []int
		if err := store.Pool.QueryRow(ctx, `select array_agg(files order by files)
			from (select count(*) as files from search_items where id = any($1) group by xmin::text) batches`, files).Scan(&batches); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(batches, wait.batches) {
			t.Errorf("%d files were written in batches of %v, want %v", len(files), batches, wait.batches)
		}
		if rows := store.searchItemsQueueRows.Load(); rows != 64 {
			t.Errorf("after batches of files a batch of other rows asks for %d, want 64 as before", rows)
		}
	}
}

func seedFaultOfSlowItems(t *testing.T, store *Store, most int, message, code string) {
	t.Helper()
	seedSearchItemsExec(t, store, "the fault of slow items", fmt.Sprintf(`
		create or replace function limit_ends_a_batch() returns trigger language plpgsql as $$
		begin
			if (select count(*) from written where text like 'slow%%') > %d then
				raise exception '%s' using errcode = '%s';
			end if;
			return null;
		end $$`, most, message, code))
}

// TestTheLimitEndsABatchOfTextFiles: a limit of the server ends a batch of files, its time limit or the
// stack of its text parser. One of several goes on with half of them, so all are written. One of a
// single file moves its queue rows behind the others, so the file behind it is written, and the error
// names it. A trigger raises the limit's error, as searchItemsTheLimitEnds does.
//
// Negative control: a batch that goes on with fewer files after the time limit alone writes none of
// those that pass the parser's stack.
func TestTheLimitEndsABatchOfTextFiles(t *testing.T) {
	t.Parallel()
	for _, limit := range []struct{ name, message, code string }{
		{"the time limit", "canceling statement due to statement timeout", pgerrcode.QueryCanceled},
		{"the parser's stack", "stack depth limit exceeded", pgerrcode.StatementTooComplex},
	} {
		t.Run(limit.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			store := searchItemsTheLimitEnds(t, 1)
			seedFaultOfSlowItems(t, store, 1, limit.message, limit.code)
			seedFileTextIssue(t, store)
			drainSearchItems(t, store)
			files := seedQueuedTextFiles(t, store, "slow-1.log", "slow-2.log", "slow-3.log", "slow-4.log")
			store.searchItemsQueueFiles.Store(4)
			if drained, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
				t.Fatalf("the drain ended after %d rows: %v", drained, err)
			}
			written := func(ids []string) (n int) {
				t.Helper()
				if err := store.Pool.QueryRow(ctx, `select count(*) from search_items where id = any($1)`, ids).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := written(files); n != len(files) {
				t.Fatalf("the drain wrote %d files, want all %d", n, len(files))
			}

			seedFaultOfSlowItems(t, store, 0, limit.message, limit.code)
			stuck := seedQueuedTextFiles(t, store, "slow-5.log")
			behind := seedQueuedTextFiles(t, store, "quick.log")
			_, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm)
			if !ReadSQLState(err).Is(limit.code) || !strings.Contains(err.Error(), "document "+stuck[0]+" alone, which now waits at the queue's end") {
				t.Fatalf("the drain over a file that cannot be written answered %v, want the limit, the file's id and its move", err)
			}
			if _, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm); err == nil {
				t.Fatal("the second drain met no file that cannot be written")
			}
			if wrote, held := written(behind), written(stuck); wrote != 1 || held != 0 {
				t.Errorf("after two drains the table holds %d of the file behind and %d of the one that cannot be written, want 1 and 0", wrote, held)
			}
		})
	}
}

// TestAFileThatCannotBeWrittenLosesItsOlderVersionsItem: a limit of the server ends the batch of a file
// alone, after a new version of two files and after a rename of a third. The item of the older version
// goes, also where the new version carries the same time. The renamed file's item holds the text of its
// latest version, so it stays. All three files stay queued.
//
// Negative controls: a batch that deletes the item whatever its version takes the renamed file out of
// the search, and one that compares the item's time with the latest version's keeps the old item of the
// file whose versions share a time.
func TestAFileThatCannotBeWrittenLosesItsOlderVersionsItem(t *testing.T) {
	t.Parallel()
	for _, limit := range []struct{ name, message, code string }{
		{"the time limit", "canceling statement due to statement timeout", pgerrcode.QueryCanceled},
		{"the parser's stack", "stack depth limit exceeded", pgerrcode.StatementTooComplex},
	} {
		t.Run(limit.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			store := searchItemsTheLimitEnds(t, 2)
			seedFileTextIssue(t, store)
			files := seedQueuedTextFiles(t, store, "slow-replaced.log", "slow-same-time.log", "slow-renamed.log")
			replaced, renamed := files[:2], files[2]
			drainSearchItems(t, store)
			seedFaultOfSlowItems(t, store, 0, limit.message, limit.code)
			seedSearchItemsExec(t, store, "the limit on an update", `create trigger limit_ends_an_update after update on search_items
				referencing new table as written for each statement execute function limit_ends_a_batch()`)
			for _, file := range replaced {
				storeFileVersion(t, store, nil, file, 2, []byte("the quokka\n"), true)
			}
			seedSearchItemsExec(t, store, "one time of both versions", `update artifact_versions v set created_at = first.created_at
				from artifact_versions first where first.artifact_id = v.artifact_id and first.number = 1 and v.number = 2 and v.artifact_id = $1`, replaced[1])
			extractFileTexts(t, store, nil)
			seedSearchItemsExec(t, store, "the rename", `update artifacts set name = 'slow-moved.log' where id = $1`, renamed)

			for range files {
				if _, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm); !ReadSQLState(err).Is(limit.code) {
					t.Fatalf("the drain over a file that cannot be written answered %v, want the limit", err)
				}
			}
			for _, file := range replaced {
				if text, _, ok := readSearchItemOf(t, store, file); ok {
					t.Errorf("a replaced file keeps the item of its first version, %q", text)
				}
			}
			if text, _, ok := readSearchItemOf(t, store, renamed); !ok || !strings.Contains(text, "wombat") {
				t.Errorf("the renamed file's item is %q (there: %v), want the one of its latest version", text, ok)
			}
			var waiting int
			if err := store.Pool.QueryRow(ctx, `select count(distinct item_id) from search_items_queue where item_id = any($1)`, files).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting != len(files) {
				t.Errorf("%d of the files wait in the queue, want all %d", waiting, len(files))
			}
		})
	}
}

// TestAFailedBatchEndsItsTurn: a write fails with an error that is no limit of the server, so its row
// keeps its place in the queue. A comment comes before each drain. Where a text file fails, each drain
// writes that comment first. Where the comments fail, each drain after the first writes a file.
//
// Negative control: files that keep their turn after a failed batch are taken first by the second
// drain, which writes no comment. Files that get no turn after a failed comment are never written.
// Files that keep the size of 4 are both taken by the second drain, which then answers that no row
// waits, though the comment does.
func TestAFailedBatchEndsItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		files   []string
		comment string
		written string
		want    []int
	}{
		{"a file that fails", []string{"slow.log"}, quokkaComment, `select count(*) from search_items where kind = 'comment'`, []int{1, 2, 3}},
		{"a comment that fails", []string{"first.log", "second.log"}, strings.Replace(quokkaComment, "About the quokka.", "slow", 1),
			`select count(*) from search_items where kind = 'document'`, []int{0, 1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			store := searchItemsTheLimitEnds(t, 0)
			seedFaultOfSlowItems(t, store, 0, "a fault of the item", pgerrcode.InternalError)
			seedFileTextIssue(t, store)
			facts.LoadHandWrittenRows(t, store.Pool)
			drainSearchItems(t, store)
			seedQueuedTextFiles(t, store, row.files...)
			store.searchItemsQueueRows.Store(SearchItemsQueueBatch)
			store.searchItemsQueueFiles.Store(4)
			for drain, want := range row.want {
				seedSearchItemsExec(t, store, "a comment", row.comment)
				if _, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm); !ReadSQLState(err).Is(pgerrcode.InternalError) {
					t.Fatalf("drain %d answered %v, want the error of the item that fails", drain+1, err)
				}
				var written int
				if err := store.Pool.QueryRow(ctx, row.written).Scan(&written); err != nil {
					t.Fatal(err)
				}
				if written != want {
					t.Fatalf("after drain %d the table holds %d of the rows that can be written, want %d", drain+1, written, want)
				}
			}
		})
	}
}

// TestABatchLeavesAListedTextFileWhereItIs: two text files and a comment wait, and the caller lists the
// first file. The batches beside it take the other file and then the comment, and the second one
// answers that nothing more waits. The retry of the listed file writes it by itself, with all its queue
// rows, and gives the other rows the next turn, so the next batch takes a new comment before a third
// file. A retry that a limit ends moves the file behind the others, names it in its error, and deletes
// the item of the version before.
//
// Negative controls: a batch that takes the oldest file, listed or not, writes the listed one first. One
// that counts a listed file among the files that wait answers that more rows wait. A retry that leaves
// the turn with the files writes the third file before the comment.
func TestABatchLeavesAListedTextFileWhereItIs(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := searchItemsTheLimitEnds(t, 0)
	seedFileTextIssue(t, store)
	facts.LoadHandWrittenRows(t, store.Pool)
	drainSearchItems(t, store)
	store.searchItemsQueueRows.Store(SearchItemsQueueBatch)
	listed := SearchItemKey{Kind: "document", ID: seedQueuedTextFiles(t, store, "listed.log")[0]}
	seedQueuedTextFiles(t, store, "free.log")
	seedSearchItemsExec(t, store, "a comment", quokkaComment)
	requireWaiting := func(when string, want ...string) {
		t.Helper()
		var waiting []string
		if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(coalesce(f.name, 'comment') order by q.last), '{}')
			from (select item_id, max(id) as last from search_items_queue group by item_id) q
			left join artifacts f on f.id::text = q.item_id`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(waiting, want) {
			t.Fatalf("%s the queue holds %v, want %v", when, waiting, want)
		}
	}
	requireWaiting("before the first batch", "listed.log", "free.log", "comment")

	store.searchItemsQueueFilesFirst.Store(true)
	if _, _, _, err := store.TryDrainSearchItemsQueue(ctx, versions.HeadForm, listed); err != nil {
		t.Fatal(err)
	}
	requireWaiting("after a batch of files beside the listed one", "listed.log", "comment")
	if _, more, _, err := store.TryDrainSearchItemsQueue(ctx, versions.HeadForm, listed); err != nil || more {
		t.Fatalf("the batch that left the listed file alone says that more rows wait: %v (%v), want false", more, err)
	}
	requireWaiting("after a batch of other rows beside the listed file", "listed.log")

	seedQueuedTextFiles(t, store, "third.log")
	seedSearchItemsExec(t, store, "a comment", quokkaComment)
	store.searchItemsQueueFilesFirst.Store(true)
	if held, err := store.RetrySearchItem(ctx, versions.HeadForm, listed); err != nil || !held {
		t.Fatalf("the retry of the listed file answered %v, held %v", err, held)
	}
	requireWaiting("after the retry of the listed file", "third.log", "comment")
	if _, _, _, err := store.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
		t.Fatal(err)
	}
	requireWaiting("after the batch behind the retry", "third.log")

	storeFileVersion(t, store, nil, listed.ID, 2, []byte("the numbat\n"), true)
	extractFileTexts(t, store, nil)
	seedSearchItemsExec(t, store, "the file's new name", `update artifacts set name = 'slow.log' where id = $1`, listed.ID)
	seedQueuedTextFiles(t, store, "fourth.log")
	seedSearchItemsExec(t, store, "the limit on an update", `create trigger limit_ends_an_update after update on search_items
		referencing new table as written for each statement execute function limit_ends_a_batch()`)
	var alone *SearchItemEndedAloneError
	if _, err := store.RetrySearchItem(ctx, versions.HeadForm, listed); !errors.As(err, &alone) || alone.Item != listed {
		t.Fatalf("the retry of a file that cannot be written answered %v, want the limit and the file", err)
	}
	requireWaiting("after the retry that the limit ended", "third.log", "fourth.log", "slow.log")
	if text, _, ok := readSearchItemOf(t, store, listed.ID); ok {
		t.Errorf("the file that cannot be written keeps the item of its first version, %q", text)
	}
}

// TestTextFilesHaveATurnWhileOtherRowsKeepComing: a comment comes in before each batch, so a row that
// names no file always waits. The batches still take the comments and the files in turns. A comment
// that can never be written ends the drain each time, and the next drain writes a file before it meets
// that comment again.
//
// Negative control: files that wait for the last other row are never written.
func TestTextFilesHaveATurnWhileOtherRowsKeepComing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := searchItemsTheLimitEnds(t, 0)
	seedFileTextIssue(t, store)
	facts.LoadHandWrittenRows(t, store.Pool)
	drainSearchItems(t, store)
	files := seedQueuedTextFiles(t, store, "first.log", "second.log", "third.log", "fourth.log")
	written := func() (n int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select count(*) from search_items where id = any($1)`, files).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	store.searchItemsQueueRows.Store(SearchItemsQueueBatch)
	for batch, want := range []int{0, 1, 1, 2, 2} {
		seedSearchItemsExec(t, store, "a comment", quokkaComment)
		if _, more, _, err := store.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || !more {
			t.Fatalf("batch %d says that no row waits behind it, or failed: %v", batch+1, err)
		}
		if n := written(); n != want {
			t.Fatalf("after batch %d the table holds %d files, want %d", batch+1, n, want)
		}
	}

	seedSearchItemsExec(t, store, "a comment that cannot be written", strings.Replace(quokkaComment, "About the quokka.", "slow", 1))
	store.searchItemsQueueRows.Store(1)
	store.searchItemsQueueFilesFirst.Store(false)
	for drain, want := range []int{2, 3, 4} {
		_, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm)
		requireOnlySlowRowEnded(t, ctx, err, searchItemsComment(t, store, "slow"))
		if n := written(); n != want {
			t.Fatalf("after drain %d over the comment that cannot be written the table holds %d files, want %d", drain+1, n, want)
		}
	}
}

// TestACommentPassesALongQueueOfTextFiles: 50,000 queue rows of 1,000 text files wait, with a comment
// behind them, and PostgreSQL last analyzed the queue when it held one row. The first batch takes the
// comment, and the next one the oldest file with its 50 rows. Neither reads the queue more than a few times, so each takes
// milliseconds, which the test logs.
//
// Negative control: a batch that looks at the oldest 500 rows alone leaves the comment.
func TestACommentPassesALongQueueOfTextFiles(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	facts.LoadHandWrittenRows(t, store.Pool)
	drainSearchItems(t, store)
	const files, rowsOfAFile, readsOfEachRow = 1_000, 50, 4
	seedSearchItemsExec(t, store, "no autovacuum of the queue", `alter table search_items_queue set (autovacuum_enabled = false)`)
	seedSearchItemsExec(t, store, "one row", `insert into search_items_queue (kind, item_id) values ('comment', gen_random_uuid()::text)`)
	seedSearchItemsExec(t, store, "the queue's statistics", `vacuum analyze search_items_queue`)
	drainSearchItems(t, store)
	began := time.Now()
	seedSearchItemsExec(t, store, "the files", `
		with files as (
		  insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		  select 'FT-1', 'FT', 'log-' || n, 'log-' || n || '.log', 'file', '{"kind":"user","id":"alice@d.example"}' from generate_series(1, $1::int) n
		  returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, 'wombat'::bytea, 'text/plain', 6, encode(sha256('wombat'::bytea), 'hex'), '[]' from files`, files)
	seedSearchItemsExec(t, store, "their text", `update file_text set state = 'text', text = 'wombat'`)
	seedSearchItemsExec(t, store, "their other queue rows", `
		insert into search_items_queue (kind, item_id)
		select 'document', artifact_id::text from file_text f cross join generate_series(1, $1 - 3) n order by n`, rowsOfAFile)
	seedSearchItemsExec(t, store, "a comment behind them", quokkaComment)
	var waiting int
	var oldest string
	if err := store.Pool.QueryRow(ctx, `select count(*), (array_agg(item_id order by id))[1] from search_items_queue`).Scan(&waiting, &oldest); err != nil {
		t.Fatal(err)
	}
	if want := files*rowsOfAFile + 1; waiting != want {
		t.Fatalf("the queue holds %d rows, want %d", waiting, want)
	}
	t.Logf("%d rows of %d files queued in %v", waiting, files, time.Since(began).Round(time.Millisecond))

	for _, want := range []struct {
		what   string
		kind   string
		id     string
		taken  int
		inFile int
	}{{"the comment", "comment", "", 1, 0}, {"the oldest file", "document", oldest, rowsOfAFile, 1}} {
		if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
			rowsRead := func() (read int) {
				t.Helper()
				if err := tx.QueryRow(ctx, `select coalesce(sum(seq_tup_read + idx_tup_fetch), 0) from pg_stat_xact_user_tables where relname = 'search_items_queue'`).Scan(&read); err != nil {
					t.Fatalf("read how many rows of the queue the connection has read: %v", err)
				}
				return read
			}
			before, began := rowsRead(), time.Now()
			batch, err := DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, true, SearchItemsAsk{Rows: SearchItemsQueueBatch, Files: 1})
			took := time.Since(began)
			if err != nil {
				return err
			}
			read := rowsRead() - before
			t.Logf("%s: a batch over %d waiting rows took %v and read %d rows", want.what, waiting, took.Round(time.Microsecond), read)
			if batch.Taken != want.taken || batch.files != want.inFile || batch.first.Kind != want.kind || want.id != "" && batch.first.ID != want.id || !batch.More {
				t.Errorf("%s: the batch took %+v, want %d rows of %s %s and more behind them", want.what, batch, want.taken, want.kind, want.id)
			}
			if read < batch.Taken || read > readsOfEachRow*waiting {
				t.Errorf("%s: the batch read %d rows of a queue of %d, want at most %d", want.what, read, waiting, readsOfEachRow*waiting)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", want.what, err)
		}
	}
}
