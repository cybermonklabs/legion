package docs

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The window probe's bounds.
//
// probeNameEvery is how often it names its set again: well inside vectorsets' namedGrace (ten
// minutes), past which a served build's drop takes a set no live process names.
//
// probePollEvery is how often it reads the set's marks and catalog row, the block-index lease's
// holders and the live server processes: the granularity of the arm's end and of the served
// loop's start wait.
//
// probeIdleBound is how long the mark count may stay unchanged before the probe stops and reports
// the marks left as owners the served loop could not window. The served loop ticks every
// blockIndexStep (2 s) while a batch is full and every BlockIndexReconcileInterval (30 s) once
// none is, and a tick that reaches the marked owners windows up to blockIndexWindowBatch of them,
// so the bound is twenty idle intervals, or three hundred steps, without a mark removed. It bounds
// a stall, not the drain of a healthy backlog.
//
// probeLeaseWait bounds the wait for the block-index lease before the preparation: the served
// loop holds it for one tick at a time, so a wait past it is a hang, not a tick. probeLeaseRetry
// is the pause between two tries.
//
// probeExamples is how many owner keys of each kind a failure names.
const (
	probeNameEvery  = 2 * time.Minute
	probePollEvery  = 5 * time.Second
	probeIdleBound  = 10 * time.Minute
	probeLeaseWait  = 10 * time.Minute
	probeLeaseRetry = time.Second
	probeExamples   = 5
)

// windowProbeServerLog names the served build's log, whose block-index lines the window probe
// counts over its lease hold and its window arm; empty, it reads none. In a copy run's Job the
// served build writes its log to the build's directory, which a script's arguments name {out}, so
// a script passes {out}/server.log (scripts/search-measure/copy_run_job.py: CopyJob.serve,
// CopyJob.run_script, CopyJob.placeholders).
var windowProbeServerLog = flag.String("window-probe-server-log", "",
	"the served build's log, whose block-index lines TestANewSetWindowsEveryOwnerOfTheCopy counts over its lease hold and its window arm")

// TestANewSetWindowsEveryOwnerOfTheCopy is the window probe: how long the served build's own
// block-index loop takes to give every owner of the database DISPATCH_BENCH_DATABASE_URL names, a
// copy of the corpus or the seed of cmd/dispatch-seed, its windows in a new set of text version 2,
// which the --estimate sum of a copy run leaves out. It runs beside that served build and drives
// no tick of its own.
//
// Its preparation is one pass under the block-index lease (BlockIndexLease), taken through
// duty.Exclusive as the served loop takes it, with no period: it registers a set of the new store
// under an identity no embedder has (vectorsets.Register), so no embedding call is made for it;
// runs the backfill, which marks every owner the window arm takes for the set
// (vectorsets.MarkOwners); and keeps each marked owner in a snapshot with whether it holds a
// current block, read from the tables the backfill reads (refs' setOwnerPages). The backfill
// commits page by page, so without the lease the served loop could window an owner of an early
// page and remove its mark before the snapshot read it. A goroutine names the set again every
// probeNameEvery from its registration on.
//
// It then frees the lease and observes, every probePollEvery: the set's marks and catalog row, the
// lease's holders and the live server processes, until no mark is left or none moved for
// probeIdleBound. It passes when no mark is left, every snapshot owner holding a current block has
// a row of the set, the set stayed live, and one server process of one build served the arm. An
// owner holding no current block gets no row, rightly (the window write deletes its mark and writes
// none, refs' windowsStatement), and is counted apart. A set recorded dropped, or whose catalog row
// is gone, refuses the run as no measurement. With -window-probe-server-log it counts the served
// build's block-index lines over the hold, where there must be none, and over the arm. It records
// the set dropped at its end, which a served build's drop then empties. It runs only with
// DISPATCH_BENCH_DATABASE_URL, so CI never runs it.
func TestANewSetWindowsEveryOwnerOfTheCopy(t *testing.T) {
	// Not parallel: a wall-clock measurement on a database of its own.
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a served copy of the corpus or the seeded database (the window probe); CI leaves it unset")
	}
	ctx := context.Background()
	// A stamp of the run's own names the set's identity, so that no earlier probe's set, nor any
	// embedder's, is taken, and the probe's two sessions in pg_stat_activity.
	stamp := time.Now().UTC().Format("20060102T150405.000")
	probe := &windowProbe{
		database: benchtime.OpenStore(t, databaseURL),
		setup: vectorsets.Setup{Current: &vectorsets.Key{
			Identity: "window-probe:" + stamp, TextVersion: itemblocks.TextTwo, Dimension: embed.DefaultDimension,
		}},
		leaseApplication: "window-probe-lease " + stamp,
	}
	leases := openProbeLeases(t, databaseURL, probe.leaseApplication)
	snapshot, err := probe.database.Pool.Dedicated(ctx, "window-probe-snapshot "+stamp)
	if err != nil {
		t.Fatalf("open the connection that holds the owner snapshot: %v", err)
	}
	testcleanup.Add(t, func() {
		if err := snapshot.Close(context.Background()); err != nil {
			t.Errorf("close the connection that holds the owner snapshot: %v", err)
		}
	})
	probe.snapshot = snapshot

	// A pass with no period reads and records none (duty.Exclusive, periodServed, recordPassOn),
	// so it costs the served loop no later pass. The lease is a try, not a queue, so the probe tries
	// again while a tick of the served loop holds it.
	var prepared error
	waitEnds := time.Now().Add(probeLeaseWait)
	for !duty.Exclusive(ctx, nil, leases, BlockIndexLease, time.Time{}, 0, func(ctx context.Context) {
		prepared = probe.prepare(ctx)
	}) {
		if time.Now().After(waitEnds) {
			t.Fatalf("another session held the lease %s for %s: the probe cannot prepare its set under it", BlockIndexLease, probeLeaseWait)
		}
		time.Sleep(probeLeaseRetry)
	}
	released := time.Now()
	// The naming stops before the drop is recorded: deferred calls run last in, first out.
	if probe.set.ID != 0 {
		defer probe.recordDropped(t)
	}
	if probe.naming != nil {
		defer probe.naming.end(t)
	}
	if prepared != nil {
		t.Fatalf("prepare the probe's set under the lease %s: %v", BlockIndexLease, prepared)
	}
	t.Logf("window probe lease hold: set=%d hold_start=%s hold_end=%s released=%s",
		probe.set.ID, probeTime(probe.holdStart), probeTime(probe.holdEnd), probeTime(released))
	t.Logf("%s: the backfill marked %d owners in %s, %d holding a current block and %d holding none; the snapshot took %s",
		probe.set, probe.marked, probe.backfill.Round(time.Millisecond), probe.currentBlock, probe.marked-probe.currentBlock,
		probe.snapshotted.Round(time.Millisecond))

	seen := probe.observe(ctx, t, released)
	probe.readMarks(ctx, t)
	kinds := probe.ownerKinds(ctx, t)

	var currentBlock, noBlock, withRows, windows, missing int64
	var missingByKind []string
	for _, kind := range kinds {
		currentBlock += kind.currentBlock
		noBlock += kind.noBlock
		withRows += kind.withRows
		windows += kind.windows
		missing += kind.missing
		t.Logf("%s: %d owners holding a current block and %d holding none; %d owners hold %d windows; %d owners holding a current block hold none",
			kind.kind, kind.currentBlock, kind.noBlock, kind.withRows, kind.windows, kind.missing)
		if kind.missing > 0 {
			missingByKind = append(missingByKind, fmt.Sprintf("%s %d (%s)", kind.kind, kind.missing, strings.Join(kind.examples, ", ")))
		}
	}
	windowed := probe.marked - seen.left
	arm := seen.armEnd.Sub(released)
	perMinute := 0.0
	if arm > 0 {
		perMinute = float64(windowed) / arm.Minutes()
	}
	startWait := "none"
	if !seen.firstMove.IsZero() {
		startWait = seen.firstMove.Sub(released).Round(time.Millisecond).String()
	}
	total := seen.armEnd.Sub(probe.backfillStart)
	t.Logf("%s: %d owners marked; the backfill %s; the served loop's start wait %s, from the lease's release to the first poll that found a mark removed, polled every %s; "+
		"%d owners windowed into %d windows over the arm's %s, %.0f owners a minute; %d owners not windowed; in all %s, from the backfill's start to the last window seen written: "+
		"an upper bound, since the backfill and the arm ran one after the other, where a served build's boot runs them at once",
		probe.set, probe.marked, probe.backfill.Round(time.Millisecond), startWait, probePollEvery,
		windowed, windows, arm.Round(time.Millisecond), perMinute, seen.left, total.Round(time.Millisecond))
	t.Logf("window probe result: set=%d marked=%d current_block=%d no_block=%d windowed=%d owners_with_rows=%d windows=%d not_windowed=%d missing_rows=%d "+
		"backfill=%s snapshot=%s start_wait=%s arm=%s total=%s owners_per_minute=%.0f",
		probe.set.ID, probe.marked, currentBlock, noBlock, windowed, withRows, windows, seen.left, missing,
		probe.backfill.Round(time.Millisecond), probe.snapshotted.Round(time.Millisecond), startWait, arm.Round(time.Millisecond),
		total.Round(time.Millisecond), perMinute)

	holders := slices.Sorted(maps.Keys(seen.holders))
	if len(holders) == 0 {
		holders = []string{"none read at any poll"}
	}
	t.Logf("the lease %s over the arm, read at %d polls: %s", BlockIndexLease, seen.polls, strings.Join(holders, "; "))
	t.Logf("the live server processes over the arm: %s", strings.Join(slices.Sorted(maps.Keys(seen.servers)), "; "))
	t.Logf("the probe ran no block-index tick: it held the lease %s only over its registration, its backfill and its snapshot, and freed it at %s",
		BlockIndexLease, probeTime(released))

	logRead := *windowProbeServerLog != ""
	var lines serverLogLines
	if logRead {
		lines, err = readServerLog(*windowProbeServerLog, probe.holdStart, probe.holdEnd, released, seen.armEnd)
		if err != nil {
			t.Errorf("read the served build's log %s: %v", *windowProbeServerLog, err)
		}
		t.Logf("the served build's log %s: %d lines with a time; %d block-index tick lines over the arm, from %s to %s, the first %q and the last %q; %d block-index lines while the probe held the lease",
			*windowProbeServerLog, lines.timed, lines.armTicks, probeTime(released), probeTime(seen.armEnd), lines.firstTick, lines.lastTick, len(lines.inHold))
	} else {
		t.Logf("the served build's log was not given (-window-probe-server-log), so its block-index tick lines are not read")
	}

	if seen.idle {
		t.Errorf("%d owners of %s are still marked after %s with no mark removed (%s): owners the served loop could not window, and a set holding such a mark is never filled",
			seen.left, probe.set, probeIdleBound, probe.markedKinds(ctx, t))
	}
	if missing > 0 {
		t.Errorf("%d owners that hold a current block have no row of %s (%s): a set missing their windows is not whole, as a document version the served build cannot read back leaves one",
			missing, probe.set, strings.Join(missingByKind, "; "))
	}
	switch commits := len(seen.commits); {
	case len(seen.servers) == 0:
		t.Errorf("no live server process was read over the arm, so nothing shows which process windowed %s", probe.set)
	case len(seen.servers) > 1 || commits > 1:
		t.Errorf("%d live server processes of %d builds were read over the arm: a second process could have worked the marks of %s",
			len(seen.servers), commits, probe.set)
	}
	if logRead {
		if lines.timed == 0 {
			t.Errorf("the served build's log %s holds no line with a time, so it is not that build's log", *windowProbeServerLog)
		}
		if len(lines.inHold) > 0 {
			t.Errorf("the served build's log shows %d block-index lines while the probe held the lease %s, so its loop ran a pass the lease should have kept out: %s",
				len(lines.inHold), BlockIndexLease, strings.Join(lines.inHold, " | "))
		}
	}
}

// windowProbe is one run of the window probe: what it reads through, and what its preparation
// leaves for the observation.
type windowProbe struct {
	database *store.Store
	// snapshot is the connection that holds window_probe_owners, a temporary table, for the
	// whole run.
	snapshot *pgx.Conn
	setup    vectorsets.Setup
	// leaseApplication is the application_name of the session duty.Exclusive takes the lease on,
	// by which the preparation finds that lease's lock in pg_locks.
	leaseApplication string

	set    vectorsets.Set
	naming *probeNaming
	// lockClass and lockObject are the lease's two keys as pg_locks shows them (classid and objid,
	// with objsubid 2), read off the probe's own session while it holds the lease, so the probe
	// copies no key of duty's.
	lockClass, lockObject int64
	holdStart, holdEnd    time.Time
	backfillStart         time.Time
	backfill, snapshotted time.Duration
	marked, currentBlock  int64
}

// prepare is the probe's pass under the block-index lease: it registers the set and starts its
// naming, reads the lease's lock off its own session, runs the backfill and keeps the snapshot.
// Nothing the served loop does can remove a mark while it runs, so the snapshot holds every owner
// the backfill marked.
func (p *windowProbe) prepare(ctx context.Context) error {
	p.holdStart = time.Now()
	sets, err := vectorsets.Register(ctx, p.database, p.setup)
	if err != nil {
		return fmt.Errorf("register the probe's vector set: %w", err)
	}
	p.set = *sets.State().Current
	p.naming = startProbeNaming(ctx, p.database, p.setup, p.set.ID)
	if err := p.readLeaseLock(ctx); err != nil {
		return err
	}
	p.backfillStart = time.Now()
	if err := vectorsets.MarkOwners(ctx, p.database); err != nil {
		return fmt.Errorf("the backfill of %s: %w", p.set, err)
	}
	p.backfill = time.Since(p.backfillStart)
	snapshotStarted := time.Now()
	if err := p.takeSnapshot(ctx); err != nil {
		return err
	}
	p.snapshotted = time.Since(snapshotStarted)
	p.holdEnd = time.Now()
	return nil
}

// leaseLockOfSession reads the lock of the lease named $2 that the session named $1 in
// pg_stat_activity holds: duty takes a lease as a two-key advisory lock, whose keys pg_locks shows
// as classid and objid with objsubid 2, the second key the hashtext of the lease's name (duty's
// leaseHeld reads it so).
const leaseLockOfSession = `
	select l.classid::bigint, l.objid::bigint
	from pg_locks l
	join pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.objsubid = 2
	  and l.database = (select oid from pg_database where datname = current_database())
	  and a.application_name = $1 and l.objid = hashtext($2)::oid`

// readLeaseLock reads the block-index lease's lock off the probe's own session, which holds it
// while prepare runs, once duty.LeaseHeld says some session holds that lease.
func (p *windowProbe) readLeaseLock(ctx context.Context) error {
	held, err := duty.LeaseHeld(ctx, p.database.Pool, BlockIndexLease)
	if err != nil {
		return err
	}
	if !held {
		return fmt.Errorf("duty reads the lease %s as held by no session while the probe's pass holds it", BlockIndexLease)
	}
	rows, err := p.database.Pool.Query(ctx, leaseLockOfSession, p.leaseApplication, BlockIndexLease)
	if err != nil {
		return fmt.Errorf("read the lock of the lease %s off the probe's session: %w", BlockIndexLease, err)
	}
	locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]int64, error) {
		var lock [2]int64
		err := row.Scan(&lock[0], &lock[1])
		return lock, err
	})
	if err != nil {
		return fmt.Errorf("read the lock of the lease %s off the probe's session: %w", BlockIndexLease, err)
	}
	if len(locks) != 1 {
		return fmt.Errorf("the probe's session %q holds %d locks of the lease %s, want 1", p.leaseApplication, len(locks), BlockIndexLease)
	}
	p.lockClass, p.lockObject = locks[0][0], locks[0][1]
	return nil
}

// createOwnerSnapshot is the snapshot's temporary table, which lives as long as the connection
// that made it.
const createOwnerSnapshot = `
	create temporary table window_probe_owners (
		kind text not null,
		owner_key text not null,
		current_block boolean not null,
		primary key (kind, owner_key)
	)`

// snapshotOwners keeps every mark of set $1 in window_probe_owners, with whether its owner holds a
// current block, read from the tables the backfill reads (refs' setOwnerPages): any row of
// document_blocks for a document ($2), and a row of the item's blocks table with a position for a
// comment, a message or an ask ($3, $4, $5), whose owner key is "<kind>/<id>". A mark of any other
// kind leaves current_block null, which the column refuses.
const snapshotOwners = `
	insert into window_probe_owners (kind, owner_key, current_block)
	select m.kind, m.owner_key, case m.kind
		when $2 then exists (select 1 from document_blocks b where b.artifact_id = m.owner_key::uuid)
		when $3 then exists (select 1 from comment_blocks b
			where b.comment_id = split_part(m.owner_key, '/', 2)::uuid and b.position is not null)
		when $4 then exists (select 1 from message_blocks b
			where b.message_id = split_part(m.owner_key, '/', 2)::uuid and b.position is not null)
		when $5 then exists (select 1 from ask_blocks b
			where b.ask_id = split_part(m.owner_key, '/', 2)::uuid and b.position is not null)
	end
	from embedding_windows_owed m
	where m.set_id = $1`

// takeSnapshot keeps the set's marks in window_probe_owners on the snapshot's connection and counts
// them.
func (p *windowProbe) takeSnapshot(ctx context.Context) error {
	if _, err := p.snapshot.Exec(ctx, createOwnerSnapshot); err != nil {
		return fmt.Errorf("make the owner snapshot's table: %w", err)
	}
	if _, err := p.snapshot.Exec(ctx, snapshotOwners, p.set.ID, refs.DocumentWindowKind,
		refs.ItemComment.WindowKind(), refs.ItemMessage.WindowKind(), refs.ItemAsk.WindowKind()); err != nil {
		return fmt.Errorf("keep the marked owners of %s: %w", p.set, err)
	}
	if err := p.snapshot.QueryRow(ctx, `select count(*), count(*) filter (where current_block) from window_probe_owners`).
		Scan(&p.marked, &p.currentBlock); err != nil {
		return fmt.Errorf("count the marked owners of %s: %w", p.set, err)
	}
	return nil
}

// probeObservation is what the probe read of the window arm: the marks left at its end, the polls
// that first and last found the mark count changed, its end, whether it ended at probeIdleBound,
// and the lease's holders, the live server processes and their builds at every poll.
type probeObservation struct {
	left                        int64
	firstMove, lastMove, armEnd time.Time
	idle                        bool
	polls                       int
	holders, servers, commits   map[string]struct{}
}

// observe reads the arm every probePollEvery from released, the moment the probe freed the lease,
// until no mark of the set is left or the mark count stayed unchanged for probeIdleBound. The arm
// ends at the poll that found no mark, or at the last poll that found the count changed.
func (p *windowProbe) observe(ctx context.Context, t *testing.T, released time.Time) probeObservation {
	t.Helper()
	seen := probeObservation{left: p.marked, lastMove: released,
		holders: map[string]struct{}{}, servers: map[string]struct{}{}, commits: map[string]struct{}{}}
	nextReport := released.Add(time.Minute)
	for {
		if err := p.naming.failure(); err != nil {
			t.Fatalf("name %s again: %v; the run is refused, and what it read is not a measurement", p.set, err)
		}
		marks := p.readMarks(ctx, t)
		p.sampleWorkers(ctx, t, &seen)
		now := time.Now()
		if marks != seen.left {
			if seen.firstMove.IsZero() {
				seen.firstMove = now
			}
			seen.left, seen.lastMove = marks, now
		}
		if seen.left == 0 {
			seen.armEnd = now
			return seen
		}
		if now.Sub(seen.lastMove) >= probeIdleBound {
			seen.armEnd, seen.idle = seen.lastMove, true
			return seen
		}
		if !now.Before(nextReport) {
			t.Logf("the window arm: %d of %d owners of %s still marked after %s", seen.left, p.marked, p.set, now.Sub(released).Round(time.Second))
			nextReport = now.Add(time.Minute)
		}
		time.Sleep(probePollEvery)
	}
}

// setReading is the set's mark count and whether its catalog row stands and records it live.
const setReading = `
	select (select count(*) from embedding_windows_owed where set_id = $1),
	       exists (select 1 from embedding_sets where id = $1),
	       exists (select 1 from embedding_sets where id = $1 and dropped_at is null)`

// readMarks answers how many marks the probe's set holds, and refuses the run where the set's
// catalog row is gone or records it dropped: a dropped set's marks are deleted by the drop, not by
// windows, so a count read off it measures nothing.
func (p *windowProbe) readMarks(ctx context.Context, t *testing.T) int64 {
	t.Helper()
	var marks int64
	var present, live bool
	if err := p.database.Pool.QueryRow(ctx, setReading, p.set.ID).Scan(&marks, &present, &live); err != nil {
		t.Fatalf("read the marks and the catalog row of %s: %v", p.set, err)
	}
	switch {
	case !present:
		t.Fatalf("%s has no catalog row any more: the run is refused, and what it read is not a measurement", p.set)
	case !live:
		t.Fatalf("%s is recorded dropped (embedding_sets.dropped_at): the run is refused, and what it read is not a measurement", p.set)
	}
	return marks
}

// leaseHolders is each session that holds the lease whose two keys are $1 and $2, read as
// leaseLockOfSession reads them, with the name and the start of its backend.
const leaseHolders = `
	select l.pid, coalesce(a.application_name, ''), a.backend_start
	from pg_locks l
	join pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.objsubid = 2
	  and l.database = (select oid from pg_database where datname = current_database())
	  and l.classid::bigint = $1 and l.objid::bigint = $2`

// sampleWorkers records the block-index lease's holders and the live server processes, with their
// builds, at one poll. A pass shorter than probePollEvery can fall between two polls; the served
// build's log, where given, holds every tick.
func (p *windowProbe) sampleWorkers(ctx context.Context, t *testing.T, seen *probeObservation) {
	t.Helper()
	rows, err := p.database.Pool.Query(ctx, leaseHolders, p.lockClass, p.lockObject)
	if err != nil {
		t.Fatalf("read the holders of the lease %s: %v", BlockIndexLease, err)
	}
	var pid int32
	var application string
	var backendStart time.Time
	if _, err := pgx.ForEachRow(rows, []any{&pid, &application, &backendStart}, func() error {
		seen.holders[fmt.Sprintf("pid %d (application_name %q, backend started %s)", pid, application, probeTime(backendStart))] = struct{}{}
		return nil
	}); err != nil {
		t.Fatalf("read the holders of the lease %s: %v", BlockIndexLease, err)
	}
	live, err := processes.Live(ctx, p.database.Pool)
	if err != nil {
		t.Fatalf("read the live server processes: %v", err)
	}
	for _, process := range live {
		seen.servers[fmt.Sprintf("instance %s (%s, started %s)", process.ID, process.Build(), probeTime(process.StartedAt))] = struct{}{}
		seen.commits[process.Commit] = struct{}{}
	}
	seen.polls++
}

// ownerKind is one kind of window owner of the snapshot: how many hold a current block and how
// many hold none, how many hold rows of the set and how many rows, and how many of those holding
// a current block hold no row, with the first probeExamples of their keys.
type ownerKind struct {
	kind                                              string
	currentBlock, noBlock, withRows, windows, missing int64
	examples                                          []string
}

// ownerRows reads, for each kind of the snapshot's owners, the counts ownerKind holds, matching a
// row of set $1 to its owner by kind and owner key (split_part(id, '#', 1)), through
// embedding_set_rows_window_owner, whose partial predicate the kinds named as literals let the
// planner prove (refs.WindowKinds). $2 is how many keys a kind names.
const ownerRows = `
	select o.kind,
	       count(*) filter (where o.current_block),
	       count(*) filter (where not o.current_block),
	       count(*) filter (where w.windows > 0),
	       coalesce(sum(w.windows), 0)::bigint,
	       count(*) filter (where o.current_block and w.windows = 0),
	       coalesce((array_agg(o.owner_key order by o.owner_key) filter (where o.current_block and w.windows = 0))[1:$2::int], '{}')
	from window_probe_owners o
	cross join lateral (
		select count(*) as windows from embedding_set_rows r
		where r.kind = o.kind and r.kind in ` + refs.WindowKinds + `
		  and split_part(r.id, '#', 1) = o.owner_key and r.set_id = $1
	) w
	group by o.kind
	order by o.kind`

// ownerKinds reads each kind of the snapshot's owners against the set's rows (ownerRows).
func (p *windowProbe) ownerKinds(ctx context.Context, t *testing.T) []ownerKind {
	t.Helper()
	rows, err := p.snapshot.Query(ctx, ownerRows, p.set.ID, probeExamples)
	if err != nil {
		t.Fatalf("read the rows of %s for each marked owner: %v", p.set, err)
	}
	kinds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownerKind, error) {
		var kind ownerKind
		err := row.Scan(&kind.kind, &kind.currentBlock, &kind.noBlock, &kind.withRows, &kind.windows, &kind.missing, &kind.examples)
		return kind, err
	})
	if err != nil {
		t.Fatalf("read the rows of %s for each marked owner: %v", p.set, err)
	}
	return kinds
}

// markedKinds names the marks the set still holds, by kind.
func (p *windowProbe) markedKinds(ctx context.Context, t *testing.T) string {
	t.Helper()
	rows, err := p.database.Pool.Query(ctx, `select kind, count(*) from embedding_windows_owed where set_id = $1 group by kind order by kind`, p.set.ID)
	if err != nil {
		t.Fatalf("read the owners %s is still owed: %v", p.set, err)
	}
	var kinds []string
	var kind string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		kinds = append(kinds, fmt.Sprintf("%s %d", kind, count))
		return nil
	}); err != nil {
		t.Fatalf("read the owners %s is still owed: %v", p.set, err)
	}
	return strings.Join(kinds, ", ")
}

// recordDropped records the probe's set dropped, which a served build's drop then empties.
func (p *windowProbe) recordDropped(t *testing.T) {
	if _, err := p.database.Pool.Exec(context.Background(),
		`update embedding_sets set dropped_at = now() where id = $1 and dropped_at is null`, p.set.ID); err != nil {
		t.Errorf("record %s dropped: %v", p.set, err)
	}
}

// openProbeLeases opens the one-connection pool duty.Exclusive takes the block-index lease on,
// whose session names itself application in pg_stat_activity.
func openProbeLeases(t *testing.T, databaseURL, application string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the measurement database's URL for the lease's pool: %v", err)
	}
	config.MaxConns = 1
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams["application_name"] = application
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the lease's pool: %v", err)
	}
	testcleanup.Add(t, pool.Close)
	return pool
}

// probeNaming names the probe's set again (vectorsets.Register) every probeNameEvery on a
// goroutine of its own, independent of the backfill and of the observation, so that a served
// build's drop, which keeps a set no live process names only for namedGrace after its last
// registration, never takes it mid-run.
type probeNaming struct {
	stop   context.CancelFunc
	done   chan struct{}
	failed chan error
}

// startProbeNaming starts the naming of set setID under setup, which every registration must take
// again: a registration that takes another set says the probe's set was dropped.
func startProbeNaming(ctx context.Context, database *store.Store, setup vectorsets.Setup, setID int64) *probeNaming {
	ctx, stop := context.WithCancel(ctx)
	naming := &probeNaming{stop: stop, done: make(chan struct{}), failed: make(chan error, 1)}
	go func() {
		defer close(naming.done)
		ticker := time.NewTicker(probeNameEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			sets, err := vectorsets.Register(ctx, database, setup)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				naming.failed <- err
				return
			case sets.State().Current.ID != setID:
				naming.failed <- fmt.Errorf("the registration took vector set %d, not the probe's set %d, which was dropped", sets.State().Current.ID, setID)
				return
			}
		}
	}()
	return naming
}

// failure is the naming's failure, nil while it still names the set.
func (n *probeNaming) failure() error {
	select {
	case err := <-n.failed:
		return err
	default:
		return nil
	}
}

// end stops the naming, waits for its goroutine, and fails t with a failure no poll read.
func (n *probeNaming) end(t *testing.T) {
	n.stop()
	<-n.done
	if err := n.failure(); err != nil {
		t.Errorf("name the probe's set again: %v", err)
	}
}

// serverLogLines is what the probe reads of the served build's log: how many of its lines carry a
// time, the block-index lines written while the probe held the lease, and the tick lines written
// over the window arm, with the first and the last of them.
type serverLogLines struct {
	timed               int
	inHold              []string
	armTicks            int
	firstTick, lastTick string
}

// readServerLog reads the served build's log at path. Its default logger is log/slog's text handler
// (cmd/dispatch's prepareStartup), which leads each line with time= at millisecond precision,
// truncated: a line written before holdStart never reads as after it, and a line written after
// holdEnd never reads as before holdEnd's millisecond. A block-index line is the tick's own
// ("dispatch: block index", blockIndexTick) or duty's line of a pass of the lease that ran
// ("dispatch duty: leased pass ran", duty.Exclusive), which duty writes before it frees the lease.
func readServerLog(path string, holdStart, holdEnd, armStart, armEnd time.Time) (serverLogLines, error) {
	file, err := os.Open(path)
	if err != nil {
		return serverLogLines{}, err
	}
	defer file.Close()
	var lines serverLogLines
	holdEndMilli, armStartMilli := holdEnd.Truncate(time.Millisecond), armStart.Truncate(time.Millisecond)
	scanner := bufio.NewScanner(file)
	// A long line of another route must not end the read before a later block-index line.
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for scanner.Scan() {
		line := scanner.Text()
		stamp, timed := strings.CutPrefix(line, "time=")
		if !timed {
			continue
		}
		stamp, _, _ = strings.Cut(stamp, " ")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			continue
		}
		lines.timed++
		tick := hasLogField(line, `msg="dispatch: block index"`)
		pass := hasLogField(line, `msg="dispatch duty: leased pass ran"`) && hasLogField(line, "lease="+BlockIndexLease)
		if (tick || pass) && at.After(holdStart) && at.Before(holdEndMilli) {
			lines.inHold = append(lines.inHold, line)
		}
		if tick && !at.Before(armStartMilli) && !at.After(armEnd) {
			if lines.armTicks == 0 {
				lines.firstTick = line
			}
			lines.lastTick = line
			lines.armTicks++
		}
	}
	return lines, scanner.Err()
}

// hasLogField reports whether line holds field whole, between spaces or the line's ends, as the
// text handler writes each attribute: `msg="dispatch: block index"` is no part of a longer
// message's line, and lease=block-index no part of another lease's name.
func hasLogField(line, field string) bool {
	for from := 0; ; {
		at := strings.Index(line[from:], field)
		if at < 0 {
			return false
		}
		at += from
		end := at + len(field)
		if (at == 0 || line[at-1] == ' ') && (end == len(line) || line[end] == ' ') {
			return true
		}
		from = at + 1
	}
}

// probeTime is at as the probe prints a moment: UTC, RFC 3339 with nanoseconds.
func probeTime(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
