package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cacheReplayHot is the table the replay tests name as their one hot table: its primary key, of
// cacheReplayHotRows integers, spans dozens of blocks, more than every index of a database the
// migrations made.
const (
	cacheReplayHot     = "cache_replay_hot"
	cacheReplayHotRows = 20000
)

func createCacheReplayHot(t *testing.T, pool *Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `create table cache_replay_hot (id int primary key);
		insert into cache_replay_hot select generate_series(1, 20000)`); err != nil {
		t.Fatalf("create the hot table: %v", err)
	}
}

// testReplay is a cache replay over pool whose postmaster started at start, of the hot table alone
// and ranges of rangeBlocks, writing its lines to the buffer it answers.
func testReplay(pool *Pool, start func() time.Time, rangeBlocks int64) (*cacheReplay, *logtest.Buffer) {
	logs := &logtest.Buffer{}
	replay := newCacheReplay(pool)
	replay.logger = slog.New(slog.NewJSONHandler(logs, nil))
	replay.tables = []string{cacheReplayHot}
	replay.rangeBlocks = rangeBlocks
	replay.postmasterStart = func(context.Context) (time.Time, error) { return start(), nil }
	return replay, logs
}

func replayLines(t *testing.T, logs *logtest.Buffer, message string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == message {
			lines = append(lines, line)
		}
	}
	return lines
}

func replayedStart(t *testing.T, pool *Pool) (time.Time, bool) {
	t.Helper()
	var started time.Time
	err := pool.QueryRow(context.Background(), `select postmaster_start from cache_replay`).Scan(&started)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatalf("read the start replayed: %v", err)
	}
	return started, true
}

// gatedClock is the real clock whose Sleep, the rest after each range of a replay, first waits
// until open is closed.
type gatedClock struct {
	clock.Clock
	open <-chan struct{}
}

func (c gatedClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-c.open:
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.Clock.Sleep(ctx, d)
}

// Two processes' replays, each on a lease pool of its own, start together on a database no replay
// recorded: the one that takes the lease replays, and its first rest waits until the other's tick
// at start has found the lease held, so the other replays nothing; the start is recorded once the
// list is loaded. A pass for the start recorded replays nothing; a later start, a restart's, is
// replayed and recorded, and so is an earlier one, a failover's to a standby that started first.
func TestTheCacheReplayRunsOncePerPostmasterStartUnderItsLease(t *testing.T) {
	t.Parallel()
	store, databaseURL := openedStore(t)
	createCacheReplayHot(t, store.Pool)
	first := time.Date(2026, time.December, 16, 9, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	open := make(chan struct{})
	var running sync.WaitGroup
	var logs [2]*logtest.Buffer
	replays := make([]*cacheReplay, 2)
	for index := range replays {
		leases, err := pgxpool.New(context.Background(), databaseURL)
		if err != nil {
			t.Fatalf("open process %d's lease pool: %v", index, err)
		}
		t.Cleanup(leases.Close)
		replays[index], logs[index] = testReplay(store.Pool, func() time.Time { return first }, 4)
		replays[index].clock = gatedClock{Clock: clock.Real(), open: open}
		running.Go(func() { replays[index].run(ctx, leases) })
	}
	// Registered after the lease pools' Close, so it runs before them: a loop still waiting on
	// open would otherwise hold a lease connection that Close waits for.
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	for index := range logs {
		testwait.Next(t, "a process's tick at start to replay or find the lease held", logs[index].Stream(), func(line string) bool {
			return strings.Contains(line, "dispatch duty: leased pass skipped") || strings.Contains(line, "dispatch: cache replay began")
		})
	}
	close(open)
	testwait.Until(t, "the first start to be recorded", func() (bool, bool) {
		recorded, found := replayedStart(t, store.Pool)
		return found && recorded.Equal(first), found && recorded.Equal(first)
	})
	cancel()
	testwait.Returns(t, "both replays' loops to end", running.Wait)
	began := len(replayLines(t, logs[0], "dispatch: cache replay began")) + len(replayLines(t, logs[1], "dispatch: cache replay began"))
	ended := len(replayLines(t, logs[0], "dispatch: cache replay ended")) + len(replayLines(t, logs[1], "dispatch: cache replay ended"))
	if began != 1 || ended != 1 {
		t.Fatalf("two processes replayed one start %d times (%d ended); want once, under the lease:\nA:\n%s\nB:\n%s",
			began, ended, logs[0].String(), logs[1].String())
	}

	again, againLogs := testReplay(store.Pool, func() time.Time { return first }, 4)
	again.pass(context.Background())
	if lines := replayLines(t, againLogs, "dispatch: cache replay began"); len(lines) != 0 {
		t.Fatalf("a pass for the start recorded replayed it again: %v", lines)
	}
	for _, other := range []struct {
		name  string
		start time.Time
	}{{"later", first.Add(time.Hour)}, {"earlier", first.Add(-time.Hour)}} {
		next, nextLogs := testReplay(store.Pool, func() time.Time { return other.start }, 4)
		next.pass(context.Background())
		if lines := replayLines(t, nextLogs, "dispatch: cache replay ended"); len(lines) != 1 {
			t.Fatalf("a pass for the %s start ended %d replays; want one:\n%s", other.name, len(lines), nextLogs.String())
		}
		if recorded, found := replayedStart(t, store.Pool); !found || !recorded.Equal(other.start) {
			t.Fatalf("after the %s start's replay the record reads %v (found %t); want %v", other.name, recorded, found, other.start)
		}
	}
}

// A replay cut before its list is loaded records no start, and the next pass replays it.
func TestACacheReplayCutBeforeItsEndRecordsNothing(t *testing.T) {
	t.Parallel()
	store, _ := openedStore(t)
	createCacheReplayHot(t, store.Pool)
	started := time.Date(2026, time.December, 16, 10, 0, 0, 0, time.UTC)
	replay, logs := testReplay(store.Pool, func() time.Time { return started }, 1)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		replay.pass(ctx)
	}()
	logtest.AwaitLogged(t, logs, "a relation loaded", "dispatch: cache replay loaded a relation")
	cancel()
	testwait.Receive(t, "the cut replay's end", stopped)
	if _, found := replayedStart(t, store.Pool); found {
		t.Fatalf("a replay cut before its end recorded its start:\n%s", logs.String())
	}
	replay.pass(context.Background())
	if recorded, found := replayedStart(t, store.Pool); !found || !recorded.Equal(started) {
		t.Fatalf("the pass after the cut replay recorded %v (found %t); want %v", recorded, found, started)
	}
}

// Each relation's mode follows its size against shared_buffers: taken from the smallest, the
// relations that fit together into a quarter of it load into it, and the rest into the page
// cache, whatever their place in the list.
func TestTheCacheReplaysModeFollowsSize(t *testing.T) {
	t.Parallel()
	relations := []replayRelation{{name: "large hnsw", bytes: 1000}, {name: "small hnsw", bytes: 10}, {name: "bm25", bytes: 30}, {name: "pkey", bytes: 20}, {name: "second pkey", bytes: 50}}
	buffered := replayModes(relations, 240)
	want := map[string]string{"large hnsw": cacheReplayRead, "small hnsw": cacheReplayBuffer, "bm25": cacheReplayBuffer, "pkey": cacheReplayBuffer, "second pkey": cacheReplayRead}
	for _, relation := range relations {
		if relation.mode != want[relation.name] {
			t.Errorf("%s of %d bytes against 240 bytes of shared_buffers loads %q; want %q", relation.name, relation.bytes, relation.mode, want[relation.name])
		}
	}
	if buffered != 60 {
		t.Errorf("the replay loads %d bytes into shared_buffers; want 60, a quarter of 240", buffered)
	}
}

// replayBatch is one batch the replay's pool sent: its statements, their arguments, and when it
// was sent and when it ended.
type replayBatch struct {
	statements []string
	args       [][]any
	sent, done time.Time
}

// replayTracer records each batch its pool sends (replayBatch).
type replayTracer struct {
	mu      sync.Mutex
	batches []*replayBatch
}

type replayBatchKey struct{}

func (r *replayTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *replayTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *replayTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	batch := &replayBatch{sent: time.Now()}
	for _, queued := range data.Batch.QueuedQueries {
		batch.statements = append(batch.statements, queued.SQL)
		batch.args = append(batch.args, queued.Arguments)
	}
	r.mu.Lock()
	r.batches = append(r.batches, batch)
	r.mu.Unlock()
	return context.WithValue(ctx, replayBatchKey{}, batch)
}

func (r *replayTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *replayTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if batch, ok := ctx.Value(replayBatchKey{}).(*replayBatch); ok {
		r.mu.Lock()
		batch.done = time.Now()
		r.mu.Unlock()
	}
}

// The replay loads each relation in ranges of at most its range's blocks, each range one batch
// whose first statement bounds it at cacheReplayStatementBound, a range ending well inside that
// bound, with a rest after each range as long as the range took; and the hot table's primary key,
// the largest relation, loads into the page cache when shared_buffers holds the others alone.
func TestTheCacheReplayLoadsBoundedRangesWithARestAfterEach(t *testing.T) {
	t.Parallel()
	tracer := &replayTracer{}
	store := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	createCacheReplayHot(t, store.Pool)
	const rangeBlocks = 8
	started := time.Date(2026, time.December, 16, 11, 0, 0, 0, time.UTC)
	replay, logs := testReplay(store.Pool, func() time.Time { return started }, rangeBlocks)
	relations, err := replay.relations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var others int64
	for _, relation := range relations {
		if relation.name != cacheReplayHot+"_pkey" {
			others += relation.bytes
		}
	}
	replay.sharedBuffers = func(context.Context) (int64, error) { return others * cacheReplayBufferShare, nil }
	replay.pass(context.Background())

	modes := map[string]string{}
	for _, line := range replayLines(t, logs, "dispatch: cache replay loaded a relation") {
		modes[line["relation"].(string)] = line["mode"].(string)
	}
	for _, relation := range relations {
		want := cacheReplayBuffer
		if relation.name == cacheReplayHot+"_pkey" {
			want = cacheReplayRead
		}
		if modes[relation.name] != want {
			t.Errorf("%s of %d bytes loaded %q; want %q, with shared_buffers four times the other relations' %d bytes", relation.name, relation.bytes, modes[relation.name], want, others)
		}
	}

	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	var ranges []*replayBatch
	for _, batch := range tracer.batches {
		if len(batch.statements) == 2 && batch.statements[1] == cacheReplayRange {
			ranges = append(ranges, batch)
		}
	}
	if len(ranges) < 2 {
		t.Fatalf("the replay sent %d range batches; want the hot table's primary key alone in several", len(ranges))
	}
	for index, batch := range ranges {
		first, last := batch.args[1][2].(int64), batch.args[1][3].(int64)
		if batch.statements[0] != cacheReplayBounds || !strings.Contains(cacheReplayBounds, "'2000'") {
			t.Errorf("range %d's batch opens with %q; want the bounds of a %v statement_timeout", index, batch.statements[0], cacheReplayStatementBound)
		}
		if last < first || last-first+1 > rangeBlocks {
			t.Errorf("range %d covers blocks %d to %d; want at most %d blocks", index, first, last, rangeBlocks)
		}
		took := batch.done.Sub(batch.sent)
		if batch.done.IsZero() || took >= cacheReplayStatementBound {
			t.Errorf("range %d took %v; want well inside its %v bound", index, took, cacheReplayStatementBound)
		}
		if index+1 < len(ranges) {
			if rest := ranges[index+1].sent.Sub(batch.done); rest < took*9/10 {
				t.Errorf("range %d took %v and the next was sent %v after it; want a rest as long as the range", index, took, rest)
			}
		}
	}
}

// The replay loads embeddings_pending after the HNSW and bm25 lists and before the primary keys: a
// search answers 503 until its indexes are warm, and the embedding queue's batch read, which walks
// embeddings_pending at each pass, read it cold from storage past its bound.
func TestTheCacheReplayLoadsThePendingIndexAfterTheSearchIndexes(t *testing.T) {
	t.Parallel()
	store, _ := openedStore(t)
	relations, err := newCacheReplay(store.Pool).relations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, relation := range relations {
		if len(order) == 0 || order[len(order)-1] != relation.list {
			order = append(order, relation.list)
		}
	}
	pending := slices.IndexFunc(relations, func(relation replayRelation) bool { return relation.name == "embeddings_pending" })
	if !slices.Equal(order, []string{"hnsw", "bm25", "queue", "primary key"}) || pending < 0 || relations[pending].list != "queue" {
		t.Fatalf("the replay loads its lists in the order %v, embeddings_pending at %d of %+v; want hnsw, bm25, queue (embeddings_pending), primary key", order, pending, relations)
	}
}
