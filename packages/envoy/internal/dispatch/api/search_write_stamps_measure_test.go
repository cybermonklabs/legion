//go:build measure

package api

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
)

// The commit stamps of migration 20261224201702: the deferred constraint trigger that, at the commit
// of a transaction that queued rows of search_items_queue, raises one NOTICE per row to a session
// that sets keptCountsStampSetting on; the line the process logs once a searchable write's Commit
// returns; and the line the worker logs once the batch that took a write has committed. Each line
// carries the write's kind and id and a committed_at, and the worker's line the read_at of its batch,
// the moment before the batch read its first item's text.
const (
	keptCountsStampMigration = "20261224201702"
	keptCountsStampTrigger   = "search_items_queue_stamp"
	keptCountsStampSetting   = "dispatch.search_write_stamps"
	keptCountsCommittedLine  = "dispatch: committed a searchable write"
	keptCountsTakenLine      = "dispatch: the keyword index took a write"
)

// keptCountsStampOrder is whether the trigger is on in each block of the stamps' cost measurement:
// ABBA twice, so that a drift over the run, linear or not too far from it, falls on both arms alike,
// and each adjacent pair of blocks (0 and 1, 2 and 3, ...) holds one block of each arm.
var keptCountsStampOrder = []bool{true, false, false, true, true, false, false, true}

// keptCountsStampBlock is how long the load writes in each block; the smoke switch shortens it
// (keptCountsSmoke).
var keptCountsStampBlock = 5 * time.Minute

// keptCountsStampWait bounds how long a reading of a create's commit waits for the process's line of
// it, which the process writes once the create's Commit has returned, before or just after its answer.
const keptCountsStampWait = 5 * time.Second

// keptCountsStamp is one line of a stamp: its item, its committed_at, its read_at (zero on a line that
// carries none), and when it was logged.
type keptCountsStamp struct {
	key       store.SearchItemKey
	committed time.Time
	readAt    time.Time
	logged    time.Time
}

// keptCountsStampBook keeps the stamps' lines, each once: a line handled on two paths (the server's
// logger and the default one) is kept the first time.
type keptCountsStampBook struct {
	mu         sync.Mutex
	seen       map[string]bool
	committed  map[store.SearchItemKey][]keptCountsStamp
	taken      map[store.SearchItemKey][]keptCountsStamp
	lines      map[string][]time.Time
	unreadable int
}

// installKeptCountsStamps makes the default logger keep the stamps' lines in a book, handing every
// record on to the handler it had, and puts that handler back when t ends. Each server the test
// builds after it logs through it, whether its lines go to its own logger (keptCountsAccessLog, whose
// next is the default handler then) or to the default.
func installKeptCountsStamps(t *testing.T) *keptCountsStampBook {
	t.Helper()
	book := &keptCountsStampBook{seen: map[string]bool{}, committed: map[store.SearchItemKey][]keptCountsStamp{},
		taken: map[store.SearchItemKey][]keptCountsStamp{}, lines: map[string][]time.Time{}}
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(&keptCountsStampLog{next: previous.Handler(), book: book}))
	// SetDefault points package log at the new handler, and slog's own default handler, which the
	// new one hands records on to, writes through package log: package log keeps its writer, or
	// that handler would hand each record back and wait on the lock it already holds.
	log.SetOutput(writer)
	log.SetFlags(flags)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return book
}

// keptCountsStampLog is the handler installKeptCountsStamps installs. It admits every record, so a
// stamp's line reaches the book at whatever level it is written.
type keptCountsStampLog struct {
	next  slog.Handler
	book  *keptCountsStampBook
	attrs []slog.Attr
}

func (h *keptCountsStampLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *keptCountsStampLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == keptCountsCommittedLine || record.Message == keptCountsTakenLine {
		stamp := keptCountsStamp{logged: record.Time}
		read := false
		take := func(attr slog.Attr) bool {
			switch attr.Key {
			case "kind":
				stamp.key.Kind = attr.Value.Resolve().String()
			case "id":
				stamp.key.ID = attr.Value.Resolve().String()
			case "committed_at":
				stamp.committed, read = keptCountsStampTime(attr.Value)
			case "read_at":
				stamp.readAt, _ = keptCountsStampTime(attr.Value)
			}
			return true
		}
		for _, attr := range h.attrs {
			take(attr)
		}
		record.Attrs(take)
		h.book.keep(record.Message, stamp, read)
	}
	if !h.next.Enabled(ctx, record.Level) {
		return nil
	}
	return h.next.Handle(ctx, record)
}

func (h *keptCountsStampLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &keptCountsStampLog{next: h.next.WithAttrs(attrs), book: h.book, attrs: append(slices.Clip(h.attrs), attrs...)}
}

func (h *keptCountsStampLog) WithGroup(name string) slog.Handler {
	return &keptCountsStampLog{next: h.next.WithGroup(name), book: h.book, attrs: h.attrs}
}

// keptCountsStampTime reads a committed_at written as a time, or as RFC 3339 text.
func keptCountsStampTime(value slog.Value) (time.Time, bool) {
	value = value.Resolve()
	switch value.Kind() {
	case slog.KindTime:
		return value.Time(), true
	case slog.KindString:
		at, err := time.Parse(time.RFC3339Nano, value.String())
		return at, err == nil
	case slog.KindAny:
		at, ok := value.Any().(time.Time)
		return at, ok
	}
	return time.Time{}, false
}

// keep files one line, once.
func (b *keptCountsStampBook) keep(message string, stamp keptCountsStamp, read bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !read || stamp.key.Kind == "" || stamp.key.ID == "" {
		b.unreadable++
		return
	}
	id := message + "\x00" + stamp.key.Kind + "\x00" + stamp.key.ID + "\x00" + stamp.committed.Format(time.RFC3339Nano) + "\x00" + stamp.readAt.Format(time.RFC3339Nano)
	if b.seen[id] {
		return
	}
	b.seen[id] = true
	b.lines[message] = append(b.lines[message], stamp.logged)
	if message == keptCountsCommittedLine {
		b.committed[stamp.key] = append(b.committed[stamp.key], stamp)
	} else {
		b.taken[stamp.key] = append(b.taken[stamp.key], stamp)
	}
}

// lagOf answers a write's two ends: its commit, the earliest committed_at of the process's lines of
// its item (any of them for a new item, every line of which is its write's or later; at or after
// the write was sent for a document version); and the worker's taking of it, the earliest of the
// worker's lines of its item whose batch read its text after that commit (read_at), and where there is
// none, the latest at or after that commit, so that a lag is never read too short, read at its committed_at, or at the time it was logged
// where its committed_at is the write's own. Either is zero where no line came.
func (b *keptCountsStampBook) lagOf(key store.SearchItemKey, started time.Time, fresh bool) (committed, taken time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, stamp := range b.committed[key] {
		if (fresh || !stamp.committed.Before(started)) && (committed.IsZero() || stamp.committed.Before(committed)) {
			committed = stamp.committed
		}
	}
	if committed.IsZero() {
		return committed, taken
	}
	var later time.Time
	for _, stamp := range b.taken[key] {
		at := stamp.committed
		if at.Equal(committed) {
			at = stamp.logged
		}
		if at.Before(committed) {
			continue
		}
		if stamp.readAt.After(committed) && (taken.IsZero() || at.Before(taken)) {
			taken = at
		}
		if at.After(later) {
			later = at
		}
	}
	if taken.IsZero() {
		taken = later
	}
	return committed, taken
}

// awaitCommitted answers the earliest committed_at of the process's lines of key, waiting at most
// wait for one to come; zero where none came.
func (b *keptCountsStampBook) awaitCommitted(key store.SearchItemKey, wait time.Duration) time.Time {
	deadline := time.Now().Add(wait)
	for {
		b.mu.Lock()
		var committed time.Time
		for _, stamp := range b.committed[key] {
			if committed.IsZero() || stamp.committed.Before(committed) {
				committed = stamp.committed
			}
		}
		b.mu.Unlock()
		if !committed.IsZero() || !time.Now().Before(deadline) {
			return committed
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitTaken waits until each of writes has both its lines, or longest has passed.
func (b *keptCountsStampBook) awaitTaken(writes []keptCountsWrite, longest time.Duration) {
	deadline := time.Now().Add(longest)
	for time.Now().Before(deadline) {
		open := 0
		for _, write := range writes {
			if _, taken := b.lagOf(store.SearchItemKey{Kind: write.kind, ID: write.id}, write.started, keptCountsFresh(write.kind)); taken.IsZero() {
				open++
			}
		}
		if open == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// linesBetween is how many lines of message were logged from from to to.
func (b *keptCountsStampBook) linesBetween(message string, from, to time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	count := 0
	for _, at := range b.lines[message] {
		if !at.Before(from) && !at.After(to) {
			count++
		}
	}
	return count
}

// summary says how many lines of each stamp the book kept, and how many it could not read.
func (b *keptCountsStampBook) summary() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fmt.Sprintf("the process logged %d commit lines and the worker %d taking lines; %d lines named no kind, id or readable committed_at",
		len(b.lines[keptCountsCommittedLine]), len(b.lines[keptCountsTakenLine]), b.unreadable)
}

// requireKeptCountsStamps fails the test where the migrated database holds no enabled trigger
// keptCountsStampTrigger, as at a head without migration 20261224201702, or where the store's
// sessions do not set keptCountsStampSetting on: either way no stamp would be logged.
func requireKeptCountsStamps(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var enabled, setting string
	if err := pool.QueryRow(ctx, `
		select coalesce((select tgenabled::text from pg_trigger where tgname = $1 and tgrelid = to_regclass('search_items_queue')), ''),
		       coalesce(current_setting($2, true), '')`, keptCountsStampTrigger, keptCountsStampSetting).Scan(&enabled, &setting); err != nil {
		t.Fatalf("read the commit stamps' trigger and setting: %v", err)
	}
	switch {
	case enabled == "":
		t.Fatalf("search_items_queue has no trigger %s: this head holds no migration %s, whose commit stamps the measurement reads", keptCountsStampTrigger, keptCountsStampMigration)
	case enabled == "D":
		t.Fatalf("the trigger %s is disabled: enable it (alter table search_items_queue enable trigger %s) before measuring", keptCountsStampTrigger, keptCountsStampTrigger)
	case setting != "on":
		t.Fatalf("the store's sessions set %s to %q, not on, so no commit stamp would reach the process", keptCountsStampSetting, setting)
	}
}

// keptCountsRequestKey carries, on a load request's context, the kind of item the request writes
// ("" for none), which keptCountsCommitClock files each COMMIT under.
type keptCountsRequestKey struct{}

// keptCountsRequestContext is ctx carrying the kind of item a request of method to path writes.
func keptCountsRequestContext(ctx context.Context, method, path string) context.Context {
	kind := ""
	if method == http.MethodPost {
		switch {
		case strings.HasSuffix(path, "/comments"):
			kind = "comment"
		case strings.HasSuffix(path, "/messages"):
			kind = "message"
		case strings.HasSuffix(path, "/asks"):
			kind = "ask"
		case strings.HasSuffix(path, "/artifacts"):
			kind = "document"
		case path == "/api/v1/issues":
			kind = "issue"
		}
	}
	return context.WithValue(ctx, keptCountsRequestKey{}, kind)
}

// keptCountsCommit is one COMMIT a pool sent: the kind of item its request wrote ("" where its context
// carried none), when it was sent, how long it took to answer, and the notices that came while it ran.
type keptCountsCommit struct {
	kind    string
	started time.Time
	took    time.Duration
	notices int
}

// keptCountsCommitClock is the tracer of the stamps' cost measurement's server pool. It times each
// COMMIT from its send to its answer and counts the notices its connection receives meanwhile (notice,
// which the pool's notice handler calls), which are the trigger's; it hands every call on to the tracer
// the store's own pool runs.
type keptCountsCommitClock struct {
	pgx.QueryTracer
	mu      sync.Mutex
	open    map[*pgconn.PgConn]*keptCountsCommit
	commits []keptCountsCommit
	strays  []time.Time
}

func (c *keptCountsCommitClock) wrap(next pgx.QueryTracer) { c.QueryTracer = next }

func (c *keptCountsCommitClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.QueryTracer != nil {
		ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	}
	if strings.EqualFold(strings.TrimSpace(data.SQL), "commit") {
		kind, _ := ctx.Value(keptCountsRequestKey{}).(string)
		c.mu.Lock()
		c.open[conn.PgConn()] = &keptCountsCommit{kind: kind, started: time.Now()}
		c.mu.Unlock()
	}
	return ctx
}

func (c *keptCountsCommitClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	c.mu.Lock()
	if commit, running := c.open[conn.PgConn()]; running {
		commit.took = time.Since(commit.started)
		c.commits = append(c.commits, *commit)
		delete(c.open, conn.PgConn())
	}
	c.mu.Unlock()
	if c.QueryTracer != nil {
		c.QueryTracer.TraceQueryEnd(ctx, conn, data)
	}
}

func (c *keptCountsCommitClock) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if releases, ok := c.QueryTracer.(pgxpool.ReleaseTracer); ok {
		releases.TraceRelease(pool, data)
	}
}

// notice counts a notice conn received: on its running COMMIT, or as a stray where none runs.
func (c *keptCountsCommitClock) notice(conn *pgconn.PgConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if commit, running := c.open[conn]; running {
		commit.notices++
		return
	}
	c.strays = append(c.strays, time.Now())
}

func (c *keptCountsCommitClock) taken() ([]keptCountsCommit, []time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.commits), slices.Clone(c.strays)
}

// keptCountsStampServerStore is the stamps' cost measurement's server store: keptCountsStore's, with
// clock its tracer and each notice counted by clock before the store's own handler takes it.
func keptCountsStampServerStore(t *testing.T, database *store.Store, clock *keptCountsCommitClock) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
		config.ConnConfig.RuntimeParams["application_name"] = keptCountsServerName
		clock.wrap(config.ConnConfig.Tracer)
		config.ConnConfig.Tracer = clock
		noticed := config.ConnConfig.OnNotice
		config.ConnConfig.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
			clock.notice(conn)
			if noticed != nil {
				noticed(conn, notice)
			}
		}
	})
}

// setKeptCountsStampTrigger turns the stamps' trigger on or off and reads that it is.
func setKeptCountsStampTrigger(t *testing.T, pool *store.Pool, on bool) {
	t.Helper()
	ctx := context.Background()
	verb, want := "disable", "D"
	if on {
		verb, want = "enable", "O"
	}
	if _, err := pool.Exec(ctx, `alter table search_items_queue `+verb+` trigger `+keptCountsStampTrigger); err != nil {
		t.Fatalf("%s the trigger %s: %v", verb, keptCountsStampTrigger, err)
	}
	var enabled string
	if err := pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgname = $1 and tgrelid = 'search_items_queue'::regclass`,
		keptCountsStampTrigger).Scan(&enabled); err != nil || enabled != want {
		t.Fatalf("the trigger %s reads %q after %s, want %q: %v", keptCountsStampTrigger, enabled, verb, want, err)
	}
}

// keptCountsStampBlockRun is one block of the stamps' cost measurement: its place, whether the
// trigger was on, its span from the load's start to its last write's answer, and the server's COMMIT
// over it as pg_stat_statements counts it (calls 0 where the server does not preload it).
type keptCountsStampBlockRun struct {
	index         int
	on            bool
	from, to      time.Time
	commitCalls   int64
	commitTotalMS float64
	commitMaxMS   float64
}

// keptCountsStatementsReadable creates pg_stat_statements where the server preloads it, and says
// whether it can be read.
func keptCountsStatementsReadable(t *testing.T, ctx context.Context, pool *store.Pool) bool {
	t.Helper()
	if _, err := pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Logf("pg_stat_statements is not readable, so no block posts the server's own COMMIT: %v", err)
		return false
	}
	if _, err := pool.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
		t.Logf("pg_stat_statements is not readable, so no block posts the server's own COMMIT: %v", err)
		return false
	}
	return true
}

// TestSearchWriteStampsCostOnTheSeededDatabase measures, on the seeded measurement database after
// the walk (TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase), what the commit stamps of
// migration 20261224201702 cost a write at its commit. With the search items worker running, the
// load's writes at keptCountsMultiple through the server's own routes (keptCountsRoutes) run in the
// blocks of keptCountsStampOrder, each keptCountsStampBlock long, with the trigger on or off; between
// blocks the load stops, every write answers, the worker empties the queue, and the trigger is turned
// (ALTER TABLE ... DISABLE or ENABLE TRIGGER). The trigger is on again at the end, whatever happens.
//
// It prints, for each kind, each arm's write answers (p50, p95, p99) and its COMMITs on the server's
// pool (from the COMMIT's send to its answer, which holds the trigger's work and its notices), the
// difference on minus off of each, with its spread: the least and most, over the adjacent pairs of
// blocks, of the difference of the pair's two p50s; how many notices each committing transaction got,
// by arm and kind; the server's COMMIT of every session as pg_stat_statements counts it in each block,
// where the server preloads it; and the stamps' lines each arm logged.
//
// It fails where the head holds no commit stamps (requireKeptCountsStamps), where a write failed, where
// a kind written with the trigger on had no COMMIT that got a notice, and where a COMMIT with the
// trigger off got one. Its readings are wall time, so it runs only where DISPATCH_BENCH_TIMING is set
// as well as DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestSearchWriteStampsCostOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it compares two arms' write times, which another test's work beside it would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	project := runner.Subjects().Project
	ctx := context.Background()
	database := benchtime.OpenStore(t, databaseURL)
	stamps := installKeptCountsStamps(t)
	requireKeptCountsStamps(t, ctx, database.Pool)
	t.Cleanup(func() { setKeptCountsStampTrigger(t, database.Pool, true) })

	clock := &keptCountsCommitClock{open: map[*pgconn.PgConn]*keptCountsCommit{}}
	handler, _ := keptCountsServer(t, keptCountsStampServerStore(t, database, clock), nil)
	workerStore := keptCountsStore(t, database, keptCountsWorkerName, nil, nil)
	load := newKeptCountsLoad(t, ctx, runner.Conn(), database.Pool, handler, project)
	workerWake := hubtest.Wakes(t, workerStore, EventsChannel)[0]
	workerCtx, stopWorker := context.WithCancel(t.Context())
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		RunSearchItemsWorker(workerCtx, workerStore, workerWake)
	}()
	defer func() {
		stopWorker()
		<-workerDone
	}()
	logKeptCountsPhase(t, "the load's documents and the drained queue")
	load.makeDocuments(t)
	awaitKeptCountsQueueEmpty(t, ctx, database.Pool)
	statements := keptCountsStatementsReadable(t, ctx, database.Pool)

	var blocks []keptCountsStampBlockRun
	for index, on := range keptCountsStampOrder {
		logKeptCountsPhase(t, fmt.Sprintf("block %d of %d, trigger on %v", index+1, len(keptCountsStampOrder), on))
		setKeptCountsStampTrigger(t, database.Pool, on)
		if statements {
			if _, err := database.Pool.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
				t.Fatalf("reset pg_stat_statements before block %d: %v", index, err)
			}
		}
		block := keptCountsStampBlockRun{index: index, on: on, from: time.Now()}
		blockCtx, stop := context.WithTimeout(t.Context(), keptCountsStampBlock)
		done := load.run(blockCtx)
		<-blockCtx.Done()
		<-done
		stop()
		block.to = time.Now()
		if statements {
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(sum(calls), 0)::bigint, coalesce(sum(total_exec_time), 0), coalesce(max(max_exec_time), 0)
				  from pg_stat_statements where lower(btrim(query)) = 'commit'`).Scan(&block.commitCalls, &block.commitTotalMS, &block.commitMaxMS); err != nil {
				t.Fatalf("read pg_stat_statements' COMMIT after block %d: %v", index, err)
			}
		}
		awaitKeptCountsQueueEmpty(t, ctx, database.Pool)
		blocks = append(blocks, block)
		t.Logf("block %d, trigger on %v: %v", index, on, block.to.Sub(block.from).Round(time.Second))
	}
	setKeptCountsStampTrigger(t, database.Pool, true)

	logKeptCountsPhase(t, "the stamps' cost report")
	writes := load.taken()
	commits, strays := clock.taken()
	logKeptCountsStampCost(t, blocks, writes, commits, strays, stamps)
	requireKeptCountsWritesAnswered(t, writes)
	requireKeptCountsStampArms(t, blocks, writes, commits)
}

// keptCountsStampKinds are the kinds the load writes, in keptCountsRoutes' order.
var keptCountsStampKinds = []string{"comment", "document", "message", "issue", "ask"}

// keptCountsBlockOf is the block whose span holds at, -1 for none.
func keptCountsBlockOf(blocks []keptCountsStampBlockRun, at time.Time) int {
	for index, block := range blocks {
		if !at.Before(block.from) && !at.After(block.to) {
			return index
		}
	}
	return -1
}

// keptCountsStampTimes is, for each block, each kind's answers and COMMITs, and its COMMITs' notices.
type keptCountsStampTimes struct {
	answers, commits map[string][]time.Duration
	notices          map[string][]int
}

func keptCountsStampTimesOf(blocks []keptCountsStampBlockRun, writes []keptCountsWrite, commits []keptCountsCommit) []keptCountsStampTimes {
	times := make([]keptCountsStampTimes, len(blocks))
	for index := range times {
		times[index] = keptCountsStampTimes{answers: map[string][]time.Duration{}, commits: map[string][]time.Duration{}, notices: map[string][]int{}}
	}
	for _, write := range writes {
		if index := keptCountsBlockOf(blocks, write.started); index >= 0 && write.failure == "" {
			times[index].answers[write.kind] = append(times[index].answers[write.kind], write.answered.Sub(write.started))
		}
	}
	for _, commit := range commits {
		if index := keptCountsBlockOf(blocks, commit.started); index >= 0 {
			kind := cmp.Or(commit.kind, "no write")
			times[index].commits[kind] = append(times[index].commits[kind], commit.took)
			times[index].notices[kind] = append(times[index].notices[kind], commit.notices)
		}
	}
	return times
}

// keptCountsArm gathers one arm's readings of one kind over its blocks.
func keptCountsArm(blocks []keptCountsStampBlockRun, times []keptCountsStampTimes, on bool, kind string) (answers, commits []time.Duration, notices []int) {
	for index, block := range blocks {
		if block.on == on {
			answers = append(answers, times[index].answers[kind]...)
			commits = append(commits, times[index].commits[kind]...)
			notices = append(notices, times[index].notices[kind]...)
		}
	}
	return answers, commits, notices
}

// keptCountsPairSpread is the least and the most, over the adjacent pairs of blocks, of the difference
// on minus off of the pair's p50s of of, and how many pairs had readings in both blocks.
func keptCountsPairSpread(blocks []keptCountsStampBlockRun, times []keptCountsStampTimes, of func(keptCountsStampTimes) []time.Duration) (least, most time.Duration, pairs int) {
	for index := 0; index+1 < len(blocks); index += 2 {
		on, off := index, index+1
		if !blocks[on].on {
			on, off = off, on
		}
		onTimes, offTimes := of(times[on]), of(times[off])
		if len(onTimes) == 0 || len(offTimes) == 0 {
			continue
		}
		difference := relatedSpreadOf(onTimes).p50 - relatedSpreadOf(offTimes).p50
		if pairs == 0 || difference < least {
			least = difference
		}
		if pairs == 0 || difference > most {
			most = difference
		}
		pairs++
	}
	return least, most, pairs
}

// keptCountsNoticeSpread prints how many of counts are 0, and the least, median and most of them.
func keptCountsNoticeSpread(counts []int) string {
	if len(counts) == 0 {
		return "-"
	}
	sorted := slices.Sorted(slices.Values(counts))
	zero := 0
	for _, count := range sorted {
		if count == 0 {
			zero++
		}
	}
	return fmt.Sprintf("%d with none; %d / %d / %d", zero, sorted[0], sorted[len(sorted)/2], sorted[len(sorted)-1])
}

// logKeptCountsStampCost prints the stamps' cost measurement's tables, as
// TestSearchWriteStampsCostOnTheSeededDatabase says.
func logKeptCountsStampCost(t *testing.T, blocks []keptCountsStampBlockRun, writes []keptCountsWrite, commits []keptCountsCommit, strays []time.Time, stamps *keptCountsStampBook) {
	t.Helper()
	times := keptCountsStampTimesOf(blocks, writes, commits)
	round := func(d time.Duration) string { return relatedTimingRound(d).String() }
	spread := func(readings []time.Duration) string {
		if len(readings) == 0 {
			return "-\t-\t-"
		}
		s := relatedSpreadOf(readings)
		return round(s.p50) + "\t" + round(s.p95) + "\t" + round(s.p99)
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "kind\tarm\twrites\tanswer p50\tp95\tp99\tCOMMITs\tCOMMIT p50\tp95\tp99\tnotices a COMMIT: none; least / median / most")
	for _, kind := range append(slices.Clone(keptCountsStampKinds), "no write") {
		for _, on := range []bool{true, false} {
			answers, commitTimes, notices := keptCountsArm(blocks, times, on, kind)
			arm := "trigger off"
			if on {
				arm = "trigger on"
			}
			_, _ = fmt.Fprintf(columns, "%s\t%s\t%d\t%s\t%d\t%s\t%s\n", kind, arm, len(answers), spread(answers), len(commitTimes), spread(commitTimes), keptCountsNoticeSpread(notices))
		}
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the stamps' arms: %v", err)
	}
	t.Logf("the commit stamps' cost: each kind's writes and their transactions' COMMITs on the server's pool, by arm, over %d blocks of %v:\n%s",
		len(blocks), keptCountsStampBlock, table.String())

	table.Reset()
	columns = tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "kind\treading\tp50 on-off\tp95 on-off\tp99 on-off\tp50 on-off over the pairs: least / most (pairs)")
	for _, kind := range keptCountsStampKinds {
		for _, reading := range []struct {
			name string
			of   func(keptCountsStampTimes) []time.Duration
		}{
			{"answer", func(times keptCountsStampTimes) []time.Duration { return times.answers[kind] }},
			{"COMMIT", func(times keptCountsStampTimes) []time.Duration { return times.commits[kind] }},
		} {
			var on, off []time.Duration
			for index, block := range blocks {
				if block.on {
					on = append(on, reading.of(times[index])...)
				} else {
					off = append(off, reading.of(times[index])...)
				}
			}
			if len(on) == 0 || len(off) == 0 {
				_, _ = fmt.Fprintf(columns, "%s\t%s\t-\t-\t-\t-\n", kind, reading.name)
				continue
			}
			onSpread, offSpread := relatedSpreadOf(on), relatedSpreadOf(off)
			least, most, pairs := keptCountsPairSpread(blocks, times, reading.of)
			_, _ = fmt.Fprintf(columns, "%s\t%s\t%s\t%s\t%s\t%s / %s (%d)\n", kind, reading.name, round(onSpread.p50-offSpread.p50),
				round(onSpread.p95-offSpread.p95), round(onSpread.p99-offSpread.p99), round(least), round(most), pairs)
		}
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the stamps' differences: %v", err)
	}
	t.Logf("the commit stamps' cost, the trigger on minus off:\n%s", table.String())

	table.Reset()
	columns = tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "block\ttrigger\tspan\tcommit lines\ttaking lines\tstray notices\tpg_stat_statements COMMITs\tmean ms\tmax ms")
	for _, block := range blocks {
		strayCount := 0
		for _, at := range strays {
			if !at.Before(block.from) && !at.After(block.to) {
				strayCount++
			}
		}
		mean := 0.0
		if block.commitCalls > 0 {
			mean = block.commitTotalMS / float64(block.commitCalls)
		}
		_, _ = fmt.Fprintf(columns, "%d\t%v\t%v\t%d\t%d\t%d\t%d\t%.3f\t%.3f\n", block.index, block.on, block.to.Sub(block.from).Round(time.Second),
			stamps.linesBetween(keptCountsCommittedLine, block.from, block.to), stamps.linesBetween(keptCountsTakenLine, block.from, block.to),
			strayCount, block.commitCalls, mean, block.commitMaxMS)
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the stamps' blocks: %v", err)
	}
	t.Logf("the blocks, with the stamps' lines each logged, the notices that came outside a COMMIT, and every session's COMMIT as pg_stat_statements counts it:\n%s", table.String())
}

// requireKeptCountsStampArms fails t where a kind written with the trigger on had no COMMIT that got a
// notice, and where any COMMIT with the trigger off got one: then the arms did not differ by the
// stamps alone, and the difference measures something else.
func requireKeptCountsStampArms(t *testing.T, blocks []keptCountsStampBlockRun, writes []keptCountsWrite, commits []keptCountsCommit) {
	t.Helper()
	times := keptCountsStampTimesOf(blocks, writes, commits)
	for _, kind := range keptCountsStampKinds {
		answers, _, notices := keptCountsArm(blocks, times, true, kind)
		if len(answers) > 0 && !slices.ContainsFunc(notices, func(count int) bool { return count > 0 }) {
			t.Errorf("%d writes of kind %s with the trigger on, and none of their COMMITs got a notice", len(answers), kind)
		}
	}
	for _, kind := range append(slices.Clone(keptCountsStampKinds), "no write") {
		_, _, notices := keptCountsArm(blocks, times, false, kind)
		if got := slices.IndexFunc(notices, func(count int) bool { return count > 0 }); got >= 0 {
			t.Errorf("a COMMIT of kind %s got %d notices with the trigger off", kind, notices[got])
		}
	}
}
