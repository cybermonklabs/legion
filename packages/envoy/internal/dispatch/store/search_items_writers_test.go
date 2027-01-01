package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

type searchItemsBatchEnd struct {
	taken int
	more  bool
	err   error
}

// heldSearchItemsWriter is a writer of a process of its own whose batch the test holds before it sends a
// statement that holds the text before.
type heldSearchItemsWriter struct {
	before  string
	reached chan uint32
	release chan struct{}
	ended   <-chan searchItemsBatchEnd
}

func (h *heldSearchItemsWriter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, h.before) {
		h.reached <- conn.PgConn().PID()
		<-h.release
	}
	return ctx
}

func (*heldSearchItemsWriter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func startSearchItemsBatch(ctx context.Context, writer *SearchItemsWriter) <-chan searchItemsBatchEnd {
	ended := make(chan searchItemsBatchEnd, 1)
	go func() {
		taken, more, _, err := writer.drainSizedBatch(ctx, versions.HeadForm, false, nil)
		ended <- searchItemsBatchEnd{taken, more, err}
	}()
	return ended
}

func requireBatchOf(t *testing.T, what string, ended <-chan searchItemsBatchEnd, want int) {
	t.Helper()
	if end := testwait.Receive(t, what, ended); end.err != nil || end.taken != want {
		t.Fatalf("%s took %d queue rows (%v), want %d", what, end.taken, end.err, want)
	}
}

func (h *heldSearchItemsWriter) goOn() <-chan searchItemsBatchEnd {
	close(h.release)
	return h.ended
}

func searchItemsProcess(t *testing.T, database *Store, writers int, configure func(*pgxpool.Config)) *Store {
	t.Helper()
	process := storeWithPool(t, database.Pool.Config().ConnString(), configure)
	process.FileSearch, process.SearchItemsWriters = FileSearchAll, writers
	return process
}

func firstSearchItemsWriter(s *Store) *SearchItemsWriter {
	writer := s.NewSearchItemsWriters()[0]
	writer.searchItemsQueueRows.Store(SearchItemsQueueBatch)
	return writer
}

func holdASearchItemsWriter(t *testing.T, database *Store, before string) (*heldSearchItemsWriter, uint32) {
	t.Helper()
	held := &heldSearchItemsWriter{before: before, reached: make(chan uint32, 1), release: make(chan struct{})}
	process := searchItemsProcess(t, database, 2, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, held)
	})
	held.ended = startSearchItemsBatch(testwait.Context(t), firstSearchItemsWriter(process))
	return held, testwait.Receive(t, "the held batch to reach "+before, held.reached)
}

func searchItemsWithComments(t *testing.T, comments ...string) *Store {
	t.Helper()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedSearchItemsProject(t, database)
	seedSearchItemsIssue(t, database, 1, "The comments' issue")
	drainSearchItems(t, database)
	addSearchItemsComments(t, database, comments...)
	return database
}

func addSearchItemsComments(t *testing.T, database *Store, comments ...string) {
	t.Helper()
	for _, body := range comments {
		seedSearchItemsExec(t, database, "a comment", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2)`, searchItemsAlice, body)
	}
}

func rewriteSearchItemsComment(t *testing.T, database *Store, from, to string) {
	t.Helper()
	seedSearchItemsExec(t, database, "the comment's next text", `update comments set body = $2, edited_at = now() where body = $1`, from, to)
}

func commentsInTheSearchTable(t *testing.T, database *Store) (texts []string) {
	t.Helper()
	if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(text order by text), '{}') from search_items where kind = 'comment'`).Scan(&texts); err != nil {
		t.Fatalf("read the comments of search_items: %v", err)
	}
	return texts
}

func requireComments(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: %q, want %q", when, got, want)
	}
}

const beforeItsWrite = "insert into search_items ("

// A writer reads an item's text, and then a newer text is saved and another process's writer runs before
// the first one writes. The newer text stands at the end, and the other writer writes every other item
// meanwhile. The same holds beside the worker of a release that takes the search items lock alone.
//
// Negative control: without the lock of each item, the second writer writes the newer text and the first
// then writes the older one over it.
func TestAnOlderTextNeverLandsOverANewerOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		writers int
	}{{"beside another process's writer", 2}, {"beside a worker that takes the lock alone", 1}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := searchItemsWithComments(t, "version 4")
			drainSearchItems(t, database)
			rewriteSearchItemsComment(t, database, "version 4", "version 5")
			older, pid := holdASearchItemsWriter(t, database, beforeItsWrite)
			rewriteSearchItemsComment(t, database, "version 5", "version 6")
			addSearchItemsComments(t, database, "another")
			other := firstSearchItemsWriter(searchItemsProcess(t, database, row.writers, func(*pgxpool.Config) {}))
			newer := startSearchItemsBatch(ctx, other)
			if row.writers > 1 {
				requireBatchOf(t, "the other process's batch, beside one that holds the comment,", newer, 1)
				requireComments(t, "while the first batch runs search_items holds", commentsInTheSearchTable(t, database), "another", "version 4")
			} else {
				awaitASessionBlockedBy(t, database, pid)
			}
			requireBatchOf(t, "the held batch", older.goOn(), 1)
			if row.writers == 1 {
				requireBatchOf(t, "the batch that waited for the lock", newer, 2)
			}
			for range 2 {
				if _, _, _, err := other.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
					t.Fatal(err)
				}
			}
			requireComments(t, "at the end search_items holds", commentsInTheSearchTable(t, database), "another", "version 6")
		})
	}
}

func awaitASessionBlockedBy(t *testing.T, database *Store, holder uint32) (waiting uint32) {
	t.Helper()
	testwait.Until(t, "a session to wait for the one that holds the lock", func() (uint32, bool) {
		if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(max(pid), 0) from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, int32(holder)).Scan(&waiting); err != nil {
			t.Fatalf("read which session waits for backend %d: %v", holder, err)
		}
		return waiting, waiting > 0
	})
	return waiting
}

// A writer whose session ends between its read and its write leaves the item in the queue, and the next
// writer writes the newest text.
//
// Negative control: a batch that commits the removal of its queue rows before it writes loses the item.
func TestAWriterCutOffBeforeItsWriteLeavesTheItemToTheNext(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsWithComments(t, "version 1")
	cut, pid := holdASearchItemsWriter(t, database, beforeItsWrite)
	rewriteSearchItemsComment(t, database, "version 1", "version 2")
	seedSearchItemsExec(t, database, "the end of the writer's session", `select pg_terminate_backend($1)`, int32(pid))
	if end := testwait.Receive(t, "the cut batch", cut.goOn()); end.err == nil {
		t.Fatal("control: the cut batch answered no error")
	}
	if queued := queuedSearchItems(t, database); len(queued) != 2 {
		t.Fatalf("after the cut the queue holds %q, want both rows of the comment", queued)
	}
	next := firstSearchItemsWriter(searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}))
	requireBatchOf(t, "the next writer's batch", startSearchItemsBatch(ctx, next), 2)
	requireComments(t, "after the next writer search_items holds", commentsInTheSearchTable(t, database), "version 2")
}

const beforeItsCommit = "commit"

// Two writers count the words of one project at one time. The first stands before its commit, its counts
// written, while the second writes its own item.
//
// Negative control: without the lock of the project's counts the second writer's batch ends with a
// duplicate key where both bring a project's first item, and where the first lists the project for a
// recount the second counts its item into a list that the walk counts again.
func TestTwoWritersCountTheWordsOfOneProjectExactly(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		seed func(*testing.T, *Store)
	}{
		{"the first two items of a project", func(t *testing.T, database *Store) {
			seedSearchItemsExec(t, database, "a project without items", `delete from search_items`)
			seedSearchItemsExec(t, database, "a project without counts", `delete from search_word_projects`)
			addSearchItemsComments(t, database, "shared first")
		}},
		{"a project that the first writer lists for a recount", func(t *testing.T, database *Store) {
			addSearchItemsComments(t, database, "shared before")
			drainSearchItems(t, database)
			seedSearchItemsExec(t, database, "a count that is missing", `delete from search_word_counts where word = 'befor'`)
			rewriteSearchItemsComment(t, database, "shared before", "shared first")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := searchItemsWithComments(t)
			if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
				t.Fatal(err)
			}
			row.seed(t, database)
			first, pid := holdASearchItemsWriter(t, database, beforeItsCommit)
			addSearchItemsComments(t, database, "shared second")
			second := firstSearchItemsWriter(searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}))
			ended := startSearchItemsBatch(ctx, second)
			awaitASessionBlockedBy(t, database, pid)
			requireBatchOf(t, "the first batch", first.goOn(), 1)
			requireBatchOf(t, "the second batch", ended, 1)
			if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
				t.Fatal(err)
			}
			requireComments(t, "after both batches search_items holds", commentsInTheSearchTable(t, database), "shared first", "shared second")
			requireWordCountsHoldTheirRows(t, database, "after both batches", "SRCH")
		})
	}
}

// PostgreSQL counts the words of one batch's changed items first and those of its new items after them.
// The first writer has counted one word of its changed comment when the second writer counts a new
// comment with that word.
//
// Negative control: without the lock of the project's counts the second writer holds the project's row
// and waits for the word, the first then waits for the row, and PostgreSQL ends one batch for a deadlock.
func TestTwoWritersOfOneProjectNeverWaitForEachOther(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsWithComments(t, "mango zebra", "changed")
	drainSearchItems(t, database)
	if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatal(err)
	}
	rewriteSearchItemsComment(t, database, "changed", "changed mango zebra")
	addSearchItemsComments(t, database, "new beside the changed")
	word, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = word.Rollback(context.Background()) })
	if tag, err := word.Exec(ctx, `select from search_word_counts where project_key = 'SRCH' and word = 'zebra' for update`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the count of the word zebra: %v, %v", tag, err)
	}
	writer := func() *SearchItemsWriter {
		return firstSearchItemsWriter(searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}))
	}
	mixed := startSearchItemsBatch(ctx, writer())
	holder := awaitASessionBlockedBy(t, database, word.Conn().PgConn().PID())
	addSearchItemsComments(t, database, "another mango")
	added := startSearchItemsBatch(ctx, writer())
	awaitASessionBlockedBy(t, database, holder)
	if err := word.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireBatchOf(t, "the batch of a changed and a new comment", mixed, 2)
	requireBatchOf(t, "the batch of another new comment", added, 1)
	requireWordCountsHoldTheirRows(t, database, "both batches", "SRCH")
}
