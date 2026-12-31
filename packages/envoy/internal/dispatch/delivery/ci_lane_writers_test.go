package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// laneWriterNewerHold names the duty hold a test's writer of a newer generation holds the copy lane
// under: a name of its own, so this release's intake still takes its own hold and meets the newer
// writer only at TakeCILane.
const laneWriterNewerHold = "delivery-intake-dispatch-ci-copies-g2"

// laneWriterLockOnly is this release's writer of the copy lane that holds the lane under the lane
// lock alone, as watchCIPosition takes it.
var laneWriterLockOnly = cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration}

// laneWriterOldRecreation is the position write of #13897's watch (722b0eac,
// ci_event_intake_gaps.go) when it finds the stream re-created: it rewrites the position, its
// publish time included, and knows nothing of the publish provenance columns.
const laneWriterOldRecreation = `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 or $9 then $7 else last_commit_at end
			where durable = $1 and worker = 0`

// laneWriterRecord is the copy lane's row of ci_lane_writers; found is false when there is none.
type laneWriterRecord struct {
	found      bool
	generation int64
	writer     string
	holder     *uuid.UUID
	holdName   *string
	takenAt    time.Time
}

func (r laneWriterRecord) String() string {
	if !r.found {
		return "no record"
	}
	holder, holdName := "null", "null"
	if r.holder != nil {
		holder = r.holder.String()
	}
	if r.holdName != nil {
		holdName = *r.holdName
	}
	return fmt.Sprintf("generation %d, writer %s, holder %s, hold %s, taken at %s", r.generation, r.writer, holder, holdName,
		r.takenAt.UTC().Format(time.RFC3339Nano))
}

// names says whether the record names generation, writer, holder and hold (uuid.Nil and "": none).
func (r laneWriterRecord) names(generation int64, writer string, holder uuid.UUID, hold string) bool {
	holderMatches := r.holder == nil && holder == uuid.Nil || r.holder != nil && *r.holder == holder
	holdMatches := r.holdName == nil && hold == "" || r.holdName != nil && *r.holdName == hold
	return r.found && r.generation == generation && r.writer == writer && holderMatches && holdMatches
}

func queryLaneWriterRecord(ctx context.Context, q store.Queryer) (laneWriterRecord, error) {
	var r laneWriterRecord
	err := q.QueryRow(ctx, `select generation, writer, holder, hold_name, taken_at from ci_lane_writers where lane = $1`,
		bus.DispatchCICopiesPosition).Scan(&r.generation, &r.writer, &r.holder, &r.holdName, &r.takenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return laneWriterRecord{}, nil
	}
	r.found = err == nil
	return r, err
}

func readLaneWriterRecord(t *testing.T, ctx context.Context, q store.Queryer) laneWriterRecord {
	t.Helper()
	r, err := queryLaneWriterRecord(ctx, q)
	if err != nil {
		t.Fatalf("read the copy lane's writer record: %v", err)
	}
	return r
}

func laneWriterExec(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
}

// laneWriterHold stores a duty hold name of holder, live for an hour.
func laneWriterHold(t *testing.T, ctx context.Context, pool *store.Pool, name string, holder uuid.UUID) {
	t.Helper()
	laneWriterExec(t, ctx, pool, `insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + interval '1 hour')`, name, holder)
}

// holdLaneForNewerWriter records a writer of generation 2 for the copy lane, as a later release's
// intake records itself, holding the lane under the live duty hold laneWriterNewerHold of holder.
func holdLaneForNewerWriter(t *testing.T, ctx context.Context, pool *store.Pool, holder uuid.UUID) {
	t.Helper()
	laneWriterHold(t, ctx, pool, laneWriterNewerHold, holder)
	laneWriterExec(t, ctx, pool, `insert into ci_lane_writers (lane, generation, writer, holder, hold_name, taken_at)
		values ($1, $2, $3, $4, $5, now())
		on conflict (lane) do update set generation = excluded.generation, writer = excluded.writer, holder = excluded.holder,
			hold_name = excluded.hold_name, taken_at = excluded.taken_at`,
		bus.DispatchCICopiesPosition, cievents.CILaneGeneration+1, cievents.CILaneIntake, holder, laneWriterNewerHold)
}

// laneWriterBind is a first watch's reading of the copy lane on epoch 1: copies 1..5, every one
// acknowledged, so the position starts at 5.
func laneWriterBind(now time.Time) ciStreamReading {
	return ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5, now: now}
}

// laneWriterPrefix is a later reading of epoch 1 whose first retained copy is 9: copies 6..8 left the
// stream unread, a metadata prefix with a work row of its own.
func laneWriterPrefix(now time.Time) ciStreamReading {
	return ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true, firstSeq: 9, lastSeq: 12, ackFloor: 5, now: now}
}

// laneWriterWatch runs the copy lane's watch as writer over reading, and says whether the watch
// called its read callback.
func laneWriterWatch(ctx context.Context, pool *store.Pool, writer cievents.CILaneWriter, reading ciStreamReading) (bool, error) {
	read := false
	_, _, err := watchCIPositionAs(ctx, pool, bus.DispatchCICopiesPosition, writer, ciLaneMemory{}, func(context.Context, ciPosition) (ciStreamReading, error) {
		read = true
		return reading, nil
	}, reading.now)
	return read, err
}

func laneWriterBound(t *testing.T, ctx context.Context, pool *store.Pool, now time.Time) {
	t.Helper()
	if _, err := laneWriterWatch(ctx, pool, laneWriterLockOnly, laneWriterBind(now)); err != nil {
		t.Fatalf("bind the copy lane: %v", err)
	}
}

// laneWriterTake takes the copy lane as w in a transaction of its own (cievents.TakeCILane).
func laneWriterTake(ctx context.Context, pool *store.Pool, w cievents.CILaneWriter) (int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	prior, err := cievents.TakeCILane(ctx, tx, w)
	if err != nil {
		return prior, err
	}
	return prior, tx.Commit(ctx)
}

// laneWriterApply records the apply of copy seq of epoch 1, published at published, as the intake's
// commit does (cievents.RecordApplied), which also records the position's publish provenance.
func laneWriterApply(t *testing.T, ctx context.Context, pool *store.Pool, seq uint64, published time.Time) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := cievents.RecordApplied(ctx, tx, bus.DispatchCICopiesPosition, 1, seq, published); err != nil {
		t.Fatalf("apply copy %d: %v", seq, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// laneWriterRows counts every gap row and every work row.
func laneWriterRows(t *testing.T, ctx context.Context, pool *store.Pool) (gaps, work int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select (select count(*) from ci_event_gaps), (select count(*) from ci_loss_recovery)`).Scan(&gaps, &work); err != nil {
		t.Fatal(err)
	}
	return gaps, work
}

// laneWriterPrefixRows reads the metadata prefix 6..8 of epoch 1: its gap row's gap_from, and its
// work row's phase and unknown_reason.
func laneWriterPrefixRows(t *testing.T, ctx context.Context, pool *store.Pool) (from time.Time, phase, unknown string) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select g.gap_from, l.phase, l.unknown_reason
		from ci_event_gaps g join ci_loss_recovery l using (stream_epoch, first_seq, last_seq)
		where g.stream_epoch = 1 and g.first_seq = 6 and g.last_seq = 8 and not g.unmeasured`).Scan(&from, &phase, &unknown); err != nil {
		t.Fatalf("read the metadata prefix 6..8 and its work row: %v", err)
	}
	return from, phase, unknown
}

// An older writer of the copy lane writes nothing while a writer of a newer generation holds the lane
// on a live duty hold that is not its own: the watch returns ErrCILaneHeldByNewerWriter before it
// reads the stream, stores no gap row and no work row, and leaves the writer record and the position
// as they were. Both shapes of this release's watch are refused: one that holds the lane under the
// lane lock alone, and the intake's, under its own live hold.
// Mutants: never refuse (never-refuse: the prefix 6..8 and its work row are stored and the record
// names generation 1; fails); the lane taken after the read callback (record-after-read: the
// refused watch read the stream; fails).
func TestAnOlderCILaneWriterWritesNothingWhileANewerOneHoldsTheLane(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		holder uuid.UUID
	}{
		{"a writer that holds the lane under the lane lock alone", uuid.Nil},
		{"the intake under its own live hold", uuid.New()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			base := time.Now().UTC().Truncate(time.Second)
			laneWriterBound(t, ctx, pool, base)
			holdLaneForNewerWriter(t, ctx, pool, uuid.New())
			writer := laneWriterLockOnly
			if tc.holder != uuid.Nil {
				writer.Holder, writer.HoldName = tc.holder, intakeHoldName(bus.DispatchCICopiesPosition)
				laneWriterHold(t, ctx, pool, writer.HoldName, tc.holder)
			}
			record := readLaneWriterRecord(t, ctx, pool)
			position, err := readCIPosition(ctx, pool, bus.DispatchCICopiesPosition, false)
			if err != nil || !position.stored {
				t.Fatalf("control: the bound position is %+v (%v), want a stored position", position, err)
			}
			read, err := laneWriterWatch(ctx, pool, writer, laneWriterPrefix(base.Add(10*time.Minute)))
			if !errors.Is(err, cievents.ErrCILaneHeldByNewerWriter) {
				t.Errorf("the older writer's watch answered %v, want %v", err, cievents.ErrCILaneHeldByNewerWriter)
			}
			if read {
				t.Error("the refused watch read the stream; a writer takes the lane before it reads a copy")
			}
			if gaps, work := laneWriterRows(t, ctx, pool); gaps != 0 || work != 0 {
				t.Errorf("the refused watch left %d gap rows and %d work rows, want none", gaps, work)
			}
			if got := readLaneWriterRecord(t, ctx, pool); got.String() != record.String() {
				t.Errorf("the refused watch changed the writer record from %s to %s", record, got)
			}
			if got, err := readCIPosition(ctx, pool, bus.DispatchCICopiesPosition, false); err != nil || got != position {
				t.Errorf("the refused watch changed the position from %+v to %+v (%v)", position, got, err)
			}
		})
	}
}

// Once the newer writer's hold is released or has expired, the older writer takes the copy lane and
// writes: its watch stores the prefix 6..8 and its work row, and the record names its own generation,
// 1, lower than the one it replaced, with no hold (it holds the lane under the lane lock alone).
// Mutant: a recorded newer generation refuses whatever its hold (refuse-without-live-hold: the watch
// is refused; fails).
func TestAnOlderCILaneWriterTakesTheLaneOnceTheNewerHoldEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, end string }{
		{"released", `delete from duty_holds where name = $1`},
		{"expired", `update duty_holds set expires_at = clock_timestamp() - interval '1 second' where name = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			base := time.Now().UTC().Truncate(time.Second)
			laneWriterBound(t, ctx, pool, base)
			holdLaneForNewerWriter(t, ctx, pool, uuid.New())
			laneWriterExec(t, ctx, pool, tc.end, laneWriterNewerHold)
			read, err := laneWriterWatch(ctx, pool, laneWriterLockOnly, laneWriterPrefix(base.Add(10*time.Minute)))
			if err != nil || !read {
				t.Fatalf("the older writer's watch after the newer hold %s answered %v (read the stream: %t), want nil", tc.name, err, read)
			}
			if gaps, work := laneWriterRows(t, ctx, pool); gaps != 1 || work != 1 {
				t.Errorf("the watch stored %d gap rows and %d work rows, want the prefix 6..8 and its work row", gaps, work)
			}
			if got := readLaneWriterRecord(t, ctx, pool); !got.names(cievents.CILaneGeneration, cievents.CILaneIntake, uuid.Nil, "") {
				t.Errorf("the writer record is %s, want generation %d, writer %s, no hold", got, cievents.CILaneGeneration, cievents.CILaneIntake)
			}
		})
	}
}

// A writer of a newer generation reads, from TakeCILane, the generation recorded before its take:
// this release's 1, which tells it an older release held the lane since it last wrote. The record
// then names the newer writer: its generation, its holder and its hold.
// Mutant: TakeCILane answers 0 (prior-zero; fails).
func TestANewerCILaneWriterReadsTheOlderGeneration(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	laneWriterBound(t, ctx, pool, time.Now().UTC().Truncate(time.Second))
	if record := readLaneWriterRecord(t, ctx, pool); !record.names(cievents.CILaneGeneration, cievents.CILaneIntake, uuid.Nil, "") {
		t.Fatalf("control: after this release's bind the writer record is %s, want generation %d", record, cievents.CILaneGeneration)
	}
	holder := uuid.New()
	laneWriterHold(t, ctx, pool, laneWriterNewerHold, holder)
	newer := cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration + 1, Holder: holder,
		HoldName: laneWriterNewerHold}
	prior, err := laneWriterTake(ctx, pool, newer)
	if err != nil || prior != cievents.CILaneGeneration {
		t.Errorf("the newer writer's take answered generation %d (%v), want the older generation %d", prior, err, cievents.CILaneGeneration)
	}
	if got := readLaneWriterRecord(t, ctx, pool); !got.names(newer.Generation, newer.Writer, holder, laneWriterNewerHold) {
		t.Errorf("after the newer writer's take the record is %s, want generation %d held by %s under %s", got, newer.Generation, holder,
			laneWriterNewerHold)
	}
}

// The CI intake records its writer before its first fetch: when its first watch (the bind's) has
// returned, no fetch has run and the copy lane's record names generation 1, writer intake, the
// intake's holder and its hold delivery-intake-dispatch-ci-copies. The intake then fetches.
// Mutant: the intake's writer without its holder (intake-writer-without-holder: the record names no
// holder and no hold; fails).
func TestTheCIIntakeRecordsItsWriterBeforeItsFirstFetch(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	ctx := t.Context()
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	type firstWatch struct {
		fetches int64
		record  laneWriterRecord
		err     error
	}
	seen := make(chan firstWatch, 1)
	var once sync.Once
	watched := func() {
		r.watches.Add(1)
		once.Do(func() {
			fetches := r.fetches.Load()
			record, err := queryLaneWriterRecord(ctx, r.pool)
			seen <- firstWatch{fetches: fetches, record: record, err: err}
		})
	}
	setWatched(t, r.tuning, &watched)
	intake, _ := r.startLane(bus.DispatchCIDurable)
	first := testwait.Receive(t, "the copy intake's first watch", seen)
	if first.err != nil {
		t.Fatalf("read the writer record at the intake's first watch: %v", first.err)
	}
	if first.fetches != 0 {
		t.Errorf("%d fetches ran before the intake's first watch returned, want 0", first.fetches)
	}
	const hold = "delivery-intake-dispatch-ci-copies"
	if hold != intakeHoldName(bus.DispatchCICopiesPosition) {
		t.Fatalf("the copy intake's hold is %s, want %s", intakeHoldName(bus.DispatchCICopiesPosition), hold)
	}
	if !first.record.names(cievents.CILaneGeneration, cievents.CILaneIntake, intake.holder, hold) {
		t.Errorf("at the intake's first watch the writer record is %s, want generation %d, writer %s, holder %s, hold %s",
			first.record, cievents.CILaneGeneration, cievents.CILaneIntake, intake.holder, hold)
	}
	testwait.Until(t, "the copy intake's first fetch", func() (int64, bool) {
		fetches := r.fetches.Load()
		return fetches, fetches > 0
	})
}

// A CI intake refused by a newer holder fetches nothing: while a writer of generation 2 holds the copy
// lane on a live hold, each of the intake's binds ends at its watch's refusal, so after two watches no
// fetch has run, no position is stored, the record still names the newer writer, and the intake's
// log names the refusal. Control: once the newer hold ends, the intake binds, records itself and
// fetches.
// Mutant: never refuse (never-refuse: the intake fetches; fails).
func TestACIIntakeRefusedByANewerHolderFetchesNothing(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	ctx := t.Context()
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	holdLaneForNewerWriter(t, ctx, r.pool, uuid.New())
	record := readLaneWriterRecord(t, ctx, r.pool)
	intake, _ := r.startLane(bus.DispatchCIDurable)
	testwait.Until(t, "two watches of the refused copy intake", func() (int64, bool) {
		watches := r.watches.Load()
		return watches, watches >= 2
	})
	if fetches := r.fetches.Load(); fetches != 0 {
		t.Errorf("the refused intake ran %d fetches, want 0", fetches)
	}
	if position, err := readCIPosition(ctx, r.pool, bus.DispatchCICopiesPosition, false); err != nil || position.stored {
		t.Errorf("the refused intake stored the position %+v (%v), want none", position, err)
	}
	if got := readLaneWriterRecord(t, ctx, r.pool); got.String() != record.String() {
		t.Errorf("the refused intake changed the writer record from %s to %s", record, got)
	}
	if logs := r.logs.String(); !strings.Contains(logs, cievents.ErrCILaneHeldByNewerWriter.Error()) {
		t.Errorf("the intake's log does not name the refusal %q:\n%s", cievents.ErrCILaneHeldByNewerWriter, logs)
	}
	laneWriterExec(t, ctx, r.pool, `delete from duty_holds where name = $1`, laneWriterNewerHold)
	testwait.Until(t, "the copy intake's first fetch once the newer hold ended", func() (int64, bool) {
		fetches := r.fetches.Load()
		return fetches, fetches > 0
	})
	hold := intakeHoldName(bus.DispatchCICopiesPosition)
	if got := readLaneWriterRecord(t, ctx, r.pool); !got.names(cievents.CILaneGeneration, cievents.CILaneIntake, intake.holder, hold) {
		t.Errorf("control: once the newer hold ended the writer record is %s, want generation %d, writer %s, holder %s, hold %s",
			got, cievents.CILaneGeneration, cievents.CILaneIntake, intake.holder, hold)
	}
}

// A take of the copy lane that finds an older generation recorded, or none, clears the copy
// position's publish provenance (last_applied_published_epoch and last_applied_published_bound null),
// so the next watch's metadata prefix 6..8 has an unknown bound: its gap row starts at the epoch's
// creation time and its work row is unknown, publish_bound_unknown. A take that finds its own
// generation keeps the provenance, and the prefix starts at the applied copy's publish time T5,
// waiting. The take answers the generation it found.
// Mutants: the clear skipped (skip-provenance-clear: the prefix starts at T5 after an older
// generation or none; fails); TakeCILane answers 0 (prior-zero: the take of this generation answers
// 0; fails).
func TestTakingTheCILaneFromAnOlderGenerationClearsThePublishProvenance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		record  string // the change to the record the bind wrote, before the take
		prior   int64
		cleared bool
	}{
		{"this generation", "", cievents.CILaneGeneration, false},
		{"no record", `delete from ci_lane_writers where lane = $1`, 0, true},
		{"an older generation", `update ci_lane_writers set generation = 0 where lane = $1`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			base := time.Now().UTC().Truncate(time.Second)
			t5 := base.Add(time.Minute)
			laneWriterBound(t, ctx, pool, base)
			laneWriterApply(t, ctx, pool, 5, t5)
			if position, err := readCIPosition(ctx, pool, bus.DispatchCICopiesPosition, false); err != nil || !position.publishedKnown ||
				!position.lastAppliedPublishedAt.Equal(t5) {
				t.Fatalf("control: after the apply of copy 5 the position is %+v (%v), want its publish time %s known", position, err, t5)
			}
			if tc.record != "" {
				laneWriterExec(t, ctx, pool, tc.record, bus.DispatchCICopiesPosition)
			}
			prior, err := laneWriterTake(ctx, pool, cievents.CILaneWriter{Writer: cievents.CILaneRepair, Generation: cievents.CILaneGeneration})
			if err != nil || prior != tc.prior {
				t.Errorf("the take answered generation %d (%v), want %d", prior, err, tc.prior)
			}
			var epochCleared, boundCleared bool
			if err := pool.QueryRow(ctx, `select last_applied_published_epoch is null, last_applied_published_bound is null
				from ci_event_positions where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition).Scan(&epochCleared, &boundCleared); err != nil {
				t.Fatal(err)
			}
			if epochCleared != tc.cleared || boundCleared != tc.cleared {
				t.Errorf("after the take the publish epoch is cleared %t and the bound cleared %t, want both %t", epochCleared, boundCleared, tc.cleared)
			}
			if _, err := laneWriterWatch(ctx, pool, laneWriterLockOnly, laneWriterPrefix(base.Add(10*time.Minute))); err != nil {
				t.Fatalf("watch the prefix: %v", err)
			}
			from, phase, unknown := laneWriterPrefixRows(t, ctx, pool)
			wantFrom, wantPhase, wantUnknown := t5, "waiting", ""
			if tc.cleared {
				wantFrom, wantPhase, wantUnknown = time.UnixMicro(1), "unknown", cievents.CIPublishBoundUnknown
			}
			if !from.Equal(wantFrom) {
				t.Errorf("the prefix 6..8 starts at %s, want %s", from, wantFrom)
			}
			if phase != wantPhase || unknown != wantUnknown {
				t.Errorf("the prefix's work row is %s (%q), want %s (%q)", phase, unknown, wantPhase, wantUnknown)
			}
		})
	}
}

// A writer of this generation that holds the copy lane under the lane lock alone (Holder uuid.Nil,
// as the repair takes it) does not overwrite a live intake record of the same generation: the
// record keeps the intake's holder, hold and taken_at. Control: once the intake's hold has expired,
// the same take records the repair, with no hold.
// Mutant: a lock-only writer overwrites a live record (lock-only-overwrites; fails).
func TestALockOnlyCILaneWriterKeepsALiveIntakeRecord(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holder, hold := uuid.New(), intakeHoldName(bus.DispatchCICopiesPosition)
	takenAt := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	laneWriterHold(t, ctx, pool, hold, holder)
	laneWriterExec(t, ctx, pool, `insert into ci_lane_writers (lane, generation, writer, holder, hold_name, taken_at)
		values ($1, $2, $3, $4, $5, $6)`, bus.DispatchCICopiesPosition, cievents.CILaneGeneration, cievents.CILaneIntake, holder, hold, takenAt)
	record := readLaneWriterRecord(t, ctx, pool)
	repair := cievents.CILaneWriter{Writer: cievents.CILaneRepair, Generation: cievents.CILaneGeneration}
	if prior, err := laneWriterTake(ctx, pool, repair); err != nil || prior != cievents.CILaneGeneration {
		t.Errorf("the lock-only take answered generation %d (%v), want %d", prior, err, cievents.CILaneGeneration)
	}
	if got := readLaneWriterRecord(t, ctx, pool); got.String() != record.String() {
		t.Errorf("the lock-only take changed the live intake record from %s to %s", record, got)
	}
	laneWriterExec(t, ctx, pool, `update duty_holds set expires_at = clock_timestamp() - interval '1 second' where name = $1`, hold)
	if prior, err := laneWriterTake(ctx, pool, repair); err != nil || prior != cievents.CILaneGeneration {
		t.Fatalf("control: the lock-only take after the hold expired answered generation %d (%v), want %d", prior, err, cievents.CILaneGeneration)
	}
	if got := readLaneWriterRecord(t, ctx, pool); !got.names(cievents.CILaneGeneration, cievents.CILaneRepair, uuid.Nil, "") || got.takenAt.Equal(takenAt) {
		t.Errorf("control: after the intake's hold expired the record is %s, want generation %d, writer %s, no hold, taken now",
			got, cievents.CILaneGeneration, cievents.CILaneRepair)
	}
}

// POLL ruling B: a #13897 writer that rewrites the copy position within the epoch leaves the publish
// bound unknown. Step 1: the position on epoch 1 with copy 5 applied (cievents.RecordApplied),
// published at T5, so the flag holds (last_applied_published_epoch = stream_epoch and
// last_applied_published_bound = last_applied_published_at) and the record names generation 1.
// Step 2: #13897's watch writes its same-epoch recreation, as its statement at 722b0eac reads, for a
// metadata reading of epoch 1 whose last sequence 4 is below the fetched 5 and whose ack floor is 5:
// the sequences stay 5 and last_applied_published_at becomes the watch's time; it writes no writer
// record. Step 3: this release's intake (generation 1, under a hold of its own) watches a reading
// whose first copy is 9. Its metadata prefix 6..8 starts at the epoch's creation time (bound unknown)
// and its work row is unknown, publish_bound_unknown. Control: the same steps without step 2 give
// the prefix T5 and a waiting work row.
// Mutant: the flag without the bound comparison (flag-without-bound: after step 2 the flag still
// holds and the prefix starts at #13897's time; fails).
func TestAnOldWritersSameEpochShortReadLeavesThePublishBoundUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		oldWrite bool
	}{
		{"#13897's same-epoch recreation write", true},
		{"control: no older write", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			key := bus.DispatchCICopiesPosition
			base := time.Now().UTC().Truncate(time.Second)
			t5 := base.Add(time.Minute)
			bind := laneWriterBind(base)
			bind.ackFloor = 4
			if _, err := laneWriterWatch(ctx, pool, laneWriterLockOnly, bind); err != nil {
				t.Fatalf("bind the copy lane at copy 4: %v", err)
			}
			if err := recordCIFetch(ctx, pool, key, 1, 5, t5, t5); err != nil {
				t.Fatalf("fetch copy 5: %v", err)
			}
			laneWriterApply(t, ctx, pool, 5, t5)
			var flag bool
			var published time.Time
			if err := pool.QueryRow(ctx, `select coalesce(last_applied_published_epoch = stream_epoch
					and last_applied_published_bound = last_applied_published_at, false), last_applied_published_at
				from ci_event_positions where durable = $1 and worker = 0`, key).Scan(&flag, &published); err != nil {
				t.Fatal(err)
			}
			if !flag || !published.Equal(t5) {
				t.Fatalf("step 1: the flag holds %t with the publish time %s, want it holding at %s", flag, published, t5)
			}
			if position, err := readCIPosition(ctx, pool, key, false); err != nil || !position.publishedKnown {
				t.Fatalf("step 1: the position reads %+v (%v), want its publish time known", position, err)
			}
			if record := readLaneWriterRecord(t, ctx, pool); !record.found || record.generation != cievents.CILaneGeneration {
				t.Fatalf("step 1: the writer record is %s, want generation %d", record, cievents.CILaneGeneration)
			}
			if tc.oldWrite {
				oldAt := base.Add(5 * time.Minute)
				laneWriterExec(t, ctx, pool, laneWriterOldRecreation, key, int64(1), int64(5), int64(5), int64(7), oldAt, oldAt, true, false)
				if position, err := readCIPosition(ctx, pool, key, false); err != nil || position.publishedKnown ||
					!position.lastAppliedPublishedAt.Equal(oldAt) {
					t.Fatalf("step 2: the position reads %+v (%v), want the publish time %s, not known", position, err, oldAt)
				}
				if record := readLaneWriterRecord(t, ctx, pool); !record.found || record.generation != cievents.CILaneGeneration {
					t.Fatalf("step 2: the writer record is %s, want generation %d still", record, cievents.CILaneGeneration)
				}
			}
			intake := cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration, Holder: uuid.New(),
				HoldName: intakeHoldName(key)}
			// The intake's watch writes only while its duty hold is live and its own.
			laneWriterHold(t, ctx, pool, intake.HoldName, intake.Holder)
			if _, err := laneWriterWatch(ctx, pool, intake, laneWriterPrefix(base.Add(10*time.Minute))); err != nil {
				t.Fatalf("step 3: the intake's watch: %v", err)
			}
			from, phase, unknown := laneWriterPrefixRows(t, ctx, pool)
			wantFrom, wantPhase, wantUnknown := t5, "waiting", ""
			if tc.oldWrite {
				wantFrom, wantPhase, wantUnknown = time.UnixMicro(1), "unknown", cievents.CIPublishBoundUnknown
			}
			if !from.Equal(wantFrom) {
				t.Errorf("the metadata prefix 6..8 starts at %s, want %s", from, wantFrom)
			}
			if phase != wantPhase || unknown != wantUnknown {
				t.Errorf("the prefix's work row is %s (%q), want %s (%q)", phase, unknown, wantPhase, wantUnknown)
			}
		})
	}
}
