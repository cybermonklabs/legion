package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// keyFunctionsHeld is the condition on a row p of pg_proc for the functions that give a row its keys or pass them on.
const keyFunctionsHeld = `p.pronamespace = 'public'::regnamespace
	and p.proname ~ '(_row_security_(stamp|propagate)|^dispatch_(title_writer|writer|recipient)_keys)$'`

// readingFunctionsHeld leaves out those that pass keys on, which write.
const readingFunctionsHeld = keyFunctionsHeld + ` and p.proname !~ '_row_security_propagate$'`

const (
	onePlanRows = 3000
	// onePlanCommon is how many rows of a table name its common source.
	onePlanCommon = 1500
	// onePlanPlace is the place of the inserts: the sources that such a row names are there, and nothing names them yet.
	onePlanPlace = 50000000
	// A plan for every row fails where it reads more than twice what a row's own plan reads, and more than this beyond it.
	onePlanSlack = 100
)

// planForEachRow has each statement of the key functions planned for its own values, in q's transaction alone.
func planForEachRow(t *testing.T, ctx context.Context, q pgx.Tx) {
	t.Helper()
	if _, err := q.Exec(ctx, `do $$ declare held regprocedure; begin
		for held in select p.oid from pg_proc p where `+readingFunctionsHeld+` loop
			execute format('alter function %s set plan_cache_mode = force_custom_plan reset enable_seqscan', held);
		end loop; end $$`); err != nil {
		t.Fatalf("have the key functions planned for each row: %v", err)
	}
}

// planReads is what a session read of each table and index, as PostgreSQL counts it within the transaction: the rows
// that a scan returned, and the entries of an index that a search went through.
type planReads map[string]int64

func readsOf(ctx context.Context, tx pgx.Tx) (planReads, error) {
	rows, err := tx.Query(ctx, `select c.relname::text, pg_stat_get_xact_tuples_returned(c.oid)
			+ case when c.relkind = 'i' then 0 else pg_stat_get_xact_tuples_fetched(c.oid) end
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'i')
			and pg_stat_get_xact_tuples_returned(c.oid) + pg_stat_get_xact_tuples_fetched(c.oid) <> 0`)
	if err != nil {
		return nil, err
	}
	reads := planReads{}
	var name string
	var count int64
	_, err = pgx.ForEachRow(rows, []any{&name, &count}, func() error { reads[name] = count; return nil })
	return reads, err
}

func (r planReads) since(before planReads) planReads {
	grown := planReads{}
	for name, count := range r {
		if count != before[name] {
			grown[name] = count - before[name]
		}
	}
	return grown
}

// wholeTables are the tables that a session read from end to end or began to, by the number of times.
func wholeTables(ctx context.Context, tx pgx.Tx) (planReads, error) {
	rows, err := tx.Query(ctx, `select c.relname::text, pg_stat_get_xact_numscans(c.oid) from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and pg_stat_get_xact_numscans(c.oid) <> 0`)
	if err != nil {
		return nil, err
	}
	scans := planReads{}
	var name string
	var count int64
	_, err = pgx.ForEachRow(rows, []any{&name, &count}, func() error { scans[name] = count; return nil })
	return scans, err
}

func (r planReads) total() (sum int64) {
	for _, count := range r {
		sum += count
	}
	return sum
}

func (r planReads) beyond(own planReads) string {
	names := slices.SortedFunc(maps.Keys(r), func(a, b string) int { return int((r[b] - own[b]) - (r[a] - own[a])) })
	var most []string
	for _, name := range names[:min(4, len(names))] {
		most = append(most, fmt.Sprintf("%s %d, not %d", name, r[name], own[name]))
	}
	return strings.Join(most, "; ")
}

var sourceByColumn = regexp.MustCompile(`^\(?p\.(\w+)(?:::text)? = t\.(\w+)(?:::\w+)?\)?$`)

func onePlanSources() []keyFillClone {
	sources := append(keyFillSourceRows(),
		keyFillClone{relation: "agent_sessions", row: map[string]string{"id": `'fill-session-' || n`}},
		keyFillClone{relation: "broadcasts", row: map[string]string{"id": keyFillSource("broadcasts", "n")}},
		keyFillClone{relation: "going_runs", row: map[string]string{"id": keyFillSource("going_runs", "n")}})
	return sources
}

var placeOfRow = regexp.MustCompile(`\bn\b`)

// refused says that a table takes no row of this form.
func refused(err error) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.UniqueViolation) || state.Is(pgerrcode.CheckViolation) || state.Is(pgerrcode.NotNullViolation) || state.Is(pgerrcode.RaiseException)
}

type onePlanTable struct {
	name string
	// plain is the row that the key fills plant, and rare one that names sources of its own, both by n.
	plain, rare map[string]string
	// common are the columns that take their source from the table's first row in onePlanCommon rows, by the source's table.
	common map[string]string
	// changes are assignments that give a row other keys.
	changes []string
	inPlace bool
	// fill is the statement with which the key fill gives stored rows their keys. Where a row takes keys from its own table
	// (follows), it answers with the changed rows and not with their number.
	fill    string
	follows bool
}

func onePlanTables(t *testing.T, database *Store) []onePlanTable {
	t.Helper()
	sources := map[string]map[string]string{}
	for _, source := range onePlanSources() {
		sources[source.relation] = source.row
	}
	fills := scheduledKeyFills(t)
	var tables []onePlanTable
	for _, name := range stampedTables() {
		if !slices.Contains(searchIndexFunctions, name+"_row_security_stamp()") {
			continue
		}
		table := onePlanTable{name: name, common: map[string]string{}}
		var columns []string
		at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.over == name && fill.progress == name })
		if at < 0 {
			at = slices.IndexFunc(fills, func(fill keyFill) bool { return fill.over == name })
		}
		if at < 0 {
			t.Logf("not judged: %s: no fill gives it a row", name)
			continue
		}
		fixture := keyFillFixtureOf(fills[at], keyFillPlanted)
		table.inPlace = fixture.inPlace
		if fill := fills[at]; fill.over == name && fill.table == name {
			table.fill, table.follows = onePlanFillStatement(t, fill)
		}
		if !fixture.inPlace {
			table.plain = keyFillIdentity(t, database, fills[at], fixture.row)
			_, stripped := rowSecurityStoredProtection(t, database, name)
			for _, column := range stripped {
				table.plain[column] = `null`
			}
			if name == "events" {
				// The planted event takes its number from a read of the whole table, which would hide what the stamp reads.
				table.plain["seq"] = `200000000 + n`
			}
			table.rare = maps.Clone(table.plain)
		}
		for _, edge := range RowSecurityClasses[name].edges() {
			read, err := columnsRead(edge.On, "t")
			if err != nil {
				t.Fatal(err)
			}
			for _, column := range read {
				if !slices.Contains(columns, column) {
					columns = append(columns, column)
				}
			}
			for _, term := range conjuncts(edge.On) {
				named := sourceByColumn.FindStringSubmatch(term)
				if named == nil || fixture.inPlace || sources[edge.Table] == nil || sources[edge.Table][named[1]] == "" || table.common[named[2]] != "" {
					continue
				}
				if table.rare[named[2]] == "" && len(conjuncts(edge.On)) == 1 {
					table.rare[named[2]] = sources[edge.Table][named[1]]
				}
				if table.rare[named[2]] != "" {
					table.common[named[2]] = edge.Table
				}
			}
		}
		table.changes = keyChanges(t, database, name, columns)
		tables = append(tables, table)
	}
	return tables
}

// skewed is a row that names the common source of the table's first row where common holds, and otherwise one of the rows
// that its source's table has.
func (o onePlanTable) skewed(rows func(string) int, common string) map[string]string {
	row := maps.Clone(o.rare)
	for column, source := range o.common {
		place := fmt.Sprintf("((n - 1) %% %d + 1)", rows(source))
		row[column] = `case when ` + common + ` then original.value -> '` + column + `' else to_jsonb((` + placeOfRow.ReplaceAllString(row[column], place) + `)::text) end`
	}
	return row
}

// growForOnePlan stores rows in each table. A table that refuses rows with common sources, or with sources of their own, gets
// the rows that it accepts, and its later writes have the same form.
func growForOnePlan(t *testing.T, database *Store, tables []onePlanTable, grown int, rows func(string) int) {
	t.Helper()
	ctx := testwait.Context(t)
	clone := func(tx pgx.Tx, relation string, row map[string]string, last int) error {
		return pgx.BeginFunc(ctx, tx, func(try pgx.Tx) error {
			return cloneKeyFillRows(ctx, try, keyFillClone{relation: relation, row: row}, grown+1, last)
		})
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, source := range onePlanSources() {
			if err := clone(tx, source.relation, source.row, rows(source.relation)); err != nil {
				return err
			}
			if grown == 0 {
				if err := cloneKeyFillRows(ctx, tx, source, onePlanPlace, onePlanPlace); err != nil {
					return err
				}
			}
		}
		for index := range tables {
			table := &tables[index]
			if table.inPlace {
				continue
			}
			common := fmt.Sprintf("n %% 2 = 1 and n < %d", 2*onePlanCommon)
			err := clone(tx, table.name, table.skewed(rows, common), rows(table.name))
			if len(table.common) != 0 && refused(err) {
				t.Logf("%s takes no common source: %v", table.name, err)
				table.common = nil
				err = clone(tx, table.name, table.rare, rows(table.name))
			}
			if refused(err) {
				t.Logf("%s takes only the planted row: %v", table.name, err)
				table.rare = table.plain
				err = clone(tx, table.name, table.rare, rows(table.name))
			}
			if err != nil {
				t.Errorf("%s takes no row: %v", table.name, err)
				table.inPlace = true
			}
		}
		return clone(tx, "events", map[string]string{
			"id": `100000000 + n`, "seq": `100000000 + n`, "type": `'user_agent_state.updated'`, "issue_key": `null`, "artifact_id": `null`, "project_key": `null`,
			"actor": `'{"kind":"session","id":"catalog-session"}'::jsonb`, "payload": `'{"login":"carol","session_id":"catalog-session"}'::jsonb`}, min(rows("events"), onePlanRows))
	}); err != nil {
		t.Fatalf("let the tables grow from %d rows: %v", grown, err)
	}
}

type onePlanWrite struct {
	name string
	run  func(context.Context, pgx.Tx) error
	// fills says that the write is the key fill's statement, whose own reads of whole tables are not a stamp's.
	fills bool
}

func onePlanFillStatement(t *testing.T, fill keyFill) (statement string, follows bool) {
	t.Helper()
	if fill.statement != "" || fill.places != "" {
		return fill.statement, false
	}
	follow, follows, err := RowSecurityClasses.followers(fill.table)
	if err != nil {
		t.Fatal(err)
	}
	if follows {
		return follow.walk, true
	}
	if statement, err = RowSecurityClasses.batchStatement(fill.table); err != nil {
		t.Fatal(err)
	}
	return statement, false
}

func onePlanWrites(t *testing.T, database *Store, table onePlanTable) []onePlanWrite {
	t.Helper()
	var writes []onePlanWrite
	if !table.inPlace {
		for _, insert := range []struct {
			name string
			row  map[string]string
		}{
			{"an insert with common sources", table.skewed(func(string) int { return 1 }, "true")},
			{"an insert with sources of its own", table.rare},
		} {
			writes = append(writes, onePlanWrite{name: insert.name, run: func(ctx context.Context, tx pgx.Tx) error {
				return cloneKeyFillRows(ctx, tx, keyFillClone{relation: table.name, row: insert.row}, onePlanPlace, onePlanPlace)
			}})
		}
	}
	var places []string
	if err := database.Pool.QueryRow(t.Context(), `select array[(select min(ctid)::text from public.`+table.name+`), (select max(ctid)::text from public.`+table.name+`)]`).Scan(&places); err != nil {
		t.Fatal(err)
	}
	for index, row := range slices.Compact(places) {
		if write := onePlanFill(t, table, row, []string{"first", "last"}[index]); table.fill != "" && storesKeys(t, database, write) {
			writes = append(writes, write)
		}
		for _, change := range table.changes {
			statement := `update public.` + table.name + ` t set ` + change + ` where t.ctid = '` + row + `'`
			writes = append(writes, onePlanWrite{name: fmt.Sprintf("%s in the %s row", change, []string{"first", "last"}[index]), run: func(ctx context.Context, tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, statement)
				if err == nil && tag.RowsAffected() != 1 {
					err = fmt.Errorf("changed %d rows", tag.RowsAffected())
				}
				return err
			}})
		}
	}
	return writes
}

// keyChanges are, for each column that names a source of the table, the first value that gives its first row other keys.
func keyChanges(t *testing.T, database *Store, table string, columns []string) []string {
	t.Helper()
	kinds := map[string]string{}
	rows, err := database.Pool.Query(t.Context(), `select attname::text, format_type(atttypid, null) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped`, table)
	if err != nil {
		t.Fatal(err)
	}
	var column, kind string
	if _, err := pgx.ForEachRow(rows, []any{&column, &kind}, func() error { kinds[column] = kind; return nil }); err != nil {
		t.Fatal(err)
	}
	keys := "jsonb_build_array(" + strings.Join(RowSecurityClasses.KeyColumns(table), ", ") + ")::text"
	first := `(select min(ctid) from public.` + table + `)`
	var held string
	if err := database.Pool.QueryRow(t.Context(), `select `+keys+` from public.`+table+` where ctid = `+first).Scan(&held); err != nil {
		t.Fatalf("read the first row of %s: %v", table, err)
	}
	var changes []string
	for _, column := range columns {
		for _, value := range stampValues[kinds[column]] {
			change := pgx.Identifier{column}.Sanitize() + ` = ` + quoteLiteral(value) + `::` + kinds[column]
			var got string
			err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if err := tx.QueryRow(t.Context(), `update public.`+table+` set `+change+` where ctid = `+first+` returning `+keys).Scan(&got); err != nil {
					return err
				}
				return errStampTried
			})
			if errors.Is(err, errStampTried) && got != held {
				changes = append(changes, change)
				break
			}
		}
	}
	return changes
}

// readsOfWrites runs each write in session, takes it back and answers what it read, and which tables it began to read from the
// start. The write itself does that once with its own table. A write that the table refuses answers nil.
var errOnePlanFilled = errors.New("the key fill does not change the row")

// onePlanFill is a batch of the key fill for one row, under the settings of its transaction.
func onePlanFill(t *testing.T, table onePlanTable, row, place string) onePlanWrite {
	t.Helper()
	var block, line int
	if _, err := fmt.Sscanf(row, "(%d,%d)", &block, &line); err != nil {
		t.Fatalf("the place %q of a row of %s: %v", row, table.name, err)
	}
	return onePlanWrite{name: "the key fill of the " + place + " row", fills: true, run: func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, keyFillSettings+"; "+keyFillTableSetting(table.name)); err != nil {
			return err
		}
		var stale, changed, strayed int64
		var rows []string
		answer := []any{&stale, &changed, &strayed}
		if table.follows {
			answer[1] = &rows
		}
		if err := tx.QueryRow(ctx, table.fill, row, fmt.Sprintf("(%d,%d)", block, line+1)).Scan(answer...); err != nil {
			return err
		}
		changed += int64(len(rows))
		if changed != 1 {
			return errOnePlanFilled
		}
		return nil
	}}
}

// storesKeys says whether the write of the key fill has a key to store in its row.
func storesKeys(t *testing.T, database *Store, write onePlanWrite) bool {
	t.Helper()
	taken := errors.New("the write is taken back")
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := write.run(t.Context(), tx); err != nil {
			return err
		}
		return taken
	})
	if !errors.Is(err, taken) && !errors.Is(err, errOnePlanFilled) {
		t.Fatalf("%s: %v", write.name, err)
	}
	return errors.Is(err, taken)
}

func readsOfWrites(t *testing.T, session *pgx.Conn, table string, own bool, writes []onePlanWrite) (reads []planReads, whole map[string]bool) {
	t.Helper()
	ctx := testwait.Context(t)
	reads, whole = make([]planReads, len(writes)), map[string]bool{}
	tx, err := session.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if own {
		planForEachRow(t, ctx, tx)
	}
	taken := errors.New("the write is taken back")
	for index, write := range writes {
		before, err := readsOf(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		begun, err := wholeTables(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		err = pgx.BeginFunc(ctx, tx, func(try pgx.Tx) error {
			if err := write.run(ctx, try); err != nil {
				return err
			}
			return taken
		})
		if !errors.Is(err, taken) {
			if ReadSQLState(err).PgError() == nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			continue
		}
		after, err := readsOf(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		reads[index] = after.since(before)
		if write.fills {
			continue
		}
		scans, err := wholeTables(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		for name, count := range scans.since(begun) {
			if name == table {
				count--
			}
			if count > 0 {
				whole[name] = true
			}
		}
	}
	return reads, whole
}

func onePlanSession(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	session, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	return session
}

// readsWhole are the tables that the stamp of a table reads from the start, by the stamp's table. session_history_complete
// holds one row at most.
var readsWhole = map[string][]string{"agent_sessions": {"session_history_complete"}}

func judgeOnePlan(t *testing.T, state string, database *Store, fixed *pgx.Conn, tables []onePlanTable) {
	t.Helper()
	owner := onePlanSession(t, database)
	filled := false
	for _, table := range tables {
		writes := onePlanWrites(t, database, table)
		filled = filled || slices.ContainsFunc(writes, func(write onePlanWrite) bool { return write.fills })
		problems, whole := dearerWrites(t, state, table.name, owner, fixed, writes)
		for _, problem := range problems {
			t.Error(problem)
		}
		if !slices.Equal(whole, readsWhole[table.name]) {
			t.Errorf("%s: the stamp of %s begins to read %v from the start, want %v", state, table.name, whole, readsWhole[table.name])
		}
	}
	if !filled {
		t.Errorf("%s: no key fill changes a row", state)
	}
}

// dearerWrites are the writes that read more with the one plan than the bound allows, and the tables that the one plan reads
// from the start although the function searches the index: no index serves that statement.
func dearerWrites(t *testing.T, state, table string, owner, fixed *pgx.Conn, writes []onePlanWrite) (problems, whole []string) {
	t.Helper()
	first, _ := readsOfWrites(t, owner, table, true, writes)
	got, scanned := readsOfWrites(t, fixed, table, false, writes)
	again, _ := readsOfWrites(t, owner, table, true, writes)
	measured, filled, dearest, most := 0, 0, "", int64(0)
	for index, write := range writes {
		if first[index] == nil || got[index] == nil || again[index] == nil {
			continue
		}
		measured++
		if writes[index].fills {
			filled++
		}
		own := first[index]
		if again[index].total() > own.total() {
			own = again[index]
		}
		sum := got[index].total()
		if beyond := sum - own.total(); beyond > most || dearest == "" {
			dearest, most = fmt.Sprintf("%s reads %d, not %d (%s)", write.name, sum, own.total(), got[index].beyond(own)), beyond
		}
		if sum > 2*own.total() && sum > own.total()+onePlanSlack {
			problems = append(problems, fmt.Sprintf("%s, %s: %s reads %d, a plan of its own %d (%s)", state, table, write.name, sum, own.total(), got[index].beyond(own)))
		}
	}
	whole = slices.Sorted(maps.Keys(scanned))
	t.Logf("%s, %s: %d of %d writes measured, %d of them key fills; whole tables %v; most beyond: %s", state, table, measured, len(writes), filled, whole, dearest)
	return problems, whole
}

// openOnePlanStore leaves each table no trigger but its stamp, so that whatever a write reads is read by the stamp and the
// functions that it calls.
func openOnePlanStore(t *testing.T) (*Store, []onePlanTable) {
	t.Helper()
	database := openTestStore(t)
	seedStampSources(t, database)
	changeRow(t, database, `do $$ declare held regclass; begin
		for held in select c.oid from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' loop
			execute format('alter table %s set (autovacuum_enabled = false)', held);
			execute format('alter table %s disable trigger user', held);
		end loop;
		for held in select g.tgrelid from pg_trigger g where g.tgname = 'zz_row_security_stamp' loop
			execute format('alter table %s enable trigger zz_row_security_stamp', held);
		end loop; end $$`)
	return database, onePlanTables(t, database)
}

func eachTable(rows int) func(string) int { return func(string) int { return rows } }

func TestOnePlanForEveryRowReadsNoMoreThanARowsOwn(t *testing.T) {
	t.Parallel()
	database, tables := openOnePlanStore(t)
	growForOnePlan(t, database, tables, 0, eachTable(onePlanRows))
	changeRow(t, database, `analyze`)
	judgeOnePlan(t, "SKEWED", database, onePlanSession(t, database), tables)
}

// Every row of the table below has one word when it is analyzed, so a plan for every word expects all rows and reads the
// table whole. A plan for the rare word itself searches the index.
func TestAKeyFunctionWhoseOnePlanReadsAWholeTableIsFound(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table one_plan_words (id bigint generated always as identity primary key, word text not null, note text, named bigint)
			with (autovacuum_enabled = false);
		create index one_plan_words_word on one_plan_words (word);
		insert into one_plan_words (word, note) select 'common', repeat('x', 100) from generate_series(1, 2999) n;
		analyze one_plan_words;
		insert into one_plan_words (word) values ('rare');
		create function one_plan_words_row_security_stamp() returns trigger language plpgsql as $$
			begin select count(held.note) into new.named from public.one_plan_words held where held.word = new.word; return new; end $$;
		create trigger zz_row_security_stamp before insert on one_plan_words for each row execute function one_plan_words_row_security_stamp();
		alter function one_plan_words_row_security_stamp() set plan_cache_mode = force_generic_plan`)
	var writes []onePlanWrite
	for _, word := range []string{"common", "rare"} {
		writes = append(writes, onePlanWrite{name: word, run: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into one_plan_words (word) values ('`+word+`')`)
			return err
		}})
	}
	problems, _ := dearerWrites(t, "PLANTED", "one_plan_words", onePlanSession(t, database), onePlanSession(t, database), writes)
	if len(problems) != 1 || !strings.Contains(problems[0], "rare reads 3000") {
		t.Errorf("the count finds %q, want the rare word alone, for which one plan reads the 3000 rows of the table", problems)
	}
}

// A connection keeps the one plan while its tables grow. PostgreSQL drops it when a table is analyzed, which autovacuum
// does after 50 new rows and a tenth of the table.
func TestOnePlanMadeOnASmallTableStaysGoodWhileItGrows(t *testing.T) {
	t.Parallel()
	const few, due = 4, 60
	for _, state := range []struct {
		name     string
		analyzed bool
	}{{"NEVER ANALYZED", false}, {"SMALL AND ANALYZED", true}} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database, tables := openOnePlanStore(t)
			growForOnePlan(t, database, tables, 0, eachTable(few))
			if state.analyzed {
				changeRow(t, database, `analyze`)
			}
			fixed := onePlanSession(t, database)
			judgeOnePlan(t, state.name+", 4 ROWS", database, fixed, tables)
			growForOnePlan(t, database, tables, few, eachTable(due))
			judgeOnePlan(t, state.name+", 60 ROWS", database, fixed, tables)
			growForOnePlan(t, database, tables, due, eachTable(onePlanRows))
			judgeOnePlan(t, state.name+", 3000 ROWS", database, fixed, tables)
			changeRow(t, database, `analyze`)
			judgeOnePlan(t, state.name+", 3000 ROWS, ANALYZED", database, fixed, tables)
		})
	}
}
