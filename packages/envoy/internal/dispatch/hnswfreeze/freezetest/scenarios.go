package freezetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const (
	// productionLockWait is what a deployment's freeze waits behind another session's lock on a
	// heap. This proof holds its own figure rather than reading hnswfreeze.LockTimeout, so that a
	// change of the product's constant cannot move the wait this proof judges.
	productionLockWait = 30 * time.Second
	// testLockWaitCap bounds the wait a case may set for itself (Harness.LockWait). A case exists
	// to judge the freeze's behaviour behind a lock, not to wait out production's timer.
	testLockWaitCap = 7 * time.Second
)

type Process struct {
	Logs        func() string
	Stop        func() error
	URL         string
	HNSWAtStart []string
}

type Harness struct {
	DB        *store.Store
	Start     func(label string, env map[string]string) (Process, error)
	Wait      func(context.Context, string, func() (bool, error)) error
	Record    func(string, any) error
	Threshold int64
	// CheckpointBeforePass runs a CHECKPOINT in case a after its tables are made and aged, just
	// before its server starts: the window in which a timed or WAL-triggered checkpoint, or another
	// session's CHECKPOINT on a shared server, can run. Only a test sets it.
	CheckpointBeforePass bool
	// LockWait, when positive, is the freeze's lock timeout in the servers the cases start
	// (DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT), and case d judges its lock_not_taken wait against
	// it; it must be at most testLockWaitCap. Zero leaves the servers production's wait, which case
	// d then judges against productionLockWait. Only a test sets it.
	LockWait time.Duration
}

type Failure struct{ Predicate, Detail string }

func (e *Failure) Error() string { return e.Predicate + ": " + e.Detail }
func failed(predicate, format string, args ...any) error {
	return &Failure{predicate, fmt.Sprintf(format, args...)}
}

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
	if h.LockWait > 0 {
		env["DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT"] = h.LockWait.String()
	}
	atStart, err := h.hnswHeaps(ctx)
	if err != nil {
		return Process{}, err
	}
	p, err := h.Start(label, env)
	p.HNSWAtStart = atStart
	return p, err
}

func (h Harness) hnswHeaps(ctx context.Context) ([]string, error) {
	rows, err := h.DB.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid=c.relnamespace where `+hnswfreeze.Population)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func field(line, key string) string {
	parsed := dispatchlog.ServerLinesEitherForm(line + "\n")
	if len(parsed) != 1 {
		return ""
	}
	value, _ := parsed[0].Field(key)
	return value
}

func lines(raw, message, table string) []string {
	result := []string{}
	for _, line := range dispatchlog.ServerLinesEitherForm(raw) {
		if line.Message != message {
			continue
		}
		if value, _ := line.Field("table"); table == "" || value == table {
			result = append(result, line.Raw)
		}
	}
	return result
}

const runMessage = "dispatch: HNSW freeze"
const inventoryMessage = "dispatch: HNSW freeze inventory"

// run waits for the freeze to log outcome for table name after the first after bytes of p's logs,
// and judges the lock_timeout of every pass line for that table on the way (lockWaitOf), not
// only the line it waits for: a wrong wait can keep that line from being logged within a case's
// time. With a 1s wait in a deployment's wiring, case c's freeze logged no done line within its
// target's 120 seconds, and only reached it on its own minutes later.
func (h Harness) run(ctx context.Context, p Process, name, outcome string, after int) (string, error) {
	var result string
	err := h.wait(ctx, name+" to log "+outcome, func() (bool, error) {
		raw := p.Logs()
		for _, line := range lines(raw[min(after, len(raw)):], runMessage, name) {
			if field(line, "outcome") == "error" {
				return false, fmt.Errorf("server reported %s", line)
			}
			if err := h.lockWaitOf(line); err != nil {
				return false, err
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

// expectedLockWait is the wait the freeze's VACUUM gets in the servers these cases start: the
// case's own wait where it set one, else what a deployment waits.
func (h Harness) expectedLockWait() time.Duration {
	if h.LockWait > 0 {
		return h.LockWait
	}
	return productionLockWait
}

// lockWaitOf refuses a freeze pass whose own session read a lock_timeout other than the wait this
// harness gave its server. The field is the server's rendering of the lock_timeout the freeze set
// immediately before its VACUUM, so a case reads the wait a deployment's whole wiring gives the
// pass (cmd/dispatch's startup call site, its boot config and hnswfreeze.LockTimeout) without
// waiting that wait out. Every case that starts its servers with no
// DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT therefore refuses a wiring that sends anything other
// than productionLockWait, whatever the case is named for.
func (h Harness) lockWaitOf(line string) error {
	want := h.expectedLockWait()
	raw := field(line, "lock_timeout")
	if raw == "" {
		return failed("lock_timeout", "the freeze logged no lock_timeout, so nothing here reads the wait its server was given: %s", line)
	}
	read, parse := time.ParseDuration(raw)
	if parse != nil || read != want {
		return failed("lock_timeout", "the freeze's session set lock_timeout to %q (%v) for its VACUUM, want %s: %s",
			raw, parse, want, line)
	}
	return nil
}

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

func (h Harness) age(ctx context.Context, count int64) error {
	block := fmt.Sprintf(`do $$ begin for i in 1..%d loop begin insert into freeze_proof.xids values (i); raise exception 'age fixture'; exception when raise_exception then null; end; end loop; end $$`, count)
	return h.DB.Pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, block)
		return err
	})
}
func (h Harness) xid(ctx context.Context, name string) (string, error) {
	var value string
	err := h.DB.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid=$1::regclass`, name).Scan(&value)
	return value, err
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
	plainBefore, holding := "", ""
	var holder pgx.Tx
	if which == "a" {
		plainBefore, err = h.xid(ctx, "freeze_proof.plain")
		if err != nil {
			return err
		}
		// A VACUUM without FREEZE still freezes a page when it writes the page's first full-page
		// image after a checkpoint, for its prune or for a hint bit under data checksums, and the
		// page would then be all-frozen (pruneheap.c). After a checkpoint such a build can reach
		// the removable cutoff. A row that an open transaction is deleting keeps its page from
		// becoming all-visible, so no vacuum freezes that page on its own; only FREEZE freezes the
		// row's committed xmin, which is older than the cutoff. The transaction stays open until
		// the case ends; the case checks that it held through every run.
		if holder, err = h.DB.Pool.Begin(ctx); err != nil {
			return err
		}
		defer holder.Rollback(ctx)
		if err = letSitIdle(ctx, holder); err != nil {
			return err
		}
		for _, row := range []struct{ table, statement string }{
			{"freeze_proof.first", `delete from freeze_proof.first where id = 1`},
			{"freeze_proof.second", `delete from freeze_proof.second where id = 1`},
		} {
			tag, deleteErr := holder.Exec(ctx, row.statement)
			if deleteErr != nil {
				return deleteErr
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("fixture: the open transaction deleted %d rows of %s, not 1", tag.RowsAffected(), row.table)
			}
		}
		if err = holder.QueryRow(ctx, `select (pg_current_xact_id()::text::bigint % 4294967296)::text`).Scan(&holding); err != nil {
			return err
		}
	}
	if which == "a" && h.CheckpointBeforePass {
		if err = h.exec(ctx, `checkpoint`); err != nil {
			return err
		}
	}
	p, err := h.start(ctx, which, h.Threshold, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Stop()) }()
	if err = h.inventory(ctx, p); err != nil {
		return err
	}
	if which == "b" {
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
		if which == "a" {
			// The open transaction holds back the VACUUM's horizon, so the run's cutoff is at or
			// before its xid; a later cutoff means the VACUUM ran after the transaction ended.
			var held bool
			if err = h.DB.Pool.QueryRow(ctx, `select age($1::xid) >= age($2::xid)`, field(runs[0], "cutoff"), holding).Scan(&held); err != nil {
				return err
			}
			if !held {
				return fmt.Errorf("fixture: %s's run has a removable cutoff after the open transaction %s: %s", name, holding, runs[0])
			}
		}
	}
	if which == "a" {
		// The transaction began before the server started and is still open, as the same
		// transaction, after every run is judged: its delete was in progress through each VACUUM.
		var still string
		if err = holder.QueryRow(ctx, `select (pg_current_xact_id()::text::bigint % 4294967296)::text`).Scan(&still); err != nil {
			return fmt.Errorf("fixture: the open transaction %s ended before the case judged its runs: %w", holding, err)
		}
		if still != holding {
			return fmt.Errorf("fixture: the open transaction %s is now %s", holding, still)
		}
		after, read := h.xid(ctx, "freeze_proof.plain")
		if read != nil {
			return read
		}
		if after != plainBefore || len(lines(p.Logs(), runMessage, "freeze_proof.plain")) != 0 {
			return failed("non_hnsw", "plain heap changed %s -> %s", plainBefore, after)
		}
		return h.record("a", map[string]any{"plain_before": plainBefore, "plain_after": after, "holding_xid": holding, "logs": p.Logs()})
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
	if err = letSitIdle(ctx, tx); err != nil {
		return err
	}
	var xmin string
	if err = tx.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xmin); err != nil {
		return err
	}
	if err = h.age(ctx, threshold+1000); err != nil {
		return err
	}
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

func (h Harness) quietHorizon(ctx context.Context, table string) error {
	return h.wait(ctx, "no session holding an xid or xmin as old as "+table+"'s relfrozenxid", func() (bool, error) {
		var held int
		err := h.DB.Pool.QueryRow(ctx, `with t as (select age(relfrozenxid) as age from pg_class where oid = $1::regclass)
			select count(*) from pg_stat_activity a, t where a.pid <> pg_backend_pid()
			and (age(a.backend_xmin) >= t.age or age(a.backend_xid) >= t.age)`, table).Scan(&held)
		return held == 0, err
	})
}

func letSitIdle(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`)
	return err
}

func (h Harness) pinPage(ctx context.Context, table string) (func() error, error) {
	conn, err := h.DB.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		return nil, err
	}
	var page string
	if err = letSitIdle(ctx, tx); err == nil {
		_, err = tx.Exec(ctx, `declare pinned_page cursor for select ctid::text from `+table)
	}
	if err == nil {
		err = tx.QueryRow(ctx, `fetch 1 from pinned_page`).Scan(&page)
	}
	if err != nil {
		err = fmt.Errorf("pin a page of %s: %w", table, errors.Join(err, tx.Rollback(ctx)))
		conn.Release()
		return nil, err
	}
	var once sync.Once
	var unpinned error
	return func() error {
		once.Do(func() {
			unpinned = tx.Rollback(context.WithoutCancel(ctx))
			conn.Release()
		})
		return unpinned
	}, nil
}

const proofState = `select format('old query=%s new query=%s; worker %s: %s; progress on %s; workers of this database: %s',
	exists(select from pg_stat_activity where pid=$1),
	exists(select from pg_stat_progress_vacuum where pid=$1 and relid='freeze_proof.first'::regclass),
	$1::int, coalesce((select query from pg_stat_activity where pid=$1), 'gone'),
	coalesce((select relid::regclass::text from pg_stat_progress_vacuum where pid=$1), 'no table'),
	(select count(*) from pg_stat_activity where backend_type='autovacuum worker' and datname=current_database()))`

func (h Harness) autovacuum(ctx context.Context, which string, threshold int64) (err error) {
	if err = h.exec(ctx, `drop table freeze_proof.first`); err != nil {
		return err
	}
	if err = h.makeTable(ctx, "first", true, 16000); err != nil {
		return err
	}
	if err = h.age(ctx, max(120000, threshold+1000)); err != nil {
		return err
	}
	options := `autovacuum_enabled=true, autovacuum_vacuum_threshold=0, autovacuum_vacuum_scale_factor=0`
	unpin := func() error { return nil }
	if which == "c" {
		options += `, autovacuum_vacuum_cost_delay=10, autovacuum_vacuum_cost_limit=1`
	} else {
		options += `, autovacuum_freeze_max_age=100000, autovacuum_freeze_table_age=0, autovacuum_freeze_min_age=0`
		if unpin, err = h.pinPage(ctx, "freeze_proof.first"); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, unpin()) }()
	}
	if which == "c" {
		if err = h.makeTable(ctx, "second", false, 4000); err != nil {
			return err
		}
		if err = h.exec(ctx, `alter system set autovacuum_max_workers = 1`, `select pg_reload_conf()`); err != nil {
			return err
		}
		block := `do $$ begin
			alter table freeze_proof.first set (`+options+`);
			for i in 1..5000 loop
				alter table freeze_proof.second set (`+options+`);
				if (select s.ctid > f.ctid from pg_class s, pg_class f where s.oid = 'freeze_proof.second'::regclass and f.oid = 'freeze_proof.first'::regclass) then
					return;
				end if;
			end loop;
			raise exception 'proof fixture: second stays before first in pg_class';
		end $$`
		if err = h.DB.Pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
			_, err := conn.Exec(ctx, block)
			return err
		}); err != nil {
			return err
		}
	}
	if which == "d" {
		if err = h.exec(ctx, `alter table freeze_proof.first set (`+options+`)`); err != nil {
			return err
		}
	}
	if err = h.exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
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
	if which == "c" {
		var state string
		if err = h.DB.Pool.QueryRow(ctx, proofState, pid).Scan(&state); err != nil {
			return err
		}
		if err = h.record("PROOF before the freeze", state); err != nil {
			return err
		}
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
		var stillVacuums bool
		var completedAfter int64
		if err = h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_progress_vacuum where pid=$1 and relid='freeze_proof.first'::regclass), (select autovacuum_count from pg_stat_all_tables where relid='freeze_proof.first'::regclass)`, pid).Scan(&stillVacuums, &completedAfter); err != nil {
			return err
		}
		var state string
		if err = h.DB.Pool.QueryRow(ctx, proofState, pid).Scan(&state); err != nil {
			return err
		}
		if err = h.record("PROOF at the check", fmt.Sprintf("%s; asserted=%t; completions %d -> %d", state, stillVacuums, completedBefore, completedAfter)); err != nil {
			return err
		}
		if stillVacuums || completedBefore != completedAfter {
			return failed("ordinary_cancel", "worker still vacuums the table=%t; completions %d -> %d", stillVacuums, completedBefore, completedAfter)
		}
		return h.record("c", map[string]any{"pid": pid, "query": query, "before": completedBefore, "after": completedAfter, "run": line})
	}
	if err = h.wait(ctx, "the freeze backend queued behind wraparound autovacuum", func() (bool, error) {
		var queued bool
		err := h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity a join pg_locks l on l.pid=a.pid where a.datname=current_database() and split_part(a.application_name, ' ', 1)=$1 and l.relation='freeze_proof.first'::regclass and not l.granted and $2=any(pg_blocking_pids(a.pid)))`, store.IndexBuildApplication, pid).Scan(&queued)
		return queued, err
	}); err != nil {
		return err
	}
	if h.LockWait > testLockWaitCap {
		return failed("lock_timeout", "the case sets a lock wait of %s, above %s: a case judges the freeze behind a lock, it does not wait out production's %s timer",
			h.LockWait, testLockWaitCap, productionLockWait)
	}
	wait := h.expectedLockWait()
	bounded, cancel := context.WithTimeout(ctx, wait+5*time.Second)
	line, runErr := h.run(bounded, p, "freeze_proof.first", "lock_not_taken", 0)
	cancel()
	if runErr != nil {
		return failed("lock_timeout", "%v; logs: %s", runErr, p.Logs())
	}
	duration, parse := time.ParseDuration(field(line, "duration"))
	if parse != nil || duration < wait || duration > wait+2*time.Second {
		return failed("lock_timeout", "duration %q outside the real %s wait plus scheduling/roundtrip allowance: %s", field(line, "duration"), wait, line)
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
	if err = unpin(); err != nil {
		return err
	}
	if err = h.wait(ctx, "wraparound autovacuum to finish of its own accord", func() (bool, error) {
		var exists bool
		err := h.DB.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid=$1)`, pid).Scan(&exists)
		return !exists, err
	}); err != nil {
		return err
	}
	if err = h.exec(ctx, `alter table freeze_proof.first reset (autovacuum_freeze_max_age, autovacuum_freeze_table_age, autovacuum_freeze_min_age)`); err != nil {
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
	signingKey := auth.NewSigningKey()
	start := h.Start
	h.Start = func(label string, env map[string]string) (Process, error) {
		env["DISPATCH_SIGNING_KEY"] = signingKey
		return start(label, env)
	}

	guard, err := pgx.ConnectConfig(ctx, h.DB.Pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() {
		_ = guard.Close(ctx)
		advisorystore.ReportClosed(guard)
	}()
	work := advisorystore.LockHNSWFreezeWork(advisorystore.Exclusive)
	if _, err = work.Exec(ctx, guard); err != nil {
		return err
	}
	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = letSitIdle(ctx, tx); err != nil {
		return err
	}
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
	if _, err = work.Unlock().Try(ctx, guard); err != nil {
		return err
	}
	if err = h.wait(ctx, "one vacuum queued on the fixture lock", func() (bool, error) {
		var count int
		err := h.DB.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity a join pg_locks l on l.pid=a.pid
			where a.datname=current_database() and split_part(a.application_name, ' ', 1)=$1
			and l.relation='freeze_proof.first'::regclass and not l.granted`, store.IndexBuildApplication).Scan(&count)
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
		and split_part(application_name, ' ', 1)=$1 and state='active' and query like 'VACUUM %'`, store.IndexBuildApplication).Scan(&count); err != nil {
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
