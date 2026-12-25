package freezetest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
)

const oldestMessage = "dispatch: freeze oldest relation"

// FreezeAll drives one case of cf-freeze-all on a fresh database, with the threshold below the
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
