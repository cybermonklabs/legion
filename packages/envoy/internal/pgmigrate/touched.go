package pgmigrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// rowWrite is what a statement does to the rows of the table it names, which decides the tables
// a foreign key reaches from it (CensusTables). A statement that writes no row (DDL, lock table, a
// foreign key's references) is 0, but for drop table (dropsTable), which removes the table's own
// foreign keys and so locks each table they reference.
type rowWrite int

const (
	insertsRows rowWrite = 1 << iota
	updatesRows
	deletesRows
	truncatesRows
	dropsTable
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
	// An upsert's do update can change any column of the row it meets, its key among them. A
	// statement holds no ; outside a literal, and readMigration empties every literal.
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)[^;]*?\bon\s+conflict\b[^;]*?\bdo\s+update\b`), updatesRows, nil},
	{regexp.MustCompile(`(?is)\block\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, nil},
	// A foreign key takes SHARE ROW EXCLUSIVE on the table it references, which holds that
	// table's writes for as long as the migration runs.
	{referencesPattern, 0, nil},
}

var referencesPattern = regexp.MustCompile(`(?is)\breferences\s+(?:only\s+)?([\w."]+)`)

// touchedIndexPatterns name the index a drop index drops or an alter index alters, whose table
// censusTables reads and firstLockNames first-locks. DROP INDEX locks the index's table ACCESS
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
// the repository's migrations use. What it reads from the text alone is part of the census's
// reading, CensusTables, which every store's tests hold to what each of its migrations really
// locks (pgmigratetest.CheckTouchedTablesAgainstLocks), so a migration written in a form this
// does not know (reindex, cluster, create policy … on, merge into) fails there and needs a
// pattern here.
func TouchedTables(sql string) []string {
	return touchedNames(readMigration(sql).code)
}

// touchedNames names, sorted and once each, the tables a migration's code names (touches).
func touchedNames(code string) []string {
	return sortedNames(touches(code))
}

// sortedNames names, sorted and once each, the tables of matches.
func sortedNames(matches []touch) []string {
	var names []string
	for _, touch := range matches {
		names = append(names, touch.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// touchedIndexes names the indexes a migration's code drops or alters.
func touchedIndexes(code string) []string {
	var names []string
	for _, match := range indexMatches(code) {
		names = append(names, match.name)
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

func touches(code string) []touch {
	return matchedTouches(code)
}

func matchedTouches(code string) []touch {
	var out []touch
	for _, form := range touchedTablePatterns {
		for _, match := range matchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: match.name, writes: form.writes, offset: match.offset})
		}
	}
	return out
}

type matchedName struct {
	name   string
	offset int
}

func namesMatching(code string, pattern *regexp.Regexp) []string {
	var names []string
	for _, match := range matchedNames(code, pattern, nil) {
		names = append(names, match.name)
	}
	return names
}

func indexMatches(code string) []matchedName {
	var out []matchedName
	for _, pattern := range touchedIndexPatterns {
		out = append(out, matchedNames(code, pattern, nil)...)
	}
	return out
}

// matchedNames names the tables pattern's first group names in code, passing over a match whose
// first name, trimmed and lower-cased with its quotes kept, is one of skipFirst.
func matchedNames(code string, pattern *regexp.Regexp, skipFirst []string) []matchedName {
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

// Querier is what the package reads the catalog and a version table through: the census's
// transaction (pgx.Tx), the connection the lock audit applies a set on (*pgx.Conn), a runner's
// transaction or connection (ReadRecorded, VersionTableColumns), and a pool.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// TouchedTable is one table of the census's reading of a migration (CensusTables).
type TouchedTable struct {
	Name string
	// Through is the table a foreign key reaches this one from, when no statement of the migration
	// names it; empty for a table one names.
	Through string
	// Conditional says only statements inside a DO block's body name the table, directly or
	// through an index: the block can branch on what the database holds, so whether the migration
	// locks the table can depend on its rows. The census reads it all the same.
	Conditional bool
	// catalogName is the name the table had before any pending migration ran, when one
	// renamed it. The census reports Name, the name the migration uses.
	catalogName string
}

// CensusTables is the census's one reading of the tables a migration locks above ACCESS SHARE,
// sorted by name: Census checks each, and pgmigratetest.CheckTouchedTablesAgainstLocks holds the
// reading to the locks each migration of a set takes. It reads, through q's catalog:
//
//   - every table TouchedTables names;
//   - the table of each index the migration drops or alters (an index the database does not have
//     yet is skipped: the pending migration that creates it names its table);
//   - every table a foreign key reaches from rows the migration writes, which a statement locks
//     only when it writes a row, or from a table it drops, whose own foreign keys go with it and
//     lock the table each references (ACCESS EXCLUSIVE). A row inserted or updated is checked
//     against the table its foreign key references (ROW SHARE). A row deleted, or one whose key an
//     update changes, is checked against every table that references it (ROW SHARE) or acted on
//     there by the key's on delete or on update (ROW EXCLUSIVE); a cascaded delete goes on from
//     that table, as truncate … cascade goes on from every table it reaches, while a set null or a
//     cascaded update stops at the table it writes. An insert's on conflict do update is read as an
//     update too.
//
// The foreign keys followed are the ones the catalog holds, read when the census is taken; Census
// adds the ones earlier pending migrations add (addedForeignKeys), which the lock audit, applying
// each migration before it reads the next, finds in the catalog.
func CensusTables(ctx context.Context, q Querier, sql string) ([]TouchedTable, error) {
	text := readMigration(sql)
	matches := matchedTouches(text.code)
	var keys []foreignKey
	if writesRows(matches) {
		var err error
		keys, err = foreignKeys(ctx, q)
		if err != nil {
			return nil, err
		}
	}
	return censusTables(ctx, q, text, matches, keys)
}

// censusTables is CensusTables over a migration as the census reads it, following keys, the
// foreign keys the database holds by the time the migration applies.
func censusTables(ctx context.Context, q Querier, text migrationText, matches []touch, keys []foreignKey) ([]TouchedTable, error) {
	writes := map[string]rowWrite{}
	unconditional := map[string]bool{}
	for _, touch := range matches {
		writes[touch.name] |= touch.writes
		if !text.conditionalAt(touch.offset) {
			unconditional[touch.name] = true
		}
	}
	for _, index := range indexMatches(text.code) {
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

// censusTablesWithRenames reads the tables at one point in the pending migrations, before or
// after a rename. Only the catalog lookup uses the old name; the report uses the written name.
func censusTablesWithRenames(ctx context.Context, q Querier, text migrationText, matches []touch, keys []foreignKey, renames pendingTableRenames) ([]TouchedTable, error) {
	tables, err := censusTables(ctx, q, text, matches, keys)
	for i := range tables {
		tables[i].catalogName = renames[tables[i].Name]
	}
	return tables, err
}

// mergeCensusTouches combines the tables read before and after a rename. A direct touch wins over
// one through a foreign key; two equal written names that resolve to different tables stay apart.
func mergeCensusTouches(before, after []TouchedTable) []TouchedTable {
	tables := append(before, after...)
	compare := func(a, b TouchedTable) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.catalogName, b.catalogName))
	}
	slices.SortStableFunc(tables, compare)
	merged := tables[:0]
	for _, table := range tables {
		if len(merged) != 0 && compare(merged[len(merged)-1], table) == 0 {
			last := &merged[len(merged)-1]
			switch {
			case last.Through != "" && table.Through == "":
				*last = table
			case last.Through == "" && table.Through == "":
				last.Conditional = last.Conditional && table.Conditional
			}
			continue
		}
		merged = append(merged, table)
	}
	return merged
}

// indexTable names the table of the index named index, as its regclass prints it under q's
// search_path with a public. qualifier stripped, or "" where the database holds no index of that
// name: the pending migration that creates it names its table. censusTables and firstLockNames
// both resolve an index's table through it.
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

func writesRows(matches []touch) bool {
	for _, match := range matches {
		if match.writes != 0 {
			return true
		}
	}
	return false
}

// dropsTables reports whether a touch of matches drops its table, which drops the table's own
// foreign keys too and locks each table they reference ACCESS EXCLUSIVE (firstLockNames).
func dropsTables(matches []touch) bool {
	return slices.ContainsFunc(matches, func(match touch) bool { return match.writes&dropsTable != 0 })
}

// foreignKey is one foreign key of the database: the table that holds it, the table it
// references, and its on delete action (pg_constraint.confdeltype: c is cascade).
type foreignKey struct {
	from, to, onDelete string
}

func foreignKeys(ctx context.Context, q Querier) ([]foreignKey, error) {
	rows, err := q.Query(ctx, `
		select conrelid::regclass::text, confrelid::regclass::text, confdeltype::text
		from pg_constraint where contype = 'f'
		order by 1, 2, conname`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var key foreignKey
		err := row.Scan(&key.from, &key.to, &key.onDelete)
		key.from, key.to = strings.TrimPrefix(key.from, "public."), strings.TrimPrefix(key.to, "public.")
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

// statementTable is the table a create table or alter table statement is about.
var statementTable = regexp.MustCompile(`(?is)\b(?:create\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?|alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?)([\w."]+)`)

var onDeleteCascade = regexp.MustCompile(`(?is)\bon\s+delete\s+cascade\b`)

// addedForeignKeys reads, from a migration's code, the foreign keys it adds: each references in a
// create table or alter table statement, from that statement's table. The statement is found
// anywhere in the text between two semicolons, as the lock patterns find theirs, so one inside a DO
// block's body counts, behind an if not exists over pg_constraint or not. A statement adding one
// with on delete cascade has every key it adds read as cascading, which reaches more tables, never
// fewer.
func addedForeignKeys(code string) []foreignKey {
	var keys []foreignKey
	for _, segment := range strings.Split(code, ";") {
		start := statementTable.FindStringIndex(segment)
		if start == nil {
			continue
		}
		statement := segment[start[0]:]
		from := namesMatching(statement, statementTable)
		if len(from) == 0 {
			continue
		}
		onDelete := "a"
		if onDeleteCascade.MatchString(statement) {
			onDelete = "c"
		}
		for _, to := range namesMatching(statement, referencesPattern) {
			keys = append(keys, foreignKey{from: from[0], to: to, onDelete: onDelete})
		}
	}
	return keys
}

// reachedByForeignKeys names each table a foreign key reaches from the rows writes says the
// migration writes, with the table it is reached from (CensusTables says which keys reach where).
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

// migrationText is a migration's SQL as the census reads it.
type migrationText struct {
	// code is the text of the statements the migration runs, a DO block's body among them.
	code string
	// conditional holds each range of code that a DO block's body supplied, where a branch can
	// decide whether the migration reaches a statement.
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

// firstLockTable is one existing table a transactional migration's first lock acquires
// SHARE UPDATE EXCLUSIVE on before the migration's own statements run (firstLockTables): its
// catalog OID, and its schema-qualified identifier for LOCK TABLE.
type firstLockTable struct {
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
//   - the table of each index the migration drops or alters (touchedIndexPatterns), resolved as
//     censusTables resolves it (indexTable); an index the database does not hold is skipped.
//     DROP INDEX locks that table ACCESS EXCLUSIVE. ALTER INDEX locks the index alone, and a
//     SET (fastupdate = …) locks it ACCESS EXCLUSIVE, which waits for the ROW EXCLUSIVE a vacuum
//     of the table holds on the index; the first lock on the table keeps every autovacuum off its
//     indexes. It is taken for every form of ALTER INDEX: on one no vacuum blocks, it costs what
//     any first lock costs (FirstLockTimeout): an ANALYZE or a DDL of the table waits for it;
//   - each table that a foreign key of a table the migration drops references, which DROP TABLE
//     locks ACCESS EXCLUSIVE as it drops the key (reachedByForeignKeys, from the dropped tables
//     alone).
//
// A table a foreign key reaches from rows the migration writes is locked ROW SHARE or ROW
// EXCLUSIVE, which an autovacuum never blocks, so it adds none. Nor does a table whose foreign key
// references a table that a truncate … cascade empties or a drop table … cascade drops, though
// Postgres locks it ACCESS EXCLUSIVE. It leaves matches as it found them.
func firstLockNames(ctx context.Context, q Querier, code string, matches []touch, keys []foreignKey) ([]string, error) {
	var names []string
	dropped := map[string]rowWrite{}
	for _, touch := range matches {
		if touch.writes&(insertsRows|updatesRows|deletesRows) == 0 {
			names = append(names, touch.name)
		}
		if touch.writes&dropsTable != 0 {
			dropped[touch.name] = dropsTable
		}
	}
	for _, index := range indexMatches(code) {
		table, err := indexTable(ctx, q, index.name)
		if err != nil {
			return nil, err
		}
		if table != "" {
			names = append(names, table)
		}
	}
	for table := range reachedByForeignKeys(dropped, keys) {
		names = append(names, table)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// tableRename is a rename of a table the census found in its catalog. source resolves before
// the pending migrations apply; name is the new name in the same schema.
type tableRename struct {
	source, schema, name string
	visible              bool
	end                  int // byte offset after the rename statement in its migration
}

// pendingTableRenames resolves a pending migration's name to the name the census can read.
type pendingTableRenames map[string]string

// add records the new name for size and first-lock reads and updates the names in existing keys.
func (renames pendingTableRenames) add(rename tableRename, keys []foreignKey) {
	qualified := rename.schema + "." + rename.name
	renames[qualified] = rename.source
	name := qualified
	if rename.visible {
		name = rename.name
		renames[name] = rename.source
	}
	source := strings.TrimPrefix(rename.source, "public.")
	for i := range keys {
		if keys[i].from == source {
			keys[i].from = name
		}
		if keys[i].to == source {
			keys[i].to = name
		}
	}
}

// firstLockTables returns, in firstLockNames' sorted order, every existing ordinary or partitioned
// table (pg_class.relkind in ('r', 'p')) that Locking.Exec takes SHARE UPDATE EXCLUSIVE on before
// a transactional migration's own statements run, given code, matches and keys as firstLockNames
// takes them, resolved under q's search_path (the reset search_path that Pin and Census both set)
// with one catalog read for the tables and one for each index the migration drops or alters.
// Census resolves names from earlier pending renames first; Exec needs no such record because
// it reads the catalog after those migrations have applied.
// Non-transactional migrations take no first lock, because a concurrent index build cannot run
// inside a transaction that holds one, so they return nil. A name is skipped where it resolves to
// no ordinary or partitioned table (a table the migration itself creates, or a view), and where
// q's role holds none of UPDATE, DELETE or TRUNCATE on it, which LOCK TABLE asks for that mode:
// such a table, which a runner that owns its tables never meets, gets no first lock, so the census
// judges its holders, and the runner waits for it, under the statements' bound. Two names of one
// table give it once, at the first. Both Locking.Exec and Locking.Census call this one function,
// so the runner's first-locked table set and the census's cannot drift.
func firstLockTables(ctx context.Context, q Querier, migration Migration, code string, matches []touch, keys []foreignKey, renames pendingTableRenames) ([]firstLockTable, error) {
	if migration.NonTransactional || nonTransactionalHeader(migration.SQL) {
		return nil, nil
	}
	names, err := firstLockNames(ctx, q, code, matches, keys)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	if len(renames) != 0 {
		for i, name := range names {
			if source := renames[name]; source != "" {
				names[i] = source
			}
		}
	}
	rows, err := q.Query(ctx, `
		select c.oid, n.nspname, c.relname
		from unnest($1::text[]) with ordinality as t(name, ord)
			join pg_class c on c.oid = to_regclass(t.name)
			join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and has_table_privilege(c.oid, 'UPDATE, DELETE, TRUNCATE')
		order by t.ord`, names)
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	tables := make([]firstLockTable, 0, len(names))
	seen := make(map[uint32]bool, len(names))
	var oid uint32
	var schema, relname string
	_, err = pgx.ForEachRow(rows, []any{&oid, &schema, &relname}, func() error {
		if !seen[oid] {
			seen[oid] = true
			tables = append(tables, firstLockTable{OID: oid, Qualified: pgx.Identifier{schema, relname}.Sanitize()})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	return tables, nil
}
