package store

// Acceptance of INFRA-6722's write-path task w-g (INFRA-7306 R3) at cybermonklabs/legion#10292's
// head 99d01523. Two readings live here, on a real PostgreSQL, with no Dispatch process:
//
//   - The owner lock statements of the previous release (legion-envoy-v40.14.0) and of this head
//     conflict on the retired schema as the owner lock protocol says: exclusive against anything,
//     shared against exclusive and not against shared, a try takes nothing another holds, and the
//     write phase's statement against all of them (TestWGAcceptBothReleasesOwnerLockFormsConflictAsTheProtocolSays).
//   - What one owner lock costs, the server's time and the client's round trip, over 20,000 calls
//     before and after the migration (TestWGAcceptOwnerLockCostBeforeAndAfterTheGateRetirement).
//
// Each carries a control that must fail: the same reading of a database whose owner_lock takes
// every blocking lock shared, and the same "after" reading of a database the migration has not
// retired.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The previous release's owner lock statements, as legion-envoy-v40.14.0 (20e87df2146c) ships them
// in store/ownerlock.go. Its read phase passes ownerLockArgs: the namespace, the keys, and the two
// windows the gate read, OwnerLockLegacyWindow (600 s) and OwnerLockMarkWindow (3600 s).
const (
	wgPreviousWriteLock = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
	wgPreviousExclusive = `select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock`
	wgPreviousShared    = `select locked_key, legacy_fleet from public.owner_lock('shared', $1, $2::text[], $3, $4) as owner_lock`
	wgPreviousTry       = `select locked_key, legacy_fleet from public.owner_lock('try', $1, $2::text[], $3, $4) as owner_lock`
)

// wgSharedOwnerLock is the control's owner_lock: the retired body, except that 'exclusive' takes
// its keys shared, as a body that swapped or merged its two blocking branches would.
const wgSharedOwnerLock = `
create or replace function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
    legacy_window_secs double precision, mark_window_secs double precision)
returns table (locked_key text, legacy_fleet boolean)
language plpgsql as $$
declare
  key_hash integer;
begin
  legacy_fleet := false;
  if lock_mode = 'try' then
    for locked_key in
      select listed.lock_key
      from pg_catalog.unnest(lock_keys) with ordinality as listed(lock_key, place)
      order by listed.place
    loop
      if pg_catalog.pg_try_advisory_xact_lock(lock_namespace, pg_catalog.hashtext(locked_key)) then
        return next;
      end if;
    end loop;
    return;
  end if;
  for key_hash in
    select distinct pg_catalog.hashtext(keyed.lock_key)
    from pg_catalog.unnest(lock_keys) as keyed(lock_key)
    order by 1
  loop
    perform pg_catalog.pg_advisory_xact_lock_shared(lock_namespace, key_hash);
  end loop;
  return next;
end $$`

// wgLockForm is one owner lock statement of one release.
type wgLockForm struct {
	build, mode string
	sql         string
	// previous is the previous release's read-phase text: it passes the two windows and reads
	// legacy_fleet. write is the write phase's pg_advisory_xact_lock, which takes one key.
	previous, write bool
}

func (f wgLockForm) String() string { return f.build + " " + f.mode }

func (f wgLockForm) args(key string) []any {
	switch {
	case f.write:
		return []any{OwnerLockNamespace, key}
	case f.previous:
		return []any{OwnerLockNamespace, []string{key}, OwnerLockLegacyWindow.Seconds(), time.Hour.Seconds()}
	}
	return []any{OwnerLockNamespace, []string{key}}
}

var wgLockForms = []wgLockForm{
	{build: "previous release", mode: "exclusive", sql: wgPreviousExclusive, previous: true},
	{build: "previous release", mode: "shared", sql: wgPreviousShared, previous: true},
	{build: "previous release", mode: "try", sql: wgPreviousTry, previous: true},
	{build: "previous release", mode: "write", sql: wgPreviousWriteLock, write: true},
	{build: "head", mode: "exclusive", sql: ownersLock},
	{build: "head", mode: "shared", sql: ownersLockShared},
	{build: "head", mode: "try", sql: ownersTryLock},
	{build: "head", mode: "write", sql: ownerLock, write: true},
}

// run runs f for key in tx. took is whether f now holds key's lock: a blocking form that answered
// holds it, a try holds it when it answered the key. legacy is every legacy_fleet the previous
// release's text read, a null read as true.
func (f wgLockForm) run(ctx context.Context, tx pgx.Tx, key string) (took bool, legacy []bool, err error) {
	rows, err := tx.Query(ctx, f.sql, f.args(key)...)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if f.write {
			continue
		}
		var locked *string
		if f.previous {
			var fleet *bool
			if err := rows.Scan(&locked, &fleet); err != nil {
				return false, nil, err
			}
			legacy = append(legacy, fleet == nil || *fleet)
		} else if err := rows.Scan(&locked); err != nil {
			return false, nil, err
		}
		if f.mode == "try" && locked != nil && *locked == key {
			took = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, nil, err
	}
	if f.mode != "try" {
		took = true
	}
	return took, legacy, nil
}

// wgLockMatrix runs every pair of wgLockForms on database, the first holding an owner's lock and
// the second asking for it under a 250 ms lock_timeout, and answers every cell whose outcome is
// not the protocol's: the two conflict unless both are shared.
func wgLockMatrix(t *testing.T, database *Store) []string {
	t.Helper()
	ctx := t.Context()
	var problems []string
	for _, holder := range wgLockForms {
		for _, waiter := range wgLockForms {
			key := fmt.Sprintf("issue:WG-%s-%s", strings.ReplaceAll(holder.String(), " ", "-"), strings.ReplaceAll(waiter.String(), " ", "-"))
			if problem := wgLockCell(ctx, database, holder, waiter, key); problem != "" {
				problems = append(problems, fmt.Sprintf("%s held, %s asked: %s", holder, waiter, problem))
			}
		}
	}
	return problems
}

func wgLockCell(ctx context.Context, database *Store, holder, waiter wgLockForm, key string) string {
	held, err := database.Pool.Begin(ctx)
	if err != nil {
		return "begin the holder: " + err.Error()
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	took, legacy, err := holder.run(ctx, held, key)
	switch {
	case err != nil:
		return "the holder's statement failed: " + err.Error()
	case !took:
		return "the holder did not take a key nobody held"
	case slices.Contains(legacy, true):
		return fmt.Sprintf("the holder read legacy_fleet %v, want false", legacy)
	}
	asked, err := database.Pool.Begin(ctx)
	if err != nil {
		return "begin the waiter: " + err.Error()
	}
	defer func() { _ = asked.Rollback(context.Background()) }()
	if _, err := asked.Exec(ctx, `set local lock_timeout = '250ms'`); err != nil {
		return "bound the waiter: " + err.Error()
	}
	conflict := !(holder.mode == "shared" && waiter.mode == "shared")
	took, legacy, err = waiter.run(ctx, asked, key)
	var pgErr *pgconn.PgError
	switch {
	case slices.Contains(legacy, true):
		return fmt.Sprintf("the waiter read legacy_fleet %v, want false", legacy)
	case waiter.mode == "try" && err != nil:
		return "the try failed: " + err.Error()
	case waiter.mode == "try" && took == conflict:
		if conflict {
			return "the try took a key the holder holds"
		}
		return "the try did not take a key the holder holds shared"
	case waiter.mode == "try":
		return ""
	case conflict && err == nil:
		return "granted at once, want a wait (lock_timeout, 55P03): two writers of one owner ran together"
	case conflict && !(errors.As(err, &pgErr) && pgErr.Code == "55P03"):
		return "failed with " + err.Error() + ", want 55P03 lock_timeout"
	case !conflict && err != nil:
		return "waited or failed (" + err.Error() + "), want granted: two shared holders conflict"
	}
	return ""
}

// The owner lock statement forms of the previous release and of this head conflict on the retired
// schema as the owner lock protocol says, every previous-release read answers legacy_fleet false,
// and the control, the same matrix over an owner_lock that takes exclusive keys shared, fails.
func TestWGAcceptBothReleasesOwnerLockFormsConflictAsTheProtocolSays(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion)
	if problems := wgLockMatrix(t, database); len(problems) > 0 {
		t.Errorf("%d of %d cells break the protocol on the retired schema:\n%s", len(problems), len(wgLockForms)*len(wgLockForms), strings.Join(problems, "\n"))
	}
	t.Run("control: an owner_lock that takes exclusive keys shared fails the matrix", func(t *testing.T) {
		t.Parallel()
		control := openMigratedTestStore(t, ownerLockGateRetiredVersion)
		if _, err := control.Pool.Exec(t.Context(), wgSharedOwnerLock); err != nil {
			t.Fatalf("install the control's owner_lock: %v", err)
		}
		problems := wgLockMatrix(t, control)
		t.Logf("the control's matrix: %d cells break the protocol:\n%s", len(problems), strings.Join(problems, "\n"))
		if !slices.ContainsFunc(problems, func(p string) bool {
			return strings.HasPrefix(p, "previous release exclusive held, head exclusive asked:")
		}) {
			t.Errorf("the matrix passed the cell of the previous release's exclusive lock and the head's exclusive lock over an owner_lock that takes both shared: the check cannot see two writers of one owner run together")
		}
	})
}

// ───── the cost of one owner lock ───────────────────────────────────────────

const wgCostCalls = 20000

// wgFunctionStat is pg_stat_user_functions' counts of one function.
type wgFunctionStat struct {
	calls           int64
	totalMS, selfMS float64
}

// wgCost is one reading of wgCostCalls owner locks, each in a transaction of its own on one
// connection.
type wgCost struct {
	name            string
	statement       string
	roundTrip       []time.Duration // the statement's, sent and its rows read, per call
	transaction     []time.Duration // begin, the statement, commit, per call
	statementCalls  int64
	statementMeanMS float64 // pg_stat_statements' mean_exec_time of the top-level statement
	functions       map[string]wgFunctionStat
}

func (c wgCost) percentile(samples []time.Duration, p float64) time.Duration {
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[min(len(sorted)-1, int(float64(len(sorted))*p))]
}

func wgMean(samples []time.Duration) time.Duration {
	var total time.Duration
	for _, sample := range samples {
		total += sample
	}
	return total / time.Duration(len(samples))
}

func (c wgCost) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%d calls of %s):\n", c.name, len(c.roundTrip), c.statement)
	fmt.Fprintf(&b, "  client round trip: mean %.4f ms, p50 %.4f ms, p95 %.4f ms, p99 %.4f ms\n",
		ms(wgMean(c.roundTrip)), ms(c.percentile(c.roundTrip, .5)), ms(c.percentile(c.roundTrip, .95)), ms(c.percentile(c.roundTrip, .99)))
	fmt.Fprintf(&b, "  whole transaction (begin, lock, commit): mean %.4f ms, p50 %.4f ms, p99 %.4f ms\n",
		ms(wgMean(c.transaction)), ms(c.percentile(c.transaction, .5)), ms(c.percentile(c.transaction, .99)))
	fmt.Fprintf(&b, "  server, pg_stat_statements top-level: %d calls, mean_exec_time %.4f ms\n", c.statementCalls, c.statementMeanMS)
	for _, name := range []string{"owner_lock", "owner_lock_fleet", "owner_lock_fleet_read"} {
		stat := c.functions[name]
		perCall := 0.0
		if stat.calls > 0 {
			perCall = stat.totalMS / float64(stat.calls)
		}
		fmt.Fprintf(&b, "  server, pg_stat_user_functions %s: %d calls, total %.4f ms a call, self %.1f ms in all\n", name, stat.calls, perCall, stat.selfMS)
	}
	return b.String()
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// gateFree is nil when the reading saw every owner lock call and no fleet read: the retired body.
// It is what the reading after the migration must answer.
func (c wgCost) gateFree() error {
	if got := c.functions["owner_lock"].calls; got < wgCostCalls {
		return fmt.Errorf("pg_stat_user_functions counted %d calls of owner_lock, want at least %d: the reading did not see the calls it made", got, wgCostCalls)
	}
	fleet, read := c.functions["owner_lock_fleet"].calls, c.functions["owner_lock_fleet_read"].calls
	if fleet != 0 || read != 0 {
		return fmt.Errorf("the %d owner locks called owner_lock_fleet %d times and owner_lock_fleet_read %d times, want 0: the gate still runs", wgCostCalls, fleet, read)
	}
	return nil
}

// gated is nil when the reading saw the gate on every call: one owner_lock_fleet and two fleet
// reads each, the before reading's shape, which shows the instrument sees the gate where it runs.
func (c wgCost) gated() error {
	fleet, read := c.functions["owner_lock_fleet"].calls, c.functions["owner_lock_fleet_read"].calls
	if fleet != wgCostCalls || read != 2*wgCostCalls {
		return fmt.Errorf("owner_lock_fleet %d calls and owner_lock_fleet_read %d, want %d and %d", fleet, read, wgCostCalls, 2*wgCostCalls)
	}
	return nil
}

// wgReadFunctions reads pg_stat_user_functions for the owner lock's functions on conn, once the
// backend has flushed what it counted.
func wgReadFunctions(t *testing.T, conn *pgxpool.Conn) map[string]wgFunctionStat {
	t.Helper()
	ctx := t.Context()
	if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush the backend's function counts: %v", err)
	}
	// The flush runs once the backend is idle after a statement; this one ends that statement's
	// transaction, and the clear drops any snapshot of the counts this backend holds.
	if _, err := conn.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := conn.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `
		select funcname, calls, total_time, self_time from pg_stat_user_functions
		where schemaname = 'public' and funcname in ('owner_lock', 'owner_lock_fleet', 'owner_lock_fleet_read')`)
	if err != nil {
		t.Fatalf("read pg_stat_user_functions: %v", err)
	}
	stats := map[string]wgFunctionStat{}
	var name string
	var stat wgFunctionStat
	if _, err := pgx.ForEachRow(rows, []any{&name, &stat.calls, &stat.totalMS, &stat.selfMS}, func() error {
		stats[name] = stat
		return nil
	}); err != nil {
		t.Fatalf("read pg_stat_user_functions: %v", err)
	}
	return stats
}

// wgMeasure sends statement with args wgCostCalls times on one connection of database, each call
// in a transaction of its own, after 500 calls that are not counted, and reads what it cost.
func wgMeasure(t *testing.T, database *Store, name, statement string, args []any) wgCost {
	t.Helper()
	ctx := t.Context()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set track_functions = 'all'`); err != nil {
		t.Fatalf("count function calls on the measuring connection: %v", err)
	}
	one := func() (time.Duration, time.Duration) {
		started := time.Now()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sent := time.Now()
		rows, err := tx.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for rows.Next() {
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		roundTrip := time.Since(sent)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return roundTrip, time.Since(started)
	}
	for range 500 {
		one()
	}
	if _, err := conn.Exec(ctx, `select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), 0)`); err != nil {
		t.Fatalf("reset pg_stat_statements for this database (the server must preload pg_stat_statements): %v", err)
	}
	before := wgReadFunctions(t, conn)
	cost := wgCost{name: name, statement: statement, functions: map[string]wgFunctionStat{}}
	for range wgCostCalls {
		roundTrip, transaction := one()
		cost.roundTrip = append(cost.roundTrip, roundTrip)
		cost.transaction = append(cost.transaction, transaction)
	}
	after := wgReadFunctions(t, conn)
	for _, function := range []string{"owner_lock", "owner_lock_fleet", "owner_lock_fleet_read"} {
		cost.functions[function] = wgFunctionStat{
			calls:   after[function].calls - before[function].calls,
			totalMS: after[function].totalMS - before[function].totalMS,
			selfMS:  after[function].selfMS - before[function].selfMS,
		}
	}
	if err := conn.QueryRow(ctx, `
		select coalesce(sum(calls), 0)::bigint, coalesce(sum(total_exec_time) / nullif(sum(calls), 0), 0)
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database())
			and toplevel and query like '%from public.owner_lock(%'`).Scan(&cost.statementCalls, &cost.statementMeanMS); err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	return cost
}

// wgSeedFleet seeds the fleet the worker's reading of #10292 seeded: four live processes and twenty
// published builds, all at owner lock protocol 1, so the gate's reads scan a fleet and find no
// earlier build.
func wgSeedFleet(t *testing.T, database *Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol, last_live_at)
		select 'wg-build-' || g, '', 1, now() from generate_series(1, 20) g`); err != nil {
		t.Fatalf("seed the published builds: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, dashboard_build, owner_lock_protocol)
		select gen_random_uuid(), 'wg-build-' || g, 1 from generate_series(1, 4) g`); err != nil {
		t.Fatalf("seed the live processes: %v", err)
	}
}

// One owner lock costs less once the migration has retired the gate: over 20,000 uncontended
// calls each, the server's time of the statement and of owner_lock fall, the client's round trip
// falls, and no call reaches the fleet read. The before reading sees the gate on every call, so
// the instrument can see it; the control takes the after reading of a database the migration has
// not retired, and its gate-free check fails.
func TestWGAcceptOwnerLockCostBeforeAndAfterTheGateRetirement(t *testing.T) {
	ctx := t.Context()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	if _, err := database.Pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("create pg_stat_statements: %v", err)
	}
	wgSeedFleet(t, database)
	previousArgs := []any{OwnerLockNamespace, []string{"issue:WG-COST"}, OwnerLockLegacyWindow.Seconds(), time.Hour.Seconds()}
	headArgs := []any{OwnerLockNamespace, []string{"issue:WG-COST"}}

	before := wgMeasure(t, database, "before: the gate, the previous release's statement", wgPreviousExclusive, previousArgs)
	t.Log(before)
	if err := before.gated(); err != nil {
		t.Errorf("the before reading does not see the gate on every call: %v", err)
	}
	if err := database.migrate(ctx, migrationsThrough(t, ownerLockGateRetiredVersion)); err != nil {
		t.Fatalf("retire the gate: %v", err)
	}
	afterPrevious := wgMeasure(t, database, "after: no gate, the previous release's statement", wgPreviousExclusive, previousArgs)
	t.Log(afterPrevious)
	after := wgMeasure(t, database, "after: no gate, this head's statement", ownersLock, headArgs)
	t.Log(after)
	for _, reading := range []wgCost{afterPrevious, after} {
		if err := reading.gateFree(); err != nil {
			t.Errorf("%s: %v", reading.name, err)
		}
	}
	if after.statementMeanMS >= before.statementMeanMS {
		t.Errorf("the statement's server time is %.4f ms after and %.4f ms before, want lower after", after.statementMeanMS, before.statementMeanMS)
	}
	perCall := func(c wgCost) float64 {
		return c.functions["owner_lock"].totalMS / float64(max(1, c.functions["owner_lock"].calls))
	}
	if perCall(after) >= perCall(before) {
		t.Errorf("owner_lock's server time is %.4f ms a call after and %.4f ms before, want lower after", perCall(after), perCall(before))
	}
	if wgMean(after.roundTrip) >= wgMean(before.roundTrip) {
		t.Errorf("the client's round trip is %.4f ms after and %.4f ms before at the mean, want lower after", ms(wgMean(after.roundTrip)), ms(wgMean(before.roundTrip)))
	}
	t.Logf("server time a call: statement %.4f -> %.4f ms (%.1f%%), owner_lock %.4f -> %.4f ms; round trip mean %.4f -> %.4f ms, p99 %.4f -> %.4f ms",
		before.statementMeanMS, after.statementMeanMS, 100*(after.statementMeanMS-before.statementMeanMS)/before.statementMeanMS,
		perCall(before), perCall(after), ms(wgMean(before.roundTrip)), ms(wgMean(after.roundTrip)),
		ms(before.percentile(before.roundTrip, .99)), ms(after.percentile(after.roundTrip, .99)))

	t.Run("control: the after reading of a database the migration has not retired", func(t *testing.T) {
		control := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
		if _, err := control.Pool.Exec(t.Context(), `create extension if not exists pg_stat_statements`); err != nil {
			t.Fatalf("create pg_stat_statements: %v", err)
		}
		wgSeedFleet(t, control)
		reading := wgMeasure(t, control, "control: this head's statement on the gate's schema", ownersLock, headArgs)
		t.Log(reading)
		err := reading.gateFree()
		t.Logf("the control's gate-free check: %v", err)
		if err == nil {
			t.Errorf("the gate-free check passed a database whose owner_lock still runs the gate: the after reading cannot see the gate")
		}
	})
}

// wgRoundTrips sends the before side's statement on one connection of before and the after side's
// on one connection of after, wgCostCalls times each, one call of each side per round, each call in
// a transaction of its own, the side that goes first alternating by round, so the runner's drift
// falls on both sides alike. It answers each side's round trips, in rounds.
func wgRoundTrips(t *testing.T, before, after *Store, beforeSQL string, beforeArgs []any, afterSQL string, afterArgs []any) ([]time.Duration, []time.Duration) {
	t.Helper()
	ctx := t.Context()
	side := func(database *Store, statement string, args []any) func() time.Duration {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release)
		return func() time.Duration {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sent := time.Now()
			rows, err := tx.Query(ctx, statement, args...)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			roundTrip := time.Since(sent)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			return roundTrip
		}
	}
	first, second := side(before, beforeSQL, beforeArgs), side(after, afterSQL, afterArgs)
	for range 500 {
		first()
		second()
	}
	beforeTrips, afterTrips := make([]time.Duration, wgCostCalls), make([]time.Duration, wgCostCalls)
	for round := range wgCostCalls {
		if round%2 == 0 {
			beforeTrips[round] = first()
			afterTrips[round] = second()
		} else {
			afterTrips[round] = second()
			beforeTrips[round] = first()
		}
	}
	return beforeTrips, afterTrips
}

// wgGain is the mean of before less after over the rounds, in ms, and its standard error.
func wgGain(before, after []time.Duration) (mean, standardError float64) {
	n := float64(len(before))
	differences := make([]float64, len(before))
	for round := range before {
		differences[round] = ms(before[round] - after[round])
		mean += differences[round] / n
	}
	var squares float64
	for _, difference := range differences {
		squares += (difference - mean) * (difference - mean)
	}
	return mean, math.Sqrt(squares/(n-1)) / math.Sqrt(n)
}

// wgGainShown is nil when after's round trip is shorter than before's by more than three standard
// errors of the paired difference: a gain the runner's noise does not explain.
func wgGainShown(before, after []time.Duration) error {
	mean, standardError := wgGain(before, after)
	if mean > 3*standardError {
		return nil
	}
	return fmt.Errorf("the round trip fell by %.4f ms at the mean, standard error %.4f ms: within three standard errors of no change", mean, standardError)
}

// The client's round trip of one owner lock, read with both sides interleaved so the order of the
// readings cannot make the gain: the previous release's statement on a database the migration has
// not retired against this head's statement on one it has, one call of each per round. The gain
// must exceed three standard errors of the paired difference. The control reads two databases the
// migration has not retired the same way, with this head's statement on the second, and must show
// no gain.
func TestWGAcceptOwnerLockRoundTripInterleaved(t *testing.T) {
	gated := func() *Store {
		database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
		wgSeedFleet(t, database)
		return database
	}
	previousArgs := []any{OwnerLockNamespace, []string{"issue:WG-COST"}, OwnerLockLegacyWindow.Seconds(), time.Hour.Seconds()}
	headArgs := []any{OwnerLockNamespace, []string{"issue:WG-COST"}}
	report := func(name string, before, after []time.Duration) {
		mean, standardError := wgGain(before, after)
		percentile := func(samples []time.Duration, p float64) float64 {
			sorted := slices.Clone(samples)
			slices.Sort(sorted)
			return ms(sorted[min(len(sorted)-1, int(float64(len(sorted))*p))])
		}
		t.Logf("%s: before mean %.4f p50 %.4f p95 %.4f p99 %.4f ms; after mean %.4f p50 %.4f p95 %.4f p99 %.4f ms; gain %.4f ms, standard error %.4f ms",
			name, ms(wgMean(before)), percentile(before, .5), percentile(before, .95), percentile(before, .99),
			ms(wgMean(after)), percentile(after, .5), percentile(after, .95), percentile(after, .99), mean, standardError)
	}

	retired := gated()
	if err := retired.migrate(t.Context(), migrationsThrough(t, ownerLockGateRetiredVersion)); err != nil {
		t.Fatalf("retire the gate: %v", err)
	}
	before, after := wgRoundTrips(t, gated(), retired, wgPreviousExclusive, previousArgs, ownersLock, headArgs)
	report("the gate's schema and the previous release's statement, against the retired schema and this head's statement", before, after)
	if err := wgGainShown(before, after); err != nil {
		t.Errorf("the gate's retirement shows no round-trip gain: %v", err)
	}

	t.Run("control: two databases the migration has not retired", func(t *testing.T) {
		before, after := wgRoundTrips(t, gated(), gated(), wgPreviousExclusive, previousArgs, ownersLock, headArgs)
		report("control", before, after)
		err := wgGainShown(before, after)
		t.Logf("the control's gain check: %v", err)
		if err == nil {
			t.Errorf("the gain check found a round-trip gain between two databases that both run the gate: the comparison cannot tell the retirement from a difference between the two sides")
		}
	})
}
