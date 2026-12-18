package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// rowWrite records the row operations a statement can perform. The conservative relation reader
// distinguishes them to follow foreign keys; firstLockNames excludes the writesRows operations,
// which take ROW EXCLUSIVE alone, and includes dropsTable and truncatesRows.
type rowWrite int

const (
	insertsRows rowWrite = 1 << iota
	updatesRows
	deletesRows
	truncatesRows
	dropsTable
	writesRows = insertsRows | updatesRows | deletesRows
)

// touchedTablePatterns are the statement forms the repository's migrations lock a table above
// ACCESS SHARE with, each with what it does to that table's rows.
var touchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    rowWrite
	skipFirst []string
}{
	{regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?[\w."]+\s+)?on\s+(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), dropsTable, nil},
	// A first name of on or or marks a truncate event in CREATE TRIGGER rather than a
	// TRUNCATE statement. The trigger form finds its table. Quoted "on" and "or" are table names,
	// so this check runs before stripping quotes.
	{regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), truncatesRows, []string{"on", "or"}},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+[\w."]+.*?\bon\s+([\w."]+)`), 0, nil},
	// drop trigger names its table where create trigger does, and both are counted as touches:
	// drop trigger takes ACCESS EXCLUSIVE on that table, create trigger SHARE ROW EXCLUSIVE.
	{regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`), 0, nil},
	// The table may carry an alias (update comments c set …), as 0043 and 0044 write it.
	{regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?([\w."]+)(?:\s+(?:as\s+)?[\w"]+)?\s+set\b`), updatesRows, nil},
	{regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?([\w."]+)`), deletesRows, nil},
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), insertsRows, nil},
	// An upsert can change a key as well as insert one; literals are empty in readMigration.
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)[^;]*?\bon\s+conflict\b[^;]*?\bdo\s+update\b`), updatesRows, nil},
	{regexp.MustCompile(`(?is)\block\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, nil},
	// A foreign key takes SHARE ROW EXCLUSIVE on the table it references, which holds that
	// table's writes for as long as the migration runs.
	{regexp.MustCompile(`(?is)\breferences\s+(?:only\s+)?([\w."]+)`), 0, nil},
}

// touchedIndexPatterns name the index a drop index drops or an alter index alters, whose table
// firstLockNames first-locks. DROP INDEX locks the index's table ACCESS
// EXCLUSIVE, and DROP INDEX CONCURRENTLY locks it SHARE UPDATE EXCLUSIVE. ALTER INDEX locks the
// index alone, in a mode that depends on its form: SHARE UPDATE EXCLUSIVE for a RENAME or a SET
// (fillfactor = …), and ACCESS EXCLUSIVE for a SET (fastupdate = …) on a GIN index, which conflicts
// with the ROW EXCLUSIVE a vacuum holds on each index of its table for the whole run.
var touchedIndexPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)\bdrop\s+index\s+(?:concurrently\s+)?(?:if\s+exists\s+)?([\w."]+)`),
	regexp.MustCompile(`(?is)\balter\s+index\s+(?:if\s+exists\s+)?([\w."]+)`),
}

// TouchedTables names, sorted and once each, the tables a migration's statements lock above
// ACCESS SHARE: the targets of alter table, create index … on, drop table, truncate, create
// trigger … on, drop trigger … on, update (with or without an alias), delete from, insert into
// and lock table, and the table a foreign key references. A table a statement only reads (insert
// … select from, create view … as) is left out: its ACCESS SHARE waits only behind an ACCESS
// EXCLUSIVE holder. It reads the statements the migration runs (readMigration): not its
// comments, its string literals or the body of a function it defines, and a DO block's body as
// statements; it lowercases and strips a public. qualifier and quotes. The forms are the ones
// the repository's migrations use. It is not the runner's first lock, which FirstLockTables
// answers from the same touches; firstLockNames says what the first lock leaves out and adds.
func TouchedTables(sql string) []string {
	var names []string
	for _, touch := range matchedTouches(readMigration(sql).code) {
		names = append(names, touch.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// touch is one table a statement of a migration names, with what the statement does to its rows.
type touch struct {
	name   string
	writes rowWrite
	offset int
}

func matchedTouches(code string) []touch {
	var out []touch
	for _, form := range touchedTablePatterns {
		for _, match := range matchedNamesAt(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: match.name, writes: form.writes, offset: match.offset})
		}
	}
	return out
}

// indexMatches names the indexes a migration's code drops or alters.
func indexMatches(code string) []string {
	var out []string
	for _, pattern := range touchedIndexPatterns {
		for _, match := range matchedNamesAt(code, pattern, nil) {
			out = append(out, match.name)
		}
	}
	return out
}

type matchedName struct {
	name   string
	offset int
}

// matchedNamesAt names the tables pattern's first group names in code and their match offsets,
// passing over a match whose first name, trimmed and lower-cased with its quotes kept, is in skipFirst.
func matchedNamesAt(code string, pattern *regexp.Regexp, skipFirst []string) []matchedName {
	var names []matchedName
	for _, match := range pattern.FindAllStringSubmatchIndex(code, -1) {
		raws := strings.Split(code[match[2]:match[3]], ",")
		if len(skipFirst) != 0 && slices.Contains(skipFirst, strings.ToLower(strings.TrimSpace(raws[0]))) {
			continue
		}
		for _, raw := range raws {
			name := strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"`))
			name = strings.TrimPrefix(name, "public.")
			if name != "" {
				names = append(names, matchedName{name: name, offset: match[0]})
			}
		}
	}
	return names
}

// Querier reads the catalog and a version table through a runner's transaction, connection or pool.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// indexTable names the table of the index named index, as its regclass prints it under q's
// search_path with a public. qualifier stripped, or "" where the database holds no index of that
// name: the migration that creates it names its table. firstLockNames resolves indexes through it.
func indexTable(ctx context.Context, q Querier, index string) (string, error) {
	var table string
	err := q.QueryRow(ctx, "select indrelid::regclass::text from pg_index where indexrelid = to_regclass($1)", index).Scan(&table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve index %s: %w", index, err)
	}
	return strings.TrimPrefix(table, "public."), nil
}

// dropsTables reports whether a touch of matches drops its table, which drops the table's own
// foreign keys too and locks each table they reference ACCESS EXCLUSIVE (firstLockNames).
func dropsTables(matches []touch) bool {
	return slices.ContainsFunc(matches, func(match touch) bool { return match.writes == dropsTable })
}

// foreignKey is one foreign key of the database: the table that holds it, the table it
// references, and its delete and update actions (pg_constraint.confdeltype and confupdtype).
// Column lists retain catalog identity for the typed lock reader; empty or missing names are
// unknown, including keys found only in pending SQL. CensusTables does not narrow its inventory.
type foreignKey struct {
	from, to, onDelete, onUpdate string
	fromColumns, toColumns       []string
}

func foreignKeys(ctx context.Context, q Querier) ([]foreignKey, error) {
	return readForeignKeyCatalog(ctx, q, false)
}

// foreignKeysWithColumns retains key-column identity only for the typed relation walk.
func foreignKeysWithColumns(ctx context.Context, q Querier) ([]foreignKey, error) {
	return readForeignKeyCatalog(ctx, q, true)
}

func readForeignKeyCatalog(ctx context.Context, q Querier, withColumns bool) ([]foreignKey, error) {
	const selectKey = `select conrelid::regclass::text, confrelid::regclass::text, confdeltype::text, confupdtype::text`
	const fromKeys = ` from pg_constraint c where contype = 'f' order by 1, 2, conname`
	query := selectKey + fromKeys
	if withColumns {
		// pg_catalog.unnest: a visible user overload such as public.unnest(int[]) would make an
		// unqualified call over the smallint key arrays ambiguous.
		query = selectKey + `,
			array(select coalesce(a.attname::text, '') from pg_catalog.unnest(c.conkey) with ordinality k(attnum, ord)
				left join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum and not a.attisdropped order by k.ord),
			array(select coalesce(a.attname::text, '') from pg_catalog.unnest(c.confkey) with ordinality k(attnum, ord)
				left join pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum and not a.attisdropped order by k.ord)` + fromKeys
	}
	rows, err := q.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var key foreignKey
		var err error
		if withColumns {
			err = row.Scan(&key.from, &key.to, &key.onDelete, &key.onUpdate, &key.fromColumns, &key.toColumns)
		} else {
			err = row.Scan(&key.from, &key.to, &key.onDelete, &key.onUpdate)
		}
		key.from, key.to = strings.TrimPrefix(key.from, "public."), strings.TrimPrefix(key.to, "public.")
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

// TouchedTable is one table in the conservative relation inventory.
type TouchedTable struct {
	Name string
	// Through names the table whose foreign key reaches this one, empty for a direct touch.
	Through string
	// Conditional says only statements inside a DO block's body name the table, directly or
	// through an index. The inventory includes it even when a branch may skip the statement.
	Conditional bool
}

// CensusTables conservatively inventories the tables a migration locks above ACCESS SHARE,
// sorted by name: its direct touches, the tables of indexes it drops or alters, and tables
// reached through foreign keys from inserted, updated, deleted, truncated or dropped rows.
// It reads the catalog as it stands before this migration; it does not execute a pre-deploy gate.
func CensusTables(ctx context.Context, q Querier, sql string) ([]TouchedTable, error) {
	text := readMigration(sql)
	matches := matchedTouches(text.code)
	var keys []foreignKey
	if slices.ContainsFunc(matches, func(match touch) bool { return match.writes != 0 }) {
		var err error
		keys, err = foreignKeys(ctx, q)
		if err != nil {
			return nil, err
		}
	}
	return censusTables(ctx, q, text, matches, keys)
}

// censusTables follows keys, the foreign keys held when the migration applies, from its touches.
func censusTables(ctx context.Context, q Querier, text migrationText, matches []touch, keys []foreignKey) ([]TouchedTable, error) {
	writes := map[string]rowWrite{}
	unconditional := map[string]bool{}
	for _, touch := range matches {
		writes[touch.name] |= touch.writes
		if !text.conditionalAt(touch.offset) {
			unconditional[touch.name] = true
		}
	}
	for _, pattern := range touchedIndexPatterns {
		for _, index := range matchedNamesAt(text.code, pattern, nil) {
			table, err := indexTable(ctx, q, index.name)
			if err != nil {
				return nil, err
			}
			if table == "" {
				continue
			}
			if _, named := writes[table]; !named {
				writes[table] = 0
			}
			if !text.conditionalAt(index.offset) {
				unconditional[table] = true
			}
		}
	}
	tables := make([]TouchedTable, 0, len(writes))
	for name := range writes {
		tables = append(tables, TouchedTable{Name: name, Conditional: !unconditional[name]})
	}
	for name, through := range reachedByForeignKeys(writes, keys) {
		if _, named := writes[name]; !named {
			tables = append(tables, TouchedTable{Name: name, Through: through})
		}
	}
	slices.SortFunc(tables, func(a, b TouchedTable) int { return strings.Compare(a.Name, b.Name) })
	return tables, nil
}

// reachedByForeignKeys names each table a foreign key reaches from the rows writes describes,
// with the table it is reached from. Deletes follow cascades; truncates follow every reference.
func reachedByForeignKeys(writes map[string]rowWrite, keys []foreignKey) map[string]string {
	reached := map[string]string{}
	reach := func(table, from string) {
		if _, ok := reached[table]; !ok {
			reached[table] = from
		}
	}
	type removal struct {
		table     string
		truncates bool
	}
	var removals []removal
	for _, table := range slices.Sorted(maps.Keys(writes)) {
		w := writes[table]
		for _, key := range keys {
			if w&(insertsRows|updatesRows|dropsTable) != 0 && key.from == table {
				reach(key.to, table)
			}
			if w&updatesRows != 0 && key.to == table {
				reach(key.from, table)
			}
		}
		if w&deletesRows != 0 {
			removals = append(removals, removal{table: table})
		}
		if w&truncatesRows != 0 {
			removals = append(removals, removal{table: table, truncates: true})
		}
	}
	done := map[removal]bool{}
	for len(removals) > 0 {
		r := removals[0]
		removals = removals[1:]
		if done[r] {
			continue
		}
		done[r] = true
		for _, key := range keys {
			if key.to != r.table {
				continue
			}
			reach(key.from, r.table)
			if r.truncates || key.onDelete == "c" {
				removals = append(removals, removal{table: key.from, truncates: r.truncates})
			}
		}
	}
	return reached
}

// migrationText is a migration's SQL as the conservative relation reader reads it.
type migrationText struct {
	// code is the text of statements it runs, a DO block's body among them.
	code string
	// conditional holds each range of code supplied by a DO block's body.
	conditional []conditionalSpan
}

type conditionalSpan struct{ start, end int }

func (m migrationText) conditionalAt(offset int) bool {
	for _, span := range m.conditional {
		if offset >= span.start && offset < span.end {
			return true
		}
	}
	return false
}

// readMigration reads the statements a migration runs, a DO block's body among them, with each
// comment a space and each literal empty, and records the DO bodies' ranges.
func readMigration(sql string) migrationText {
	var code strings.Builder
	var conditional []conditionalSpan
	statement := "" // the first word of the statement being read
	scanSQL(sql, func(token sqlToken) error {
		text := sql[token.start:token.end]
		switch {
		case token.kind == sqlComment, token.kind == sqlSpace:
			code.WriteByte(' ')
		case token.kind == sqlString, token.kind == sqlUnicodeEscape && text[2] == '\'':
			code.WriteString("''")
		case token.kind == sqlDollarString && statement == "do":
			open := strings.IndexByte(text[1:], '$') + 2
			body := readMigration(strings.TrimSuffix(text[open:], text[:open]))
			code.WriteByte(' ')
			bodyStart := code.Len()
			code.WriteString(body.code)
			conditional = append(conditional, conditionalSpan{start: bodyStart, end: code.Len()})
			code.WriteByte(' ')
		case token.kind == sqlDollarString:
			code.WriteString("''")
		default:
			switch {
			case token.kind == sqlWord && statement == "":
				statement = strings.ToLower(text)
			case text == ";":
				statement = ""
			}
			code.WriteString(text)
		}
		return nil
	})
	return migrationText{code: code.String(), conditional: conditional}
}

// FirstLockTable is one existing table a transactional migration's first lock acquires
// SHARE UPDATE EXCLUSIVE on before the migration's own statements run (FirstLockTables): its
// catalog OID, and its schema-qualified identifier for LOCK TABLE.
type FirstLockTable struct {
	OID       uint32
	Qualified string
}

// firstLockNames names, sorted and once each, the tables whose autovacuum can hold up a
// migration's statements, given code, the text of the statements it runs (readMigration), matches,
// their touches (matchedTouches), and keys, the foreign keys the database holds by the time it
// applies. Those are the tables its statements lock in a mode that conflicts with an autovacuum's
// SHARE UPDATE EXCLUSIVE, and the tables of the indexes it drops or alters:
//
//   - every touch (touchedTablePatterns) but an insert, an update or a delete. Those three take
//     ROW EXCLUSIVE, which an autovacuum never blocks, so a table the migration only writes rows
//     of needs no first lock, and taking one would only hold up a concurrent ANALYZE or index
//     build of it;
//   - the table of each index the migration drops or alters (touchedIndexPatterns), resolved
//     through indexTable; an index the database does not hold is skipped.
//     DROP INDEX locks that table ACCESS EXCLUSIVE. ALTER INDEX locks the index alone, and a
//     SET (fastupdate = …) locks it ACCESS EXCLUSIVE, which waits for the ROW EXCLUSIVE a vacuum
//     of the table holds on the index; the first lock on the table keeps every autovacuum off its
//     indexes. It is taken for every form of ALTER INDEX: on one no vacuum blocks, it costs what
//     any first lock costs (FirstLockTimeout): an ANALYZE or a DDL of the table waits for it;
//   - each table that a foreign key of a table the migration drops references, which DROP TABLE
//     locks ACCESS EXCLUSIVE as it drops the key.
//
// A table a foreign key reaches from rows the migration writes is locked ROW SHARE or ROW
// EXCLUSIVE, which an autovacuum never blocks, so it adds none. Nor does a table whose foreign key
// references a table that a truncate … cascade empties or a drop table … cascade drops, though
// Postgres locks it ACCESS EXCLUSIVE. It leaves matches as it found them.
func firstLockNames(ctx context.Context, q Querier, code string, matches []touch, keys []foreignKey) ([]string, error) {
	var names []string
	dropped := map[string]bool{}
	for _, touch := range matches {
		if touch.writes&writesRows == 0 {
			names = append(names, touch.name)
		}
		if touch.writes == dropsTable {
			dropped[touch.name] = true
		}
	}
	for _, index := range indexMatches(code) {
		table, err := indexTable(ctx, q, index)
		if err != nil {
			return nil, err
		}
		if table != "" {
			names = append(names, table)
		}
	}
	for _, key := range keys {
		if dropped[key.from] {
			names = append(names, key.to)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// FirstLockTables returns, in firstLockNames' sorted order, every existing ordinary or partitioned
// table (pg_class.relkind in ('r', 'p')) that Locking.Exec takes SHARE UPDATE EXCLUSIVE on before
// the transactional migration whose text is sql runs its own statements, read through q, under
// q's search_path, on the database as it stands before the migration applies. It reads the
// statements the migration runs (readMigration) and their touches (matchedTouches), reads the
// catalog's foreign keys only for a migration that drops a table, whose keys' tables
// firstLockNames adds, and resolves firstLockNames' names with one catalog read for the tables and
// one for each index the migration drops or alters.
// A name is skipped where it resolves to no ordinary or partitioned table (a table the migration
// itself creates, or a view), and where q's role holds none of UPDATE, DELETE or TRUNCATE on it,
// which LOCK TABLE asks for that mode: such a table, which a runner that owns its tables never
// meets, gets no first lock and waits under the statements' bound. Two names of one table give
// it once, at the first.
// It is the one reading of the first lock: takeFirstLocks locks what it answers on the migration's
// own transaction, and pgmigratetest.CheckFirstLocksAgainstLocks holds what it answers to the
// locks each migration of a store's set takes.
func FirstLockTables(ctx context.Context, q Querier, sql string) ([]FirstLockTable, error) {
	code := readMigration(sql).code
	matches := matchedTouches(code)
	var keys []foreignKey
	if dropsTables(matches) {
		var err error
		if keys, err = foreignKeys(ctx, q); err != nil {
			return nil, err
		}
	}
	names, err := firstLockNames(ctx, q, code, matches, keys)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select c.oid, n.nspname, c.relname
		from pg_catalog.unnest($1::text[]) with ordinality as t(name, ord)
			join pg_class c on c.oid = to_regclass(t.name)
			join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and has_table_privilege(c.oid, 'UPDATE, DELETE, TRUNCATE')
		order by t.ord`, names)
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	tables := make([]FirstLockTable, 0, len(names))
	seen := make(map[uint32]bool, len(names))
	var oid uint32
	var schema, relname string
	_, err = pgx.ForEachRow(rows, []any{&oid, &schema, &relname}, func() error {
		if !seen[oid] {
			seen[oid] = true
			tables = append(tables, FirstLockTable{OID: oid, Qualified: pgx.Identifier{schema, relname}.Sanitize()})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	return tables, nil
}
