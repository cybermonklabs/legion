package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type rowWrite int

const (
	writesRows rowWrite = iota + 1
	dropsTable
)

var touchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    rowWrite
	skipFirst []string
}{
	{regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?[\w."]+\s+)?on\s+(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), dropsTable, nil},
	{regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, []string{"on", "or"}},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+[\w."]+.*?\bon\s+([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?([\w."]+)(?:\s*\*\s*|\s+)(?:(?:as\s+)?[\w"]+\s+)?set\b`), writesRows, nil},
	{regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?([\w."]+)`), writesRows, nil},
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), writesRows, nil},
	{regexp.MustCompile(`(?is)\block\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, nil},
	{regexp.MustCompile(`(?is)\breferences\s+(?:only\s+)?([\w."]+)`), 0, nil},
}

// rowWritingPatterns are the statement forms that write a table's rows and that
// touchedTablePatterns leaves out: a table created from a query (create table … as, with any of
// its column names, access method, storage parameters, on commit action and tablespace, and
// select … into) is a new table, so its creation locks no table a migration waits on, and no
// migration of the repository runs a merge into or a copy … from. A statement a form matches
// writes rows unless its unless matches it too: the create table … as form takes its statement
// whole, so that noData leaves out one that writes no row.
var rowWritingPatterns = []extraPattern{
	{pattern: regexp.MustCompile(`(?is)\bmerge\s+into\s+(?:only\s+)?([\w."]+)`)},
	{pattern: regexp.MustCompile(`(?is)\bcopy\s+([\w."]+)(?:\s*\([\w\s,"]*\))?\s+from\b`)},
	{pattern: regexp.MustCompile(`(?is)\bcreate\s+(?:(?:global|local)\s+)?(?:(?:temp|temporary|unlogged)\s+)?table\s+(?:if\s+not\s+exists\s+)?([\w."]+)(?:\s*\([\w\s,"]*\))?(?:\s+using\s+[\w"]+)?(?:\s+with\s*\([^;)]*\)|\s+without\s+oids)?(?:\s+on\s+commit\s+(?:drop|delete\s+rows|preserve\s+rows))?(?:\s+tablespace\s+[\w"]+)?\s+as\b[^;]*?(?:;|$)`), unless: noData},
	{pattern: regexp.MustCompile(`(?is)\bselect\b[^;]*?\binto\s+(?:(?:temp|temporary|unlogged)\s+)?(?:table\s+)?([\w."]+)`)},
}

// extraPattern is a statement form that names a table in its first group, but not in a statement
// unless matches.
type extraPattern struct {
	pattern *regexp.Regexp
	unless  *regexp.Regexp
}

var touchedIndexPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)\bdrop\s+index\s+(?:concurrently\s+)?(?:if\s+exists\s+)?([\w."]+)`),
	regexp.MustCompile(`(?is)\balter\s+index\s+(?:if\s+exists\s+)?([\w."]+)`),
}

// TouchedTables names, sorted and once each, the tables a migration's statements lock above
// ACCESS SHARE: the targets of alter table, create index … on, drop table, truncate, create
// trigger … on, drop trigger … on, update (with or without an alias), delete from, insert into
// and lock table, and the table a foreign key references. A table a statement only reads (insert
// … select from, create view … as) is left out: its ACCESS SHARE waits only behind an ACCESS
// EXCLUSIVE holder. It reads the statements the migration runs, as readMigration gives them, and
// lowercases and strips a public. qualifier and quotes. The forms are the ones
// the repository's migrations use. It is not the runner's first lock, which FirstLockTables
// answers from the same touches; firstLockNames says what the first lock leaves out and adds.
func TouchedTables(sql string) []string {
	return tableNames(sql, func(touch) bool { return true }, nil)
}

// RowWrittenTables names, sorted and once each, the tables whose rows a statement of the migration
// writes: the targets of insert into, update and delete from (TouchedTables' writes), and of the
// forms that touchedTablePatterns leaves out (rowWritingPatterns): merge into, copy … from, and a
// table created from a query, by create table … as (but one created with no data) or
// select … into. It reads the statements readMigration gives, as TouchedTables does, so a write
// in dynamic SQL is not named, and in a do block select … into names the variable it fills.
func RowWrittenTables(sql string) []string {
	writes := func(t touch) bool { return t.writes == writesRows }
	return tableNames(sql, writes, rowWritingPatterns)
}

// tableNames names, sorted and once each, the tables of the touches keep keeps among the statements
// sql's migration runs (readMigration), and the tables each of extra's forms names there.
func tableNames(sql string, keep func(touch) bool, extra []extraPattern) []string {
	code := readMigration(sql)
	var names []string
	for _, touch := range matchedTouches(code) {
		if keep(touch) {
			names = append(names, touch.name)
		}
	}
	for _, form := range extra {
		for _, match := range form.pattern.FindAllStringSubmatch(code, -1) {
			if form.unless == nil || !form.unless.MatchString(match[0]) {
				names = append(names, namesIn(match[1])...)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

type touch struct {
	name   string
	writes rowWrite
}

func matchedTouches(code string) []touch {
	var out []touch
	for _, form := range touchedTablePatterns {
		for _, name := range matchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: name, writes: form.writes})
		}
	}
	return out
}

func indexMatches(code string) []string {
	var out []string
	for _, pattern := range touchedIndexPatterns {
		out = append(out, matchedNames(code, pattern, nil)...)
	}
	return out
}

func matchedNames(code string, pattern *regexp.Regexp, skipFirst []string) []string {
	var names []string
	for _, match := range pattern.FindAllStringSubmatch(code, -1) {
		first, _, _ := strings.Cut(match[1], ",")
		if len(skipFirst) != 0 && slices.Contains(skipFirst, strings.ToLower(strings.TrimSpace(first))) {
			continue
		}
		names = append(names, namesIn(match[1])...)
	}
	return names
}

// namesIn names each table of a form's comma-separated list, lower-cased, with its quotes and a
// public. qualifier taken off.
func namesIn(list string) []string {
	var names []string
	for _, raw := range strings.Split(list, ",") {
		name := strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"`))
		name = strings.TrimPrefix(name, "public.")
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// noData is the clause of a table created from a query that leaves it empty: create table … as …
// with no data, read over the form's whole statement.
var noData = regexp.MustCompile(`(?is)\bwith\s+no\s+data\s*;?$`)

// Querier reads the catalog and a version table through a runner's transaction, connection or pool.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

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

func dropsTables(matches []touch) bool {
	return slices.ContainsFunc(matches, func(match touch) bool { return match.writes == dropsTable })
}

type foreignKey struct {
	from, to string
}

func foreignKeys(ctx context.Context, q Querier) ([]foreignKey, error) {
	rows, err := q.Query(ctx, `
		select conrelid::regclass::text, confrelid::regclass::text
		from pg_constraint where contype = 'f'
		order by 1, 2, conname`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var key foreignKey
		err := row.Scan(&key.from, &key.to)
		key.from, key.to = strings.TrimPrefix(key.from, "public."), strings.TrimPrefix(key.to, "public.")
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

// readMigration is the text of the statements a migration runs, with each comment a space and each
// literal empty. The statements of a dollar-quoted DO block's body and of an SQL-standard function
// body (begin atomic … end) are read as the migration's own; a function's body quoted as a literal
// ($$ … $$ or '…') is a literal, so a statement in it names nothing.
func readMigration(sql string) string {
	var code strings.Builder
	statement := ""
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
			code.WriteString(body)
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
	return spacedDot.ReplaceAllString(code.String(), ".")
}

// spacedDot is a qualifier's dot with the space PostgreSQL allows around it (public . events),
// which readMigration takes out so that each form reads the qualified name whole.
var spacedDot = regexp.MustCompile(`\s*\.\s*`)

// FirstLockTable is one existing table a transactional migration's first lock acquires
// SHARE UPDATE EXCLUSIVE on before the migration's own statements run (FirstLockTables): its
// catalog OID, and its schema-qualified identifier for LOCK TABLE.
type FirstLockTable struct {
	OID       uint32
	Qualified string
}

func firstLockNames(ctx context.Context, q Querier, code string, matches []touch, keys []foreignKey) ([]string, error) {
	var names []string
	dropped := map[string]bool{}
	for _, touch := range matches {
		if touch.writes != writesRows {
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
	code := readMigration(sql)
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
		from unnest($1::text[]) with ordinality as t(name, ord)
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
