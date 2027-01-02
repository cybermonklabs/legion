package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	beforeItsWrite  = "insert into search_items ("
	beforeItsCommit = "commit"
)

type searchItemsBatchEnd struct {
	taken int
	held  bool
	err   error
}

type heldSearchItemsWriter struct {
	before  string
	held    atomic.Bool
	reached chan uint32
	release chan struct{}
	ended   <-chan searchItemsBatchEnd
}

func (h *heldSearchItemsWriter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.TrimSpace(data.SQL), h.before) && h.held.CompareAndSwap(false, true) {
		h.reached <- conn.PgConn().PID()
		<-h.release
	}
	return ctx
}

func (*heldSearchItemsWriter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *heldSearchItemsWriter) goOn() <-chan searchItemsBatchEnd {
	close(h.release)
	return h.ended
}

func searchItemsProcess(t *testing.T, database *Store, count int, configure func(*pgxpool.Config)) (*Store, []*SearchItemsWriter) {
	t.Helper()
	process := storeWithPool(t, database.Pool.Config().ConnString(), configure)
	process.FileSearch, process.SearchItemsWriters = FileSearchAll, count
	writers := process.NewSearchItemsWriters(duty.Backoff{First: time.Minute, Max: time.Minute})
	for _, writer := range writers {
		writer.rows = SearchItemsQueueBatch
	}
	return process, writers
}

func startSearchItemsBatch(ctx context.Context, writer *SearchItemsWriter) <-chan searchItemsBatchEnd {
	ended := make(chan searchItemsBatchEnd, 1)
	go func() {
		taken, _, held, err := writer.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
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

func holdASearchItemsBatch(t *testing.T, database *Store, before string) (held *heldSearchItemsWriter, process *Store, writers []*SearchItemsWriter, pid uint32) {
	t.Helper()
	held = &heldSearchItemsWriter{before: before, reached: make(chan uint32, 1), release: make(chan struct{})}
	process, writers = searchItemsProcess(t, database, 4, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, held)
	})
	held.ended = startSearchItemsBatch(testwait.Context(t), writers[0])
	return held, process, writers, testwait.Receive(t, "the held batch to reach "+before, held.reached)
}

func searchItemsWithComments(t *testing.T, comments ...string) *Store {
	t.Helper()
	database := openTestStore(t)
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

func requireCommentsInTheSearchTable(t *testing.T, database *Store, when string, want ...string) {
	t.Helper()
	var got []string
	if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(name order by name), '{}') from (select split_part(text, '|', 1) as name from search_items where kind = 'comment') comments`).Scan(&got); err != nil {
		t.Fatalf("read the comments of search_items: %v", err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s search_items holds %q, want %q", when, got, want)
	}
}

func sessionBlockedBy(t *testing.T, database *Store, holder uint32) bool {
	t.Helper()
	var blocked bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`, int32(holder)).Scan(&blocked); err != nil {
		t.Fatalf("read whether a session waits for backend %d: %v", holder, err)
	}
	return blocked
}

// A writer reads an item's text, and then a newer text is saved and another process runs before the
// first one writes. The newer text stands at the end. A process with several writers writes every other
// item meanwhile, and a worker with one writer waits for the first.
//
// Negative control: without the lock of each item the second process takes the comment too and waits for
// the queue row that the first one has deleted, and the other comment waits with it.
func TestAnOlderTextNeverLandsOverANewerOne(t *testing.T) {
	t.Parallel()
	for _, several := range []bool{true, false} {
		t.Run(map[bool]string{true: "beside another process's writers", false: "beside a process with one writer"}[several], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := searchItemsWithComments(t, "version 4")
			drainSearchItems(t, database)
			rewriteSearchItemsComment(t, database, "version 4", "version 5")
			older, _, _, pid := holdASearchItemsBatch(t, database, beforeItsWrite)
			rewriteSearchItemsComment(t, database, "version 5", "version 6")
			addSearchItemsComments(t, database, "another")
			other, writers := searchItemsProcess(t, database, map[bool]int{true: 4, false: 1}[several], func(*pgxpool.Config) {})
			drained := make(chan error, 1)
			if several {
				batch, _, _, err := writers[0].choiceWithoutTheLease(ctx, t)
				if err != nil || !slices.Equal(batch, []string{"another"}) {
					t.Fatalf("beside the batch that holds the comment the other process chose %q (%v), want the other comment alone", batch, err)
				}
				requireBatchOf(t, "the held batch", older.goOn(), 1)
			} else {
				go func() {
					_, err := other.DrainSearchItemsQueue(ctx, versions.HeadForm)
					drained <- err
				}()
				testwait.Until(t, "the process with one writer to wait for the held batch", func() (bool, bool) {
					blocked := sessionBlockedBy(t, database, pid)
					return blocked, blocked
				})
				requireBatchOf(t, "the held batch", older.goOn(), 1)
				if err := testwait.Receive(t, "the drain of the process with one writer", drained); err != nil {
					t.Fatal(err)
				}
			}
			drainSearchItems(t, database)
			requireCommentsInTheSearchTable(t, database, "at the end", "another", "version 6")
		})
	}
}

// choiceWithoutTheLease answers the texts of the comments that a batch of w would take now, as where the
// lease is free: a batch of another process can outlive the one that took the lease.
func (w *SearchItemsWriter) choiceWithoutTheLease(ctx context.Context, t *testing.T) (texts []string, ids []int64, crowd bool, err error) {
	t.Helper()
	tx, err := w.store.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := shareSearchItems(ctx, tx); err != nil {
		return nil, nil, false, err
	}
	chosen, err := w.choose(ctx, tx, versions.HeadForm, true)
	if err != nil {
		return nil, nil, false, err
	}
	for _, item := range chosen.items {
		var text string
		if err := w.store.Pool.QueryRow(ctx, `select split_part(body, '|', 1) from comments where id = $1::uuid`, item.ID).Scan(&text); err != nil {
			return nil, nil, false, err
		}
		texts = append(texts, text)
	}
	slices.Sort(texts)
	w.group.release(false, chosen.items)
	return texts, chosen.ids, chosen.crowd, nil
}

// Several writers, the walk of the word counts, a recount and the pass of the totals run on one project
// whose comments come, change and go. At the end the totals with the open rows are a fresh count of the
// project's items, and no pass found a count that would fall below zero, which a pass notes as a relist.
//
// Negative control: a walk that shares the search items lock passes the rows of the batch that has not
// committed yet, whose triggers had left them to the walk, so nothing ever counts them.
func TestSeveralWritersAndAWalkCountOneProjectExactly(t *testing.T) {
	t.Parallel()
	requireExactCounts := func(t *testing.T, database *Store) {
		t.Helper()
		drainSearchItems(t, database)
		if _, err := database.FillSearchWordCounts(testwait.Context(t), map[string]int{}); err != nil {
			t.Fatal(err)
		}
		requireWordCountsHoldTheirRows(t, database, "the writers and the walk", "SRCH")
		applyWordCountChanges(t, database)
		requireWordCountTotalsEqualTheirRows(t, database, "the last pass", "SRCH")
		var relists int
		if err := database.Pool.QueryRow(testwait.Context(t), `select relists from search_word_projects where project_key = 'SRCH'`).Scan(&relists); err != nil || relists != 0 {
			t.Errorf("a pass found a count that would fall below zero %d times (%v), want never", relists, err)
		}
	}

	t.Run("the walk begins before a batch commits", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := searchItemsWithComments(t, "shared stays", "shared changes", "shared goes")
		drainSearchItems(t, database)
		recountWordCounts(t, database, "SRCH")
		addSearchItemsComments(t, database, "shared new")
		rewriteSearchItemsComment(t, database, "shared changes", "shared changed")
		seedSearchItemsExec(t, database, "a comment that goes", `delete from comments where body = 'shared goes'`)
		held, process, writers, pid := holdASearchItemsBatch(t, database, beforeItsCommit)
		addSearchItemsComments(t, database, "shared beside")
		requireBatchOf(t, "another writer's batch beside the held one", startSearchItemsBatch(ctx, writers[1]), 1)
		walked := make(chan error, 1)
		go func() {
			_, err := process.FillSearchWordCounts(ctx, map[string]int{})
			walked <- err
		}()
		testwait.Until(t, "the walk to wait for the held batch or to end", func() (bool, bool) {
			met := len(walked) > 0 || sessionBlockedBy(t, database, pid)
			return met, met
		})
		requireBatchOf(t, "the held batch", held.goOn(), 3)
		if err := testwait.Receive(t, "the walk", walked); err != nil {
			t.Fatal(err)
		}
		requireExactCounts(t, database)
	})

	t.Run("all of them at once", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := searchItemsWithComments(t)
		process, writers := searchItemsProcess(t, database, 4, func(*pgxpool.Config) {})
		running, stop := context.WithCancel(ctx)
		defer stop()
		var all sync.WaitGroup
		repeat := func(what string, run func() error) {
			all.Go(func() {
				for running.Err() == nil {
					if err := run(); err != nil {
						t.Errorf("%s: %v", what, err)
						return
					}
				}
			})
		}
		for number, writer := range writers {
			repeat(fmt.Sprintf("writer %d", number+1), func() error {
				_, _, _, err := writer.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
				return err
			})
		}
		repeat("the pass of the totals", func() error { return process.ApplySearchWordChanges(ctx) })
		repeat("the recount and its walk", func() error {
			if err := process.RecountSearchWordCounts(ctx, "SRCH"); err != nil {
				return err
			}
			_, err := process.FillSearchWordCounts(ctx, map[string]int{})
			return err
		})
		for round := range 100 {
			seedSearchItemsExec(t, database, "new comments", `insert into comments (issue_key, author, body)
				select 'SRCH-1', $1, format('shared round%s number%s', $2::int, n) from generate_series(1, 8) n`, searchItemsAlice, round)
			seedSearchItemsExec(t, database, "changed comments", `update comments set body = body || ' changed' || $1::int, edited_at = now()
				where id in (select id from comments order by md5(id::text || $1::int) limit 4)`, round)
			// A batch holds a key-share lock on each comment it writes until it commits, in an order of its
			// own. A statement that deletes several comments can deadlock with it; one that deletes one cannot.
			for range 3 {
				seedSearchItemsExec(t, database, "a deleted comment", `delete from comments where id = (select id from comments order by md5($1::int || id::text) limit 1)`, round)
			}
		}
		testwait.Until(t, "the writers to empty the queue", func() (bool, bool) {
			queued, err := database.SearchItemsQueued(ctx)
			return !queued, err == nil && !queued
		})
		stop()
		testwait.Returns(t, "the writers, the walk and the pass to end", all.Wait)
		requireExactCounts(t, database)
	})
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
	database := searchItemsWithComments(t, aCommentOf("long 1", SearchItemsBatchBytes+1000), aCommentOf("long 2", SearchItemsBatchBytes+1000), "short 1", "short 2")
	_, writers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	found := []string{}
	for number, batch := range [][]string{{"short 1", "short 2"}, {"long 1"}, {"short 3"}, {"long 2"}, {"short 5", "short 6"}} {
		requireBatchOf(t, fmt.Sprintf("batch %d", number+1), startSearchItemsBatch(testwait.Context(t), writers[number%2]), len(batch))
		found = append(found, batch...)
		requireCommentsInTheSearchTable(t, database, fmt.Sprintf("after batch %d", number+1), found...)
		if number < 4 && number != 1 {
			addSearchItemsComments(t, database, fmt.Sprintf("short %d", 3+number))
		}
	}
}

// A batch takes as many items as its bytes hold.
//
// Negative control: a batch bounded by its rows alone takes all four comments.
func TestABatchOfSearchItemsEndsAtItsBytes(t *testing.T) {
	t.Parallel()
	each := SearchItemsBatchBytes * 2 / 5
	database := searchItemsWithComments(t, aCommentOf("1", each), aCommentOf("2", each), aCommentOf("3", each), aCommentOf("4", each))
	_, writers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	for range 2 {
		requireBatchOf(t, "a batch of comments that each fill two fifths of it", startSearchItemsBatch(testwait.Context(t), writers[0]), 2)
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
	long, _, writers, _ := holdASearchItemsBatch(t, database, beforeItsWrite)
	addSearchItemsComments(t, database, "a comment")
	_, strangers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	if end := testwait.Receive(t, "another process's batch", startSearchItemsBatch(ctx, strangers[0])); end.held || end.err != nil {
		t.Fatalf("another process's worker ran a batch beside this one's: %+v", end)
	}
	requireBatchOf(t, "the second writer's batch", startSearchItemsBatch(ctx, writers[1]), 1)
	requireCommentsInTheSearchTable(t, database, "while the long text is written", "a comment")
	requireBatchOf(t, "the long text's batch", long.goOn(), 1)
	requireCommentsInTheSearchTable(t, database, "at the end", "a comment", "the long one")
}

// An item that a limit of the server ends alone waits by itself: every writer goes on with the others,
// and none takes it before its wait is over.
//
// Negative control: where the group forgets the item, the next writer takes it again at once.
func TestAnItemThatALimitEndsAloneHoldsUpNoWriter(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsTheLimitEnds(t, 0, "slow", "quick")
	process, writers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	now := clocktest.New(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	process.locking.Clock = now
	writers[0].rows = 1
	requireBatchOf(t, "the batch that a limit ends", startSearchItemsBatch(ctx, writers[0]), 0)
	if at, want := writers[1].RetryAt(), now.Now().Add(time.Minute); !at.Equal(want) {
		t.Fatalf("the item that a limit ended may be tried again at %s, want %s", at, want)
	}
	requireBatchOf(t, "another writer's batch", startSearchItemsBatch(ctx, writers[1]), 1)
	requireBatchOf(t, "a batch while the item waits", startSearchItemsBatch(ctx, writers[1]), 0)
	seedSearchItemsExec(t, database, "the limit's end", `drop trigger limit_ends_a_batch on search_items`)
	now.Advance(time.Minute)
	requireBatchOf(t, "a batch after the item's wait", startSearchItemsBatch(ctx, writers[1]), 1)
	requireCommentsInTheSearchTable(t, database, "at the end", "quick", "slow")
	if at := writers[0].RetryAt(); !at.IsZero() {
		t.Errorf("after the item is written one may be tried again at %s, want none", at)
	}
}

// A batch that finds an item that a writer of another process holds looks for it again: it answers more
// where it wrote others, and then as where that process holds the lease, so its loop passes again after
// searchItemsWorkerRetry. Nothing tells it that the other process ended and left the item.
//
// Negative control: a batch that answers as over an empty queue leaves the item until the next write.
func TestAnItemThatAnotherProcessHoldsIsLookedForAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsWithComments(t, "held", "free")
	_, writers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(context.Background()) }()
	item := SearchItemKey{Kind: "comment"}
	if err := other.QueryRow(ctx, `select id::text from comments where body = 'held'`).Scan(&item.ID); err != nil {
		t.Fatal(err)
	}
	if locked, err := lockEachSearchItem(ctx, other, map[SearchItemKey][]int64{item: nil}); err != nil || len(locked) != 1 {
		t.Fatalf("the other process locked %v (%v), want the comment", locked, err)
	}
	type answer struct {
		taken      int
		more, held bool
	}
	for _, want := range []answer{{1, true, true}, {}} {
		var got answer
		got.taken, got.more, got.held, err = writers[0].TryDrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil || got != want {
			t.Fatalf("a batch beside the held comment answered %+v (%v), want %+v", got, err, want)
		}
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireBatchOf(t, "the batch after the other process ended", startSearchItemsBatch(ctx, writers[0]), 1)
	requireCommentsInTheSearchTable(t, database, "at the end", "free", "held")
}

// An item that a limit of the server ended alone is waited for no longer once the queue is empty, as
// where another process wrote it.
//
// Negative control: where the group keeps it, the first writer reads the empty queue each second.
func TestNoItemIsWaitedForOverAnEmptyQueue(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsTheLimitEnds(t, 0, "slow")
	_, writers := searchItemsProcess(t, database, 2, func(*pgxpool.Config) {})
	requireBatchOf(t, "the batch that a limit ends", startSearchItemsBatch(ctx, writers[0]), 0)
	if writers[1].RetryAt().IsZero() {
		t.Fatal("no item waits after a limit ended its write")
	}
	seedSearchItemsExec(t, database, "the limit's end", `drop trigger limit_ends_a_batch on search_items`)
	drainSearchItems(t, database)
	if queued, err := writers[0].SearchItemsQueued(ctx); err != nil || queued {
		t.Fatalf("the queue holds a row (%v, %v) after another process wrote the item", queued, err)
	}
	if at := writers[1].RetryAt(); !at.IsZero() {
		t.Errorf("over an empty queue an item may be tried again at %s, want none", at)
	}
}
