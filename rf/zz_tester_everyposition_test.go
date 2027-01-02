//go:build testhooks

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const zzMarks = "project_role_holder_marks"

var zzTables = []string{
	zzMarks, "repo_projects", "ci_loss_interior_scan",
	"merge_bot_runner_events", "merge_bot_runner_events_parked", "merge_bot_runner_event_positions", "merge_bot_runner_event_failures",
}

var zzNamed = regexp.MustCompile(`\b(` + strings.Join(zzTables, "|") + `)\b`)

func zzStep(fill keyFill) string { return cmp.Or(fill.progress, fill.table) }

func TestZZTesterNoOtherStepNamesADroppedTable(t *testing.T) {
	fills, texts, control := rowSecurityKeyFills(), 0, false
	for _, fill := range fills {
		step := zzStep(fill)
		fill.over = cmp.Or(fill.over, fill.table)
		own := zzWalksItsTable(fill)
		said := append(zzRendered(t, fill), fmt.Sprintf("%+v", fill), fmt.Sprintf("%+v", *RowSecurityClasses.guardKeyFill(fill.table, own, fill.writes...)))
		if own {
			follow, _, err := RowSecurityClasses.followers(fill.table)
			if err != nil {
				t.Fatal(err)
			}
			walk, err := RowSecurityClasses.batchStatement(fill.table)
			if err != nil {
				t.Fatal(err)
			}
			said = append(said, fmt.Sprintf("%+v", follow), walk)
		}
		if fill.unsourced != "" {
			said = append(said, fill.countUnsourced())
		}
		for _, table := range fill.counts {
			said = append(said, RowSecurityClasses.unsourcedRow(table))
		}
		texts += len(said)
		named := map[string]bool{}
		for _, text := range said {
			for _, name := range zzNamed.FindAllString(text, -1) {
				named[name] = true
			}
		}
		if step == zzMarks {
			control = named[zzMarks] && len(named) == 1
			t.Logf("control: the step %s names %q", step, slices.Collect(maps.Keys(named)))
		} else if len(named) != 0 {
			t.Errorf("the step %s names %q", step, slices.Collect(maps.Keys(named)))
		}
	}
	if !control {
		t.Errorf("the search does not find the step %s itself", zzMarks)
	}
	t.Logf("STATIC %d steps, %d texts read", len(fills), texts)
}

type zzKeyed struct {
	name, strip, digest string
}

type zzRig struct {
	database *Store
	raw      *pgx.Conn
	steps    []string
	keyed    []zzKeyed
	up       []string
	want     map[string]string
	owed     int
}

func (r *zzRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.raw.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%.300s: %v", sql, err)
	}
}

func (r *zzRig) text(t *testing.T, sql string, args ...any) (value string) {
	t.Helper()
	if err := r.raw.QueryRow(t.Context(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%.300s: %v", sql, err)
	}
	return value
}

// zzConnect opens a connection that none of the store's guards watches.
func zzConnect(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	raw, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close(context.Background()) })
	return raw
}

func zzOpen(t *testing.T) *zzRig {
	t.Helper()
	r := &zzRig{database: openKeyFillProof(t, scheduledKeyFills(t)).database}
	r.database.locking.Clock = clock.Real()
	r.raw = zzConnect(t, r.database)
	for _, fill := range rowSecurityKeyFills() {
		r.steps = append(r.steps, zzStep(fill))
	}
	files, err := filepath.Glob(filepath.Join(os.Getenv("ZZ_UP"), "*.up.sql"))
	if err != nil || len(files) != 4 {
		t.Fatalf("the change's migrations in %q: %v %v", os.Getenv("ZZ_UP"), files, err)
	}
	slices.Sort(files)
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r.up = append(r.up, string(text))
	}
	r.exec(t, `create schema zz; create table zz.changes (at timestamptz default clock_timestamp(), paused boolean, stopped text, waits text);
		create function zz.note() returns trigger language plpgsql as $$ begin
			insert into zz.changes (paused, stopped, waits) values (new.paused, new.stopped_because, new.waits_for); return null; end $$`)
	for _, table := range zzTables {
		r.exec(t, `create table zz.`+table+` (like public.`+table+` including all)`)
	}
	refused := 0
	for _, name := range KeyedTablesForTest() {
		if name == zzMarks {
			continue
		}
		var columns []string
		if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(a.attname::text order by a.attnum), '{}') from pg_attribute a
			where a.attrelid = ('public.' || $1)::regclass and a.attnum > 0 and not a.attisdropped and not a.attnotnull and a.attgenerated = '' and a.attname = any($2)`,
			name, RowSecurityClasses.protectionColumns(name)).Scan(&columns); err != nil {
			t.Fatal(err)
		}
		if len(columns) == 0 {
			continue
		}
		table := zzKeyed{name: name, strip: `update public.` + name + ` set ` + strings.Join(columns, ` = null, `) + ` = null`,
			digest: `select count(*) || ' rows ' || coalesce(md5(string_agg(h, '' order by h)), '') from (select md5(to_jsonb(t)::text) h from public.` + name + ` t) held`}
		if err := r.stripped(t.Context(), table); err != nil {
			refused++
			t.Logf("SKIPPED %s, which refuses rows without keys: %v", name, err)
			continue
		}
		r.keyed = append(r.keyed, table)
	}
	began := time.Now()
	r.ready(t)
	r.owed = r.rowsOwed(t)
	if err, _ := r.fill(t, t.Context(), nil); err != nil {
		t.Fatalf("the fill with every table in place: %v", err)
	}
	r.ready(t)
	if err, _ := r.fill(t, t.Context(), nil); err != nil {
		t.Fatalf("the second fill with every table in place: %v", err)
	}
	r.want = r.digests(t)
	left := r.rowsOwed(t)
	r.workers(t)
	done, err := r.database.KeyFillsDone(t.Context())
	t.Logf("RIG %d steps, %d tables with their keys taken away, %d refuse that; %d rows are owed keys before the fill and %d after it; done %t (%v); two fills took %s",
		len(r.steps), len(r.keyed), refused, r.owed, left, done, err, time.Since(began).Round(time.Millisecond))
	if r.owed < 100 || left != 0 || !done {
		t.Errorf("the rig shows nothing: %d rows owed before, %d after, done %t", r.owed, left, done)
	}
	return r
}

func (r *zzRig) stripped(ctx context.Context, table zzKeyed) error {
	return pgx.BeginFunc(ctx, r.raw, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		var off, on string
		if err := tx.QueryRow(ctx, `select coalesce(string_agg(format('alter table %s disable trigger %I', tgrelid::regclass, tgname), '; '), ''),
			coalesce(string_agg(format('alter table %s enable always trigger %I', tgrelid::regclass, tgname), '; '), '')
			from pg_trigger where tgrelid = ('public.' || $1)::regclass and tgenabled = 'A' and not tgisinternal`, table.name).Scan(&off, &on); err != nil {
			return err
		}
		for _, statement := range []string{off, table.strip, on} {
			if statement == "" {
				continue
			}
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
}

// workers does what the workers of a server do beside the fill: they take the marks that it leaves for other tables.
func (r *zzRig) workers(t *testing.T) {
	t.Helper()
	for _, table := range RowSecurityOwedTables() {
		r.exec(t, `delete from public.`+table)
	}
}

func (r *zzRig) rowsOwed(t *testing.T) (owed int) {
	t.Helper()
	for _, table := range r.keyed {
		if len(RowSecurityClasses[table.name].CustomKeyColumns) != 0 {
			continue
		}
		rows := keysOwed(t, r.database, table.name)
		owed += rows
	}
	return owed
}

func (r *zzRig) digests(t *testing.T) map[string]string {
	t.Helper()
	held := map[string]string{}
	for _, table := range r.keyed {
		held[table.name] = r.text(t, table.digest)
	}
	return held
}

// ready puts the tables back, takes every key away, and leaves the fill as it stands before it begins.
func (r *zzRig) ready(t *testing.T) {
	t.Helper()
	r.exec(t, `drop trigger if exists zz_note on public.key_fill_control`)
	for _, table := range zzTables {
		r.exec(t, `create table if not exists public.`+table+` (like zz.`+table+` including all)`)
	}
	if err := pgx.BeginFunc(t.Context(), r.database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica; insert into public.`+zzMarks+` (project_key)
			select 'MANY-' || repeat('M', 200) || n from generate_series(1, 12000) n on conflict do nothing`)
		return err
	}); err != nil {
		t.Fatalf("fill the marks: %v", err)
	}
	r.keyed = slices.DeleteFunc(r.keyed, func(table zzKeyed) bool {
		err := r.stripped(t.Context(), table)
		if err != nil {
			t.Logf("SKIPPED %s, whose rows refuse to lose the keys of a fill: %v", table.name, err)
		}
		return err != nil
	})
	r.exec(t, `delete from public.key_fills`)
	if err := r.database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `insert into public.key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()`, zzPasses)
	r.workers(t)
	r.exec(t, `update public.key_fill_control set paused = false, stopped_because = null, duty = 1, rest_by = null, rest_until = null, waits_for = null`)
	r.exec(t, `truncate zz.changes`)
	r.exec(t, `create trigger zz_note after update on public.key_fill_control for each row
		when (old.paused is distinct from new.paused or old.stopped_because is distinct from new.stopped_because or old.waits_for is distinct from new.waits_for) execute function zz.note()`)
}

// change runs the change's migrations as the runner does, one transaction each under the runner's key, which it keeps for
// so long as keep says.
func (r *zzRig) change(t *testing.T, keep time.Duration, without int) {
	t.Helper()
	config := r.database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock($1)`, migrationLockKey); err != nil {
		t.Fatal(err)
	}
	for index, text := range r.up {
		if index == without {
			continue
		}
		for try := 1; ; try++ {
			err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), text); return err })
			if err == nil {
				break
			}
			if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || try == 40 {
				t.Errorf("migration %d of the change beside the running fill: %v", index+1, err)
				break
			}
			t.Logf("migration %d of the change found a table taken at try %d, and tries again as the runner does: %v; holders: %s", index+1, try, err,
				r.text(t, `select coalesce(string_agg(format('%s %s %s', a.backend_type, l.mode, left(a.query, 60)), '; '), 'none any more') from pg_locks l join pg_stat_activity a using (pid)
					where l.granted and l.relation = any (select c.oid from pg_class c where c.relname = any($1))`, zzTables))
			time.Sleep(250 * time.Millisecond)
		}
	}
	end := func() { _ = conn.Close(context.Background()) }
	if keep == 0 {
		end()
		return
	}
	time.AfterFunc(keep, end)
}

func (r *zzRig) fill(t *testing.T, ctx context.Context, before func(step string, call int)) (error, []string) {
	t.Helper()
	s, real := r.database, clock.Real()
	nowait := func(float64, int64, time.Duration, int64) time.Duration { return 0 }
	fills := inBackground(rowSecurityKeyFills(), s.keyFillTurn(), s.inTurn(real, s.pausedAndPaced(real, nowait)))
	var missed []string
	for index := range fills {
		step, inner, calls := zzStep(fills[index]), fills[index].around, 0
		fills[index].around = func(ctx context.Context, batch func() (bool, error)) (bool, error) {
			calls++
			if step == filledLast {
				r.workers(t)
			}
			if before != nil {
				before(step, calls)
			}
			done, err := inner(ctx, batch)
			if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
				missed = append(missed, step+" at call "+strconv.Itoa(calls))
			}
			return done, err
		}
	}
	return s.fillKeys(ctx, discardLog, RowSecurityClasses, fills), missed
}

const zzStands = `select format('started %s, done %s, next block %s', started_at is not null, done_at is not null, next_block) from public.key_fills where table_name = '` + zzMarks + `'`

// beside runs one whole fill, and the change's migrations in it before the named call of the named step.
func (r *zzRig) beside(t *testing.T, step string, call int, keep time.Duration) (ran bool) {
	t.Helper()
	what := fmt.Sprintf("the change before call %d of step %s, its key kept %s", call, step, keep)
	r.ready(t)
	stood := ""
	err, missed := r.fill(t, t.Context(), func(now string, calls int) {
		if now == step && calls == call {
			stood = r.text(t, zzStands)
			r.change(t, keep, -1)
			ran = true
		}
	})
	if !ran {
		return false
	}
	if err != nil {
		t.Errorf("%s: the fill ended with %v", what, err)
	}
	if stand := r.text(t, `select count(*)::text from pg_class where relnamespace = 'public'::regnamespace and relname = any($1)`, zzTables); stand != "0" {
		t.Errorf("%s: %s of the tables stand", what, stand)
	}
	if open := r.text(t, `select coalesce(string_agg(step, ', '), 'none') from unnest($1::text[]) step where not exists (select from public.key_fills where table_name = step and started_at is not null and done_at is not null)`, r.steps); open != "none" {
		t.Errorf("%s: these steps are open: %s", what, open)
	}
	if stops := r.text(t, `select (select format('paused %s, stop %s', paused, coalesce(stopped_because, 'none')) from public.key_fill_control) || ', changes ' || (select count(*) from zz.changes where paused or stopped is not null)`); stops != "paused f, stop none, changes 0" {
		t.Errorf("%s: the fill was stopped or paused: %s", what, stops)
	}
	r.workers(t)
	if done, err := r.database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("%s: the release does not count its fill as done: %v", what, err)
	}
	same := 0
	for name, held := range r.digests(t) {
		if held != r.want[name] {
			t.Errorf("%s: %s holds %s, and the fill without the change left %s", what, name, held, r.want[name])
		} else {
			same++
		}
	}
	waits := r.text(t, `select count(*)::text from zz.changes where waits like 'a migration%'`)
	if len(missed) > 1 {
		t.Errorf("%s: the fill missed a table %d times: %q", what, len(missed), missed)
	}
	if step == zzMarks || len(missed) != 0 || testing.Verbose() && call == 1 && step == r.steps[0] {
		t.Logf("%s: the marks' row stood at %q; missed %q; waits for a migration noted %s; %d tables as without the change", what, stood, missed, waits, same)
	}
	return true
}

func zzNumber(name string, otherwise int) int {
	if value, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return value
	}
	return otherwise
}

func TestZZTesterEveryPositionOfARunningFill(t *testing.T) {
	if _, err := strconv.Atoi(os.Getenv("ZZ_EVERY")); err != nil {
		r := zzOpen(t)
		for _, step := range strings.Split(os.Getenv("ZZ_EVERY"), ",") {
			if !r.beside(t, step, 1, 0) {
				t.Errorf("the fill never came to the step %s", step)
			} else {
				t.Logf("POSITION the change before step %s, %d of %d; %d tables compared", step, slices.Index(r.steps, step)+1, len(r.steps), len(r.keyed))
			}
		}
		r.ready(t)
		ctx, end := context.WithCancel(t.Context())
		defer end()
		err, missed := r.fill(t, ctx, func(now string, call int) {
			if now == zzMarks && call == 6 {
				r.change(t, 0, -1)
				time.AfterFunc(600*time.Millisecond, end)
			}
		})
		stop := r.text(t, `select coalesce(stopped_because, '') from public.key_fill_control`)
		t.Logf("WINDOW a server that ends in the second after the one miss: %v; missed %q; stop %q; the marks' row %s", err, missed, stop, r.text(t, zzStands))
		if stop == "" {
			t.Fatal("the window leaves no stop")
		}
		if err := r.database.ClearKeyFillStop(t.Context(), stop, "the table went with its step ended"); err != nil {
			t.Fatal(err)
		}
		r.exec(t, `update public.key_fill_control set paused = false`)
		err, missed = r.fill(t, t.Context(), nil)
		r.workers(t)
		done, doneErr := r.database.KeyFillsDone(t.Context())
		differ := 0
		for name, held := range r.digests(t) {
			if held != r.want[name] {
				differ++
			}
		}
		t.Logf("REPAIRED with clear-stop and paused = false: the fill ended with %v; missed %q; done %t (%v); %d of %d tables differ from the fill without the change", err, missed, done, doneErr, differ, len(r.keyed))
		if err != nil || len(missed) != 0 || !done || differ != 0 {
			t.Error("the repair does not finish the fill")
		}
		return
	}
	shards, every := zzNumber("ZZ_SHARDS", 6), zzNumber("ZZ_EVERY", 1)
	for shard := range shards {
		t.Run(fmt.Sprintf("shard %d", shard), func(t *testing.T) {
			t.Parallel()
			r := zzOpen(t)
			at, tried := slices.Index(r.steps, zzMarks), 0
			for place := shard * every; place < len(r.steps); place += shards * every {
				if !r.beside(t, r.steps[place], 1, 0) {
					t.Errorf("the fill never came to the step %s", r.steps[place])
				}
				tried++
			}
			if shard != 0 {
				t.Logf("POSITIONS shard %d: the change before %d of %d steps; %d tables compared each time", shard, tried, len(r.steps), len(r.keyed))
				return
			}
			calls := 1
			for ; r.beside(t, zzMarks, calls, 0); calls++ {
				tried++
			}
			for _, call := range []int{2, calls - 2} {
				r.beside(t, zzMarks, call, 2200*time.Millisecond)
				tried++
			}
			r.beside(t, r.steps[at-1], 1, 2200*time.Millisecond)
			r.beside(t, r.steps[at+1], 1, 2200*time.Millisecond)
			t.Logf("POSITIONS shard 0: %d runs; the marks are step %d of %d and take %d calls; %d tables compared each time", tried+2, at+1, len(r.steps), calls-1, len(r.keyed))

			r.ready(t)
			err, missed := r.fill(t, t.Context(), func(now string, call int) {
				if now == zzMarks && call == 2 {
					r.change(t, 0, 0)
				}
			})
			differ := 0
			for name, held := range r.digests(t) {
				if held != r.want[name] {
					differ++
				}
			}
			stop := r.text(t, `select format('paused %s, stop %s', paused, coalesce(stopped_because, 'none')) from public.key_fill_control`)
			t.Logf("CONTROL without the row of key_fills: %v; missed %q; %s; %d tables differ, %d rows are owed keys", err, missed, stop, differ, r.rowsOwed(t))
			if !ReadSQLState(err).Is(pgerrcode.UndefinedTable) || !strings.HasPrefix(stop, "paused t") || differ == 0 || len(missed) != keyFillFaultTries {
				t.Error("the control did not stop the fill")
			}

			r.ready(t)
			ctx, end := context.WithCancel(t.Context())
			defer end()
			err, missed = r.fill(t, ctx, func(now string, call int) {
				if now == zzMarks && call == calls-2 {
					r.change(t, 0, -1)
					time.AfterFunc(600*time.Millisecond, end)
				}
			})
			t.Logf("OBSERVED a server that ends in the second after the one miss: cancelled %t; missed %q; %s", errors.Is(err, context.Canceled) || ctx.Err() != nil, missed,
				r.text(t, `select format('paused %s, stop %s', paused, coalesce(stopped_because, 'none')) from public.key_fill_control`))
		})
	}
}

func TestZZTesterFunctionsThatNameADroppedTable(t *testing.T) {
	r := &zzRig{database: openTestStore(t)}
	r.raw = zzConnect(t, r.database)
	t.Logf("FUNCTIONS of this schema that name a dropped table: %s", r.text(t, `select coalesce(string_agg(n.nspname || '.' || p.proname, ', ' order by 1), 'none')
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace where n.nspname not in ('pg_catalog', 'information_schema') and p.prosrc ~ $1`, `\m(`+strings.Join(zzTables, "|")+`)\M`))
}
