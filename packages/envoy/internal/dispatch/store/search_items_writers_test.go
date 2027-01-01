package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	held  bool
	err   error
}

// heldSearchItemsWriter is a writer of a process of its own whose batch the test holds before it sends a
// statement that holds the text before.
type heldSearchItemsWriter struct {
	before  string
	once    sync.Once
	reached chan uint32
	release chan struct{}
	ended   <-chan searchItemsBatchEnd
}

func (h *heldSearchItemsWriter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, h.before) {
		h.once.Do(func() {
			h.reached <- conn.PgConn().PID()
			<-h.release
		})
	}
	return ctx
}

func (*heldSearchItemsWriter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func startSearchItemsBatch(ctx context.Context, writer *SearchItemsWriter) <-chan searchItemsBatchEnd {
	return startSearchItemsBatchOf(ctx, writer, false)
}

func startSearchItemsBatchOf(ctx context.Context, writer *SearchItemsWriter, worker bool) <-chan searchItemsBatchEnd {
	ended := make(chan searchItemsBatchEnd, 1)
	go func() {
		taken, _, held, err := writer.drainSizedBatch(ctx, versions.HeadForm, worker, nil)
		ended <- searchItemsBatchEnd{taken, held, err}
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

func holdABatchBefore(t *testing.T, database *Store, before string, worker bool) (held *heldSearchItemsWriter, writers []*SearchItemsWriter, pid uint32) {
	t.Helper()
	held = &heldSearchItemsWriter{before: before, reached: make(chan uint32, 1), release: make(chan struct{})}
	process := searchItemsProcess(t, database, 2, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, held)
	})
	writers = process.NewSearchItemsWriters()
	for _, writer := range writers {
		writer.searchItemsQueueRows.Store(SearchItemsQueueBatch)
	}
	held.ended = startSearchItemsBatchOf(testwait.Context(t), writers[0], worker)
	return held, writers, testwait.Receive(t, "the held batch to reach "+before, held.reached)
}

func holdASearchItemsWriter(t *testing.T, database *Store, before string) (*heldSearchItemsWriter, uint32) {
	t.Helper()
	held, _, pid := holdABatchBefore(t, database, before, false)
	return held, pid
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
	if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(name order by name), '{}') from (select split_part(text, '|', 1) as name from search_items where kind = 'comment') comments`).Scan(&texts); err != nil {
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
// Negative control: without the lock of each item the second writer takes the comment too and waits for
// the queue row that the first one has deleted, and the other comment waits with it.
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
	word, release := holdUntil(t, database, `select from search_word_counts where project_key = 'SRCH' and word = 'zebra' for update`)
	writer := func() *SearchItemsWriter {
		return firstSearchItemsWriter(searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}))
	}
	mixed := startSearchItemsBatch(ctx, writer())
	holder := awaitASessionBlockedBy(t, database, word)
	addSearchItemsComments(t, database, "another mango")
	added := startSearchItemsBatch(ctx, writer())
	awaitASessionBlockedBy(t, database, holder)
	release()
	requireBatchOf(t, "the batch of a changed and a new comment", mixed, 2)
	requireBatchOf(t, "the batch of another new comment", added, 1)
	requireWordCountsHoldTheirRows(t, database, "both batches", "SRCH")
}

func aCommentOf(name string, bytes int) string {
	return name + "|" + strings.Repeat("word ", bytes/len("word "))
}

// Where more waits than one batch holds, the shortest texts go in a batch of their own, and the batch
// after it begins with the oldest waiting item, however long and whatever came meanwhile.
//
// Negative control: batches in the queue's order write the first long text before the short ones, and
// batches by length alone write the third short text before the long one.
func TestShortTextsAndTheOldestItemTakeTurns(t *testing.T) {
	t.Parallel()
	for _, writers := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d writers", writers), func(t *testing.T) {
			t.Parallel()
			database := searchItemsWithComments(t, aCommentOf("long 1", SearchItemsBatchBytes+1000), aCommentOf("long 2", SearchItemsBatchBytes+1000), "short 1", "short 2")
			writer := firstSearchItemsWriter(searchItemsProcess(t, database, writers, func(*pgxpool.Config) {}))
			found := []string{}
			for number, batch := range [][]string{{"short 1", "short 2"}, {"long 1"}, {"short 3"}, {"long 2"}, {"short 4", "short 5"}} {
				requireBatchOf(t, fmt.Sprintf("batch %d", number+1), startSearchItemsBatch(testwait.Context(t), writer), len(batch))
				found = append(found, batch...)
				requireComments(t, fmt.Sprintf("after batch %d search_items holds", number+1), commentsInTheSearchTable(t, database), found...)
				if number < 4 && number != 1 {
					addSearchItemsComments(t, database, fmt.Sprintf("short %d", 3+number))
				}
			}
		})
	}
}

// A batch takes as many items as its bytes hold.
//
// Negative control: a batch bounded by its rows alone takes all four comments.
func TestABatchOfSearchItemsEndsAtItsBytes(t *testing.T) {
	t.Parallel()
	each := SearchItemsBatchBytes * 2 / 5
	database := searchItemsWithComments(t, aCommentOf("1", each), aCommentOf("2", each), aCommentOf("3", each), aCommentOf("4", each))
	for range 2 {
		requireBatchOf(t, "a batch of comments that each fill two fifths of it", startSearchItemsBatch(testwait.Context(t), firstSearchItemsWriter(database)), 2)
	}
}

// While one writer of the worker's process writes a long text, another writes a comment that came after
// it, under the lease that the first one holds. No writer of another process runs beside them.
//
// Negative control: where each writer needs the lease for itself, the comment waits for the long text.
func TestACommentIsWrittenWhileAnotherWriterWritesALongText(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsWithComments(t, aCommentOf("the long one", SearchItemsBatchBytes+1000))
	long, writers, _ := holdABatchBefore(t, database, beforeItsWrite, true)
	addSearchItemsComments(t, database, "a comment")
	stranger := firstSearchItemsWriter(searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}))
	if end := testwait.Receive(t, "another process's batch", startSearchItemsBatchOf(ctx, stranger, true)); end.held || end.err != nil {
		t.Fatalf("another process's worker ran a batch beside this one's: %+v", end)
	}
	requireBatchOf(t, "the second writer's batch", startSearchItemsBatchOf(ctx, writers[1], true), 1)
	requireComments(t, "while the long text is written search_items holds", commentsInTheSearchTable(t, database), "a comment")
	requireBatchOf(t, "the long text's batch", long.goOn(), 1)
	requireComments(t, "at the end search_items holds", commentsInTheSearchTable(t, database), "a comment", "the long one")
}

// An item that a limit ended alone stays out of every writer's batches until the writer that met it
// tries it again, and is free for all of them from then on.
//
// Negative control: where the writers keep the item listed after that try, its next text waits for the
// writer that listed it.
func TestAnItemThatWasTriedAgainIsFreeForEveryWriter(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsTheLimitEnds(t, 0, "slow")
	writers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}).NewSearchItemsWriters()
	var alone *SearchItemEndedAloneError
	if end := testwait.Receive(t, "the batch that a limit ends", startSearchItemsBatch(ctx, writers[1])); !errors.As(end.err, &alone) {
		t.Fatalf("control: the batch ended with %v, want its item ended alone", end.err)
	}
	requireBatchOf(t, "another writer's batch beside the listed item", startSearchItemsBatch(ctx, writers[0]), 0)
	seedSearchItemsExec(t, database, "the limit's end", `drop trigger limit_ends_a_batch on search_items`)
	if _, err := writers[1].RetrySearchItem(ctx, versions.HeadForm, alone.Item); err != nil {
		t.Fatal(err)
	}
	rewriteSearchItemsComment(t, database, "slow", "slow again")
	requireBatchOf(t, "another writer's batch after the item was tried again", startSearchItemsBatch(ctx, writers[0]), 1)
	requireComments(t, "at the end search_items holds", commentsInTheSearchTable(t, database), "slow again")
}

func holdUntil(t *testing.T, database *Store, statement string, args ...any) (pid uint32, release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	t.Cleanup(release)
	if _, err := tx.Exec(testwait.Context(t), statement, args...); err != nil {
		t.Fatalf("hold %s: %v", statement, err)
	}
	if err := tx.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid, release
}

// The fill of the word lists shares the search items lock with the writers. It writes up to the first
// item that a writer holds, and goes on from there once the writer has committed.
//
// Negative control: without the locks of the items the fill's first batch writes all three.
func TestTheFillOfTheWordListsStopsBeforeAnItemThatAWriterHolds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsWithComments(t, aCommentOf("1", 40_000), aCommentOf("2", 40_000), aCommentOf("3", 40_000))
	drainSearchItems(t, database)
	seedSearchItemsExec(t, database, "items without word lists", `delete from search_items_bm25_terms`)
	seedSearchItemsExec(t, database, "a fill from the start", `update search_items_bm25_terms_fill set kind = '', id = '', done = false`)
	var second string
	if err := database.Pool.QueryRow(ctx, `select id from search_items where kind = 'comment' order by id offset 1 limit 1`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	_, release := holdUntil(t, database, `select pg_advisory_xact_lock(hashtext('dispatch-search-item'), hashtext($1))`, "comment "+second)
	process := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	for number, want := range []int64{1, 0} {
		batch, err := process.fillBM25CountsBatch(ctx, BM25CountsFillBatch)
		if err != nil || batch.written != want || !batch.blocked || batch.finished {
			t.Fatalf("batch %d of the fill beside the held item: %+v, %v; want %d written and a stop", number+1, batch, err, want)
		}
	}
	release()
	if written, err := process.FillBM25CountsWhen(ctx, nil); err != nil || written != 2 {
		t.Fatalf("the fill after the writer's commit wrote %d items (%v), want the other 2", written, err)
	}
}

// A recount needs the search items lock alone. It asks for a moment and lets the writers go on, and it
// runs once they leave a gap. The walk of the word counts takes the lock the same way.
//
// Negative control: a recount that waits for the lock without a bound holds up every batch that starts
// behind it until the running ones end, here for good.
func TestARecountLetsTheWritersGoOnUntilTheyLeaveAGap(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsWithComments(t, "a comment")
	process := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	pid, release := holdUntil(t, database, `select pg_advisory_xact_lock_shared(hashtext('dispatch-search-items'), 0)`)
	recounted := make(chan error, 1)
	go func() { recounted <- process.RecountSearchWordCounts(ctx, "SRCH") }()
	awaitASessionBlockedBy(t, database, pid)
	requireBatchOf(t, "a batch that starts behind the waiting recount", startSearchItemsBatch(ctx, firstSearchItemsWriter(process)), 1)
	release()
	if err := testwait.Receive(t, "the recount", recounted); err != nil {
		t.Fatal(err)
	}
	if listed := listedWordCountProjects(t, database); !slices.Equal(listed, []string{"SRCH"}) {
		t.Fatalf("after the recount the projects listed for the walk are %q, want SRCH", listed)
	}
}
