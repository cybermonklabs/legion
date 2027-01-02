//go:build testhooks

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

// planReads is what a session read of each table and index within a transaction, as PostgreSQL counts it.
type planReads map[string]planRead

type planRead struct {
	// rows are the rows that a scan returned and the entries of an index that a search went through.
	rows int64
	// whole is how often a table was read from end to end, or began to be.
	whole int64
}

func readsOf(ctx context.Context, tx pgx.Tx) (planReads, error) {
	rows, err := tx.Query(ctx, `select * from (select c.relname::text,
			pg_stat_get_xact_tuples_returned(c.oid) + case when c.relkind = 'i' then 0 else pg_stat_get_xact_tuples_fetched(c.oid) end as rows,
			case when c.relkind = 'i' then 0 else pg_stat_get_xact_numscans(c.oid) end as whole
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'i')) read where rows + whole <> 0`)
	if err != nil {
		return nil, err
	}
	reads := planReads{}
	var name string
	var read planRead
	_, err = pgx.ForEachRow(rows, []any{&name, &read.rows, &read.whole}, func() error { reads[name] = read; return nil })
	return reads, err
}

func (r planReads) since(before planReads) planReads {
	grown := planReads{}
	for name, now := range r {
		if was := before[name]; now != was {
			grown[name] = planRead{rows: now.rows - was.rows, whole: now.whole - was.whole}
		}
	}
	return grown
}

func (r planReads) total() (sum int64) {
	for _, read := range r {
		sum += read.rows
	}
	return sum
}

func (r planReads) beyond(own planReads) string {
	names := slices.SortedFunc(maps.Keys(r), func(a, b string) int { return int((r[b].rows - own[b].rows) - (r[a].rows - own[a].rows)) })
	var most []string
	for _, name := range names[:min(4, len(names))] {
		most = append(most, fmt.Sprintf("%s %d, not %d", name, r[name].rows, own[name].rows))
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
	changes    []string
	inPlace    bool
	insertable []string
	copyTypes  map[string]string
	// fill is the statement with which the key fill gives stored rows their keys. Where a row takes keys from its own table
	// (follows), it answers with the changed rows and not with their number.
	fill    string
	follows bool
}

type onePlanTableColumns struct {
	kinds      map[string]string
	insertable []string
	copyTypes  map[string]string
}

func readOnePlanTableColumns(t *testing.T, database *Store, tables []string) map[string]onePlanTableColumns {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select c.relname::text, a.attname::text,
			format_type(a.atttypid, null), a.attgenerated = '', format_type(a.atttypid, a.atttypmod)
		from pg_class c join pg_attribute a on a.attrelid = c.oid
		where c.relnamespace = 'public'::regnamespace and c.relname = any($1::text[])
			and a.attnum > 0 and not a.attisdropped
		order by c.relname, a.attnum`, tables)
	if err != nil {
		t.Fatal(err)
	}
	catalog := make(map[string]onePlanTableColumns, len(tables))
	var table, column, kind, copyType string
	var insertable bool
	if _, err := pgx.ForEachRow(rows, []any{&table, &column, &kind, &insertable, &copyType}, func() error {
		columns := catalog[table]
		if columns.kinds == nil {
			columns.kinds = map[string]string{}
			columns.copyTypes = map[string]string{}
		}
		columns.kinds[column] = kind
		if insertable {
			columns.insertable = append(columns.insertable, column)
			columns.copyTypes[column] = copyType
		}
		catalog[table] = columns
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return catalog
}

// onePlanTables are every second table that has a stamp with onePlanSettings, from the first or the second on.
func onePlanTables(t *testing.T, database *Store, part int) []onePlanTable {
	t.Helper()
	sources := map[string]map[string]string{}
	for _, source := range onePlanSources() {
		sources[source.relation] = source.row
	}
	fills := scheduledKeyFills(t)
	var names []string
	for place, name := range stampedTables() {
		if place%2 == part && slices.Contains(onePlanFunctions, name+"_row_security_stamp()") {
			names = append(names, name)
		}
	}
	catalog := readOnePlanTableColumns(t, database, names)
	var tables []onePlanTable
	for _, name := range names {
		at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.over == name && fill.progress == name })
		if at < 0 {
			at = slices.IndexFunc(fills, func(fill keyFill) bool { return fill.over == name })
		}
		if at < 0 {
			t.Logf("not judged: %s: no fill gives it a row", name)
			continue
		}
		attributes, ok := catalog[name]
		if !ok {
			t.Fatalf("read the columns of %s: no relation or columns", name)
		}
		table := onePlanTable{name: name, common: map[string]string{}, insertable: attributes.insertable, copyTypes: attributes.copyTypes}
		var columns []string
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
		table.changes = keyChanges(t, database, name, columns, attributes.kinds)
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
	clone := func(tx pgx.Tx, relation string, row map[string]string, last int, names []string, types map[string]string) error {
		return pgx.BeginFunc(ctx, tx, func(try pgx.Tx) error {
			return cloneKeyFillRowsWithColumns(ctx, try, keyFillClone{relation: relation, row: row}, grown+1, last, names, types)
		})
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, source := range onePlanSources() {
			if err := clone(tx, source.relation, source.row, rows(source.relation), nil, nil); err != nil {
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
			err := clone(tx, table.name, table.skewed(rows, common), rows(table.name), table.insertable, table.copyTypes)
			if len(table.common) != 0 && refused(err) {
				t.Logf("%s takes no common source: %v", table.name, err)
				table.common = nil
				err = clone(tx, table.name, table.rare, rows(table.name), table.insertable, table.copyTypes)
			}
			if refused(err) {
				t.Logf("%s takes only the planted row: %v", table.name, err)
				table.rare = table.plain
				err = clone(tx, table.name, table.rare, rows(table.name), table.insertable, table.copyTypes)
			}
			if err != nil {
				t.Errorf("%s takes no row: %v", table.name, err)
				table.inPlace = true
			}
		}
		return clone(tx, "events", map[string]string{
			"id": `100000000 + n`, "seq": `100000000 + n`, "type": `'user_agent_state.updated'`, "issue_key": `null`, "artifact_id": `null`, "project_key": `null`,
			"actor": `'{"kind":"session","id":"catalog-session"}'::jsonb`, "payload": `'{"login":"carol","session_id":"catalog-session"}'::jsonb`}, min(rows("events"), onePlanRows), nil, nil)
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
				return cloneKeyFillRowsWithColumns(ctx, tx, keyFillClone{relation: table.name, row: insert.row}, onePlanPlace, onePlanPlace, table.insertable, nil)
			}})
		}
	}
	var places []string
	if err := database.Pool.QueryRow(t.Context(), `select array[(select min(ctid)::text from public.`+table.name+`), (select max(ctid)::text from public.`+table.name+`)]`).Scan(&places); err != nil {
		t.Fatal(err)
	}
	for index, row := range slices.Compact(places) {
		if write := onePlanFill(t, table, row, []string{"first", "last"}[index]); table.fill != "" {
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
func keyChanges(t *testing.T, database *Store, table string, columns []string, kinds map[string]string) []string {
	t.Helper()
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

// readsOfWrites runs each write in tx, takes it back and answers what it read. A write that the table refuses answers nil, and
// so does a key fill that has no key to store in its row.
func readsOfWrites(t *testing.T, tx pgx.Tx, writes []onePlanWrite) []planReads {
	t.Helper()
	ctx := testwait.Context(t)
	taken := errors.New("the write is taken back")
	reads := make([]planReads, len(writes))
	before, err := readsOf(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	for index, write := range writes {
		written := pgx.BeginFunc(ctx, tx, func(try pgx.Tx) error {
			if err := write.run(ctx, try); err != nil {
				return err
			}
			return taken
		})
		after, err := readsOf(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case errors.Is(written, taken):
			reads[index] = after.since(before)
		case !errors.Is(written, errOnePlanFilled) && ReadSQLState(written).PgError() == nil:
			t.Fatalf("%s: %v", write.name, written)
		}
		before = after
	}
	return reads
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

// inOnePlanSession runs judge in a transaction of session, and takes it back.
func inOnePlanSession(t *testing.T, session *pgx.Conn, judge func(pgx.Tx)) {
	t.Helper()
	tx, err := session.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	judge(tx)
}

func judgeOnePlan(t *testing.T, state string, database *Store, fixed *pgx.Conn, tables []onePlanTable) {
	t.Helper()
	filled := 0
	inOnePlanSession(t, fixed, func(fixed pgx.Tx) {
		inOnePlanSession(t, onePlanSession(t, database), func(owner pgx.Tx) {
			planForEachRow(t, testwait.Context(t), owner)
			for _, table := range tables {
				problems, whole, fills := dearerWrites(t, state, table.name, owner, fixed, onePlanWrites(t, database, table))
				filled += fills
				for _, problem := range problems {
					t.Error(problem)
				}
				if len(whole) != 0 {
					t.Errorf("%s: the stamp of %s begins to read %v from the start, want none", state, table.name, whole)
				}
			}
		})
	})
	if filled == 0 {
		t.Errorf("%s: no key fill changes a row", state)
	}
}

// dearerWrites are the writes that read more in fixed, with the one plan, than the bound allows over what they read in owner,
// and the tables that the one plan reads from the start although the function searches the index: no index serves that statement.
//
// The writes of owner come last. Each write that is taken back leaves a dead row, which a later search can still meet.
func dearerWrites(t *testing.T, state, table string, owner, fixed pgx.Tx, writes []onePlanWrite) (problems, whole []string, filled int) {
	t.Helper()
	got := readsOfWrites(t, fixed, writes)
	own := readsOfWrites(t, owner, writes)
	begun := map[string]bool{}
	measured, dearest, most := 0, "", int64(0)
	for index, write := range writes {
		if got[index] == nil || own[index] == nil {
			continue
		}
		measured++
		if write.fills {
			filled++
		}
		for name, read := range got[index] {
			// The write itself reads its own table from the start, and the key fill's statement any table.
			if !write.fills && (read.whole > 1 || read.whole == 1 && name != table) {
				begun[name] = true
			}
		}
		sum, bound := got[index].total(), own[index].total()
		if beyond := sum - bound; beyond > most || dearest == "" {
			dearest, most = fmt.Sprintf("%s reads %d, not %d (%s)", write.name, sum, bound, got[index].beyond(own[index])), beyond
		}
		if sum > 2*bound && sum > bound+onePlanSlack {
			problems = append(problems, fmt.Sprintf("%s, %s: %s reads %d, a plan of its own %d (%s)", state, table, write.name, sum, bound, got[index].beyond(own[index])))
		}
	}
	whole = slices.Sorted(maps.Keys(begun))
	t.Logf("%s, %s: %d of %d writes measured, %d of them key fills; whole tables %v; most beyond: %s", state, table, measured, len(writes), filled, whole, dearest)
	return problems, whole, filled
}

// openOnePlanStore leaves each table no trigger but its stamp, so that whatever a write reads is read by the stamp and the
// functions that it calls.
func openOnePlanStore(t *testing.T, part int) (*Store, []onePlanTable) {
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
	return database, onePlanTables(t, database, part)
}

func eachTable(rows int) func(string) int { return func(string) int { return rows } }

func TestOnePlanForEveryRowReadsNoMoreThanARowsOwnPart1(t *testing.T) {
	judgeOnePlanOfAnalyzedTables(t, 0)
}

func TestOnePlanForEveryRowReadsNoMoreThanARowsOwnPart2(t *testing.T) {
	judgeOnePlanOfAnalyzedTables(t, 1)
}

func judgeOnePlanOfAnalyzedTables(t *testing.T, part int) {
	t.Parallel()
	database, tables := openOnePlanStore(t, part)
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
	var problems []string
	inOnePlanSession(t, onePlanSession(t, database), func(fixed pgx.Tx) {
		inOnePlanSession(t, onePlanSession(t, database), func(owner pgx.Tx) {
			planForEachRow(t, testwait.Context(t), owner)
			problems, _, _ = dearerWrites(t, "PLANTED", "one_plan_words", owner, fixed, writes)
		})
	})
	if len(problems) != 1 || !strings.Contains(problems[0], "rare reads 3000") {
		t.Errorf("the count finds %q, want the rare word alone, for which one plan reads the 3000 rows of the table", problems)
	}
}

func TestOnePlanMadeOnAFewAnalyzedRowsStaysGoodWhileTheTableGrowsPart1(t *testing.T) {
	judgeOnePlanOfGrowingTables(t, "SMALL AND ANALYZED", true, 0)
}

func TestOnePlanMadeOnAFewAnalyzedRowsStaysGoodWhileTheTableGrowsPart2(t *testing.T) {
	judgeOnePlanOfGrowingTables(t, "SMALL AND ANALYZED", true, 1)
}

func TestOnePlanMadeOnATableNeverAnalyzedStaysGoodWhileItGrowsPart1(t *testing.T) {
	judgeOnePlanOfGrowingTables(t, "NEVER ANALYZED", false, 0)
}

func TestOnePlanMadeOnATableNeverAnalyzedStaysGoodWhileItGrowsPart2(t *testing.T) {
	judgeOnePlanOfGrowingTables(t, "NEVER ANALYZED", false, 1)
}

// A connection keeps the one plan while its tables grow. PostgreSQL drops it when a table is analyzed, which autovacuum
// does after 50 new rows and a tenth of the table.
func judgeOnePlanOfGrowingTables(t *testing.T, state string, analyzed bool, part int) {
	t.Parallel()
	const few = 4
	database, tables := openOnePlanStore(t, part)
	growForOnePlan(t, database, tables, 0, eachTable(few))
	if analyzed {
		changeRow(t, database, `analyze`)
	}
	fixed := onePlanSession(t, database)
	inOnePlanSession(t, fixed, func(tx pgx.Tx) {
		for _, table := range tables {
			readsOfWrites(t, tx, onePlanWrites(t, database, table))
		}
	})
	growForOnePlan(t, database, tables, few, eachTable(onePlanRows))
	judgeOnePlan(t, state, database, fixed, tables)
}

func TestOnePlanFixtureMatchesLiveCatalog(t *testing.T) {
	database, _ := openOnePlanStore(t, 1)
	tables := stampedTables()
	catalog := readOnePlanTableColumns(t, database, tables)
	if len(tables) == 0 || len(catalog) != len(tables) {
		t.Fatalf("batched catalog holds %d of %d stamped tables", len(catalog), len(tables))
	}
	equal := func(actual, want onePlanTableColumns) bool {
		return maps.Equal(actual.kinds, want.kinds) && slices.Equal(actual.insertable, want.insertable) && maps.Equal(actual.copyTypes, want.copyTypes)
	}
	controlled := false
	ctx := t.Context()
	for _, table := range tables {
		rows, err := database.Pool.Query(ctx, `select attname::text, format_type(atttypid, null) from pg_attribute
			where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped`, table)
		if err != nil {
			t.Fatal(err)
		}
		want := onePlanTableColumns{kinds: map[string]string{}}
		var name, kind string
		if _, err := pgx.ForEachRow(rows, []any{&name, &kind}, func() error {
			want.kinds[name] = kind
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		rows, err = database.Pool.Query(ctx, `select attname::text, format_type(atttypid, atttypmod) from pg_attribute
			where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = '' order by attnum`, table)
		if err != nil {
			t.Fatal(err)
		}
		want.copyTypes = map[string]string{}
		if _, err := pgx.ForEachRow(rows, []any{&name, &kind}, func() error {
			want.insertable = append(want.insertable, name)
			want.copyTypes[name] = kind
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if actual := catalog[table]; !equal(actual, want) {
			t.Fatalf("%s: batched catalog %+v differs from independent reads %+v", table, actual, want)
		}
		if !controlled && len(want.insertable) > 0 {
			short := want
			short.insertable = short.insertable[1:]
			if equal(catalog[table], short) {
				t.Fatalf("%s: catalog check admitted a missing insert column", table)
			}
			controlled = true
		}
	}
	if !controlled {
		t.Fatal("no insert column observed for the catalog control")
	}
	t.Logf("plan catalog equivalence: %d live tables match old column reads and the missing column is rejected", len(tables))
	requireBulkSeedCopyEquivalence(t, database)
}

func requireBulkSeedCopyEquivalence(t *testing.T, database *Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `create type public.bulk_seed_detail as (held text, changed text);
		create domain public.bulk_seed_label as varchar(12) check (value <> 'forbidden');
		create table public.bulk_seed_shape (
			id bigint generated always as identity primary key,
			position integer not null unique,
			detail public.bulk_seed_detail,
			names text[],
			metadata json,
			label public.bulk_seed_label,
			short_name varchar(6),
			derived bigint generated always as (id * 2) stored
		);
		insert into public.bulk_seed_shape (id, position, detail, names, metadata) overriding system value values
			(0, 0, row('old field', 'old value')::public.bulk_seed_detail, '[2:3]={a,b}', '{"b":0,"a":1,"a":2}');
		create temporary table bulk_seed_effects (id bigint, position integer, primary key (id, position));
		create function pg_temp.bulk_seed_audit() returns trigger language plpgsql as $body$
		begin
			insert into pg_temp.bulk_seed_effects values (new.id, new.position);
			return new;
		end
		$body$;
		create trigger bulk_seed_audit after insert on public.bulk_seed_shape
		for each row execute function pg_temp.bulk_seed_audit()`); err != nil {
		t.Fatal(err)
	}
	fixture := keyFillClone{relation: "bulk_seed_shape", row: map[string]string{
		"id":         `nextval('public.bulk_seed_shape_id_seq')`,
		"position":   `n`,
		"label":      `'domain'`,
		"short_name": `'short'`,
		"detail":     `jsonb_build_object('changed', 'new value')`,
		"metadata":   `case when n % 2 = 0 then original.value -> 'metadata' else 'null'::jsonb end`,
	}}
	snapshot := func() string {
		var stored string
		if err := tx.QueryRow(ctx, `select jsonb_build_array(
			(select jsonb_agg(to_jsonb(s) || jsonb_build_object('metadata_text', metadata::text) order by id) from public.bulk_seed_shape s),
			(select jsonb_agg(to_jsonb(e) order by id) from pg_temp.bulk_seed_effects e),
			(select last_value from public.bulk_seed_shape_id_seq))::text`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	copyRows := func(types map[string]string) string {
		if err := cloneKeyFillRowsWithColumns(ctx, tx, fixture, 1, 3, nil, types); err != nil {
			t.Fatal(err)
		}
		var ids []int64
		var positions []int32
		var complete, effects, lastValue int
		if err := tx.QueryRow(ctx, `select array_agg(id order by id), array_agg(position order by position),
			count(*) filter (where (detail).held is null and (detail).changed = 'new value' and names::text = '{a,b}' and derived = id * 2 and label = 'domain' and short_name = 'short'
				and case when position = 2 then metadata::text = '{"a": 2, "b": 0}' else metadata is null end),
			(select count(*) from pg_temp.bulk_seed_effects join public.bulk_seed_shape using (id, position)),
			(select last_value from public.bulk_seed_shape_id_seq)
			from public.bulk_seed_shape where id <> 0`).Scan(&ids, &positions, &complete, &effects, &lastValue); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids, []int64{1, 2, 3}) || !slices.Equal(positions, []int32{1, 2, 3}) || complete != 3 || effects != 3 || lastValue != 3 {
			t.Fatalf("bulk seed copies: IDs %v, positions %v, full rows %d, trigger rows %d, sequence last value %d, want [1 2 3], [1 2 3], 3, 3, 3", ids, positions, complete, effects, lastValue)
		}
		return snapshot()
	}
	before := copyRows(nil)
	if _, err := tx.Exec(ctx, `delete from public.bulk_seed_shape where id <> 0;
		truncate pg_temp.bulk_seed_effects;
		alter sequence public.bulk_seed_shape_id_seq restart with 1`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select attname::text, format_type(atttypid, atttypmod) from pg_attribute
		where attrelid = 'public.bulk_seed_shape'::regclass and attnum > 0 and not attisdropped and attgenerated = ''`)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]string{}
	var name, kind string
	if _, err := pgx.ForEachRow(rows, []any{&name, &kind}, func() error {
		types[name] = kind
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name := range fixture.row {
		if types[name] == "" {
			t.Fatalf("fixture patch column %s has no SQL type", name)
		}
	}
	after := copyRows(types)
	if before != after {
		t.Fatalf("full and projected record copies differ:\nfull %s\nprojected %s", before, after)
	}
	if _, err := tx.Exec(ctx, `update public.bulk_seed_shape set detail = row('wrong', 'new value') where id = 1`); err != nil {
		t.Fatal(err)
	}
	if snapshot() == before {
		t.Fatal("copy comparison accepted a changed nested field")
	}
	t.Log("projected record equivalence: matched the full row decoder, including domain, typmod and trigger effects")
	t.Log("bulk seed equivalence: exact range, nested replacement, canonical array, nullable JSON, generated column, trigger rows and sequence")
}
