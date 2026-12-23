package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The checks of the fill's N passes hold them where they stand in two ways. In one process, a
// gate (holdFillPasses) holds each fill pass after its claim until the check opens it. Across
// processes, a barrier in the database (holdBacklinkFillBarrier) holds them, keyed by issue: each
// fill pass waits, inside its count transaction, after its slot and its claim, for
// pg_advisory_xact_lock(<barrier>, hashtext(<issue>)), which the check holds as a session lock of a
// connection of its own until it lets that issue go. So pg_locks names, by its key, the issue each
// waiting pass holds, and counts the passes open from their claim to their transaction's end in
// whichever process they run. A mark loop's pass, which takes no slot and so never reaches
// backlinkFillAfterSlot, goes through either.

// The barrier's first keys are the checks' own, which no lock of the server takes:
// backlinkFillBarrierKey ("BARR"), backlinkFillSecondBarrierKey ("BARS") for the passes of a second
// definition, and backlinkFillAfterKey ("AFTR") for a hold after a fill pass's commit.
const (
	backlinkFillBarrierKey       int32 = 0x42415252
	backlinkFillSecondBarrierKey int32 = 0x42415253
	backlinkFillAfterKey         int32 = 0x41465452
)

// backlinkFillGate is a check's gate of one worker's fill passes (holdFillPasses).
type backlinkFillGate struct {
	fills    sync.Map
	standing chan string
	opened   chan struct{}
	once     sync.Once
}

// holdFillPasses holds each fill pass of worker after its claim, until the check opens the gate,
// except a pass whose issue through lets go on; at, where it is set, is told of every point
// first.
func holdFillPasses(worker *BacklinkWorker, through func(issue string) bool, at func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error) *backlinkFillGate {
	gate := &backlinkFillGate{standing: make(chan string, 64), opened: make(chan struct{})}
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
		if at != nil {
			if err := at(ctx, point, tx, issue); err != nil {
				return err
			}
		}
		switch point {
		case backlinkFillAfterSlot:
			gate.fills.Store(tx, true)
		case backlinkCountAfterClaim:
			if _, fill := gate.fills.LoadAndDelete(tx); fill && !through(issue) {
				gate.standing <- issue
				select {
				case <-gate.opened:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		return nil
	}
	return gate
}

// open lets every pass the gate holds go on, and every later one through.
func (g *backlinkFillGate) open() { g.once.Do(func() { close(g.opened) }) }

// awaitStanding waits until n fill passes stand at the gate and answers their issues; run ending
// first fails t.
func (g *backlinkFillGate) awaitStanding(t *testing.T, n int, run *backlinkFillRun) []string {
	t.Helper()
	var standing []string
	return testwait.Until(t, fmt.Sprintf("%d fill passes to stand at the gate", n), func() ([]string, bool) {
		ended := run.over()
		for drained := false; !drained; {
			select {
			case issue := <-g.standing:
				standing = append(standing, issue)
			default:
				drained = true
			}
		}
		if len(standing) < n && ended {
			t.Fatalf("the round of the fill ended (%v) with %d of its passes at the gate (%q), want %d at once", run.err, len(standing), standing, n)
		}
		return standing, len(standing) >= n
	})
}

// backlinkFillRun is a round of a fill a check runs on a goroutine of its own (startFillRound).
type backlinkFillRun struct {
	ended chan struct{}
	round backlinkFillRound
	err   error
}

// startFillRound runs one round of worker's fill with passes passes on a goroutine of its own.
// cleanup, where it is set, runs when the check ends, before its wait for the round to end: it
// lets go whatever the check holds the passes at.
func startFillRound(t *testing.T, worker *BacklinkWorker, passes int, cleanup func()) *backlinkFillRun {
	t.Helper()
	run := &backlinkFillRun{ended: make(chan struct{})}
	go func() {
		defer close(run.ended)
		run.round, run.err = worker.fill(context.Background(), passes)
	}()
	t.Cleanup(func() {
		if cleanup != nil {
			cleanup()
		}
		testwait.Receive(t, "the round of the fill to end during cleanup", run.ended)
	})
	return run
}

// over says the round has ended.
func (r *backlinkFillRun) over() bool {
	select {
	case <-r.ended:
		return true
	default:
		return false
	}
}

// wait waits for the round to end and answers what it did, failing t on an error.
func (r *backlinkFillRun) wait(t *testing.T) backlinkFillRound {
	t.Helper()
	testwait.Receive(t, "the round of the fill to end", r.ended)
	if r.err != nil {
		t.Fatalf("a round of the fill: %v", r.err)
	}
	return r.round
}

// backlinkFillBarrier is a check's hold of one barrier key over issues, as session locks of a
// connection of its own (holdBacklinkFillBarrier).
type backlinkFillBarrier struct {
	conn   *pgx.Conn
	key    int32
	issues []string
}

// backlinkFillWait is a pass that waits at the barrier: the issue whose key it waits on, and its
// backend's pid.
type backlinkFillWait struct {
	issue string
	pid   int32
}

// holdBacklinkFillBarrier holds key's lock of each of issues as a session lock of a connection of
// its own to database, until the check lets it go or ends.
func holdBacklinkFillBarrier(t *testing.T, database *store.Store, key int32, issues []string) *backlinkFillBarrier {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Connect(ctx, database.Pool.Config().ConnString(), "backlink-fill-barrier")
	if err != nil {
		t.Fatalf("connect the barrier: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, hashtext(k)) from unnest($2::text[]) k`, key, issues); err != nil {
		t.Fatalf("hold the barrier: %v", err)
	}
	return &backlinkFillBarrier{conn: conn, key: key, issues: issues}
}

// release lets the pass that waits on issue's key go on, and a later one through.
func (b *backlinkFillBarrier) release(t *testing.T, issue string) {
	t.Helper()
	var released bool
	if err := b.conn.QueryRow(context.Background(), `select pg_advisory_unlock($1, hashtext($2))`, b.key, issue).Scan(&released); err != nil || !released {
		t.Fatalf("let %s go at the barrier: released %t (%v)", issue, released, err)
	}
}

// releaseAll lets every pass go on, and every later one through.
func (b *backlinkFillBarrier) releaseAll(t *testing.T) {
	t.Helper()
	if _, err := b.conn.Exec(context.Background(), `select pg_advisory_unlock_all()`); err != nil {
		t.Fatalf("let the barrier go: %v", err)
	}
}

// waiting is each pass that waits at the barrier, by issue, read in pg_locks through q.
func (b *backlinkFillBarrier) waiting(t *testing.T, q store.Queryer) []backlinkFillWait {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select k.key, l.pid from pg_catalog.pg_locks l
		join unnest($2::text[]) k (key) on l.objid::pg_catalog.int8 = pg_catalog.hashtext(k.key)::pg_catalog.int8 & 4294967295
		where l.locktype = 'advisory' and l.objsubid = 2 and not l.granted
		and l.classid::pg_catalog.int8 = $1::pg_catalog.int8
		and l.database = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())
		order by k.key collate "C"
	`, b.key, b.issues)
	if err != nil {
		t.Fatalf("read the passes that wait at the barrier: %v", err)
	}
	var waits []backlinkFillWait
	var wait backlinkFillWait
	if _, err := pgx.ForEachRow(rows, []any{&wait.issue, &wait.pid}, func() error {
		waits = append(waits, wait)
		return nil
	}); err != nil {
		t.Fatalf("read the passes that wait at the barrier: %v", err)
	}
	return waits
}

// waitingIssues is the issue of each of waits.
func waitingIssues(waits []backlinkFillWait) []string {
	issues := make([]string, 0, len(waits))
	for _, wait := range waits {
		issues = append(issues, wait.issue)
	}
	return issues
}

// atBacklinkFillBarrier makes each fill pass of worker wait at the barrier whose first key is
// barrier, on its issue's key, after its slot and its claim. Where after is not 0, each fill pass
// that has committed its count then waits on after's key of its issue, holding no transaction and
// no slot, before it goes on to its next.
func atBacklinkFillBarrier(worker *BacklinkWorker, barrier, after int32) {
	var fills, claimed sync.Map
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
		switch point {
		case backlinkFillAfterSlot:
			fills.Store(tx, true)
		case backlinkCountAfterClaim:
			if _, fill := fills.LoadAndDelete(tx); fill {
				claimed.Store(issue, true)
				if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, barrier, issue); err != nil {
					return fmt.Errorf("wait at the barrier of %s: %w", issue, err)
				}
			}
		case backlinkCountAfterCommit:
			if _, fill := claimed.LoadAndDelete(issue); fill && after != 0 {
				if _, err := worker.Pool.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, after, issue); err != nil {
					return fmt.Errorf("wait past the commit of %s: %w", issue, err)
				}
			}
		}
		return nil
	}
}

// dropBacklinkMarks deletes every raw mark the inbox holds, by distributions while database
// registers no definition (backlinkDistributeSQL): a definition registered after it owes no write
// of its seed, which its fill counts.
func dropBacklinkMarks(t *testing.T, database *store.Store) {
	t.Helper()
	nobody := &BacklinkWorker{Pool: database.Pool, Process: "backlink-test-drop", Logger: slog.New(slog.DiscardHandler)}
	for {
		moved, err := nobody.distribute(context.Background())
		if err != nil {
			t.Fatalf("drop the seed's raw marks: %v", err)
		}
		if moved < backlinkTakeBatch {
			return
		}
	}
}

// fillUnstored is the issues definition holds no stored count of, in the fill's order
// (backlinkFillRankSQL), read through q.
func fillUnstored(t *testing.T, q store.Queryer, definition string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), backlinkFillRankSQL, definition)
	if err != nil {
		t.Fatalf("read the issues %s holds no stored count of: %v", definition, err)
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var key string
		var alone bool
		err := row.Scan(&key, &alone)
		return key, err
	})
	if err != nil {
		t.Fatalf("read the issues %s holds no stored count of: %v", definition, err)
	}
	return issues
}

// newLargeFillSeed is the fill's seed (newFillSeed) with an issue of ACME for each key of large,
// each with that many rows of block_refs that point at it, from blocks of a document of its own.
func newLargeFillSeed(t *testing.T, large map[string]int) *store.Store {
	t.Helper()
	database := newFillSeed(t)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		document, _ := createReferenceArtifact(t, tx, "", "ACME", "large")
		for _, key := range slices.Sorted(maps.Keys(large)) {
			createFillIssue(t, tx, key)
			execFixture(t, tx, fmt.Sprintf("cite %s from %d blocks", key, large[key]), `
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				select $1::uuid, $2::text || '-' || n::text, 'large-' || $2::text || '-' || n::text, 'issue', $2::text, 'mentions', 1
				from pg_catalog.generate_series(1, $3::int) n
			`, document, key, large[key])
		}
	})
	return database
}

// fillSlotsHeld is how many of definition's slots slots of its fill (backlinkFillSlotSQL) each
// backend holds, by pid, read in pg_locks through q.
func fillSlotsHeld(t *testing.T, q store.Queryer, definition string, slots int) map[int32]int {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select l.pid, pg_catalog.count(*)::int from pg_catalog.pg_locks l
		join pg_catalog.generate_series(0, $3::int - 1) s (slot)
			on l.objid::pg_catalog.int8 = pg_catalog.hashtext($2::text || ':' || s.slot::text)::pg_catalog.int8 & 4294967295
		where l.locktype = 'advisory' and l.objsubid = 2 and l.granted
		and l.classid::pg_catalog.int8 = $1::pg_catalog.int8
		and l.database = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())
		group by l.pid
	`, backlinkFillSlotNamespace, definition, slots)
	if err != nil {
		t.Fatalf("read the slots of the fill of %s: %v", definition, err)
	}
	held := map[int32]int{}
	var pid int32
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&pid, &count}, func() error {
		held[pid] = count
		return nil
	}); err != nil {
		t.Fatalf("read the slots of the fill of %s: %v", definition, err)
	}
	return held
}

// requireCountedAlone waits until a fill pass of definition waits at barrier on issue, which the
// fill counts alone, and requires it to be the only pass there and to hold every one of the
// definition's slots slots, so that no other count of the fill, in any process, can start until it
// commits. stopped says why a process or a round that could take issue has ended.
func requireCountedAlone(t *testing.T, database *store.Store, definition string, barrier *backlinkFillBarrier, issue string, slots int, stopped func() string) {
	t.Helper()
	waits := testwait.Until(t, "a fill pass to wait at the barrier on "+issue, func() ([]backlinkFillWait, bool) {
		waits := barrier.waiting(t, database.Pool)
		on := slices.ContainsFunc(waits, func(wait backlinkFillWait) bool { return wait.issue == issue })
		if why := stopped(); !on && why != "" {
			t.Fatalf("with the passes at the barrier %v, %s", waits, why)
		}
		return waits, on
	})
	if held := fillSlotsHeld(t, database.Pool, definition, slots); len(waits) != 1 || len(held) != 1 || held[waits[0].pid] != slots {
		t.Fatalf("while the fill counts %s, which it counts alone, the passes at the barrier are %v and the fill's slots are held %v (pid: slots), want that pass alone, holding all %d slots",
			issue, waits, held, slots)
	}
}

// requireCountedTogether waits until the fill passes of definition at barrier are exactly the ones
// that wait on issues, and requires each to hold one slot of the definition's slots slots.
func requireCountedTogether(t *testing.T, database *store.Store, definition string, barrier *backlinkFillBarrier, issues []string, slots int, stopped func() string) {
	t.Helper()
	slices.Sort(issues)
	waits := testwait.Until(t, fmt.Sprintf("fill passes to wait at the barrier on %v at once", issues), func() ([]backlinkFillWait, bool) {
		waits := barrier.waiting(t, database.Pool)
		together := slices.Equal(slices.Sorted(slices.Values(waitingIssues(waits))), issues)
		if why := stopped(); !together && why != "" {
			t.Fatalf("with the passes at the barrier %v, %s", waits, why)
		}
		return waits, together
	})
	held := fillSlotsHeld(t, database.Pool, definition, slots)
	for _, wait := range waits {
		if held[wait.pid] != 1 {
			t.Fatalf("the fill counts %v at once, past the stretch it counts alone, and its slots are held %v (pid: slots), want one slot each", waits, held)
		}
	}
}

// TestALargeIssueIsCountedAlone holds the stretch of the fill's order that it counts alone, in one
// process's round with N = 2, over the fill's seed with ACME-7 and ACME-8 of
// backlinkFillAloneLinks + 2 and + 1 links and ACME-9 of one less than backlinkFillAloneLinks, each
// pass waiting at the barrier after its slots and its claim. The pass that holds ACME-7, the first
// of the order, holds both slots, so the other pass takes no issue, and no second count starts
// beside it for several of its back-offs; once ACME-7 is let go, ACME-8 is counted alone the same
// way. Once ACME-8 is let go the stretch has ended: ACME-9, with fewer links than
// backlinkFillAloneLinks, and ACME-3, the next in the order, are counted at once, one slot each.
// The round then counts every issue and ends the fill, and every stored count is Q.
func TestALargeIssueIsCountedAlone(t *testing.T) {
	t.Parallel()
	const passes = 2
	database := newLargeFillSeed(t, map[string]int{
		"ACME-7": backlinkFillAloneLinks + 2, "ACME-8": backlinkFillAloneLinks + 1, "ACME-9": backlinkFillAloneLinks - 1,
	})
	worker := newBacklinkWorker(t, database, "definition")
	issues := append(slices.Sorted(maps.Keys(fillLinks)), "ACME-7", "ACME-8", "ACME-9")
	barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
	atBacklinkFillBarrier(worker, backlinkFillBarrierKey, 0)
	run := startFillRound(t, worker, passes, func() { barrier.releaseAll(t) })
	stopped := func() string {
		if run.over() {
			return fmt.Sprintf("the round ended (%v)", run.err)
		}
		return ""
	}
	for _, issue := range []string{"ACME-7", "ACME-8"} {
		requireCountedAlone(t, database, worker.Definition, barrier, issue, passes, stopped)
		testwait.Span(t, 4*backlinkFillBackOff,
			"a pass that finds the fill reserved or a slot held takes nothing and writes nothing a check could wait for: the span lets the other pass look for its slot again several times")
		requireCountedAlone(t, database, worker.Definition, barrier, issue, passes, stopped)
		barrier.release(t, issue)
	}
	requireCountedTogether(t, database, worker.Definition, barrier, []string{"ACME-3", "ACME-9"}, passes, stopped)
	barrier.releaseAll(t)
	if round := run.wait(t); !round.ended || round.counted != len(issues) {
		t.Errorf("the round counted %d issues and ended %t, want every issue, %d, and its end", round.counted, round.ended, len(issues))
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestALargeIssueIsCountedAloneAcrossProcesses holds the same over two processes of the
// definition, each a child of this test binary (TestTheBacklinkFillChild) with N = 2, over the same
// seed: while a pass of either process holds ACME-7, and then ACME-8, it is the only pass of
// either at the barrier and holds both of the definition's slots, for several back-offs; past the
// stretch, ACME-9 and ACME-3 are counted at once, one slot each, by whichever passes take them.
// Once the barrier is let go both rounds end, a worker ends the fill, and every stored count is Q.
func TestALargeIssueIsCountedAloneAcrossProcesses(t *testing.T) {
	t.Parallel()
	const passes = 2
	database := newLargeFillSeed(t, map[string]int{
		"ACME-7": backlinkFillAloneLinks + 2, "ACME-8": backlinkFillAloneLinks + 1, "ACME-9": backlinkFillAloneLinks - 1,
	})
	worker := newBacklinkWorker(t, database, "definition")
	issues := append(slices.Sorted(maps.Keys(fillLinks)), "ACME-7", "ACME-8", "ACME-9")
	barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
	t.Cleanup(func() { barrier.releaseAll(t) })
	child := backlinkFillChild{Database: database.Pool.Config().ConnString(), Definition: "definition", Passes: passes, Barrier: backlinkFillBarrierKey}
	var processes []*backlinkFillProcess
	for _, name := range []string{"backlink-fill-a", "backlink-fill-b"} {
		child.Process = name
		processes = append(processes, startBacklinkFillProcess(t, child))
	}
	stopped := func() string {
		for _, process := range processes {
			if process.exited() {
				return fmt.Sprintf("%s ended (%v):\n%s", process.name, process.err, process.output.String())
			}
		}
		return ""
	}
	for _, process := range processes {
		process.awaitRanked(t)
	}
	for _, issue := range []string{"ACME-7", "ACME-8"} {
		requireCountedAlone(t, database, worker.Definition, barrier, issue, passes, stopped)
		testwait.Span(t, 4*backlinkFillBackOff,
			"a pass that finds the fill reserved or a slot held takes nothing and writes nothing a check could wait for: the span lets the other processes' passes look for their slots again several times")
		requireCountedAlone(t, database, worker.Definition, barrier, issue, passes, stopped)
		barrier.release(t, issue)
	}
	requireCountedTogether(t, database, worker.Definition, barrier, []string{"ACME-3", "ACME-9"}, passes, stopped)
	barrier.releaseAll(t)
	for _, process := range processes {
		if roundErr := process.requireEnded(t); roundErr != "<nil>" {
			t.Errorf("%s's round ended with %s", process.name, roundErr)
		}
	}
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestAStretchIssueOfALaterRoundReservesTheFill holds the wait of a count the fill makes alone to
// the counts running when it begins. Over the fill's seed with ACME-7 of backlinkFillAloneLinks + 1
// links and ACME-8 to ACME-19 of none, a first process, a child of this test binary with N = 2,
// ranks while the check holds ACME-7's claim as another worker's count would, skips ACME-7, and
// then keeps both slots with counts of single slots at the barrier, taking a new slot as soon as
// one is let go. A second process then ranks with ACME-7 unstored at the front of its order, as a
// later round finds a stretch issue an earlier one left, and its pass reserves the fill. When the
// check lets one of the first process's counts go, that process takes no new slot while the
// reservation stands; once the other count that ran when the reservation was made is let go,
// ACME-7 is counted alone, holding both slots. Then the barrier is let go, both rounds end, a
// worker ends the fill, and every stored count is Q.
func TestAStretchIssueOfALaterRoundReservesTheFill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const passes = 2
	database := newLargeFillSeed(t, map[string]int{"ACME-7": backlinkFillAloneLinks + 1})
	issues := append(slices.Sorted(maps.Keys(fillLinks)), "ACME-7")
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		for n := 8; n <= 19; n++ {
			key := fmt.Sprintf("ACME-%d", n)
			createFillIssue(t, tx, key)
			issues = append(issues, key)
		}
	})
	worker := newBacklinkWorker(t, database, "definition")
	barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
	t.Cleanup(func() { barrier.releaseAll(t) })
	if _, err := database.Pool.Exec(ctx, `insert into issue_backlink_count_claims (issue_key) values ('ACME-7') on conflict do nothing`); err != nil {
		t.Fatalf("make ACME-7's claim row: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of ACME-7's claim: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select 1 from issue_backlink_count_claims where issue_key = 'ACME-7' for update`); err != nil {
		t.Fatalf("hold ACME-7's claim: %v", err)
	}

	child := backlinkFillChild{Database: database.Pool.Config().ConnString(), Definition: "definition", Passes: passes, Barrier: backlinkFillBarrierKey}
	child.Process = "backlink-fill-single"
	processes := []*backlinkFillProcess{startBacklinkFillProcess(t, child)}
	stopped := func() string {
		for _, process := range processes {
			if process.exited() {
				return fmt.Sprintf("%s ended (%v):\n%s", process.name, process.err, process.output.String())
			}
		}
		return ""
	}
	running := testwait.Until(t, "the first process's two passes to wait at the barrier", func() ([]backlinkFillWait, bool) {
		waits := barrier.waiting(t, database.Pool)
		if why := stopped(); len(waits) < passes && why != "" {
			t.Fatalf("with the passes at the barrier %v, %s", waits, why)
		}
		return waits, len(waits) == passes
	})
	if slices.ContainsFunc(running, func(wait backlinkFillWait) bool { return wait.issue == "ACME-7" }) {
		t.Fatalf("the first process's passes wait at the barrier on %v, want two issues of single slots: ACME-7's claim is held", running)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let ACME-7's claim go: %v", err)
	}

	child.Process = "backlink-fill-stretch"
	stretch := startBacklinkFillProcess(t, child)
	processes = append(processes, stretch)
	stretch.awaitRanked(t)
	testwait.Span(t, 4*backlinkFillBackOff,
		"the second process's pass for ACME-7 then reserves the fill and waits for the counts that run, or, with no reservation, looks for every slot and backs off, and neither writes anything a check could wait for: the span lets it get there")
	barrier.release(t, running[0].issue)
	testwait.Span(t, 4*backlinkFillBackOff,
		"a pass that finds the fill reserved takes no slot and writes nothing a check could wait for: the span lets the first process's freed pass look for a slot again several times")
	if waits := barrier.waiting(t, database.Pool); !slices.Equal(waits, running[1:]) {
		t.Fatalf("with the second process waiting to count ACME-7 alone and %s let go, the passes at the barrier are %v, want only the count still running, %v: a new count of a single slot started",
			running[0].issue, waits, running[1:])
	}
	barrier.release(t, running[1].issue)
	requireCountedAlone(t, database, worker.Definition, barrier, "ACME-7", passes, stopped)
	barrier.releaseAll(t)
	for _, process := range processes {
		if roundErr := process.requireEnded(t); roundErr != "<nil>" {
			t.Errorf("%s's round ended with %s", process.name, roundErr)
		}
	}
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestAStretchIssueFoundStoredHoldsBackNoCount holds a pass whose round ranked a stretch issue that
// another process has counted since: over the fill's seed with ACME-7 of backlinkFillAloneLinks + 1
// links, filled to the end, while the check holds a count of a single slot open (the fill's gate
// shared and a slot, backlinkFillSlotSQL), a count transaction whose cursor holds ACME-7 to count
// alone skips it as stored at once, without waiting for the gate: a wait there would hold back every
// new count of a single slot, in every process, until the counts running then end.
func TestAStretchIssueFoundStoredHoldsBackNoCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const passes = 2
	database := newLargeFillSeed(t, map[string]int{"ACME-7": backlinkFillAloneLinks + 1})
	worker := newBacklinkWorker(t, database, "definition")
	fillToTheEnd(t, worker)
	running, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the count that runs: %v", err)
	}
	t.Cleanup(func() { _ = running.Rollback(context.Background()) })
	var slot int
	if err := running.QueryRow(ctx, backlinkFillSlotSQL, backlinkFillSlotNamespace, worker.Definition, passes).Scan(&slot); err != nil {
		t.Fatalf("take a slot of the fill as a count of a single slot does: %v", err)
	}
	bounded, cancel := context.WithTimeout(ctx, 4*backlinkFillBackOff)
	defer cancel()
	cursor := &backlinkFillCursor{issues: []backlinkFillIssue{{key: "ACME-7", alone: true}}}
	try, err := worker.fillCount(bounded, passes, cursor)
	if err != nil || try != backlinkFillSkipped {
		t.Fatalf("with a count of a single slot running, a pass whose round ranked ACME-7, stored since, answered %v (%v), want it skipped within %s without waiting for the counts that run",
			try, err, 4*backlinkFillBackOff)
	}
	if !cursor.done() {
		t.Errorf("the pass that skipped ACME-7 left it in its round's cursor")
	}
}

// TestAPassWaitingToCountAloneLeavesItsIssueNext holds the issue a pass waits to count alone at the
// front of its round's cursor until the pass holds every slot. Over the fill's seed with ACME-7 of
// backlinkFillAloneLinks + 1 links, unstored, while the check holds a count of a single slot open (the
// fill's gate shared and a slot, backlinkFillSlotSQL), a count transaction whose cursor holds ACME-7
// to count alone and then ACME-3 reserves the fill and waits for the gate; while it waits, ACME-7 is
// still the cursor's next issue. Had the pass taken it before its wait began, another pass of the
// round would find ACME-3 next and could take a slot for it in between, and the count of ACME-7
// would wait for that count as well. Once the check ends its count, the pass counts ACME-7 and
// leaves ACME-3 next.
func TestAPassWaitingToCountAloneLeavesItsIssueNext(t *testing.T) {
	t.Parallel()
	const passes = 2
	database := newLargeFillSeed(t, map[string]int{"ACME-7": backlinkFillAloneLinks + 1})
	worker := newBacklinkWorker(t, database, "definition")
	running, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the count that runs: %v", err)
	}
	t.Cleanup(func() { _ = running.Rollback(context.Background()) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var slot int
	if err := running.QueryRow(ctx, backlinkFillSlotSQL, backlinkFillSlotNamespace, worker.Definition, passes).Scan(&slot); err != nil {
		t.Fatalf("take a slot of the fill as a count of a single slot does: %v", err)
	}
	type fillTry struct {
		try backlinkFillTry
		err error
	}
	cursor := &backlinkFillCursor{issues: []backlinkFillIssue{{key: "ACME-7", alone: true}, {key: "ACME-3"}}}
	done := make(chan fillTry, 1)
	go func() {
		try, err := worker.fillCount(ctx, passes, cursor)
		done <- fillTry{try, err}
	}()
	testwait.Until(t, "the pass that counts ACME-7 alone to wait for the fill's gate", func() (int, bool) {
		select {
		case got := <-done:
			t.Fatalf("with a count of a single slot running, the pass for ACME-7 answered %v (%v) without waiting for the fill's gate", got.try, got.err)
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select pg_catalog.count(*)::int from pg_catalog.pg_locks l
			where l.locktype = 'advisory' and l.objsubid = 2 and not l.granted
			and l.classid::pg_catalog.int8 = $1::pg_catalog.int8
			and l.objid::pg_catalog.int8 = pg_catalog.hashtext($2::text || ':gate')::pg_catalog.int8 & 4294967295
			and l.database = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())
		`, backlinkFillSlotNamespace, worker.Definition).Scan(&waiting); err != nil {
			t.Fatalf("read the waits for the fill's gate: %v", err)
		}
		return waiting, waiting == 1
	})
	cursor.mu.Lock()
	next := cursor.issues[cursor.next].key
	cursor.mu.Unlock()
	if next != "ACME-7" {
		t.Errorf("while a pass waits for the fill's gate to count ACME-7 alone, the round's next issue is %s: the pass took ACME-7 before it held every slot, so another pass could take a slot for %s in between", next, next)
	}
	if err := running.Rollback(ctx); err != nil {
		t.Fatalf("end the count that runs: %v", err)
	}
	if got := testwait.Receive(t, "the count of ACME-7 once the running count ended", done); got.err != nil || got.try != backlinkFillCounted {
		t.Fatalf("once the running count ended, the pass for ACME-7 answered %v (%v), want it counted", got.try, got.err)
	}
	if issue, ok := cursor.take(len(cursor.issues)); !ok || issue != "ACME-3" {
		t.Errorf("after the count of ACME-7 the round's next issue is %q (%t), want ACME-3", issue, ok)
	}
}

// requireFillOrderAtTheBarrier holds the fill of definition, whose passes wait at barrier, to its
// order with N = 3: at each step it waits until the passes stand still at the barrier - as many
// waiting as there are issues with no stored count, up to 3, the issue it let go last stored - and
// requires the issues they hold to be the first that many of the fill's order among the issues
// with no stored count: each pass that opened holds the issue with the most links that is neither
// stored nor claimed. Then it lets the first of them go. Where after holds the hold past each
// commit, it lets the pass it let go before on past its commit only once the passes stand still
// again, so the slot that commit freed goes to a pass that had found none. stopped says why a
// process or a round that could take that slot has ended, which fails a step whose issue let go
// is stored with fewer passes at the barrier than it wants: a process's round ends only once it
// has taken every issue, each then stored or claimed, so in a fill that keeps its order no slot
// is left for one that ended to take.
func requireFillOrderAtTheBarrier(t *testing.T, database *store.Store, definition string, barrier, after *backlinkFillBarrier, stopped func() string) {
	t.Helper()
	const slots = 3
	type standing struct{ held, unstored []string }
	released, past := "", ""
	for step := 1; ; step++ {
		state := testwait.Until(t, fmt.Sprintf("the fill's passes to stand still at the barrier (step %d)", step), func() (standing, bool) {
			why := stopped()
			unstored := fillUnstored(t, database.Pool, definition)
			waits := barrier.waiting(t, database.Pool)
			if len(waits) > slots {
				t.Fatalf("step %d: %d passes wait at the barrier at once, more than the %d slots: %v", step, len(waits), slots, waits)
			}
			state := standing{held: waitingIssues(waits), unstored: unstored}
			stored := !slices.Contains(unstored, released)
			still := len(state.held) == min(slots, len(unstored)) && stored
			if !still && stored && why != "" {
				t.Fatalf("step %d: %s with the passes at the barrier holding %q and the issues with no stored count %q", step, why, state.held, unstored)
			}
			return state, still
		})
		want := state.unstored[:len(state.held)]
		if !slices.Equal(slices.Sorted(slices.Values(state.held)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("step %d: the passes at the barrier hold %q, want the first %d of the issues with no stored count, in the fill's order %q", step, state.held, len(want), state.unstored)
		}
		if step == 1 && len(want) < slots {
			t.Fatalf("step 1: %d passes stood at the barrier, want %d: the fill's passes did not wait there, %d at once", len(want), slots, slots)
		}
		if past != "" {
			after.release(t, past)
			past = ""
		}
		if len(want) == 0 {
			return
		}
		released = want[0]
		barrier.release(t, released)
		if after != nil {
			past = released
		}
	}
}

// backlinkFillChildEnv names, in a child of this test binary, the backlinkFillChild
// TestTheBacklinkFillChild runs, as JSON.
const backlinkFillChildEnv = "DISPATCH_TEST_BACKLINK_FILL_CHILD"

// backlinkFillChild is one process of a check that fills one database from several: one round of
// the fill (BacklinkWorker.fill) of the definition named Definition (backlinkTestBuild) over the
// database at Database, with Passes passes, at the barrier whose first key is Barrier and the hold
// past a commit whose first key is After (atBacklinkFillBarrier); with Marks, the process's mark
// loop (RunBacklinkMarks) beside it until the round ends, woken on each mark's notice
// (listenBacklinkMarks) and probed every BacklinkProbeTick, as cmd/dispatch runs it: a mark one
// process's hold skips is counted by another's loop at its probe, since nothing announces it;
// and Held held from being counted in the process (HoldBacklinkIssues).
type backlinkFillChild struct {
	Database   string   `json:"database"`
	Definition string   `json:"definition"`
	Process    string   `json:"process"`
	Passes     int      `json:"passes"`
	Barrier    int32    `json:"barrier"`
	After      int32    `json:"after"`
	Marks      bool     `json:"marks"`
	Held       []string `json:"held"`
}

// backlinkFillRankedLine is what a child writes once its round has read the issues it fills.
const backlinkFillRankedLine = "the round ranked its issues"

// TestTheBacklinkFillChild is the process a check of the fill across processes starts again from
// this test binary, with backlinkFillChildEnv naming what it runs (backlinkFillChild): one round of
// the fill, after which it ends, writing `round: counted=<n> ended=<b> error=<e>`. A round that
// fails, as one whose pass the check ends at the barrier does, fails no test here: the check reads
// the line. Without the variable it skips.
func TestTheBacklinkFillChild(t *testing.T) {
	t.Parallel()
	raw := os.Getenv(backlinkFillChildEnv)
	if raw == "" {
		t.Skipf("%s is unset: the checks of the fill across processes run this test in a child of their binary", backlinkFillChildEnv)
	}
	var child backlinkFillChild
	if err := json.Unmarshal([]byte(raw), &child); err != nil {
		t.Fatalf("read %s: %v", backlinkFillChildEnv, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	database, err := store.Open(ctx, child.Database)
	if err != nil {
		t.Fatalf("open the database the check made: %v", err)
	}
	defer database.Pool.Close()
	identity := newBacklinkIdentity(database.Pool, child.Process, slog.New(slog.NewTextHandler(os.Stderr, nil)), backlinkTestBuild(child.Definition))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	if len(child.Held) > 0 {
		HoldBacklinkIssues(child.Held)
	}
	marks := make(chan struct{})
	if child.Marks {
		wake := listenBacklinkMarks(ctx, t, database)
		probe := time.NewTicker(BacklinkProbeTick)
		go func() {
			defer close(marks)
			defer probe.Stop()
			RunBacklinkMarks(ctx, identity, wake, nil, probe.C)
		}()
	} else {
		close(marks)
	}
	worker := identity.worker(definition)
	atBacklinkFillBarrier(worker, child.Barrier, child.After)
	barrier := worker.at
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
		if point == backlinkFillRanked {
			fmt.Fprintf(os.Stderr, "%s: %s\n", child.Process, backlinkFillRankedLine)
		}
		return barrier(ctx, point, tx, issue)
	}
	round, err := worker.fill(ctx, child.Passes)
	cancel()
	<-marks
	t.Logf("round: counted=%d ended=%t error=%v", round.counted, round.ended, err)
}

// listenBacklinkMarks is a mark loop's wake on BacklinkMarksChannel, as a process's hub gives it
// (cmd/dispatch's configureWakes): a connection of its own over database listens until ctx ends
// and signals the wake at each notice, a signal sent while one waits folding into it.
func listenBacklinkMarks(ctx context.Context, t *testing.T, database *store.Store) <-chan struct{} {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the mark loop's listener: %v", err)
	}
	if _, err := conn.Exec(ctx, `listen `+BacklinkMarksChannel); err != nil {
		t.Fatalf("listen on %s: %v", BacklinkMarksChannel, err)
	}
	wake := make(chan struct{}, 1)
	go func() {
		defer func() { _ = conn.Close(context.Background()) }()
		for {
			if _, err := conn.WaitForNotification(ctx); err != nil {
				return
			}
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}()
	return wake
}

// backlinkFillProcess is a child of this test binary that runs one backlinkFillChild
// (startBacklinkFillProcess).
type backlinkFillProcess struct {
	name   string
	output logtest.Buffer
	done   chan struct{}
	err    error
}

// startBacklinkFillProcess starts a child of this test binary that runs child, without the
// variables that name the test's database server, so it resolves no template: it opens only the
// database child names. The check's cleanup kills it if it still runs, and waits for it.
func startBacklinkFillProcess(t *testing.T, child backlinkFillChild) *backlinkFillProcess {
	t.Helper()
	raw, err := json.Marshal(child)
	if err != nil {
		t.Fatalf("write the child's %s: %v", backlinkFillChildEnv, err)
	}
	timeout := "0"
	if end, bounded := testwait.GiveUpAt(t); bounded {
		timeout = time.Until(end).Round(time.Second).String()
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTheBacklinkFillChild$", "-test.count=1", "-test.v", "-test.timeout="+timeout)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, storetest.DatabaseURLEnv+"=") && !strings.HasPrefix(entry, storetest.DatabaseURLFromEnv+"=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, backlinkFillChildEnv+"="+string(raw))
	process := &backlinkFillProcess{name: child.Process, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &process.output, &process.output
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", child.Process, err)
	}
	go func() {
		defer close(process.done)
		process.err = cmd.Wait()
	}()
	t.Cleanup(func() {
		if !process.exited() {
			_ = cmd.Process.Kill()
		}
		testwait.Receive(t, fmt.Sprintf("%s to end during cleanup", child.Process), process.done)
	})
	return process
}

// exited says the process has ended.
func (p *backlinkFillProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// awaitRanked waits until the process's round has read the issues it fills; the process ending
// first fails t.
func (p *backlinkFillProcess) awaitRanked(t *testing.T) {
	t.Helper()
	line := p.name + ": " + backlinkFillRankedLine
	testwait.Until(t, p.name+"'s round to read its issues", func() (string, bool) {
		ended := p.exited()
		if strings.Contains(p.output.String(), line) {
			return "", true
		}
		if ended {
			t.Fatalf("%s ended before its round read its issues (%v):\n%s", p.name, p.err, p.output.String())
		}
		return p.name + " has not read its issues", false
	})
}

// requireEnded waits for the process to end, requires it to have ended passing, and answers the
// error its round ended with, as its line writes it ("<nil>" for none).
func (p *backlinkFillProcess) requireEnded(t *testing.T) string {
	t.Helper()
	testwait.Receive(t, p.name+" to end", p.done)
	output := p.output.String()
	if p.err != nil || !strings.Contains(output, "--- PASS: TestTheBacklinkFillChild") {
		t.Fatalf("%s ended with %v:\n%s", p.name, p.err, output)
	}
	_, line, found := strings.Cut(output, "round: ")
	if !found {
		t.Fatalf("%s wrote no line of its round:\n%s", p.name, output)
	}
	line, _, _ = strings.Cut(line, "\n")
	_, roundErr, _ := strings.Cut(line, " error=")
	return roundErr
}

// TestTheFillHoldsAtMostNPassesAcrossProcesses holds N, the passes of one definition's fill at
// once, across the processes of the definition: two processes, each a child of this test binary
// (TestTheBacklinkFillChild) with N = 3 for one definition, fill 12 issues, each pass waiting at
// the barrier after its slot and its claim. The check counts the waits on the barrier in pg_locks
// at every read while it stands: never more than 3, and 3 at once. While the 3 wait, each
// process's mark loop counts the marked issue the other holds from being counted
// (HoldBacklinkIssues), so a mark loop takes no slot; a pass whose transaction the check ends at
// the barrier frees its slot to a pass that found none; and a second definition, filling at the
// same time from a third process with its own N = 3, holds its own 3 slots, so the slots are the
// definition's. Once the barrier is let go and the rounds end, a worker of each definition ends
// its fill, and every stored count is Q.
func TestTheFillHoldsAtMostNPassesAcrossProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const passes = 3
	database := newFillSeed(t)
	issues := slices.Sorted(maps.Keys(fillLinks))
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		for n := len(issues) + 1; n <= 12; n++ {
			key := fmt.Sprintf("ACME-%d", n)
			createFillIssue(t, tx, key)
			issues = append(issues, key)
		}
	})
	dropBacklinkMarks(t, database)
	first := newBacklinkWorker(t, database, "definition")
	second := newBacklinkWorker(t, database, "definition-second")
	firstBarrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
	secondBarrier := holdBacklinkFillBarrier(t, database, backlinkFillSecondBarrierKey, issues)
	t.Cleanup(func() {
		firstBarrier.releaseAll(t)
		secondBarrier.releaseAll(t)
	})
	// ACME-8 and ACME-9 have no link and come last in the fill's order, so none of the six passes
	// the barrier holds, of either definition, holds them.
	url := database.Pool.Config().ConnString()
	processes := []*backlinkFillProcess{
		startBacklinkFillProcess(t, backlinkFillChild{Database: url, Definition: "definition", Process: "backlink-fill-a",
			Passes: passes, Barrier: backlinkFillBarrierKey, Marks: true, Held: []string{"ACME-9"}}),
		startBacklinkFillProcess(t, backlinkFillChild{Database: url, Definition: "definition", Process: "backlink-fill-b",
			Passes: passes, Barrier: backlinkFillBarrierKey, Marks: true, Held: []string{"ACME-8"}}),
		startBacklinkFillProcess(t, backlinkFillChild{Database: url, Definition: "definition-second", Process: "backlink-fill-c",
			Passes: passes, Barrier: backlinkFillSecondBarrierKey}),
	}
	ended := func() string {
		for _, process := range processes {
			if process.exited() {
				return fmt.Sprintf("%s ended (%v):\n%s", process.name, process.err, process.output.String())
			}
		}
		return ""
	}
	most, mostSecond := 0, 0
	// waits reads the waits on both barriers, failing t on more than N of either.
	waits := func() ([]backlinkFillWait, []backlinkFillWait) {
		firstWaits, secondWaits := firstBarrier.waiting(t, database.Pool), secondBarrier.waiting(t, database.Pool)
		if len(firstWaits) > passes {
			t.Fatalf("%d passes of the definition's fill wait at the barrier at once, more than its N = %d: %v", len(firstWaits), passes, firstWaits)
		}
		if len(secondWaits) > passes {
			t.Fatalf("%d passes of the second definition's fill wait at the barrier at once, more than its N = %d: %v", len(secondWaits), passes, secondWaits)
		}
		most, mostSecond = max(most, len(firstWaits)), max(mostSecond, len(secondWaits))
		return firstWaits, secondWaits
	}
	testwait.Until(t, "3 passes of each definition's fill to wait at the barrier", func() (string, bool) {
		why := ended()
		firstWaits, secondWaits := waits()
		full := len(firstWaits) == passes && len(secondWaits) == passes
		if !full && why != "" {
			t.Fatalf("with %d and %d passes at the barrier, %s", len(firstWaits), len(secondWaits), why)
		}
		return fmt.Sprintf("the definition's passes %v, the second definition's %v", firstWaits, secondWaits), full
	})
	held, _ := waits()

	var comment string
	before8, before9 := baseBacklinkCount(t, database.Pool, "ACME-8", nil), baseBacklinkCount(t, database.Pool, "ACME-9", nil)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		comment = createReferenceComment(t, tx, "ACME-4")
		for _, key := range []string{"ACME-8", "ACME-9"} {
			execFixture(t, tx, "cite "+key, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`, comment, key)
		}
	})
	requireBacklinkQChanged(t, database, "ACME-8", nil, before8)
	requireBacklinkQChanged(t, database, "ACME-9", nil, before9)
	want8, want9 := baseBacklinkCount(t, database.Pool, "ACME-8", nil), baseBacklinkCount(t, database.Pool, "ACME-9", nil)
	testwait.Until(t, "each process's mark loop to count its marked issue while 3 passes of the fill wait at the barrier", func() (string, bool) {
		why := ended()
		firstWaits, secondWaits := waits()
		if !slices.Equal(firstWaits, held) || len(secondWaits) != passes {
			t.Fatalf("with no pass let go, the passes at the barrier moved from %v to %v (the second definition's %v)", held, firstWaits, secondWaits)
		}
		if why != "" {
			t.Fatalf("while the barrier held 3 passes, %s", why)
		}
		parts8 := storedBacklinkParts(t, database.Pool, "ACME-8", first.Definition)
		parts9 := storedBacklinkParts(t, database.Pool, "ACME-9", first.Definition)
		return fmt.Sprintf("ACME-8 stores %v (want %d), ACME-9 %v (want %d)", parts8, want8, parts9, want9), parts8[""] == want8 && parts9[""] == want9
	})

	gone := held[0]
	var cancelled bool
	if err := database.Pool.QueryRow(ctx, `select pg_cancel_backend($1)`, gone.pid).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("end the transaction of the pass at the barrier on %s: cancelled %t (%v)", gone.issue, cancelled, err)
	}
	testwait.Until(t, "a pass that found no slot to take the slot of the pass ended at the barrier", func() (string, bool) {
		firstWaits, _ := waits()
		freed := len(firstWaits) == passes && !slices.ContainsFunc(firstWaits, func(wait backlinkFillWait) bool { return wait.pid == gone.pid })
		return fmt.Sprintf("the passes at the barrier %v, the one ended %v", firstWaits, gone), freed
	})

	firstBarrier.releaseAll(t)
	secondBarrier.releaseAll(t)
	for _, process := range processes {
		process.requireEnded(t)
	}
	if most != passes || mostSecond != passes {
		t.Errorf("at most %d and %d passes of the two definitions' fills waited at the barrier at once, want %d of each", most, mostSecond, passes)
	}
	fillToTheEnd(t, first)
	fillToTheEnd(t, second)
	settleBacklinks(t, database, first, second)
	requireBacklinkCountsAreQ(t, database, first.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, second.Definition, backlinkReaders)
}
