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

type rowWrite int

const (
	writesRows rowWrite = iota + 1
	dropsTable
)

// relationForm is the loose shape of a relation that readRelation checks: a name, with ONLY and
// parentheses around the name before and after it.
const relationForm = `(?:only\b\s*)?(?:\(\s*[\w."]+\s*\)|[\w."]+)`

var touchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    rowWrite
	skipFirst []string
}{
	{regexp.MustCompile(`(?is)\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?[\w."]+\s+)?on\s+(` + relationForm + `)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), dropsTable, nil},
	{regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?(` + relationForm + `(?:\s*,\s*` + relationForm + `)*)`), 0, []string{"on", "or"}},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+[\w."]+.*?\bon\s+([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bupdate\s+(` + relationForm + `)(?:\s*\*\s*|\s+|\b)(?:(?:as\s+)?[\w"]+\s+)?set\b`), writesRows, nil},
	{regexp.MustCompile(`(?is)\bdelete\s+from\s+(` + relationForm + `)`), writesRows, nil},
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), writesRows, nil},
	{regexp.MustCompile(`(?is)\block\s+(?:table\s+)?(` + relationForm + `(?:\s*,\s*` + relationForm + `)*)`), 0, nil},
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
	{pattern: regexp.MustCompile(`(?is)\bmerge\s+into\s+(` + relationForm + `)`)},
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

// noData is the clause of a table created from a query that leaves it empty: create table … as …
// with no data, read over the form's whole statement.
var noData = regexp.MustCompile(`(?is)\bwith\s+no\s+data\s*;?$`)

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
	name, only := readRelation(&r)
	if name == "" {
		return touch{}
	}
	enable := only && r.keyword("enable") && r.keyword("row") &&
		r.keyword("level") && r.keyword("security") && r.at == len(tokens)
	return touch{name: name, only: enable}
}

// readRelation reads a relation as PostgreSQL's relation_expr names it: a name (readLockName),
// which ONLY can precede, with parentheses around the name after ONLY.
func readRelation(r *headReader) (name string, only bool) {
	only = r.keyword("only")
	parenthesized := only && r.punctuation("(")
	if name = readLockName(r); name == "" || parenthesized && !r.punctuation(")") {
		return "", false
	}
	return name, only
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

var touchedIndexPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)\bdrop\s+index\s+(?:concurrently\s+)?(?:if\s+exists\s+)?([\w."]+)`),
	regexp.MustCompile(`(?is)\balter\s+index\s+(?:if\s+exists\s+)?([\w."]+)`),
}

// TouchedTables names, sorted and once each, the tables a migration's statements lock above ACCESS
// SHARE: the targets of alter table, create index … on, drop table, truncate, create trigger … on,
// drop trigger … on, update (with or without an alias), delete from, insert into and lock table,
// and the table a foreign key references. A table a statement only reads (insert … select from,
// create view … as) is left out: its ACCESS SHARE waits only behind an ACCESS EXCLUSIVE holder. So is
// the table of an index that drop index or alter index names, which FirstLockTables resolves. It
// reads the statements the migration runs, as readMigration gives them. Simple names are normalized
// without a public. qualifier or unnecessary quotes; quoted names keep the case PostgreSQL needs to
// resolve them, and only alter table's keep other punctuation: elsewhere a quoted name holding a
// character other than a letter, a digit, an underscore, a dot or a doubled quote is left out. It
// reads the forms the repository's migrations use. It is not the runner's first lock, which
// FirstLockTables answers from the same touches (firstLockNames).
func TouchedTables(sql string) []string {
	return tableNames(sql, func(touch) bool { return true }, nil)
}

// RowWrittenTables names, sorted and once each, the tables whose rows a statement of the migration
// writes: the targets of insert into, update and delete from (TouchedTables' writes), and of the
// forms that touchedTablePatterns leaves out (rowWritingPatterns): merge into, copy … from, and a
// table created from a query, by create table … as (but one created with no data) or
// select … into. It reads the statements readMigration gives, as TouchedTables does, so a write
// in dynamic SQL is not named, and in a do block select … into names the word after into: the
// variable it fills, or strict.
func RowWrittenTables(sql string) []string {
	writes := func(t touch) bool { return t.writes == writesRows }
	return tableNames(sql, writes, rowWritingPatterns)
}

// tableNames names, sorted and once each, the tables of the touches keep keeps among the statements
// sql's migration runs (matchedTouches), and the tables each of extra's forms names there.
func tableNames(sql string, keep func(touch) bool, extra []extraPattern) []string {
	code, matches := matchedTouches(sql)
	var names []string
	for _, touch := range matches {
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
	only   bool
}

func matchedTouches(sql string) (string, []touch) {
	var scrubbed scrubbedCode
	out := readMigration(sql, &scrubbed, nil, false)
	code := scrubbed.text.String()
	for _, form := range touchedTablePatterns {
		for _, name := range matchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: name, writes: form.writes})
		}
	}
	return code, out
}

// scrubbedCode is the code readMigration writes for matchedTouches. It joins a qualifier's dot with
// the space or comment PostgreSQL allows around it (public . events), so that each form reads the
// qualified name whole. A quoted identifier is one token, so a dot inside it keeps its spaces.
type scrubbedCode struct {
	text             strings.Builder
	gapped, afterDot bool
}

// gap puts a space before the next token, unless that token or the one before it is a dot.
func (c *scrubbedCode) gap() {
	c.gapped = true
}

func (c *scrubbedCode) token(text string) {
	dot := text == "."
	if c.gapped && !dot && !c.afterDot {
		c.text.WriteByte(' ')
	}
	c.gapped, c.afterDot = false, dot
	c.text.WriteString(text)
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

// namesIn names each table of a form's comma-separated list, each normalized as an ALTER TABLE
// name is (TableName).
func namesIn(list string) []string {
	var names []string
	for _, raw := range strings.Split(list, ",") {
		if name := TableName(strings.TrimSpace(raw)); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// TableName is a table as a statement names it (raw), named as TouchedTables and RowWrittenTables
// name it, or "" where raw is no table name. An unquoted name is folded to lower case without a
// public. qualifier on the fast path. A name with quotes, ONLY or parentheses is read as
// alterTableTouch reads ALTER TABLE's relation (readRelation), so a recursive touch can resolve to
// the same relation: a quoted part keeps its quotes where PostgreSQL needs them.
func TableName(raw string) string {
	if !strings.ContainsAny(raw, "\"( \t\n\f\r") {
		return strings.TrimPrefix(downcaseIdentifier(raw), "public.")
	}
	var tokens []sqlToken
	scanSQL(raw, func(token sqlToken) error {
		if token.kind != sqlSpace {
			tokens = append(tokens, token)
		}
		return nil
	})
	r := headReader{sql: raw, tokens: tokens}
	name, _ := readRelation(&r)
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

// readMigration writes to code the text of the statements a migration runs, with each comment a
// space and each literal empty, and returns out with the touch of each ALTER TABLE it reads
// (alterTableTouch). The statements of a dollar-quoted DO block's body and of an SQL-standard
// function body (begin atomic … end) are read as the migration's own; a function's body quoted as
// a literal ($$ … $$ or '…') is a literal, so a statement in it names nothing.
func readMigration(sql string, code *scrubbedCode, out []touch, inBody bool) []touch {
	statement := ""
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
			code.gap()
		case token.kind == sqlString, token.kind == sqlUnicodeEscape && text[2] == '\'':
			code.token("''")
		case token.kind == sqlDollarString && statement == "do":
			open := strings.IndexByte(text[1:], '$') + 2
			body := strings.TrimSuffix(text[open:], text[:open])
			code.gap()
			out = readMigration(body, code, out, true)
			code.gap()
		case token.kind == sqlDollarString:
			code.token("''")
		default:
			switch {
			case token.kind == sqlWord && statement == "":
				statement = strings.ToLower(text)
			case text == ";":
				statement = ""
			}
			code.token(text)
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
