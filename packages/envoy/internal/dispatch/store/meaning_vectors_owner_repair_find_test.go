package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const windowsOfThreeReads = 2*meaningVectorOwnerComparePage + 1

func claimedRepair(t *testing.T, ctx context.Context, db *Store) *meaningVectorOwnerRepair {
	t.Helper()
	repair, _, err := meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real()}.claim(ctx, nil, time.Now().Add(time.Minute))
	if err != nil || repair == nil {
		t.Fatalf("claim the oldest repair: %v, %v", repair, err)
	}
	return repair
}

func foundRepair(t *testing.T, ctx context.Context, db *Store) *meaningVectorOwnerRepair {
	t.Helper()
	repair := claimedRepair(t, ctx, db)
	if err := (meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real()}).find(ctx, repair, time.Now().Add(time.Minute)); err != nil || len(repair.stale)+len(repair.differ) == 0 {
		t.Fatalf("find what to repair: %v, %d stale and %d different", err, len(repair.stale), len(repair.differ))
	}
	return repair
}

func finishTurn(t *testing.T, ctx context.Context, db *Store, repair *meaningVectorOwnerRepair) {
	t.Helper()
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real(), hold: time.Minute, turn: time.Minute}
	if done, err := repairs.takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("the turn ends with done = %t, %v; want it done", done, err)
	}
}

type statementTracer func(sql string)

func (before statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	before(data.SQL)
	return ctx
}

func (statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type repairTracer struct {
	before func(ctx context.Context, conn *pgx.Conn, sql string)
	after  func(err error)
}

func (tracer repairTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tracer.before(ctx, conn, data.SQL)
	return ctx
}

func (tracer repairTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	tracer.after(data.Err)
}

const (
	readOfPreparedTransactions = "from pg_prepared_xacts"
	readOfTheOwner             = "array_agg(v.project_key"
	comparisonOfAPage          = "array_agg(page.id order by page.id)"
	questionForSources         = "cross join lateral (select from public.embeddings"
	writeOfACopy               = "insert into public.meaning_vectors as v"
	endOfARepair               = "delete from public.meaning_vectors_owner_repairs where id"
)

func tracedPool(t *testing.T, db *Store, before statementTracer) *Pool {
	t.Helper()
	return tracedBy(t, db, before, nil)
}

func tracedBy(t *testing.T, db *Store, tracer pgx.QueryTracer, settings map[string]string) *Pool {
	t.Helper()
	config := db.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	config.ConnConfig.Tracer = tracer
	maps.Copy(config.ConnConfig.RuntimeParams, settings)
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the connection of the traced pool to come back", pool.Close) })
	return NewPool(pool)
}

func withoutLimits(ctx context.Context, conn *pgx.Conn, sql string) {
	if strings.Contains(sql, writeOfACopy) || strings.Contains(sql, "delete from public.meaning_vectors v") {
		_ = conn.PgConn().Exec(ctx, `set local lock_timeout = 0; set local statement_timeout = 0`).Close()
	}
}

func unhurriedConnection(t *testing.T, db *Store) (*Pool, uint32) {
	t.Helper()
	pool := tracedBy(t, db, repairTracer{before: withoutLimits, after: func(error) {}}, nil)
	return pool, pidOfPool(t, pool)
}

func pidOfPool(t *testing.T, oneConnection *Pool) uint32 {
	t.Helper()
	var pid uint32
	if err := oneConnection.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

func seedOtherDocuments(t *testing.T, ctx context.Context, db *Store, windows int) {
	t.Helper()
	execFixture(t, ctx, db, "leave both tables without statistics", `alter table embeddings set (autovacuum_enabled = off); alter table meaning_vectors_default set (autovacuum_enabled = off)`)
	execFixture(t, ctx, db, "make many sources quick to write", `drop index embeddings_cosine, embeddings_cosine_issue, embeddings_cosine_ask_part, embeddings_cosine_message_block`)
	of := `md5((n / 20)::text)::uuid || '#b' || n from generate_series(1, ` + strconv.Itoa(windows) + `) n`
	withoutTriggers(t, ctx, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		select 'document_block', id, 'test', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now() from (select `+of+`) other(id)`)
	withoutTriggers(t, ctx, db, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'document_block', id, split_part(id, '#', 1), 'user', 'first', array_fill(0.01::real, array[1536])::halfvec(1536) from (select `+of+`) other(id)`)
}

func TestAnOwnerOfManyWindowsIsDoneInOneTurn(t *testing.T) {
	t.Parallel()
	for name, wrong := range map[string]string{
		"with nothing to repair":                         "none",
		"with the copy of its last window alone missing": repairedDocument + "#b" + strconv.Itoa(windowsOfThreeReads),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOtherDocuments(t, ctx, db, 1000)
			seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
			execFixture(t, ctx, db, "make every copy right but one", `with missing as (delete from meaning_vectors where id = $2)
				update meaning_vectors set model = 'second' where owner_id = $1 and id <> $2`, repairedDocument, wrong)
			seedOwnerToRepair(t, ctx, db, documentBehind, 1)
			repairs := meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real(), hold: time.Nanosecond, turn: time.Nanosecond}
			if done, err := repairs.takeTurn(ctx, claimedRepair(t, ctx, db), time.Now().Add(time.Minute)); err != nil || !done {
				t.Errorf("the first turn of the owner of %d windows ends with done = %t, %v; want it done", windowsOfThreeReads, done, err)
			}
			if copies := copiesOf(t, db, repairedDocument, "second"); copies != windowsOfThreeReads {
				t.Errorf("after its first turn the owner has %d right copies, want %d", copies, windowsOfThreeReads)
			}
			repairRun(t, db, 1, 1)
			if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
				t.Errorf("the next turn repaired %d copies of the owner behind, want 1", copies)
			}
		})
	}
}

type readRelation struct{ table, name string }

type readsOfItsOwn struct {
	t            *testing.T
	inside       bool
	begun, total map[readRelation]int
}

const countersOfTheTransaction = `select of_table.id::text, c.relname || case c.relkind when 'i' then '' else ' one after the other' end, pg_stat_get_xact_tuples_returned(c.oid)
	from unnest(array['public.embeddings', 'public.meaning_vectors_default']::regclass[]) of_table(id)
	join pg_class c on c.oid = of_table.id or c.oid in (select indexrelid from pg_index where indrelid = of_table.id)`

func (reads *readsOfItsOwn) counted(ctx context.Context, conn *pgx.Conn) map[readRelation]int {
	reads.t.Helper()
	rows, err := conn.Query(ctx, countersOfTheTransaction)
	if err != nil {
		reads.t.Fatal(err)
	}
	found := map[readRelation]int{}
	var relation readRelation
	var read int
	if _, err := pgx.ForEachRow(rows, []any{&relation.table, &relation.name, &read}, func() error { found[relation] = read; return nil }); err != nil {
		reads.t.Fatal(err)
	}
	return found
}

func (reads *readsOfItsOwn) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case data.SQL == countersOfTheTransaction || strings.HasPrefix(data.SQL, "begin"):
	case data.SQL == meaningVectorOwnerRepairBounds:
		reads.begun, reads.inside = reads.counted(ctx, conn), true
	case data.SQL == "commit":
		for relation, read := range reads.counted(ctx, conn) {
			reads.total[relation] += read - reads.begun[relation]
		}
		reads.inside = false
	case !reads.inside:
		reads.t.Errorf("the read sent %q outside its transactions, where nobody counts it", data.SQL)
	}
	return ctx
}

func (*readsOfItsOwn) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheReadOfAnOwnerReadsNoOtherOwner(t *testing.T) {
	t.Parallel()
	const others, versionsOfItsWindows = 2000, 2 * windowsOfThreeReads
	for _, plan := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, analyzed := range []bool{false, true} {
			t.Run(plan+map[bool]string{false: " without statistics", true: " with statistics"}[analyzed], func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				seedOtherDocuments(t, ctx, db, others)
				seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
				if analyzed {
					execFixture(t, ctx, db, "analyze the sources", `analyze embeddings`)
					execFixture(t, ctx, db, "analyze the copies", `analyze meaning_vectors`)
				}
				reads := &readsOfItsOwn{t: t, total: map[readRelation]int{}}
				pool := tracedBy(t, db, reads, map[string]string{"plan_cache_mode": plan, "max_parallel_workers_per_gather": "0"})
				repair := claimedRepair(t, ctx, db)
				if err := (meaningVectorOwnerRepairs{pool: pool, clock: clock.Real()}).find(ctx, repair, time.Now().Add(time.Minute)); err != nil || len(repair.differ) != windowsOfThreeReads {
					t.Fatalf("the read found %d different copies, %v; want %d", len(repair.differ), err, windowsOfThreeReads)
				}
				ofTable := map[string]int{}
				for relation, read := range reads.total {
					if ofTable[relation.table] += read; read > versionsOfItsWindows || read != 0 && strings.HasSuffix(relation.name, "one after the other") {
						t.Errorf("the read of an owner of %d windows in two versions read %d rows of %s, want no other owner's", windowsOfThreeReads, read, relation.name)
					}
				}
				for _, table := range []string{"embeddings", "meaning_vectors_default"} {
					if ofTable[table] < 2*windowsOfThreeReads {
						t.Errorf("control: the read's own transactions counted %d rows of %s and its indexes, want each of the %d windows twice", ofTable[table], table, windowsOfThreeReads)
					}
				}
			})
		}
	}
}

func TestTheTurnOfAnOwnerBeginsAfterItsRead(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 5)
	passClock := clocktest.New(time.Unix(0, 0))
	pool := tracedPool(t, db, func(sql string) {
		if strings.Contains(sql, readOfTheOwner) {
			passClock.Advance(2 * time.Hour)
		}
	})
	repairs := meaningVectorOwnerRepairs{pool: pool, clock: passClock, turn: time.Hour}
	if done, err := repairs.takeTurn(ctx, claimedRepair(t, ctx, db), passClock.Now().Add(24*time.Hour)); err != nil || !done {
		t.Errorf("the turn after a read that takes longer than a turn ends with done = %t, %v and %d of 5 copies repaired; want it done", done, err, copiesOf(t, db, repairedDocument, "second"))
	}
}

func TestAnOwnerUnderAnOpenWriteIsNotRead(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `update embeddings set model = 'third' where id = '`+repairedDocument+`#b01'`)
	reads := 0
	repairs := meaningVectorOwnerRepairs{pool: tracedPool(t, db, func(sql string) {
		if strings.Contains(sql, readOfTheOwner) {
			reads++
		}
	}), clock: clock.Real(), hold: time.Minute, turn: time.Minute, pass: time.Minute}
	if repaired, err := repairs.run(ctx, 1); err != nil || repaired != 1 {
		t.Errorf("the pass repaired %d owners, %v; want the one behind", repaired, err)
	}
	if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
		t.Errorf("the pass repaired %d copies of the owner behind the one under a write, want 1", copies)
	}
	if reads != 1 {
		t.Errorf("the pass read %d owners, want only the one behind", reads)
	}
	if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{repairedDocument}) {
		t.Errorf("after the pass the queue is %q, want the owner under a write", queued)
	}
}

func TestTheReadOfAnOwnerTakesPagesTogetherForAsLongAsABatch(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
	repair := claimedRepair(t, ctx, db)
	passClock := clocktest.New(time.Unix(0, 0))
	var statements []string
	pool := tracedPool(t, db, func(sql string) {
		switch {
		case strings.Contains(sql, comparisonOfAPage):
			passClock.Advance(100 * time.Millisecond)
			statements = append(statements, "page")
		case sql == "commit" && len(statements) != 0:
			statements = append(statements, "commit")
		}
	})
	if err := (meaningVectorOwnerRepairs{pool: pool, clock: passClock, hold: 150 * time.Millisecond}).find(ctx, repair, passClock.Now().Add(time.Hour)); err != nil || len(repair.differ) != windowsOfThreeReads {
		t.Fatalf("the read finds %d of %d windows to repair, %v", len(repair.differ), windowsOfThreeReads, err)
	}
	if want := []string{"page", "page", "commit", "page", "commit"}; !slices.Equal(statements, want) {
		t.Errorf("with 100 ms for a page the read of three pages sent %q, want %q: no transaction longer than 150 ms and a page", statements, want)
	}
}

func TestManyBusyOwnersLeaveThePassItsTimeForALongOneBehind(t *testing.T) {
	t.Parallel()
	const busyOwners, roundTrip = MeaningVectorOwnerRepairBatch - 1, 11 * time.Millisecond
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "queue owners that a writer will hold", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
		select 'issue', 'BUSY-' || n, clock_timestamp() from generate_series(1, $1::int) n`, busyOwners)
	seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:issue/BUSY-' || n, 0)) from generate_series(1, `+strconv.Itoa(busyOwners)+`) n`)
	passClock := clocktest.New(time.Unix(0, 0))
	began := passClock.Now()
	pool := tracedPool(t, db, func(string) { passClock.Advance(roundTrip) })
	execFixture(t, ctx, db, "make the long document right", `update meaning_vectors set model = 'second' where owner_id = $1`, repairedDocument)
	repairs := meaningVectorOwnerRepairs{pool: pool, clock: passClock, hold: 150 * time.Millisecond, turn: time.Second, pass: 50 * roundTrip}
	if repaired, err := repairs.run(ctx, MeaningVectorOwnerRepairBatch); err != nil || repaired != 0 {
		t.Errorf("a pass that is too short for the busy owners ended %d owners, %v; want none and no error", repaired, err)
	}
	if trips := passClock.Now().Sub(began) / roundTrip; trips > 55 {
		t.Errorf("a pass with time for 50 round trips took %d", trips)
	}
	began, repairs.pass = passClock.Now(), 7500*time.Millisecond
	if repaired, err := repairs.run(ctx, MeaningVectorOwnerRepairBatch); err != nil || repaired != 2 {
		t.Errorf("behind %d busy owners the pass ended %d owners, %v; want both", busyOwners, repaired, err)
	}
	if trips := passClock.Now().Sub(began) / roundTrip; trips > 2*busyOwners {
		t.Errorf("the pass took %d round trips, want one for each of the %d busy owners and at most as many for all else", trips, busyOwners)
	}
	if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id like 'BUSY-%'`); queued != busyOwners {
		t.Errorf("after the pass %d busy owners are queued, want all %d", queued, busyOwners)
	}
}

func TestAnOwnerWhoseReadMeetsALockedTableKeepsItsPlace(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	entry := func() (times string) {
		if err := db.Pool.QueryRow(ctx, `select id || ' ' || queued_at || ' ' || seen_at from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument).Scan(&times); err != nil {
			t.Fatal(err)
		}
		return times
	}
	before := entry()
	var attach pgx.Tx
	pool := tracedPool(t, db, func(sql string) {
		switch {
		case attach == nil && strings.Contains(sql, readOfTheOwner):
			var err error
			if attach, err = db.Pool.Begin(ctx); err != nil {
				t.Fatal(err)
			}
			readerSQL(t, attach, `lock table public.meaning_vectors_default in access exclusive mode`)
		case attach != nil && sql == "rollback":
			_ = attach.Rollback(ctx)
		}
	})
	if repaired, err := (meaningVectorOwnerRepairs{pool: pool, clock: clock.Real(), hold: time.Minute, turn: time.Minute, pass: time.Minute}).run(ctx, 1); err != nil || repaired != 1 {
		t.Errorf("a pass for one owner whose first read meets a locked table repaired %d, %v; want the owner behind", repaired, err)
	}
	if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{repairedDocument}) {
		t.Fatalf("after the pass the queue is %q, want the owner whose read met the lock", queued)
	}
	if after := entry(); after != before {
		t.Errorf("after the pass the entry stands at %s, want it where it was, at %s", after, before)
	}
}

func TestAReadThatThePassCutsOff(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name string
		left time.Duration
		want error
	}{
		{"had half of the pass", 30 * time.Minute, errMeaningVectorReadCutOff},
		{"had less than half of it", 30*time.Minute - time.Nanosecond, errMeaningVectorOwnerKeepsPlace},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
			passClock := clocktest.New(time.Unix(0, 0))
			pool := tracedPool(t, db, func(sql string) {
				if strings.Contains(sql, readOfTheOwner) {
					passClock.Advance(read.left)
				}
			})
			repairs := meaningVectorOwnerRepairs{pool: pool, clock: passClock, pass: time.Hour}
			if done, err := repairs.takeTurn(ctx, claimedRepair(t, ctx, db), passClock.Now().Add(read.left)); done || !errors.Is(err, read.want) {
				t.Errorf("the turn whose read is cut off ends with done = %t, %v; want %v", done, err, read.want)
			}
		})
	}
}

func TestAnOwnerWhoseReadIsCutOffGoesFirstOnceAndThenLast(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for _, document := range []string{repairedDocument, documentBehind, documentLast} {
		seedOwnerToRepair(t, ctx, db, document, 1)
	}
	passClock := clocktest.New(time.Unix(0, 0))
	pool := tracedPool(t, db, func(sql string) {
		if strings.Contains(sql, readOfTheOwner) {
			passClock.Advance(40 * time.Minute)
		}
	})
	for _, pass := range []struct {
		name             string
		length           time.Duration
		repaired, errors int
		left             []string
	}{
		{"the first pass, which ends in the second read", time.Hour, 1, 0, []string{documentBehind, documentLast}},
		{"the pass that this read fills", 40 * time.Minute, 0, 1, []string{documentLast, documentBehind}},
		{"a pass with time for both", 24 * time.Hour, 2, 0, nil},
	} {
		repaired, err := meaningVectorOwnerRepairs{pool: pool, clock: passClock, turn: time.Hour, pass: pass.length}.run(ctx, 10)
		named := 0
		if err != nil {
			named = strings.Count(err.Error(), documentBehind)
		}
		if queued := queuedOwners(t, ctx, db); repaired != pass.repaired || named != pass.errors || !slices.Equal(queued, pass.left) {
			t.Errorf("%s repaired %d owners, %v, and left %q; want %d, %d errors that name the owner, and %q", pass.name, repaired, err, queued, pass.repaired, pass.errors, pass.left)
		}
	}
}

// TestAPassRepairsNoMoreOwnersThanItsLimit: the clock stands still, so that the limit ends the pass and
// not the time of a busy host.
func TestAPassRepairsNoMoreOwnersThanItsLimit(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "queue one owner more than a pass takes", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
		select 'issue', 'missing-' || n, clock_timestamp() from generate_series(1, $1::int) n`, MeaningVectorOwnerRepairBatch+1)
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, clock: clocktest.New(time.Unix(0, 0)), hold: 150 * time.Millisecond, turn: time.Second, pass: 7500 * time.Millisecond}
	for _, want := range []int{MeaningVectorOwnerRepairBatch, 1} {
		if repaired, err := repairs.runBefore(ctx, time.Time{}, MeaningVectorOwnerRepairBatch); err != nil || repaired != want {
			t.Fatalf("a pass repairs %d owners, %v; want %d", repaired, err, want)
		}
	}
	if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); queued != 0 {
		t.Errorf("after both passes %d owners are queued, want none", queued)
	}
}

func TestTheClaimLooksAtNoMoreThanTheNextEntries(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "queue others and then the owner again", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
		select case when n = $1::int then 'document_block' else 'issue' end, case when n = $1::int then $2 else 'none-' || n end, clock_timestamp() from generate_series(1, $1::int) n order by n`, meaningVectorRepairsLookedAt, repairedDocument)
	if repair := claimedRepair(t, ctx, db); repair.owner != repairedDocument || len(repair.entries) != 1 {
		t.Errorf("the claim takes %d entries of %s, want its oldest one and none behind the %d that a claim looks at", len(repair.entries), repair.owner, meaningVectorRepairsLookedAt)
	}
}

func TestAnOwnerWithNothingToRepairWaitsForNoWriter(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "make its copy right", `update meaning_vectors set model = 'second' where owner_id = $1`, repairedDocument)
	repair := claimedRepair(t, ctx, db)
	if err := (meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real()}).find(ctx, repair, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `update embeddings set model = 'third' where id = '`+repairedDocument+`#b01'`)
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real(), hold: time.Nanosecond, turn: time.Nanosecond}
	if done, err := repairs.takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
		t.Errorf("the turn beside a writer that came after the read ends with done = %t, %v; want it done", done, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if copies, left := copiesOf(t, db, repairedDocument, "third"), len(queuedOwners(t, ctx, db)); copies != 1 || left != 0 {
		t.Errorf("after the writer %d copies are as it wrote them and %d entries are left, want 1 and none", copies, left)
	}
}

func TestARepairEndsEveryEntryThatItsReadCovers(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	queue := func(entries int, seen string) {
		t.Helper()
		execFixture(t, ctx, db, "queue the owner", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) select 'document_block', $1, `+seen+` from generate_series(1, $2::int)`, repairedDocument, entries)
	}
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	queue(MeaningVectorOwnerRepairBatch-1, "clock_timestamp()")
	queue(1, "null")
	repair := claimedRepair(t, ctx, db)
	queue(1, "clock_timestamp()")
	finishTurn(t, ctx, db, repair)
	if left := queuedEntries(t, db); len(left) != 2 || holdsAny(left, repair.entries) {
		t.Errorf("after the repair the entries %d are left, want the one that no pass had seen and the one queued after the claim, and none of the %d claimed", left, len(repair.entries))
	}
}

func writtenCopy(t *testing.T, db *Store) string {
	t.Helper()
	var row string
	if err := db.Pool.QueryRow(context.Background(), `select coalesce(string_agg(model || ' ' || ctid || ' ' || xmin, ', '), 'none') from meaning_vectors where owner_id = $1`, repairedDocument).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestASourceRestoredAfterTheReadKeepsItsCopy(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed before the batch", true: "open during the batch"}[open], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
			withoutTriggers(t, ctx, db, `delete from embeddings where split_part(id, '#', 1) = '`+repairedDocument+`'`)
			repair := foundRepair(t, ctx, db)
			before := writtenCopy(t, db)
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := writer.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
				values ('document_block', $1, 'test', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now())`, repairedDocument+"#b01"); err != nil {
				t.Fatal(err)
			}
			if open {
				one, pid := singleConnection(t, db)
				ended := make(chan error, 1)
				go func() {
					_, err := meaningVectorOwnerRepairs{pool: one.Pool, clock: clock.Real(), hold: time.Minute}.batch(ctx, repair)
					ended <- err
				}()
				if err, early := awaitBlockedBy(t, db, BackendPID(writer), pid, ended); !early || !errors.Is(err, errMeaningVectorOwnerBusy) {
					t.Errorf("the batch beside the writer waits for it = %t, or answers %v; want the answer that the owner is busy", !early, err)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			finishTurn(t, ctx, db, repair)
			if after := writtenCopy(t, db); after != before {
				t.Errorf("after the repair the copy of the restored source is %s, want the one that was there: %s", after, before)
			}
		})
	}
}

func TestAMoveAfterTheReadLeavesEachCopyInItsProject(t *testing.T) {
	t.Parallel()
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "away from the copies", true: "to a copy that was wrong"}[back], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 3)
			if back {
				execFixture(t, ctx, db, "make the copies right", `update meaning_vectors set model = 'second' where owner_id = $1`, repairedDocument)
				execFixture(t, ctx, db, "leave copies in the other project too", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
					select 'MVTO', kind, id, owner_id, author_kind, model, embedding from meaning_vectors where owner_id = $1`, repairedDocument)
			}
			repair := foundRepair(t, ctx, db)
			execFixture(t, ctx, db, "move the document", `update artifacts set project_key = 'MVTO' where id = $1::uuid`, repairedDocument)
			finishTurn(t, ctx, db, repair)
			copies := func(project string) int {
				return repairCount(t, db, `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2 and model = 'second'`, project, repairedDocument)
			}
			if moved := copies("MVTO"); moved != 3 {
				t.Errorf("after the turn %d right copies stand in the new project, want 3", moved)
			}
			finishRepairs(t, ctx, db)
			if moved, left := copies("MVTO"), repairCount(t, db, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, repairedDocument); moved != 3 || left != 0 {
				t.Errorf("once the queue is empty %d right copies stand in the new project and %d in the old one, want 3 and none", moved, left)
			}
		})
	}
}

func TestACopyThatAWriterMadeRightAfterTheReadIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	repair := foundRepair(t, ctx, db)
	execFixture(t, ctx, db, "write the source", `update embeddings set model = 'third' where split_part(id, '#', 1) = $1`, repairedDocument)
	before := writtenCopy(t, db)
	finishTurn(t, ctx, db, repair)
	if after := writtenCopy(t, db); after != before || !strings.HasPrefix(after, "third ") {
		t.Errorf("after the repair the copy is %s, want it as the writer left it: %s", after, before)
	}
}
