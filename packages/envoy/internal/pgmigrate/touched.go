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

// rowWrite is what a statement form does to the rows of the table it names, as firstLockNames
// reads it: 0 for a form that locks the table itself, writesRows for an insert, an update or a
// delete, which take ROW EXCLUSIVE alone, and dropsTable for a drop table, whose foreign keys'
// referenced tables the first lock takes too.
type rowWrite int

const (
	writesRows rowWrite = iota + 1
	dropsTable
)

// touchedTablePatterns are the forms other than ALTER TABLE that lock a table above ACCESS SHARE,
// with what each does to that table's rows.
var touchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    rowWrite
	skipFirst []string
}{
	{regexp.MustCompile(`(?is)\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?[\w."]+\s+)?on\s+(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), dropsTable, nil},
	// A first name of on or or marks a truncate event in CREATE TRIGGER rather than a
	// TRUNCATE statement. The trigger form finds its table. Quoted "on" and "or" are table names,
	// so this check runs before stripping quotes.
	{regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, []string{"on", "or"}},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+[\w."]+.*?\bon\s+([\w."]+)`), 0, nil},
	// drop trigger names its table where create trigger does, and both are counted as touches:
	// drop trigger takes ACCESS EXCLUSIVE on that table, create trigger SHARE ROW EXCLUSIVE.
	{regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`), 0, nil},
	// The table may carry an alias (update comments c set …), as 0043 and 0044 write it.
	{regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?([\w."]+)(?:\s+(?:as\s+)?[\w"]+)?\s+set\b`), writesRows, nil},
	{regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?([\w."]+)`), writesRows, nil},
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), writesRows, nil},
	{regexp.MustCompile(`(?is)\block\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, nil},
	// A foreign key takes SHARE ROW EXCLUSIVE on the table it references, which holds that
	// table's writes for as long as the migration runs.
	{regexp.MustCompile(`(?is)\breferences\s+(?:only\s+)?([\w."]+)`), 0, nil},
}

// alterTableTouch reads one ALTER TABLE head. Only a standalone ENABLE ROW LEVEL SECURITY can
// opt out of recursion: other actions, such as DETACH PARTITION and VALIDATE CONSTRAINT, can
// reach children despite ONLY.
func alterTableTouch(sql string, tokens []sqlToken) touch {
	r := headReader{sql: sql, tokens: tokens}
	if !r.keyword("alter") || !r.keyword("table") {
		return touch{}
	}
	if r.keyword("if") && !r.keyword("exists") {
		r.at--
	}
	only := r.keyword("only")
	parenthesized := only && r.punctuation("(")
	name := readLockName(&r)
	if name == "" || parenthesized && !r.punctuation(")") {
		return touch{}
	}
	enable := only && r.keyword("enable") && r.keyword("row") &&
		r.keyword("level") && r.keyword("security") && r.at == len(tokens)
	return touch{name: name, only: enable}
}

var plainLockNamePart = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)

// readLockName reads a dotted relation or index name, keeping the quotes PostgreSQL needs to
// resolve it. It drops a public qualifier and folds only unquoted parts.
func readLockName(r *headReader) string {
	var name strings.Builder
	first := true
	for r.at < len(r.tokens) {
		token := r.tokens[r.at]
		text := r.sql[token.start:token.end]
		switch token.kind {
		case sqlWord:
			text = downcaseIdentifier(text)
		case sqlQuotedIdentifier:
			// A regular expression can capture only part of a quoted name. Do not pass
			// such a capture to to_regclass or resolve it as a different, unquoted name.
			if token.identifier == "" || len(text) != len(token.identifier)+strings.Count(token.identifier, `"`)+2 {
				return ""
			}
			if plainLockNamePart.MatchString(token.identifier) {
				text = token.identifier
			}
		default:
			return ""
		}
		r.at++
		if !r.punctuation(".") {
			if name.Len() == 0 {
				return text
			}
			name.WriteString(text)
			return name.String()
		}
		if !first || text != "public" {
			name.WriteString(text)
			name.WriteByte('.')
		}
		first = false
	}
	return ""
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
// statements. Simple names are normalized without a public. qualifier or unnecessary quotes;
// quoted names keep the case and punctuation PostgreSQL needs to resolve them. It reads the
// forms the repository's migrations use. It is not the runner's first lock, which FirstLockTables
// answers from the same touches; firstLockNames says what the first lock leaves out and adds.
func TouchedTables(sql string) []string {
	_, matches := matchedTouches(sql)
	var names []string
	for _, touch := range matches {
		names = append(names, touch.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// touch is one table a statement names, whether it changes rows and whether it needs only a
// parent first lock.
type touch struct {
	name   string
	writes rowWrite
	only   bool
}

func matchedTouches(sql string) (string, []touch) {
	var scrubbed strings.Builder
	out := readMigration(sql, &scrubbed, nil, false)
	code := scrubbed.String()
	for _, form := range touchedTablePatterns {
		for _, name := range matchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: name, writes: form.writes})
		}
	}
	return code, out
}

// indexMatches names the indexes a migration's code drops or alters.
func indexMatches(code string) []string {
	var out []string
	for _, pattern := range touchedIndexPatterns {
		out = append(out, matchedNames(code, pattern, nil)...)
	}
	return out
}

// matchedNames names the tables pattern's first group names in code, passing over a match whose
// first name, trimmed and lower-cased with its quotes kept, is one of skipFirst.
func matchedNames(code string, pattern *regexp.Regexp, skipFirst []string) []string {
	var names []string
	for _, match := range pattern.FindAllStringSubmatch(code, -1) {
		raws := strings.Split(match[1], ",")
		if len(skipFirst) != 0 && slices.Contains(skipFirst, strings.ToLower(strings.TrimSpace(raws[0]))) {
			continue
		}
		for _, raw := range raws {
			name := normalizeMatchedName(strings.TrimSpace(raw))
			if name != "" {
				names = append(names, name)
			}
		}
	}
	return names
}

// normalizeMatchedName keeps the usual unquoted captures on the fast path. Quoted captures use
// the same identifier rules as ALTER TABLE so a recursive touch can resolve to the same relation.
func normalizeMatchedName(raw string) string {
	if !strings.ContainsRune(raw, '"') {
		return strings.TrimPrefix(downcaseIdentifier(raw), "public.")
	}
	var tokens []sqlToken
	scanSQL(raw, func(token sqlToken) error {
		tokens = append(tokens, token)
		return nil
	})
	r := headReader{sql: raw, tokens: tokens}
	name := readLockName(&r)
	if r.at != len(tokens) {
		return ""
	}
	return name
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

// foreignKey is one foreign key of the database: the table that holds it and the table it
// references.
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

// readMigration appends ALTER TABLE touches from the original tokens and writes the text read by
// the other matchers: comments become spaces, literals become empty, and DO bodies are read.
func readMigration(sql string, code *strings.Builder, out []touch, inBody bool) []touch {
	statement := "" // the first word of the statement being read
	var alter []sqlToken
	finishAlter := func() {
		if table := alterTableTouch(sql, alter); table.name != "" {
			out = append(out, table)
		}
		alter = alter[:0]
	}
	scanSQL(sql, func(token sqlToken) error {
		text := sql[token.start:token.end]
		switch {
		case token.kind == sqlSpace || token.kind == sqlComment:
		case token.kind == sqlOther && text == ";":
			finishAlter()
		default:
			// Top-level ALTER starts a statement. In a DO body it can follow PL/pgSQL
			// control words such as BEGIN or THEN; only an ALTER TABLE token pair counts.
			if inBody && len(alter) == 1 && !(token.kind == sqlWord && strings.EqualFold(text, "table")) {
				alter = alter[:0]
			}
			if len(alter) != 0 || (inBody || statement == "") && token.kind == sqlWord && strings.EqualFold(text, "alter") {
				alter = append(alter, token)
			}
		}
		switch {
		case token.kind == sqlComment, token.kind == sqlSpace:
			code.WriteByte(' ')
		case token.kind == sqlString, token.kind == sqlUnicodeEscape && text[2] == '\'':
			code.WriteString("''")
		case token.kind == sqlDollarString && statement == "do":
			open := strings.IndexByte(text[1:], '$') + 2
			body := strings.TrimSuffix(text[open:], text[:open])
			code.WriteByte(' ')
			out = readMigration(body, code, out, true)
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
	finishAlter()
	return out
}

// FirstLockTable is one existing table a transactional migration's first lock acquires
// SHARE UPDATE EXCLUSIVE on before the migration's own statements run (FirstLockTables): its
// catalog OID, its schema-qualified identifier and whether LOCK TABLE must use ONLY.
type FirstLockTable struct {
	OID       uint32
	Qualified string
	Only      bool
}

// firstLockNames maps each table whose autovacuum can hold up a migration to whether the first
// lock can skip its descendants. That requires every lock-bearing touch of the table to be a
// standalone ALTER TABLE ONLY … ENABLE ROW LEVEL SECURITY. It reads the table touches and the
// foreign keys present before the migration. The names are the tables the statements lock in
// a mode that conflicts with an autovacuum's SHARE UPDATE EXCLUSIVE:
//
//   - every table touch but an insert, an update or a delete. Those three take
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
func firstLockNames(ctx context.Context, q Querier, code string, matches []touch, keys []foreignKey) (map[string]bool, error) {
	names := map[string]bool{}
	record := func(name string, only bool) {
		prior, exists := names[name]
		names[name] = only && (!exists || prior)
	}
	dropped := map[string]bool{}
	for _, touch := range matches {
		if touch.writes != writesRows {
			record(touch.name, touch.only)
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
			record(table, false)
		}
	}
	for _, key := range keys {
		if dropped[key.from] {
			record(key.to, false)
		}
	}
	return names, nil
}

// FirstLockTables returns the existing ordinary or partitioned relations (pg_class.relkind in
// ('r', 'p')) that Locking.Exec first-locks, sorted lexically by the matched names. It resolves
// the names with one catalog read under q's search_path, before the migration applies. It
// reads the catalog's foreign keys only if the migration drops a table, and looks up each
// dropped or altered index's table (firstLockNames).
// A name is skipped where it resolves to no ordinary or partitioned table (a table the migration
// itself creates, or a view), and where q's role holds none of UPDATE, DELETE or TRUNCATE on it,
// which LOCK TABLE asks for that mode: such a table, which a runner that owns its tables never
// meets, gets no first lock and waits under the statements' bound. If two names resolve to
// the same table, the first name in sorted order fixes its position, and either name can require
// recursion.
// It is the one reading of the first lock: takeFirstLocks locks what it answers on the migration's
// own transaction, and pgmigratetest.CheckFirstLocksAgainstLocks holds what it answers to the
// locks each migration of a store's set takes.
func FirstLockTables(ctx context.Context, q Querier, sql string) ([]FirstLockTable, error) {
	code, matches := matchedTouches(sql)
	var keys []foreignKey
	if dropsTables(matches) {
		var err error
		if keys, err = foreignKeys(ctx, q); err != nil {
			return nil, err
		}
	}
	onlyByName, err := firstLockNames(ctx, q, code, matches, keys)
	if err != nil {
		return nil, err
	}
	if len(onlyByName) == 0 {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(onlyByName))
	rows, err := q.Query(ctx, `
		select c.oid, n.nspname, c.relname, t.name
		from unnest($1::text[]) with ordinality as t(name, ord)
			join pg_class c on c.oid = to_regclass(t.name)
			join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and has_table_privilege(c.oid, 'UPDATE, DELETE, TRUNCATE')
		order by t.ord`, names)
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	tables := make([]FirstLockTable, 0, len(names))
	seen := make(map[uint32]int, len(names))
	var oid uint32
	var schema, relname, name string
	_, err = pgx.ForEachRow(rows, []any{&oid, &schema, &relname, &name}, func() error {
		only := onlyByName[name]
		if i, ok := seen[oid]; ok {
			tables[i].Only = tables[i].Only && only
		} else {
			seen[oid] = len(tables)
			tables = append(tables, FirstLockTable{OID: oid, Qualified: pgx.Identifier{schema, relname}.Sanitize(), Only: only})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	return tables, nil
}
