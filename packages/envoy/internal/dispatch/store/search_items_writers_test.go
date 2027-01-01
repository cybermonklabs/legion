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
	taken      int
	more, held bool
	err        error
}

// heldSearchItemsWriter is a writer of a process of its own whose batch the test holds before it sends a
// statement that holds the text before.
type heldSearchItemsWriter struct {
	store   *Store
	writer  *SearchItemsWriter
	before  string
	reached chan uint32
	release chan struct{}
	ended   chan searchItemsBatchEnd
}

func (h *heldSearchItemsWriter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, h.before) {
		h.reached <- conn.PgConn().PID()
		<-h.release
	}
	return ctx
}

func (*heldSearchItemsWriter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *heldSearchItemsWriter) batch(ctx context.Context) {
	taken, more, held, err := h.writer.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
	h.ended <- searchItemsBatchEnd{taken, more, held, err}
}

func (h *heldSearchItemsWriter) goOn(t *testing.T) searchItemsBatchEnd {
	t.Helper()
	close(h.release)
	return testwait.Receive(t, "the held batch", h.ended)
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
	held := &heldSearchItemsWriter{before: before, reached: make(chan uint32, 1), release: make(chan struct{}), ended: make(chan searchItemsBatchEnd, 1)}
	held.store = searchItemsProcess(t, database, 2, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, held)
	})
	held.writer = firstSearchItemsWriter(held.store)
	go held.batch(testwait.Context(t))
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
			newer := make(chan searchItemsBatchEnd, 1)
			go func() {
				taken, more, _, err := other.drainSizedBatch(ctx, versions.HeadForm, false, nil)
				newer <- searchItemsBatchEnd{taken: taken, more: more, err: err}
			}()
			if row.writers > 1 {
				if end := testwait.Receive(t, "the other process's batch", newer); end.err != nil || end.taken != 1 {
					t.Fatalf("beside a batch that holds the comment the other writer took %d rows (%v), want the other comment's", end.taken, end.err)
				}
				requireComments(t, "while the first batch runs search_items holds", commentsInTheSearchTable(t, database), "another", "version 4")
			} else {
				awaitAnyBlockedBy(t, database, pid)
			}
			if end := older.goOn(t); end.err != nil || end.taken != 1 {
				t.Fatalf("the held batch took %d rows (%v), want 1", end.taken, end.err)
			}
			if row.writers == 1 {
				if end := testwait.Receive(t, "the batch that waited for the lock", newer); end.err != nil || end.taken != 2 {
					t.Fatalf("the batch behind the lock took %d rows (%v), want 2", end.taken, end.err)
				}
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

func awaitAnyBlockedBy(t *testing.T, database *Store, holder uint32) {
	t.Helper()
	testwait.Until(t, "a session to queue behind the held batch", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, int32(holder)).Scan(&waiting); err != nil {
			t.Fatalf("read which sessions wait for backend %d: %v", holder, err)
		}
		return waiting, waiting > 0
	})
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
	if end := cut.goOn(t); end.err == nil {
		t.Fatal("control: the cut batch answered no error")
	}
	if queued := queuedSearchItems(t, database); len(queued) != 2 {
		t.Fatalf("after the cut the queue holds %q, want both rows of the comment", queued)
	}
	next := firstSearchItemsWriter(searchItemsProcess(t, database, 2, func(*pgxpool.Config) {}))
	if taken, _, _, err := next.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || taken != 2 {
		t.Fatalf("the next writer took %d rows (%v), want 2", taken, err)
	}
	requireComments(t, "after the next writer search_items holds", commentsInTheSearchTable(t, database), "version 2")
}

const beforeItsCommit = "commit"

func requireExactSearchWordCounts(t *testing.T, database *Store) {
	t.Helper()
	var wrong []string
	if err := database.Pool.QueryRow(testwait.Context(t), `
		with words as (
		  select s.project_key, w.word, count(*) as items
		    from search_items s cross join lateral unnest(tsvector_to_array(s.search)) w (word)
		   where s.project_key is not null group by 1, 2)
		select coalesce(array_agg(format('%s %s: %s kept, %s in search_items', coalesce(k.project_key, w.project_key), coalesce(k.word, w.word), k.items, w.items)), '{}')
		  from search_word_counts k full join words w on w.project_key = k.project_key and w.word = k.word
		 where k.items is distinct from w.items`).Scan(&wrong); err != nil {
		t.Fatalf("compare the search word counts with search_items: %v", err)
	}
	if len(wrong) > 0 {
		t.Errorf("%d search word counts are wrong: %q", len(wrong), wrong)
	}
}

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
			ended := make(chan searchItemsBatchEnd, 1)
			go func() {
				taken, more, _, err := second.drainSizedBatch(ctx, versions.HeadForm, false, nil)
				ended <- searchItemsBatchEnd{taken: taken, more: more, err: err}
			}()
			awaitAnyBlockedBy(t, database, pid)
			if end := first.goOn(t); end.err != nil || end.taken != 1 {
				t.Fatalf("the first batch took %d rows (%v), want 1", end.taken, end.err)
			}
			if end := testwait.Receive(t, "the second batch", ended); end.err != nil || end.taken != 1 {
				t.Fatalf("the second batch took %d rows (%v), want 1", end.taken, end.err)
			}
			if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
				t.Fatal(err)
			}
			requireComments(t, "after both batches search_items holds", commentsInTheSearchTable(t, database), "shared first", "shared second")
			requireExactSearchWordCounts(t, database)
		})
	}
}
