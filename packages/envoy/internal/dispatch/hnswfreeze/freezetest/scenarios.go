// Package freezetest drives real Dispatch processes and reads their logs and PostgreSQL catalogs.
// It is shared by the command-line proof and cmd/dispatch's process behavior tests.
package freezetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Process is one actual envoy-dispatch. Stop waits for its exit; Logs is safe during writes.
// HNSWAtStart is every heap the freeze inventories (hnswfreeze.FreezePopulation with an HNSW
// index), read just before the harness started the process: heaps can only join that population
// while it runs, so its first pass read at least these.
type Process struct {
	Logs        func() string
	Stop        func() error
	URL         string
	HNSWAtStart []string
}

// Harness owns a fresh migrated database. Start must start an actual server, with env overriding
// its test settings. A Go test supplies startDispatchProcessWith and testwait; the proof command
// supplies held-port.py and a context bounded by the builds Job's deadline.
type Harness struct {
	DB     *store.Store
	Start  func(label string, env map[string]string) (Process, error)
	Wait   func(context.Context, string, func() (bool, error)) error
	Record func(string, any) error
	// Threshold zero tests the production expression with the server's actual setting.
	// A positive value is the absolute override used by small isolated Go fixtures.
	Threshold int64
}

// Failure identifies the behavioral predicate, so a broken fixture cannot count as a successful
// negative control merely because its process returned a nonzero status.
type Failure struct{ Predicate, Detail string }

func (e *Failure) Error() string { return e.Predicate + ": " + e.Detail }
func failed(predicate, format string, args ...any) error {
	return &Failure{predicate, fmt.Sprintf(format, args...)}
}

// Await polls a fact, never using a fixed sleep to order two actors. Its only deadline is ctx's.
func Await(ctx context.Context, what string, ready func() (bool, error)) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		ok, err := ready()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, ctx.Err())
		case <-tick.C:
		}
	}
}

func (h Harness) wait(ctx context.Context, what string, ready func() (bool, error)) error {
	if h.Wait != nil {
		return h.Wait(ctx, what, ready)
	}
	return Await(ctx, what, ready)
}
func (h Harness) record(name string, value any) error {
	if h.Record == nil {
		return nil
	}
	return h.Record(name, value)
}
func (h Harness) exec(ctx context.Context, statements ...string) error {
	for _, sql := range statements {
		if _, err := h.DB.Pool.Exec(ctx, sql); err != nil {
			return fmt.Errorf("fixture SQL %s: %w", sql, err)
		}
	}
	return nil
}
func (h Harness) threshold(ctx context.Context) (int64, error) {
	if h.Threshold > 0 {
		return h.Threshold, nil
	}
	var threshold int64
	err := h.DB.Pool.QueryRow(ctx, `select current_setting('autovacuum_freeze_max_age')::bigint - 50000000`).Scan(&threshold)
	if err == nil && (threshold < 1 || threshold > 200000) {
		err = fmt.Errorf("scenario proof needs a scratch server's autovacuum_freeze_max_age between 50000001 and 50200000; got threshold %d", threshold)
	}
	return threshold, err
}
func (h Harness) start(ctx context.Context, label string, threshold int64, every time.Duration) (Process, error) {
	env := map[string]string{"DISPATCH_TEST_HNSW_FREEZE_INTERVAL": every.String()}
	if threshold > 0 {
		env["DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"] = strconv.FormatInt(threshold, 10)
	}
	atStart, err := h.hnswHeaps(ctx)
	if err != nil {
		return Process{}, err
	}
	p, err := h.Start(label, env)
	p.HNSWAtStart = atStart
	return p, err
}

// hnswHeaps is every heap the freeze inventories, the relations of hnswfreeze.FreezePopulation that
// hold an HNSW index (hnswfreeze.HNSWIndexed), by its schema-qualified name.
func (h Harness) hnswHeaps(ctx context.Context) ([]string, error) {
	rows, err := h.DB.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid=c.relnamespace
		where `+hnswfreeze.FreezePopulation+` and `+hnswfreeze.HNSWIndexed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func field(line, key string) string { value, _ := horizontest.Field(line, key); return value }
func lines(raw, message, table string) []string {
	result := []string{}
	for line := range strings.Lines(raw) {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		line = strings.TrimSuffix(line, "\n")
		if field(line, "msg") == message && (table == "" || field(line, "table") == table) {
			result = append(result, line)
		}
	}
	return result
}

const runMessage = "dispatch: HNSW freeze"
const inventoryMessage = "dispatch: HNSW freeze inventory"
const oldestMessage = "dispatch: freeze oldest relation"

func (h Harness) run(ctx context.Context, p Process, name, outcome string, after int) (string, error) {
	var result string
	err := h.wait(ctx, name+" to log "+outcome, func() (bool, error) {
		raw := p.Logs()
		for _, line := range lines(raw[min(after, len(raw)):], runMessage, name) {
			if field(line, "outcome") == "error" {
				return false, fmt.Errorf("server reported %s", line)
			}
			if field(line, "outcome") == outcome {
				result = line
				return true, nil
			}
		}
		return false, nil
	})
	return result, err
}

// inventory checks the process's one first-pass inventory against the population that pass could
// read. Heaps only join it while the process runs (a server builds a project's meaning-vector
// graph on its own), so the pass read at least the heaps present at the process's start and at
// most those present now: the line must name every one of the first, each with its age, once, and
// nothing outside the second.
func (h Harness) inventory(ctx context.Context, p Process) error {
	return h.wait(ctx, "the complete first-pass inventory barrier", func() (bool, error) {
		entries := lines(p.Logs(), inventoryMessage, "")
		if len(entries) == 0 {
			return false, nil
		}
		if len(entries) != 1 {
			return false, failed("inventory", "got %d inventory lines", len(entries))
		}
		var listed []struct {
			Table string `json:"table"`
			Age   *int64 `json:"age"`
		}
		if err := json.Unmarshal([]byte(field(entries[0], "tables")), &listed); err != nil {
			return false, err
		}
		if listed == nil {
			return false, failed("inventory", "inventory is null, not []")
		}
		now, err := h.hnswHeaps(ctx)
		if err != nil {
			return false, err
		}
		present := map[string]bool{}
		for _, name := range now {
			present[name] = true
		}
		seen := map[string]bool{}
		for _, entry := range listed {
			if entry.Age == nil || seen[entry.Table] {
				return false, failed("inventory", "missing age or duplicate: %+v", entry)
			}
			if !present[entry.Table] {
				return false, failed("inventory", "listed %s, which the catalog %v does not hold", entry.Table, now)
			}
			seen[entry.Table] = true
		}
		for _, name := range p.HNSWAtStart {
			if !seen[name] {
				return false, failed("inventory", "omitted %s, an HNSW heap before the process started", name)
			}
		}
		return true, nil
	})
}

func (h Harness) makeTable(ctx context.Context, name string, indexed bool, rows int) error {
	sql := []string{
		`create table freeze_proof.` + name + ` (id integer primary key, embedding vector(3), padding text) with (autovacuum_enabled=false)`,
		`alter table freeze_proof.` + name + ` alter column padding set storage plain`,
		fmt.Sprintf(`insert into freeze_proof.%s select i, '[1,0,0]', repeat(md5(i::text), 56) from generate_series(1,%d) i`, name, rows),
	}
	if indexed {
		sql = append(sql, `create index on freeze_proof.`+name+` using hnsw (embedding vector_cosine_ops)`)
	}
	sql = append(sql, `delete from freeze_proof.`+name+` where id % 2 = 0`, `analyze freeze_proof.`+name)
	return h.exec(ctx, sql...)
}

// age assigns rolled-back subtransaction xids, without pg_catalog writes or server settings.
func (h Harness) age(ctx context.Context, count int64) error {
	return h.exec(ctx, fmt.Sprintf(`do $$ begin for i in 1..%d loop begin insert into freeze_proof.xids values (i); raise exception 'age fixture'; exception when raise_exception then null; end; end loop; end $$`, count))
}
func (h Harness) xid(ctx context.Context, name string) (string, error) {
	var value string
	err := h.DB.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid=$1::regclass`, name).Scan(&value)
	return value, err
}

// checkpoint performs a checkpoint, which needs superuser or pg_checkpoint, and returns the
// count of checkpoints performed so far.
func (h Harness) checkpoint(ctx context.Context) (int64, error) {
	if err := h.exec(ctx, `checkpoint`); err != nil {
		return 0, err
	}
	var done int64
	err := h.DB.Pool.QueryRow(ctx, `select num_done from pg_stat_checkpointer`).Scan(&done)
	return done, err
}

func (h Harness) completed(ctx context.Context, line, name string, requireNew bool) error {
	if field(line, "index_scans") != "0" {
		return failed("index_scans", "%s", line)
	}
	for _, key := range []string{"age_before", "age_after", "cutoff", "cutoff_age", "relfrozenxid", "duration", "verbose"} {
		if field(line, key) == "" {
			return failed("cutoff", "missing %s: %s", key, line)
		}
	}
	raw := field(line, "verbose")
	if !strings.Contains(strings.SplitN(raw, "\n", 2)[0], "."+name+"\": index scans: 0") {
		return failed("heap_report", "not the exact target heap with zero index scans: %s", line)
	}
	if !strings.Contains(raw, "\nremovable cutoff: "+field(line, "cutoff")+", which was "+field(line, "cutoff_age")+" XIDs old") {
		return failed("cutoff", "logged cutoff does not match the raw PostgreSQL report: %s", line)
	}
	actual, err := h.xid(ctx, name)
	if err != nil {
		return err
	}
	if actual != field(line, "relfrozenxid") {
		return failed("relfrozenxid", "catalog %s != log: %s", actual, line)
	}
	if actual != field(line, "cutoff") {
		return failed("frozen_to_cutoff", "catalog relfrozenxid %s did not reach the removable cutoff: %s", actual, line)
	}
	reported := field(line, "reported_new_relfrozenxid")
	if (requireNew && reported == "") || (reported != "" && actual != reported) {
		return failed("relfrozenxid", "catalog %s != reported new: %s", actual, line)
	}
	if reported != "" && !strings.Contains(raw, "\nnew relfrozenxid: "+reported+",") {
		return failed("relfrozenxid", "reported new xid is absent from the raw PostgreSQL report: %s", line)
	}
	return nil
}

// Scenario drives exactly one of the seven specification cases on a fresh database.
func (h Harness) Scenario(ctx context.Context, which string) (err error) {
	threshold, err := h.threshold(ctx)
	if err != nil {
		return err
	}
	if err = h.exec(ctx, `create schema freeze_proof`, `create table freeze_proof.xids (id bigint) with (autovacuum_enabled=false)`); err != nil {
		return err
	}
	if which == "f" {
		return h.empty(ctx)
	}
	var checkpointsBefore int64
	if which == "a" {
		// PostgreSQL freezes a page even without FREEZE when the vacuum writes its first full-page
		// image after a checkpoint (pruneheap.c). The no-FREEZE wrong build therefore fails (a) only
		// when no checkpoint runs between the tables' creation and the pass: this case takes one now,
		// which restarts the timed schedule, and refuses a run in which another one is performed.
		if checkpointsBefore, err = h.checkpoint(ctx); err != nil {
			return err
		}
	}
	if err = h.makeTable(ctx, "first", true, 100); err != nil {
		return err
	}
	if which == "a" {
		if err = h.makeTable(ctx, "second", true, 100); err != nil {
			return err
		}
		if err = h.makeTable(ctx, "plain", false, 100); err != nil {
			return err
		}
		// Several indexes on one heap must not duplicate its run or inventory entry.
		if err = h.exec(ctx, `create index on freeze_proof.first using hnsw (embedding vector_l2_ops)`); err != nil {
			return err
		}
	}
	if which == "c" || which == "d" {
		return h.autovacuum(ctx, which, threshold)
	}
	if which == "e" {
		return h.snapshot(ctx, threshold)
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	if which == "g" {
		return h.two(ctx)
	}
	plainBefore := ""
	if which == "a" {
		plainBefore, err = h.xid(ctx, "freeze_proof.plain")
		if err != nil {
			return err
		}
	}
	p, err := h.start(ctx, which, h.Threshold, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	// The first barrier is bounded for the deliberate no-vacuum wrong-threshold build too.
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	if which == "a" {
		var checkpointsAfter int64
		if err = h.DB.Pool.QueryRow(ctx, `select num_done from pg_stat_checkpointer`).Scan(&checkpointsAfter); err != nil {
			return err
		}
		if err = h.record("a-checkpoints", map[string]any{"before": checkpointsBefore, "after": checkpointsAfter}); err != nil {
			return err
		}
		if checkpointsAfter != checkpointsBefore {
			return failed("checkpoint", "%d checkpoints ran between the tables' creation and the pass", checkpointsAfter-checkpointsBefore)
		}
	}
	if which == "b" {
		// Each pass rereads the catalog, where freeze_proof.first, just frozen, is far below the
		// threshold, so no later pass vacuums it before the database is aged again. A build that
		// keeps its first inventory vacuums it again at its next pass, a second after the first,
		// often before the process is listening. Wait for that pass to end, then count the runs, so
		// such a build is refused on stale_inventory whatever the boot's timing, and the catalog read
		// below never meets its second VACUUM.
		if err = h.wait(ctx, "a second hnsw-freeze pass", func() (bool, error) {
			passes := 0
			for _, line := range lines(p.Logs(), "dispatch duty: leased pass ran", "") {
				if field(line, "lease") == hnswfreeze.Lease {
					passes++
				}
			}
			return passes >= 2, nil
		}); err != nil {
			return err
		}
		if runs := lines(p.Logs(), runMessage, "freeze_proof.first"); len(runs) != 1 {
			return failed("stale_inventory", "%d runs for freeze_proof.first before the database aged again: a later pass vacuumed it from an earlier inventory; logs: %s", len(runs), p.Logs())
		}
	}
	for _, name := range []string{"freeze_proof.first", "freeze_proof.second"} {
		if which != "a" && name == "freeze_proof.second" {
			continue
		}
		runs := lines(p.Logs(), runMessage, name)
		if len(runs) == 0 {
			return failed("threshold", "no run for qualifying %s after inventory: %s", name, p.Logs())
		}
		if err = h.completed(ctx, runs[0], name, true); err != nil {
			return err
		}
	}
	if which == "a" {
		// Every relation the server may vacuum is frozen, the heap without an HNSW index too.
		runs := lines(p.Logs(), runMessage, "freeze_proof.plain")
		if len(runs) == 0 {
			return failed("non_hnsw", "no run for the qualifying heap without an HNSW index: %s", p.Logs())
		}
		if err = h.completed(ctx, runs[0], "freeze_proof.plain", true); err != nil {
			return err
		}
		after, read := h.xid(ctx, "freeze_proof.plain")
		if read != nil {
			return read
		}
		return h.record("a", map[string]any{"plain_before": plainBefore, "plain_after": after, "plain_run": runs[0], "logs": p.Logs()})
	}
	if which != "b" {
		return fmt.Errorf("unknown scenario %q", which)
	}
	before := len(p.Logs())
	if err = h.makeTable(ctx, "third", true, 100); err != nil {
		return err
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	line, err := h.run(bounded, p, "freeze_proof.third", "done", before)
	if err != nil {
		return failed("rediscovery", "%v; logs: %s", err, p.Logs())
	}
	if err = h.completed(ctx, line, "freeze_proof.third", true); err != nil {
		return err
	}
	return h.record("b", map[string]any{"run": line})
}

func (h Harness) empty(ctx context.Context) (err error) {
	p, err := h.start(ctx, "f", math.MaxInt64, time.Hour)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	if err = p.Stop(); err != nil {
		return err
	}
	if got := lines(p.Logs(), runMessage, ""); len(got) != 0 {
		return failed("empty", "%v", got)
	}
	return h.record("f", map[string]any{"run_lines": 0, "inventory": lines(p.Logs(), inventoryMessage, "")})
}

func (h Harness) snapshot(ctx context.Context, threshold int64) (err error) {
	if err = h.quietHorizon(ctx, "freeze_proof.first"); err != nil {
		return err
	}
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var xmin string
	if err = tx.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xmin); err != nil {
		return err
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	// This transaction commits after the snapshot and before the pass. Without the open
	// transaction's hold, the run's cutoff would pass it; a frozen xid that reaches it shows no hold.
	var aged string
	if err = h.DB.Pool.QueryRow(ctx, `select (pg_current_xact_id()::text::bigint % 4294967296)::text`).Scan(&aged); err != nil {
		return err
	}
	p, err := h.start(ctx, "e", h.Threshold, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	line, err := h.run(ctx, p, "freeze_proof.first", "done", 0)
	if err != nil {
		return err
	}
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	if err = h.completed(ctx, line, "freeze_proof.first", true); err != nil {
		return err
	}
	var bounded, actualBounded, reachesAged bool
	err = h.DB.Pool.QueryRow(ctx, `select age($1::xid)>=age($2::xid), age($3::xid)>=age($1::xid), age($3::xid)<=age($4::xid)`, field(line, "cutoff"), xmin, field(line, "relfrozenxid"), aged).Scan(&bounded, &actualBounded, &reachesAged)
	if err != nil {
		return err
	}
	if !bounded || !actualBounded {
		return failed("snapshot", "xmin=%s; %s", xmin, line)
	}
	if reachesAged {
		return failed("aged_xid_control", "the old snapshot did not hold relfrozenxid below transaction %s, which committed after it: %s", aged, line)
	}
	// The next real pass under the same snapshot completes without a fabricated new-xid line.
	mark := len(p.Logs())
	second, err := h.run(ctx, p, "freeze_proof.first", "done", mark)
	if err != nil {
		return err
	}
	if err = h.completed(ctx, second, "freeze_proof.first", false); err != nil {
		return err
	}
	if field(second, "relfrozenxid") != field(line, "relfrozenxid") {
		return failed("unchanged", "%s\n%s", line, second)
	}
	return h.record("e", map[string]any{"xmin": xmin, "aged_xid": aged, "first": line, "second": second, "relfrozenxid_reaches_aged_xid": reachesAged})
}

// quietHorizon waits until no other session holds an xid or xmin as old as table's relfrozenxid.
// A snapshot's xmin counts the running transactions of every database, and so did the table's
// relfrozenxid when the table was made, while a VACUUM's cutoff counts only its own database's
// sessions. A session elsewhere that began before the table was made (an earlier case's slowed
// autovacuum, still sampling for ANALYZE) gives case e's open snapshot that old xmin: its database's
// cutoff falls back to the relfrozenxid itself, and the pass can advance neither. Once no such
// session remains, a snapshot taken next is newer than the table's relfrozenxid.
func (h Harness) quietHorizon(ctx context.Context, table string) error {
	return h.wait(ctx, "no session holding an xid or xmin as old as "+table+"'s relfrozenxid", func() (bool, error) {
		var held int
		err := h.DB.Pool.QueryRow(ctx, `with t as (select age(relfrozenxid) as age from pg_class where oid = $1::regclass)
			select count(*) from pg_stat_activity a, t where a.pid <> pg_backend_pid()
			and (age(a.backend_xmin) >= t.age or age(a.backend_xid) >= t.age)`, table).Scan(&held)
		return held == 0, err
	})
}

func (h Harness) autovacuum(ctx context.Context, which string, threshold int64) (err error) {
	// About 4,000 heap pages. At cost limit 1 and 10 ms delay the worker stays observable
	// beyond the real 30 s timeout. This table alone is slowed; no cluster flag is changed.
	if err = h.exec(ctx, `drop table freeze_proof.first`); err != nil {
		return err
	}
	if err = h.makeTable(ctx, "first", true, 16000); err != nil {
		return err
	}
	if err = h.age(ctx, max(120000, threshold+1000)); err != nil {
		return err
	}
	options := `autovacuum_enabled=true, autovacuum_vacuum_threshold=0, autovacuum_vacuum_scale_factor=0, autovacuum_vacuum_cost_delay=10, autovacuum_vacuum_cost_limit=1`
	if which == "d" {
		options += `, autovacuum_freeze_max_age=100000`
	}
	if err = h.exec(ctx, `alter table freeze_proof.first set (`+options+`)`, `select pg_stat_force_next_flush()`); err != nil {
		return err
	}
	var pid int
	var query string
	if err = h.wait(ctx, "the real autovacuum worker to hold this heap", func() (bool, error) {
		err := h.DB.Pool.QueryRow(ctx, `select a.pid, a.query from pg_stat_activity a join pg_stat_progress_vacuum v on v.pid=a.pid where a.datname=current_database() and a.backend_type='autovacuum worker' and v.relid='freeze_proof.first'::regclass and exists(select from pg_locks l where l.pid=a.pid and l.relation=v.relid and l.mode='ShareUpdateExclusiveLock' and l.granted)`).Scan(&pid, &query)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}); err != nil {
		return err
	}
	wrap := strings.Contains(query, "to prevent wraparound")
	if wrap != (which == "d") {
		return failed("autovacuum_fixture", "case %s found %q", which, query)
	}
	var completedBefore int64
	if err = h.DB.Pool.QueryRow(ctx, `select autovacuum_count from pg_stat_all_tables where relid='freeze_proof.first'::regclass`).Scan(&completedBefore); err != nil {
		return err
	}
	p, err := h.start(ctx, which, h.Threshold, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	if which == "c" {
		line, runErr := h.run(ctx, p, "freeze_proof.first", "done", 0)
		if runErr != nil {
			return runErr
		}
		if err = h.inventory(ctx, p); err != nil {
			return err
		}
		if err = h.completed(ctx, line, "freeze_proof.first", true); err != nil {
			return err
		}
		var alive bool
		var completedAfter int64
		if err = h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid=$1), (select autovacuum_count from pg_stat_all_tables where relid='freeze_proof.first'::regclass)`, pid).Scan(&alive, &completedAfter); err != nil {
			return err
		}
		if alive || completedBefore != completedAfter {
			return failed("ordinary_cancel", "worker alive=%t; completions %d -> %d", alive, completedBefore, completedAfter)
		}
		return h.record("c", map[string]any{"pid": pid, "query": query, "before": completedBefore, "after": completedAfter, "run": line})
	}
	// Start the bound when pg_locks proves this backend is queued, not at process boot.
	if err = h.wait(ctx, "the freeze backend queued behind wraparound autovacuum", func() (bool, error) {
		var queued bool
		err := h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity a join pg_locks l on l.pid=a.pid where a.datname=current_database() and a.application_name=$1 and l.relation='freeze_proof.first'::regclass and not l.granted and $2=any(pg_blocking_pids(a.pid)))`, store.MaintenanceFreezeApplication, pid).Scan(&queued)
		return queued, err
	}); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 35*time.Second)
	line, runErr := h.run(bounded, p, "freeze_proof.first", "lock_not_taken", 0)
	cancel()
	if runErr != nil {
		return failed("lock_timeout", "%v; logs: %s", runErr, p.Logs())
	}
	duration, parse := time.ParseDuration(field(line, "duration"))
	if parse != nil || duration < 30*time.Second || duration > 32*time.Second {
		return failed("lock_timeout", "duration %q outside real 30s wait plus scheduling/roundtrip allowance: %s", field(line, "duration"), line)
	}
	var alive bool
	if err = h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid=$1)`, pid).Scan(&alive); err != nil {
		return err
	}
	if !alive {
		return failed("wraparound_not_cancelled", "worker %d ended before the lock timeout", pid)
	}
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	if err = h.wait(ctx, "wraparound autovacuum to finish of its own accord", func() (bool, error) {
		var exists bool
		err := h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid=$1)`, pid).Scan(&exists)
		return !exists, err
	}); err != nil {
		return err
	}
	// Autovacuum's own freeze made the heap young. Restore its normal freeze age and
	// age it again so the later pass is owed, without forcing a second wraparound worker.
	if err = h.exec(ctx, `alter table freeze_proof.first reset (autovacuum_freeze_max_age)`); err != nil {
		return err
	}
	mark := len(p.Logs())
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	done, err := h.run(ctx, p, "freeze_proof.first", "done", mark)
	if err != nil {
		return err
	}
	if err = h.completed(ctx, done, "freeze_proof.first", true); err != nil {
		return err
	}
	return h.record("d", map[string]any{"pid": pid, "query": query, "lock_not_taken": line, "later_done": done})
}

func (h Harness) two(ctx context.Context) (err error) {
	// The two homes serve one database, so both processes need the same signing key.
	signingKey, err := auth.NewSigningKey()
	if err != nil {
		return fmt.Errorf("generate the two-process fixture's signing key: %w", err)
	}
	start := h.Start
	h.Start = func(label string, env map[string]string) (Process, error) {
		env["DISPATCH_SIGNING_KEY"] = signingKey
		return start(label, env)
	}

	// Gate both processes on the backend work guard until both have booted. Their
	// boot time must not spend the real table-lock timeout that this row observes.
	guard, err := pgx.ConnectConfig(ctx, h.DB.Pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer guard.Close(ctx)
	if _, err = guard.Exec(ctx, `select pg_advisory_lock($1, 0)`, hnswfreeze.WorkNamespace); err != nil {
		return err
	}
	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `lock table freeze_proof.first in share update exclusive mode`); err != nil {
		return err
	}
	a, err := h.start(ctx, "g-a", h.Threshold, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, a.Stop()) }()
	b, err := h.start(ctx, "g-b", h.Threshold, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.Stop()) }()
	if _, err = guard.Exec(ctx, `select pg_advisory_unlock($1, 0)`, hnswfreeze.WorkNamespace); err != nil {
		return err
	}
	if err = h.wait(ctx, "one vacuum queued on the fixture lock", func() (bool, error) {
		var count int
		err := h.DB.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity a join pg_locks l on l.pid=a.pid
			where a.datname=current_database() and a.application_name=$1
			and l.relation='freeze_proof.first'::regclass and not l.granted`, store.MaintenanceFreezeApplication).Scan(&count)
		return count == 1, err
	}); err != nil {
		return err
	}
	aMark, bMark := len(a.Logs()), len(b.Logs())
	if err = h.wait(ctx, "the other process to skip the held normal duty lease", func() (bool, error) {
		aLog, bLog := a.Logs(), b.Logs()
		for _, line := range lines(aLog[aMark:]+bLog[bMark:], "dispatch duty: leased pass skipped", "") {
			if field(line, "lease") == hnswfreeze.Lease {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		return err
	}
	var count int
	if err = h.DB.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database()
		and application_name=$1 and state='active' and query like 'VACUUM %'`, store.MaintenanceFreezeApplication).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return failed("single_vacuum", "got %d active vacuums", count)
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	var completed string
	var winner Process
	if err = h.wait(ctx, "one completed freeze across the two processes", func() (bool, error) {
		for _, process := range []Process{a, b} {
			runs := lines(process.Logs(), runMessage, "freeze_proof.first")
			if len(runs) == 0 {
				continue
			}
			if field(runs[0], "outcome") == "done" {
				completed, winner = runs[0], process
				return true, nil
			}
			return false, fmt.Errorf("unexpected freeze outcome: %s", runs[0])
		}
		return false, nil
	}); err != nil {
		return err
	}
	if err = h.inventory(ctx, winner); err != nil {
		return err
	}
	if err = h.completed(ctx, completed, "freeze_proof.first", true); err != nil {
		return err
	}
	if err = a.Stop(); err != nil {
		return err
	}
	if err = b.Stop(); err != nil {
		return err
	}
	if got := len(lines(a.Logs()+b.Logs(), runMessage, "freeze_proof.first")); got != 1 {
		return failed("single_vacuum", "got %d run lines", got)
	}
	return h.record("g", map[string]any{"active": count, "first": a.Logs(), "second": b.Logs()})
}

// FreezeAll drives one case of cf-freeze-all (R5) on a fresh database, with the threshold below the
// age of every relation: (a) one pass freezes a table with no HNSW index, a materialized view and
// pg_catalog.pg_type, and no shared catalog; (b) a pass freezes a table whose own age is below the
// threshold and whose TOAST table's age is past it; (c) after each pass, the oldest-relation line
// names a relation and an age that pg_class, read after the pass's last vacuum, confirms, with a
// reading time no earlier than that vacuum's line.
func (h Harness) FreezeAll(ctx context.Context, which string) error {
	threshold, err := h.threshold(ctx)
	if err != nil {
		return err
	}
	if err = h.exec(ctx, `create schema freeze_proof`, `create table freeze_proof.xids (id bigint) with (autovacuum_enabled=false)`); err != nil {
		return err
	}
	switch which {
	case "a":
		return h.everyRelation(ctx, threshold)
	case "b":
		return h.toastAge(ctx, threshold)
	case "c":
		return h.oldestAfterEachPass(ctx, threshold)
	}
	return fmt.Errorf("unknown freeze-all case %q", which)
}

// firstPass is the process's log up to its first pass's inventory line, the last line that pass
// logs, which inventory has already waited for.
func firstPass(raw string) string {
	at := strings.Index(raw, `msg="`+inventoryMessage+`"`)
	if at < 0 {
		return raw
	}
	if end := strings.IndexByte(raw[at:], '\n'); end >= 0 {
		return raw[:at+end+1]
	}
	return raw
}

// sharedCatalogs is every catalog the server's databases share, by its schema-qualified name, with
// its relfrozenxid.
func (h Harness) sharedCatalogs(ctx context.Context) (map[string]string, error) {
	rows, err := h.DB.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname), c.relfrozenxid::text from pg_class c
		join pg_namespace n on n.oid = c.relnamespace where c.relisshared and c.relkind in ('r', 'm')`)
	if err != nil {
		return nil, err
	}
	shared := map[string]string{}
	for rows.Next() {
		var name, frozen string
		if err = rows.Scan(&name, &frozen); err != nil {
			rows.Close()
			return nil, err
		}
		shared[name] = frozen
	}
	return shared, rows.Err()
}

// everyRelation is case a. Every relation is aged past the threshold, pg_database included, so only
// its being shared keeps that catalog out; the first pass freezes pg_type, the plain table and the
// materialized view, each to the cutoff its line names, and no shared catalog gets a line or moves.
func (h Harness) everyRelation(ctx context.Context, threshold int64) (err error) {
	if err = h.makeTable(ctx, "plain", false, 100); err != nil {
		return err
	}
	if err = h.exec(ctx, `create materialized view freeze_proof.matview as select id, padding from freeze_proof.plain`); err != nil {
		return err
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	shared, err := h.sharedCatalogs(ctx)
	if err != nil {
		return err
	}
	var sharedAge int64
	if err = h.DB.Pool.QueryRow(ctx, `select age(relfrozenxid) from pg_class where oid = 'pg_catalog.pg_database'::regclass`).Scan(&sharedAge); err != nil {
		return err
	}
	if _, ok := shared["pg_catalog.pg_database"]; !ok || sharedAge <= threshold {
		return fmt.Errorf("case a needs pg_database shared and past the threshold %d: age %d, shared catalogs %v", threshold, sharedAge, shared)
	}
	// One pass: the hourly interval's first tick is at startup.
	p, err := h.start(ctx, "a", h.Threshold, time.Hour)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	first := firstPass(p.Logs())
	runs := map[string]string{}
	for _, relation := range []struct{ name, predicate string }{
		{"pg_catalog.pg_type", "pg_type_frozen"},
		{"freeze_proof.plain", "table_frozen"},
		{"freeze_proof.matview", "matview_frozen"},
	} {
		found := lines(first, runMessage, relation.name)
		if len(found) != 1 || field(found[0], "outcome") != "done" {
			return failed(relation.predicate, "the first pass logged %v for %s, past the threshold, want one completed run", found, relation.name)
		}
		if err = h.completed(ctx, found[0], relation.name, true); err != nil {
			return err
		}
		runs[relation.name] = found[0]
	}
	after, err := h.sharedCatalogs(ctx)
	if err != nil {
		return err
	}
	for name, frozen := range shared {
		if found := lines(p.Logs(), runMessage, name); len(found) != 0 {
			return failed("shared_catalog", "%s, a shared catalog, got a run line: %s", name, found[0])
		}
		if after[name] != frozen {
			return failed("shared_catalog", "%s, a shared catalog, moved relfrozenxid %s -> %s", name, frozen, after[name])
		}
	}
	return h.record("a", map[string]any{"runs": runs, "pg_database_age": sharedAge, "shared_before": shared, "shared_after": after})
}

// toastState is freeze_proof.toasted's TOAST relfrozenxid and the ages of its heap and its TOAST
// table.
type toastState struct {
	ToastFrozen string `json:"toast_relfrozenxid"`
	HeapAge     int64  `json:"heap_age"`
	ToastAge    int64  `json:"toast_age"`
}

func (h Harness) toast(ctx context.Context) (toastState, error) {
	var s toastState
	err := h.DB.Pool.QueryRow(ctx, `select t.relfrozenxid::text, age(c.relfrozenxid), age(t.relfrozenxid) from pg_class c
		join pg_class t on t.oid = c.reltoastrelid where c.oid = 'freeze_proof.toasted'::regclass`).Scan(&s.ToastFrozen, &s.HeapAge, &s.ToastAge)
	return s, err
}

// toastAge is case b. After the database is aged, the fixture freezes freeze_proof.toasted's heap
// alone, so its own age falls below the threshold and its TOAST table's stays past it. A session
// that began before the aging (an analyze of the tables the case's database was just given) can
// hold the removable cutoff back, leaving the heap's age where it was, so the fixture freezes the
// heap again until its age is below the threshold. The first pass freezes the table, judged at its
// TOAST table's age, and the TOAST table's relfrozenxid moves below the threshold.
func (h Harness) toastAge(ctx context.Context, threshold int64) (err error) {
	if err = h.exec(ctx,
		`create table freeze_proof.toasted (id integer primary key, body text) with (autovacuum_enabled=false, toast.autovacuum_enabled=false)`,
		`alter table freeze_proof.toasted alter column body set storage external`,
		`insert into freeze_proof.toasted select i, (select string_agg(md5((i*1000+j)::text), '') from generate_series(1, 200) j) from generate_series(1, 20) i`,
	); err != nil {
		return err
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	var before toastState
	if err = h.wait(ctx, "freeze_proof.toasted's heap frozen below the threshold", func() (bool, error) {
		if err := h.exec(ctx, `vacuum (freeze, process_toast false) freeze_proof.toasted`); err != nil {
			return false, err
		}
		state, err := h.toast(ctx)
		before = state
		return err == nil && state.HeapAge < threshold, err
	}); err != nil {
		return err
	}
	if before.ToastAge <= threshold {
		return fmt.Errorf("case b needs freeze_proof.toasted's TOAST table past the threshold %d: %+v", threshold, before)
	}
	if err = h.record("b-fixture", before); err != nil {
		return err
	}
	p, err := h.start(ctx, "b", h.Threshold, time.Hour)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	found := lines(firstPass(p.Logs()), runMessage, "freeze_proof.toasted")
	if len(found) != 1 || field(found[0], "outcome") != "done" {
		return failed("toast_age", "the first pass logged %v for freeze_proof.toasted, whose TOAST table's age %d is past the threshold %d and whose own age %d is not; want one completed run",
			found, before.ToastAge, threshold, before.HeapAge)
	}
	// The fixture froze the heap just before; whether this pass moves its relfrozenxid again depends
	// on the transaction IDs the server took meanwhile.
	if err = h.completed(ctx, found[0], "freeze_proof.toasted", false); err != nil {
		return err
	}
	if judged, parse := strconv.ParseInt(field(found[0], "age_before"), 10, 64); parse != nil || judged < before.ToastAge {
		return failed("toast_age", "the run judged freeze_proof.toasted at age %q, not its TOAST table's age, at least %d: %s", field(found[0], "age_before"), before.ToastAge, found[0])
	}
	after, err := h.toast(ctx)
	if err != nil {
		return err
	}
	if after.ToastFrozen == before.ToastFrozen || after.ToastAge >= threshold {
		return failed("toast_age", "the TOAST table went %+v -> %+v, want its relfrozenxid moved below the threshold %d", before, after, threshold)
	}
	return h.record("b", map[string]any{"before": before, "after": after, "run": found[0]})
}

// oldestPasses is how many passes case c reads.
const oldestPasses = 3

// oldestAfterEachPass is case c. Every relation is aged past the threshold before each pass, so each
// pass vacuums them all. After each pass ends, the harness takes the work lock, so no later pass
// vacuums while it reads pg_class, then confirms that pass's oldest-relation line; it ages the
// database again before it gives the lock back.
func (h Harness) oldestAfterEachPass(ctx context.Context, threshold int64) (err error) {
	// confirmOldest writes the population out without its privilege test, which every relation
	// passes for a login that owns its database or is a superuser.
	var owner bool
	if err = h.DB.Pool.QueryRow(ctx, `select pg_has_role(d.datdba, 'USAGE') from pg_database d where d.datname = current_database()`).Scan(&owner); err != nil {
		return err
	}
	if !owner {
		return fmt.Errorf("case c needs a login that owns its database or is a superuser")
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
	lock, err := pgx.ConnectConfig(ctx, h.DB.Pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer lock.Close(context.WithoutCancel(ctx))
	// A pass every ten seconds leaves the harness far more than it needs to take the work lock after
	// each pass; a pass that came first is refused by confirmOldest rather than read.
	p, err := h.start(ctx, "c", h.Threshold, 10*time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	mark := 0
	readings := make([]map[string]any, 0, oldestPasses)
	for pass := 1; pass <= oldestPasses; pass++ {
		if err = h.wait(ctx, fmt.Sprintf("pass %d's oldest-relation line", pass), func() (bool, error) {
			return passEnded(p.Logs()[mark:])
		}); err != nil {
			return err
		}
		// Waits for the pass's session to give the work lock back.
		if _, err = lock.Exec(ctx, `select pg_advisory_lock($1, 0)`, hnswfreeze.WorkNamespace); err != nil {
			return err
		}
		var reading map[string]any
		reading, err = h.confirmOldest(ctx, p.Logs()[mark:])
		readings = append(readings, reading)
		if err != nil {
			return errors.Join(err, h.record("c", map[string]any{"passes": readings}))
		}
		if pass < oldestPasses {
			if err = h.age(ctx, threshold+1000); err != nil {
				return err
			}
		}
		mark = len(p.Logs())
		if _, err = lock.Exec(ctx, `select pg_advisory_unlock($1, 0)`, hnswfreeze.WorkNamespace); err != nil {
			return err
		}
	}
	return h.record("c", map[string]any{"passes": readings})
}

// passEnded reads the log after a mark: true once a pass has logged its oldest-relation line. A pass
// that logged run lines and ended with none fails at once, so a build that never logs the line is
// refused at its first pass rather than at the deadline; one that ended with no run line found the
// work lock held and read no catalog.
func passEnded(raw string) (bool, error) {
	runs := 0
	for line := range strings.Lines(raw) {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		switch field(line, "msg") {
		case oldestMessage:
			return true, nil
		case runMessage:
			runs++
		case "dispatch duty: leased pass ran":
			if field(line, "lease") == hnswfreeze.Lease && runs > 0 {
				return false, failed("oldest_after_vacuum", "a pass logged %d run lines and ended with no oldest-relation line", runs)
			}
			runs = 0
		}
	}
	return false, nil
}

// confirmOldest reads the last oldest-relation line after a mark, with the work lock held, so no
// VACUUM has run since that line's pass ended. That pass must have vacuumed, or its line has no
// vacuum to be read after. pg_class, read now, must hold the relation the line names as the oldest,
// at no less than its logged age, and the line's reading time must be no earlier than the pass's
// last run line; the text handler floors both times to the millisecond.
func (h Harness) confirmOldest(ctx context.Context, raw string) (map[string]any, error) {
	var oldest, lastRun, currentLast string
	runs, current := 0, 0
	for line := range strings.Lines(raw) {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		line = strings.TrimSuffix(line, "\n")
		switch field(line, "msg") {
		case runMessage:
			currentLast = line
			current++
		case oldestMessage:
			oldest, lastRun, runs = line, currentLast, current
			currentLast, current = "", 0
		}
	}
	reading := map[string]any{"line": oldest, "last_run": lastRun, "runs": runs}
	if oldest == "" || current > 0 {
		return reading, fmt.Errorf("the log after the mark holds %d run lines after its last oldest-relation line %q, with the work lock held", current, oldest)
	}
	if runs == 0 {
		return reading, fmt.Errorf("the pass of the oldest-relation line %q vacuumed nothing, so a later pass ran before the harness took the work lock", oldest)
	}
	relation := field(oldest, "relation")
	logged, ageErr := strconv.ParseInt(field(oldest, "age"), 10, 64)
	readAt, readErr := time.Parse(time.RFC3339, field(oldest, "read_at"))
	ranAt, ranErr := time.Parse(time.RFC3339, field(lastRun, "time"))
	if parse := errors.Join(ageErr, readErr, ranErr); relation == "" || parse != nil {
		return reading, failed("oldest_after_vacuum", "the oldest-relation line or the pass's last run line does not read (%v): %s", parse, oldest)
	}
	var named *int64
	var oldestNow int64
	if err := h.DB.Pool.QueryRow(ctx, `with population as (
		select format('%I.%I', n.nspname, c.relname) as name,
			greatest(age(c.relfrozenxid), coalesce(age(t.relfrozenxid), 0))::bigint as age
		from pg_class c join pg_namespace n on n.oid = c.relnamespace left join pg_class t on t.oid = c.reltoastrelid
		where c.relkind in ('r', 'm') and c.relpersistence <> 't' and not c.relisshared)
		select (select age from population where name = $1), (select max(age) from population)`, relation).Scan(&named, &oldestNow); err != nil {
		return reading, err
	}
	reading["age_now"], reading["oldest_now"] = named, oldestNow
	if readAt.Before(ranAt) {
		return reading, failed("oldest_after_vacuum", "the oldest relation was read at %s, before the pass's last run line at %s: %s", readAt, ranAt, oldest)
	}
	if named == nil || *named < logged || *named != oldestNow {
		return reading, failed("oldest_after_vacuum", "after the pass, pg_class gives %s age %v and the oldest relation age %d; the line gives age %d: %s", relation, named, oldestNow, logged, oldest)
	}
	return reading, nil
}
