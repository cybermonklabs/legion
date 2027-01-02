package step3_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// step3Unit is what the forms have in common when they are compared: one search alone, or one group eight at a time, in one
// round of one way of running. A unit counts only when it has all its runs.
type step3Unit struct {
	cold               bool
	together, turn, of int
}

func (run step3Run) unit() step3Unit {
	if run.together > 1 {
		return step3Unit{run.cold, run.together, run.turn, run.group}
	}
	return step3Unit{run.cold, run.together, run.turn, run.n}
}

// step3KeptTables lie beside the other forms' tables, since those are dropped before a build.
const step3KeptTables = `create schema if not exists kept;
	create table if not exists kept.draws (run text primary key, sum text not null);
	create table if not exists kept.now (run text primary key, at timestamptz not null, cold boolean not null, together int not null, turn int not null, one int not null, form text not null, why text not null default 'the program ended before the run did');
	create table if not exists kept.stops (place bigint generated always as identity primary key, run text not null, line text not null);
	create table if not exists kept.runs (place bigint generated always as identity primary key, run text not null, line text not null, whole boolean not null default true)`

func step3Line(run step3Run) string {
	return fmt.Sprintf("%d,%s,%t,%s,%t,%d,%d,%.2f,%d,%s,%d,%d,%d", run.n, run.row, run.failed, run.form, run.cold, run.together, run.turn, run.ms, run.status, run.same, run.total, run.read, run.group)
}

func step3ReadLine(line string) (run step3Run, err error) {
	fields := strings.Split(line, ",")
	if len(fields) != 13 {
		return run, fmt.Errorf("a run has %d fields, want 13", len(fields))
	}
	run.row, run.form, run.same = fields[1], fields[3], fields[9]
	for at, into := range map[int]*int{0: &run.n, 5: &run.together, 6: &run.turn, 8: &run.status, 10: &run.total, 12: &run.group} {
		if *into, err = strconv.Atoi(fields[at]); err != nil {
			return run, fmt.Errorf("field %d of a run: %w", at+1, err)
		}
	}
	for at, into := range map[int]*bool{2: &run.failed, 4: &run.cold} {
		if *into, err = strconv.ParseBool(fields[at]); err != nil {
			return run, fmt.Errorf("field %d of a run: %w", at+1, err)
		}
	}
	if run.ms, err = strconv.ParseFloat(fields[7], 64); err != nil {
		return run, fmt.Errorf("field 8 of a run: %w", err)
	}
	if run.read, err = strconv.ParseInt(fields[11], 10, 64); err != nil {
		return run, fmt.Errorf("field 12 of a run: %w", err)
	}
	return run, nil
}

// goOn takes up the run of this name where it broke off. Units with all their runs stay as they are. What is left of any other
// stays in the table, marked, and the unit is asked again as a whole.
func (b *step3Bench) goOn(name, sum string, batches [][]step3Search) {
	b.t.Helper()
	b.exec("the second copy's tables", step3KeptTables)
	b.exec("the draw of this run", `insert into kept.draws (run, sum) values ($1, $2) on conflict do nothing`, name, sum)
	if before := step3One[string](b, "the draw it began with", `select sum from kept.draws where run = $1`, name); before != sum {
		b.t.Fatalf("the run %q began with another draw, %s, and this is %s", name, before, sum)
	}
	b.kept, b.done = name, map[step3Unit]bool{}
	b.server = step3One[string](b, "since when the server runs", step3Server)
	for _, why := range step3List[string](b, "why the run is not over", `select why from kept.now where run = $1`, name) {
		b.stop(why)
	}
	b.stops()
	want := map[int]int{}
	for _, searches := range batches {
		if len(searches) > 0 {
			for at, group := range b.groups(step3Mixed(searches)) {
				want[step3BatchGroups*(searches[0].n/step3BatchFrom)+at] = len(group) * len(step3Forms)
			}
		}
	}
	lines := step3List[string](b, "the runs so far", `select line from kept.runs where run = $1 and whole order by place`, name)
	runs, have, half := make([]step3Run, len(lines)), map[step3Unit]int{}, []string{}
	for at, line := range lines {
		run, err := step3ReadLine(line)
		if err != nil {
			b.t.Fatal(err)
		}
		runs[at] = run
		have[run.unit()]++
	}
	for at, run := range runs {
		all := len(step3Forms)
		if run.together > 1 {
			all = want[run.group]
		}
		if have[run.unit()] != all {
			half = append(half, lines[at])
			continue
		}
		b.done[run.unit()] = true
		b.runs = append(b.runs, run)
		fmt.Fprintln(b.out, lines[at])
	}
	if len(half) > 0 {
		b.exec("mark the runs of units that broke off", `update kept.runs set whole = false where run = $1 and line = any($2)`, name, half)
	}
	b.t.Logf("the run %q: %d runs of %d whole units are there already, and %d runs of units that broke off don't count", name, len(b.runs), len(b.done), len(half))
}

// running notes what is asked next, so that a run that breaks off names it.
func (b *step3Bench) running(unit step3Unit, form step3Form) {
	b.t.Helper()
	if b.kept != "" {
		b.exec("note what is asked next", `insert into kept.now (run, at, cold, together, turn, one, form) values ($1, clock_timestamp(), $2, $3, $4, $5, $6)
			on conflict (run) do update set at = excluded.at, cold = excluded.cold, together = excluded.together, turn = excluded.turn, one = excluded.one, form = excluded.form`, b.kept, unit.cold, unit.together, unit.turn, unit.of, form.name)
	}
}

// stop adds a line for a break: when, cold or not, how many at a time, the round, the search or group, the form, and the cause.
func (b *step3Bench) stop(cause string) {
	b.t.Helper()
	if b.kept != "" {
		b.exec("note a break", `insert into kept.stops (run, line) select $1, format('%s,%s,%s,%s,%s,%s,%s', to_char(at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), cold::text, together, turn, one, form, replace($2, ',', ';')) from kept.now where run = $1`, b.kept, cause)
	}
}

// over says that the run has all its units. After a round that stopped it hasn't, and its next start asks what is missing.
func (b *step3Bench) over() {
	b.t.Helper()
	switch {
	case b.kept == "":
	case len(b.stopped) == 0:
		b.exec("the run is over", `delete from kept.now where run = $1`, b.kept)
	default:
		b.exec("the run is not over", `update kept.now set why = 'started again for what a stopped round left' where run = $1`, b.kept)
	}
}

// stops writes the list of breaks beside the runs. Without a break the file is empty.
func (b *step3Bench) stops() {
	b.t.Helper()
	if b.kept == "" {
		return
	}
	text := ""
	for _, line := range step3List[string](b, "the breaks", `select line from kept.stops where run = $1 order by place`, b.kept) {
		text += line + "\n"
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(b.out.Name()), "stops.csv"), []byte(text), 0o600); err != nil {
		b.t.Fatal(step3Told(err))
	}
}

// left says that a way of running still lacks a round of one of these searches or groups.
func (b *step3Bench) left(searches []step3Search, together int, cold bool, rounds int) bool {
	of := []int{}
	if together > 1 {
		for at := range b.groups(searches) {
			of = append(of, step3BatchGroups*(searches[0].n/step3BatchFrom)+at)
		}
	} else {
		for _, search := range searches {
			of = append(of, search.n)
		}
	}
	for _, one := range of {
		for turn := range rounds {
			if !b.done[step3Unit{cold, together, turn, one}] {
				return true
			}
		}
	}
	return false
}

// step3Server changes when the server is started again, and also when it starts itself again after one of its processes died:
// that leaves pg_postmaster_start_time as it was, but not the checkpointer.
const step3Server = `select pg_postmaster_start_time() || ' ' || coalesce((select max(backend_start)::text from pg_stat_activity where backend_type = 'checkpointer'), '')`

func (b *step3Bench) restarted() bool {
	now := ""
	return b.pool.QueryRow(b.t.Context(), step3Server).Scan(&now) != nil || now != b.server
}

// save copies the runs since the last copy into the database itself, because the file goes with the machine it lies on. It is
// called between two units, so no search is timed meanwhile. The unit during which the server was started again is not copied.
func (b *step3Bench) save() {
	b.t.Helper()
	if b.kept == "" || b.gone {
		return
	}
	if b.restarted() {
		b.gone, b.unsaved = true, nil
		b.t.Fatal("the database was started again during this round")
	}
	if len(b.unsaved) == 0 {
		return
	}
	if _, err := b.pool.Exec(b.t.Context(), `insert into kept.runs (run, line) select $1, line from unnest($2::text[]) with ordinality l(line, at) order by at`, b.kept, b.unsaved); err != nil {
		b.t.Errorf("copy %d runs into the database: %v", len(b.unsaved), step3Told(err))
		return
	}
	b.unsaved = nil
}

// step3BreakRecords notes which searches are on record, since those that a run adds would change the draw of the next one here:
// the made-up records are by the same person.
const step3BreakRecords = step3KeptTables + `; create table kept.records as select id from public.search_records`

// step3BreakTables cut a finished run off in the middle of a group, and take one run out of its first pair.
const step3BreakTables = `delete from public.search_records where id not in (select id from kept.records);
	create table kept.cut as select place from kept.runs where split_part(line, ',', 5) = 'true' and split_part(line, ',', 6) = '8' and split_part(line, ',', 7) = '1' order by place offset 4 limit 1;
	create table kept.before as select place, line from kept.runs;
	delete from kept.runs where place > (select place from kept.cut) or place = (select min(place) from kept.before);
	insert into kept.now (run, at, cold, together, turn, one, form) select run, now(), true, 8, 1, split_part(line, ',', 13)::int, 'today' from kept.runs where place = (select place from kept.cut)`

// step3Broken counts what the second start has to leave alone, mark and ask again. The marked ones are the other run of the
// first pair and five runs of a group.
const step3Broken = `select (select count(*) from kept.before, kept.cut where before.place <= cut.place) - 7,
	(select count(*) from kept.runs r join kept.before b using (place) where r.whole and r.line = b.line),
	count(*) filter (where not whole),
	(select count(*) from kept.before where split_part(line, ',', 7)::int < 50),
	count(*) filter (where whole and turn < 50),
	count(distinct (split_part(line, ',', 1), split_part(line, ',', 4), split_part(line, ',', 5), split_part(line, ',', 6), turn)) filter (where whole and turn < 50),
	(select count(*) from kept.stops where line like '%,true,8,1,%,today,the program ended before the run did') * 100 + (select count(*) from kept.stops) * 10 + (select count(*) from kept.now)
	from (select line, whole, split_part(line, ',', 7)::int as turn from kept.runs) r`

func step3On(t *testing.T, address, sql string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), address)
	if err != nil {
		t.Fatal(step3Told(err))
	}
	defer conn.Close(t.Context())
	if _, err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatal(step3Told(err))
	}
}

// step3Restarts is the control for restarted: the same server is none that was started again, another one is, and one that
// doesn't answer is too.
func step3Restarts(t *testing.T, address string) {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), address)
	if err != nil {
		t.Fatal(step3Told(err))
	}
	defer pool.Close()
	b := &step3Bench{t: t, pool: pool}
	b.server = step3One[string](b, "since when the server runs", step3Server)
	same := b.restarted()
	b.server += " before"
	other := b.restarted()
	b.server = strings.TrimSuffix(b.server, " before")
	pool.Close()
	silent := b.restarted()
	t.Logf("started again: the same server %t, another %t, one that doesn't answer %t", same, other, silent)
	if same || !other || !silent {
		t.Error("a run must end when the server was started again, and only then")
	}
}

func step3Mended(t *testing.T, address string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), address)
	if err != nil {
		t.Fatal(step3Told(err))
	}
	defer conn.Close(t.Context())
	var old, same, half, before, after, apart, stops int
	if err := conn.QueryRow(t.Context(), step3Broken).Scan(&old, &same, &half, &before, &after, &apart, &stops); err != nil {
		t.Fatal(step3Told(err))
	}
	t.Logf("after a break: %d of %d runs of whole units stand as they were, %d don't count any more; %d runs in the end, %d before the break, %d of them apart; breaks %d, want 110", same, old, half, after, before, apart, stops)
	if old <= 0 || same != old || half != 6 || after != before || apart != after || stops != 110 {
		t.Error("a run that goes on after a break must keep each whole pair and group, ask each other one again as a whole, ask nothing twice, and name the break")
	}
}
