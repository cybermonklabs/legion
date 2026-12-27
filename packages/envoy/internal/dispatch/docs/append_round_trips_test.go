package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roundTrip struct {
	conn    *pgx.Conn
	sql     []string
	args    []any
	batch   bool
	prepare bool
	bounded bool
}

func (t roundTrip) names(room string) bool {
	for _, arg := range t.args {
		if text, ok := arg.(string); ok && text == room {
			return true
		}
	}
	return false
}

type roundTripRecorder struct {
	mu    sync.Mutex
	trips []roundTrip
	seen  map[*pgx.Conn]map[string]bool
}

func (r *roundTripRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.sawSQL(conn, data.SQL)
	r.record(roundTrip{conn: conn, sql: []string{data.SQL}, args: slices.Clone(data.Args)})
	return ctx
}

func (r *roundTripRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roundTripRecorder) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	r.sawSQL(conn, data.SQL)
	r.record(roundTrip{conn: conn, sql: []string{data.SQL}, prepare: true})
	return ctx
}

func (r *roundTripRecorder) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

func (r *roundTripRecorder) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	_, bounded := ctx.Deadline()
	trip := roundTrip{conn: conn, batch: true, bounded: bounded}
	for _, queued := range data.Batch.QueuedQueries {
		trip.sql = append(trip.sql, queued.SQL)
		trip.args = append(trip.args, queued.Arguments...)
	}
	if r.sawSQL(conn, trip.sql...) {
		r.record(roundTrip{conn: conn, sql: slices.Clone(trip.sql), batch: true, prepare: true})
	}
	r.record(trip)
	return ctx
}

func (r *roundTripRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *roundTripRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *roundTripRecorder) record(trip roundTrip) {
	r.mu.Lock()
	r.trips = append(r.trips, trip)
	r.mu.Unlock()
}

func (r *roundTripRecorder) sawSQL(conn *pgx.Conn, sql ...string) (fresh bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[*pgx.Conn]map[string]bool)
	}
	cached := r.seen[conn]
	if cached == nil {
		cached = make(map[string]bool)
		r.seen[conn] = cached
	}
	for _, statement := range sql {
		if !cached[statement] {
			cached[statement] = true
			fresh = true
		}
	}
	return fresh
}

func (r *roundTripRecorder) reset() {
	r.mu.Lock()
	r.trips = nil
	r.mu.Unlock()
}

func (r *roundTripRecorder) recorded() []roundTrip {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.trips)
}

func (r *roundTripRecorder) roomLockRuns(room string) [][]roundTrip {
	var runs [][]roundTrip
	trips := r.recorded()
	for index, trip := range trips {
		if trip.prepare || !trip.batch || !trip.names(room) || oneLineSQL(trip.sql[0]) != "begin" {
			continue
		}
		run := []roundTrip{trip}
		if index > 0 {
			if before := trips[index-1]; before.prepare && before.conn == trip.conn {
				run = []roundTrip{before, trip}
			}
		}
		for _, later := range trips[index+1:] {
			if later.conn != trip.conn {
				continue
			}
			run = append(run, later)
			if slices.ContainsFunc(later.sql, func(sql string) bool {
				return oneLineSQL(sql) == "commit" || oneLineSQL(sql) == "rollback"
			}) {
				break
			}
		}
		runs = append(runs, run)
	}
	return runs
}

func (r *roundTripRecorder) connOf(t *testing.T, room, statement string, answered <-chan error) *pgx.Conn {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a round trip running %q for document %s", statement, room), func() (*pgx.Conn, bool) {
		for _, trip := range r.recorded() {
			holds := slices.ContainsFunc(trip.sql, func(sql string) bool { return strings.Contains(sql, statement) })
			if !trip.prepare && trip.names(room) && holds {
				return trip.conn, true
			}
		}
		select {
		case err := <-answered:
			t.Fatalf("the call answered (%v) before the wait found a round trip running %q for document %s", err, statement, room)
		default:
		}
		return nil, false
	})
}

func (r *roundTripRecorder) labelsOn(conn *pgx.Conn) []string {
	var trips []roundTrip
	for _, trip := range r.recorded() {
		if trip.conn == conn {
			trips = append(trips, trip)
		}
	}
	return roundTripLabels(trips)
}

func roundTripLabels(trips []roundTrip) []string {
	labels := make([]string, 0, len(trips))
	for _, trip := range trips {
		labels = append(labels, roundTripLabel(trip))
	}
	return labels
}

func roundTripLabel(trip roundTrip) string {
	label := statementLabel(oneLineSQL(trip.sql[0]))
	if trip.batch {
		label = pipelineLabel(trip, label)
	}
	if trip.prepare {
		return "a prepare of " + label
	}
	return label
}

func isAppendInsert(sql string) bool {
	return strings.Contains(sql, "insert into doc_updates")
}

func statementLabel(sql string) string {
	switch {
	case sql == oneLineSQL(appendGateStatement):
		return "the append gate read"
	case isAppendInsert(sql):
		return "the append's insert"
	case sql == oneLineSQL(takePruneCheckpointStatement), sql == oneLineSQL(readPruneCheckpointStatement):
		return "the prune checkpoint read"
	case strings.Contains(sql, "pg_advisory_lock(hashtext"):
		return "pg_advisory_lock"
	case strings.Contains(sql, "pg_advisory_unlock(hashtext"):
		return "pg_advisory_unlock"
	case strings.Contains(sql, "pg_advisory_xact_lock(hashtext"):
		return "pg_advisory_xact_lock"
	case strings.Contains(sql, "pg_try_advisory_lock(hashtext"):
		return "pg_try_advisory_lock"
	}
	return sql
}

func pipelineLabel(trip roundTrip, first string) string {
	if slices.ContainsFunc(trip.sql, isAppendInsert) {
		return "the append's writes (one batch)"
	}
	switch first {
	case "begin":
		return "the append's opening (one batch)"
	case "commit":
		return "the append's commit (one batch)"
	case "rollback":
		return "the append's rollback (one batch)"
	case "the prune checkpoint read":
		return "the append's prune recovery (one batch)"
	}
	return first + " (one batch)"
}

func oneLineSQL(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

func tracedRoomService(t *testing.T) (*Service, string, *roundTripRecorder) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	recorder := &roundTripRecorder{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}
	deps := testServiceDeps(traced)
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	return service, artifactID, recorder
}

// If this test fails because it is brittle, delete it.
func TestAWarmBrowserKeystrokeFlushesInThreeRoundTrips(t *testing.T) {
	t.Parallel()
	service, artifactID, recorder := tracedRoomService(t)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	waitForLandedAppends(t, service, artifactID)
	recorder.reset()
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second, bob.", "Second, bob typed."))
	waitForLandedAppends(t, service, artifactID)

	runs := recorder.roomLockRuns(artifactID)
	if len(runs) != 1 {
		t.Fatalf("the keystroke took the document's lock %d times, want once: %v", len(runs), runs)
	}
	got := roundTripLabels(runs[0])
	want := []string{
		"the append's opening (one batch)",
		"the append's writes (one batch)",
		"the append's commit (one batch)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a warm keystroke's store made %d round trips:\n\t%s\nwant %d:\n\t%s",
			len(got), strings.Join(got, "\n\t"), len(want), strings.Join(want, "\n\t"))
	}
}

// A batch's writes can wait in PostgreSQL for a lock that another transaction holds. They wait with
// no deadline of the batch's own and without the room's state, so everything else in the room goes
// on, and the edit is stored once the lock goes. roomCommitTimeout bounds the commit alone.
func TestABatchWhoseWritesWaitForALockIsStoredOnceTheLockGoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, recorder := tracedRoomService(t)
	roomFailed := watchRoomFailed(t, service, artifactID)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds doc_updates: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table doc_updates in share mode`); err != nil {
		t.Fatalf("hold doc_updates: %v", err)
	}

	recorder.reset()
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	storetest.WaitForLockWaiters(t, holder, 1)
	trips := recorder.recorded()
	labels := roundTripLabels(trips)
	waiting := slices.Index(labels, "the append's writes (one batch)")
	if waiting < 0 {
		t.Fatalf("no round trip is the append's writes, so the one that waits for the lock is not the batch's:\n\t%s", strings.Join(labels, "\n\t"))
	}
	if trips[waiting].bounded {
		t.Error("the batch's writes wait for the lock under a deadline, want none: they are given up when it passes")
	}
	stateFree := make(chan struct{})
	go func() {
		if state := service.lockExistingState(artifactID); state != nil {
			service.unlockState(artifactID, state)
		}
		close(stateFree)
	}()
	testwait.Receive(t, "the room's state while the batch's writes wait for the lock", stateFree)
	if waiters, err := storetest.LockWaiters(ctx, holder); err != nil || waiters != 1 || roomFailed() {
		t.Fatalf("once the room's state was free, %d writes waited for the lock (%v) and the room had failed: %t; want the batch's writes still waiting in a room that has not failed",
			waiters, err, roomFailed())
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let doc_updates go: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Second, bob.") {
		t.Errorf("the stored document is %q once the lock had gone, want the edit that waited for it", stored)
	}
	if roomFailed() {
		t.Error("the room failed, want it kept: its batch only waited for a lock")
	}
}

// If this test fails because it is brittle, delete it.
func TestALiveWriteAndAKeystrokeQueueOnTheRoomsLockAndNeitherIsLost(t *testing.T) {
	t.Parallel()
	service, artifactID, recorder := tracedRoomService(t)
	head := storedHead(t, service.store, artifactID)
	ctx := context.Background()
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}

	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	storetest.WaitForLockWaiters(t, holder, 1)
	written := make(chan error, 1)
	recorder.reset()
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{
			{Op: "replace", Find: "First.", With: "First, written."},
		}, storedOrderAgent, nil)
		written <- err
	}()
	writeConn := recorder.connOf(t, artifactID, "pg_advisory_xact_lock(hashtext", written)
	if err, early := storetest.WaitForQueuedBehind(t, holder, writeConn.PgConn().PID(), written); early {
		t.Fatalf("the live write answered %v before it queued behind the room's lock: it waited on no lock of the room", err)
	}
	for _, appended := range []string{"the append gate read", "the append's insert"} {
		if labels := recorder.labelsOn(writeConn); slices.Contains(labels, appended) {
			t.Fatalf("the live write queued behind the room's lock only after %q, so it did not wait at its one read of the document (readFork, historyHeadUnderDocumentLock); it ran:\n\t%s",
				appended, strings.Join(labels, "\n\t"))
		}
	}
	if moved := storedHead(t, service.store, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d while the room's lock was held", head, moved)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the room's lock: %v", err)
	}

	if err := testwait.Receive(t, "the live write to finish once the room's lock was free", written); err != nil {
		t.Fatalf("the live write: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	report := assertStoredOrder(t, service, artifactID)
	if report.UpdatesChecked < 2 {
		t.Fatalf("the stored history holds %d updates to check, want the keystroke's and the write's", report.UpdatesChecked)
	}
	if moved := storedHead(t, service.store, artifactID); moved != head+2 {
		t.Fatalf("the document moved from update %d to %d, want one append each", head, moved)
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, want := range []string{"First, written.", "Second, bob."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document is %q, want %q in it: one of the two writers lost its edit", stored, want)
		}
	}
}

// A batch's commit goes by itself, since the batch takes its room's state between its writes and
// its commit (appendRoomTx). So the batch holds its transaction id over two round trips, one
// directly after the other, and the event log's safe horizon waits for no more than those.
//
// If this test fails because it is brittle, delete it.
func TestARoomsAppendBatchHoldsItsXidForItsWritesAndItsCommitAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, recorder := tracedRoomService(t)
	versioned := service.persistence.(*PgVersioned)
	for range 2 {
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
			[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}}); err != nil {
			t.Fatalf("seed the document's history: %v", err)
		}
	}
	head, err := versioned.head(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's head: %v", err)
	}
	if head < 2 {
		t.Fatalf("the document stands at version %d, want at least 2", head)
	}
	ceiling := int64(head) - 1
	if _, err := service.store.Pool.Exec(ctx, `
		insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)
	`, artifactID, ceiling); err != nil {
		t.Fatalf("leave a half-done prune's checkpoint: %v", err)
	}

	recorder.reset()
	stored, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
		[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}})
	if err != nil {
		t.Fatalf("append the room's update: %v", err)
	}
	if stored != persistence.Version(ceiling+1) {
		t.Fatalf("the append stored version %d, want %d: the prune's rest did not run with its writes",
			stored, ceiling+1)
	}
	var checkpoints int
	if err := service.store.Pool.QueryRow(ctx,
		`select count(*) from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&checkpoints); err != nil {
		t.Fatalf("count the document's checkpoints: %v", err)
	}
	if checkpoints != 0 {
		t.Fatalf("the append left the prune's checkpoint standing")
	}

	if failure := appendXidWindowFailure(recorder.recorded()); failure != "" {
		t.Fatal(failure)
	}
}

func appendXidWindowFailure(recorded []roundTrip) string {
	writes := slices.IndexFunc(recorded, func(trip roundTrip) bool {
		return !trip.prepare && slices.ContainsFunc(trip.sql, xidwindowtest.XidAssigningSQL)
	})
	if writes < 0 {
		return fmt.Sprintf("the append sent no write, so nothing here says where its xid window is:\n\t%s",
			strings.Join(roundTripLabels(recorded), "\n\t"))
	}
	trips := slices.DeleteFunc(slices.Clone(recorded), func(trip roundTrip) bool { return trip.conn != recorded[writes].conn })
	labels := roundTripLabels(trips)
	writing, committing := -1, -1
	for index, trip := range trips {
		if trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			if xidwindowtest.XidAssigningSQL(sql) && writing < 0 {
				writing = index
			}
			if oneLineSQL(sql) == "commit" {
				committing = index
			}
		}
	}
	if writing < 0 || committing < 0 {
		return fmt.Sprintf("the append sent no write and no commit, so nothing here says where its xid window is:\n\t%s",
			strings.Join(labels, "\n\t"))
	}
	if window, want := labels[writing:committing+1], []string{"the append's writes (one batch)", "the append's commit (one batch)"}; !slices.Equal(window, want) {
		return fmt.Sprintf("the append holds a transaction id across round trips %d to %d, %q, want its writes and then its commit alone, %q:\n\t%s",
			writing+1, committing+1, window, want, strings.Join(labels, "\n\t"))
	}
	return ""
}
