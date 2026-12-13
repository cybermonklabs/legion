package docs

import (
	"context"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// versionTreeStore stores the display trees of the versions a Service's writes commit
// (Ledger.storeVersionTrees) on workers of its own, so a write answers once its version is durable
// and not once its tree is also read and stored: reading a 1 MiB version for display costs about
// half a second of CPU, which an upload's answer used to wait on. No answer changes. Until a tree
// lands, a reader of that version reads its markdown, as it reads any text no row holds yet (api's
// display tree reader), and reads the tree the worker then stores: pmdoc.DisplayJSON and
// pmdoc.DisplayTreeToStore make the same reading.
//
// It holds at most maxEntries batches and maxBytes of their markdown between a commit and the end
// of that batch's store, in-flight batches included. A batch larger than maxBytes still goes in
// when nothing else is held. A commit that finds it full waits for room and drops no tree. So a
// server that writes faster than its workers store answers as late as it did when each write
// stored its own trees, and every tree still lands. Shutdown drains it (drain); a commit after
// that stores its own trees, as every write did before.
type versionTreeStore struct {
	write func(ctx context.Context, texts []string) error
	log   func() *slog.Logger
	// workers is how many batches are stored at once. New sets it to the process's CPUs, which is
	// as many trees as writes that stored their own could read at once, so a full queue drains at
	// least as fast as those writes did.
	workers    int
	maxEntries int
	maxBytes   int
	// base is what the workers' stores run under, each with a hold mark of its own
	// (store.ForConcurrentWorker); drain cancels it when its own context ends first.
	base   context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	pending []versionTreeBatch
	// held and bytes count the batches queued or being stored, and their markdown.
	held, bytes int
	running     int
	shut        bool
	// room is closed and replaced whenever a batch's store ends or drain begins, which wakes every
	// commit waiting for room.
	room chan struct{}
	// idle is closed and replaced whenever the last worker returns.
	idle chan struct{}
	// waiting counts the commits currently waiting for room in a full queue.
	waiting int
	// hold, while set, is waited on before each store (HoldVersionTreesForTest); holdReached
	// receives whether that store runs on the committing goroutine, and holdAwaited a signal when
	// a wait for the workers (waitIdle) blocks behind it.
	hold        chan struct{}
	holdReached chan bool
	holdAwaited chan struct{}
}

type versionTreeBatch struct {
	written []ledgerVersionText
	bytes   int
}

const (
	// versionTreeQueueBytes keeps the markdown of 32 of the largest documents alive past their
	// writes (pmdoc.MaxDocumentBytes): several seconds of the largest uploads arriving at once.
	versionTreeQueueBytes = 32 * pmdoc.MaxDocumentBytes
	// versionTreeQueueEntries bounds the batches, so a stream of small versions holds no more than
	// a few seconds of the workers' stores.
	versionTreeQueueEntries = 1024
	// versionTreeStoreTimeout bounds each worker's store, which no request's cancellation ends, as
	// api's storeTreesTimeout bounds a read's.
	versionTreeStoreTimeout = 30 * time.Second
)

const warnVersionTrees = "dispatch: store document version display trees failed"

// newServiceVersionTrees is the version tree store of s: as many workers as the process has CPUs,
// each storing through texttrees.StoreFor in the latest display mode, as a commit's own store did.
func newServiceVersionTrees(s *Service) *versionTreeStore {
	write := func(ctx context.Context, texts []string) error {
		return texttrees.StoreFor(ctx, s.store, pmdoc.DisplayLatest, texts...)
	}
	return newVersionTreeStore(write, s.log, runtime.GOMAXPROCS(0), versionTreeQueueEntries, versionTreeQueueBytes)
}

func newVersionTreeStore(write func(context.Context, []string) error, log func() *slog.Logger, workers, maxEntries, maxBytes int) *versionTreeStore {
	base, cancel := context.WithCancel(context.Background())
	return &versionTreeStore{
		write: write, log: log, workers: max(workers, 1), maxEntries: maxEntries, maxBytes: maxBytes,
		base: base, cancel: cancel, room: make(chan struct{}), idle: make(chan struct{}),
	}
}

// store hands the trees of written to the workers, and waits for room while the queue is full. A
// commit whose ctx ends while it waits stores nothing, as a store under that ctx would have failed;
// a reader of those versions then reads their markdown.
func (q *versionTreeStore) store(ctx context.Context, written []ledgerVersionText) {
	batch := versionTreeBatch{written: written}
	for _, one := range written {
		batch.bytes += len(one.markdown)
	}
	for {
		q.mu.Lock()
		if q.shut {
			q.mu.Unlock()
			q.storeOwn(ctx, written, true)
			return
		}
		if q.held < q.maxEntries && (q.held == 0 || q.bytes+batch.bytes <= q.maxBytes) {
			q.pending = append(q.pending, batch)
			q.held++
			q.bytes += batch.bytes
			if q.running < q.workers {
				q.running++
				go q.work()
			}
			q.mu.Unlock()
			return
		}
		room := q.room
		q.waiting++
		q.mu.Unlock()
		select {
		case <-room:
		case <-ctx.Done():
		}
		q.mu.Lock()
		q.waiting--
		q.mu.Unlock()
		if err := ctx.Err(); err != nil {
			q.log().Warn(warnVersionTrees, "documents", documentsOf(written), "error", err)
			return
		}
	}
}

// storeOwn stores the trees of written on the calling goroutine: a worker's batch, or a commit's
// own store once drain has begun (own).
func (q *versionTreeStore) storeOwn(ctx context.Context, written []ledgerVersionText, own bool) {
	q.mu.Lock()
	hold, reached := q.hold, q.holdReached
	q.mu.Unlock()
	if hold != nil {
		select {
		case reached <- own:
		default:
		}
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	texts := make([]string, 0, len(written))
	for _, one := range written {
		texts = append(texts, one.markdown)
	}
	if err := q.write(ctx, texts); err != nil {
		q.log().Warn(warnVersionTrees, "documents", documentsOf(written), "error", err)
	}
}

// work stores the queued batches in order until none is left.
func (q *versionTreeStore) work() {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running--
			if q.running == 0 {
				close(q.idle)
				q.idle = make(chan struct{})
			}
			q.mu.Unlock()
			return
		}
		batch := q.pending[0]
		q.pending[0] = versionTreeBatch{}
		q.pending = q.pending[1:]
		if len(q.pending) == 0 {
			q.pending = nil
		}
		q.mu.Unlock()
		if q.base.Err() == nil {
			ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(q.base), versionTreeStoreTimeout)
			q.storeOwn(ctx, batch.written, false)
			cancel()
		}
		q.mu.Lock()
		q.held--
		q.bytes -= batch.bytes
		close(q.room)
		q.room = make(chan struct{})
		q.mu.Unlock()
	}
}

// drain stops the queue taking batches and waits until every held batch is stored and its workers
// have returned. If ctx ends first, it cancels the stores, drops the batches not yet begun, and
// waits for the workers, each of which returns once its statement sees the cancel. Any commit after
// drain began, or still waiting for room, stores its own trees.
func (q *versionTreeStore) drain(ctx context.Context) {
	q.mu.Lock()
	q.shut = true
	close(q.room)
	q.room = make(chan struct{})
	q.mu.Unlock()
	if err := q.waitIdle(ctx); err != nil {
		q.mu.Lock()
		dropped := len(q.pending)
		q.mu.Unlock()
		q.log().Warn("dispatch: shutdown ended before every version display tree was stored", "batches_not_begun", dropped, "error", err)
		q.cancel()
		_ = q.waitIdle(context.Background())
	}
	q.cancel()
}

// waitIdle waits until no worker runs, which is when every batch handed to the queue before the
// call has been stored, or until ctx ends.
func (q *versionTreeStore) waitIdle(ctx context.Context) error {
	q.mu.Lock()
	idle, running, awaited := q.idle, q.running, q.holdAwaited
	q.mu.Unlock()
	if running == 0 {
		return nil
	}
	if awaited != nil {
		select {
		case awaited <- struct{}{}:
		default:
		}
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (q *versionTreeStore) waiters() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.waiting
}

func documentsOf(written []ledgerVersionText) []string {
	documents := make([]string, 0, len(written))
	for _, one := range written {
		documents = append(documents, one.artifactID)
	}
	return documents
}

// VersionTreeHold holds every store of version display trees, the worker's and a commit's own,
// until Release is called; Release may be called more than once. Reached receives true when a
// commit's own store reaches the hold and false when a worker's does. Awaited receives when a wait
// for the workers (VersionTreesStoredForTest, drain) blocks while they are held.
type VersionTreeHold struct {
	Reached <-chan bool
	Awaited <-chan struct{}
	Release func()
}

// HoldVersionTreesForTest holds the service's version tree stores (VersionTreeHold).
func (s *Service) HoldVersionTreesForTest() VersionTreeHold {
	q := s.versionTrees
	hold := make(chan struct{})
	reached := make(chan bool, 16)
	awaited := make(chan struct{}, 1)
	q.mu.Lock()
	q.hold, q.holdReached, q.holdAwaited = hold, reached, awaited
	q.mu.Unlock()
	var once sync.Once
	return VersionTreeHold{Reached: reached, Awaited: awaited, Release: func() {
		once.Do(func() {
			q.mu.Lock()
			q.hold, q.holdReached, q.holdAwaited = nil, nil, nil
			q.mu.Unlock()
			close(hold)
		})
	}}
}

// VersionTreesStoredForTest waits until the display tree of every version committed before the
// call is stored, or until ctx ends.
func (s *Service) VersionTreesStoredForTest(ctx context.Context) error {
	return s.versionTrees.waitIdle(ctx)
}
