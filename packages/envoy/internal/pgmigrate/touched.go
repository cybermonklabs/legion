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
	"unicode/utf8"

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

const quotedNameRE = `"(?:""|[^"])*"`
const namePartRE = `(?:` + quotedNameRE + `|[A-Za-z_\x{0080}-\x{10FFFF}][A-Za-z_0-9$\x{0080}-\x{10FFFF}]*)`
const relationNameRE = namePartRE + `(?:\s*\.\s*` + namePartRE + `){0,2}`
const relationListRE = relationNameRE + `(?:\s*,\s*` + relationNameRE + `)*`

// touchPattern skips identifiers quoted outside the statement form, so words inside them
// cannot start another match. Only the form's alternative captures a relation name.
func touchPattern(form string) *regexp.Regexp {
	return regexp.MustCompile(quotedNameRE + `|(?is)` + form)
}

// touchedTablePatterns are the statement forms the repository's migrations lock a table above
// ACCESS SHARE with, each with what it does to that table's rows.
var touchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    rowWrite
	skipFirst []string
}{
	{touchPattern(`\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?(` + relationNameRE + `)`), 0, nil},
	{touchPattern(`\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?` + namePartRE + `\s+)?on\s+(?:only\s+)?(` + relationNameRE + `)`), 0, nil},
	{touchPattern(`\bdrop\s+table\s+(?:if\s+exists\s+)?(` + relationListRE + `)`), dropsTable, nil},
	// A first name of on or or marks a truncate event in CREATE TRIGGER rather than a
	// TRUNCATE statement. The trigger form finds its table. Quoted "on" and "or" are table names,
	// so this check runs before stripping quotes.
	{touchPattern(`\btruncate\s+(?:table\s+)?(?:only\s+)?(` + relationListRE + `)`), truncatesRows, []string{"on", "or"}},
	{touchPattern(`\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+` + namePartRE + `.*?\bon\s+(` + relationNameRE + `)`), 0, nil},
	// drop trigger names its table where create trigger does, and both are counted as touches:
	// drop trigger takes ACCESS EXCLUSIVE on that table, create trigger SHARE ROW EXCLUSIVE.
	{touchPattern(`\bdrop\s+trigger\s+(?:if\s+exists\s+)?` + namePartRE + `\s+on\s+(` + relationNameRE + `)`), 0, nil},
	// The table may carry an alias (update comments c set …), as 0043 and 0044 write it.
	{touchPattern(`\bupdate\s+(?:only\s+)?(` + relationNameRE + `)(?:\s+(?:as\s+)?` + namePartRE + `)?\s+set\b`), updatesRows, nil},
	{touchPattern(`\bdelete\s+from\s+(?:only\s+)?(` + relationNameRE + `)`), deletesRows, nil},
	{touchPattern(`\binsert\s+into\s+(` + relationNameRE + `)`), insertsRows, nil},
	// An upsert's do update can change any column of the row it meets, its key among them. A
	// statement holds no ; outside a literal, and readMigration empties every literal.
	{touchPattern(`\binsert\s+into\s+(` + relationNameRE + `)(?:` + quotedNameRE + `|[^;"])*?\bon\s+conflict\b(?:` + quotedNameRE + `|[^;"])*?\bdo\s+update\b`), updatesRows, nil},
	{touchPattern(`\block\s+(?:table\s+)?(?:only\s+)?(` + relationListRE + `)`), 0, nil},
	// A foreign key takes SHARE ROW EXCLUSIVE on the table it references, which holds that
	// table's writes for as long as the migration runs.
	{referencesPattern, 0, nil},
}

var referencesPattern = touchPattern(`\breferences\s+(?:only\s+)?(` + relationNameRE + `)`)

// touchedIndexPatterns name the index a drop index drops or an alter index alters, whose table
// censusTables reads and firstLockNames first-locks. DROP INDEX locks the index's table ACCESS
// EXCLUSIVE, and DROP INDEX CONCURRENTLY locks it SHARE UPDATE EXCLUSIVE. ALTER INDEX locks the
// index alone, in a mode that depends on its form: SHARE UPDATE EXCLUSIVE for a RENAME or a SET
// (fillfactor = …), and ACCESS EXCLUSIVE for a SET (fastupdate = …) on a GIN index, which conflicts
// with the ROW EXCLUSIVE a vacuum holds on each index of its table for the whole run.
var touchedIndexPatterns = []*regexp.Regexp{
	touchPattern(`\bdrop\s+index\s+(?:concurrently\s+)?(?:if\s+exists\s+)?(` + relationListRE + `)`),
	touchPattern(`\balter\s+index\s+(?:if\s+exists\s+)?(` + relationNameRE + `)`),
}

// TouchedTables names, sorted and once each, the tables a migration's statements lock above
// ACCESS SHARE: the targets of alter table, create index … on, drop table, truncate, create
// trigger … on, drop trigger … on, update (with or without an alias), delete from, insert into
// and lock table, and the table a foreign key references. A table a statement only reads (insert
// … select from, create view … as) is left out: its ACCESS SHARE waits only behind an ACCESS
// EXCLUSIVE holder. It reads the statements the migration runs (readMigration): not its
// comments, its string literals or the body of a function it defines, and a DO block's body as
// statements. For the migration audit it omits a public. qualifier; the census and runner
// still resolve that name in public alone. The forms are the ones the repository's migrations
// use. What it reads from the text alone is part of the census's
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
		names = append(names, strings.TrimPrefix(touch.lookup, "public."))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// touchedIndexes names the indexes a migration's code drops or alters.
func touchedIndexes(code string) []string {
	var names []string
	for _, match := range indexMatches(code) {
		names = append(names, strings.TrimPrefix(match.lookup, "public."))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// touch is one table a statement of a migration names, with what the statement does to its rows.
type touch struct {
	name, lookup string
	writes       rowWrite
	offset       int
}

func touches(code string) []touch {
	return matchedTouches(code)
}

func matchedTouches(code string) []touch {
	var out []touch
	for _, form := range touchedTablePatterns {
		for _, match := range matchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: match.name, lookup: match.lookup, writes: form.writes, offset: match.offset})
		}
	}
	return out
}

type matchedName struct {
	name, lookup string
	offset       int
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
		if match[2] < 0 {
			continue
		}
		first, ignored := true, false
		eachRelationName(code[match[2]:match[3]], func(raw, lookup string) {
			if first {
				ignored = slices.Contains(skipFirst, lookup) && !strings.HasPrefix(raw, `"`)
				first = false
			}
			if !ignored {
				names = append(names, matchedName{name: raw, lookup: lookup, offset: match[0]})
			}
		})
	}
	return names
}

// eachRelationName takes the identifier tokens of a name list. Only dots and commas outside
// quotes separate parts or names; the lexer has already decoded doubled quotes. Postgres
// truncates each identifier part to NAMEDATALEN-1 bytes, without splitting a character.
func eachRelationName(text string, yield func(raw, lookup string)) {
	var parts [3]string
	n, start, end := 0, 0, 0
	emit := func() {
		if n > 0 {
			yield(text[start:end], relationLookup(parts[:n]...))
			n = 0
		}
	}
	_ = scanSQL(text, func(token sqlToken) error {
		switch token.kind {
		case sqlOther:
			if text[token.start] == ',' {
				emit()
			}
		case sqlWord, sqlQuotedIdentifier:
			if n == 0 {
				start = token.start
			}
			part := token.identifier
			if token.kind == sqlWord {
				part = strings.Map(func(r rune) rune {
					if 'A' <= r && r <= 'Z' {
						return r + ('a' - 'A')
					}
					return r
				}, text[token.start:token.end])
			}
			parts[n] = TruncateIdentifier(part)
			n++
			end = token.end
		}
		return nil
	})
	emit()
}

// TruncateIdentifier clips a decoded PostgreSQL identifier to NAMEDATALEN-1 bytes without
// splitting a UTF-8 character, as PostgreSQL's truncate_identifier does.
func TruncateIdentifier(part string) string {
	const maxBytes = namedatalen - 1
	if len(part) <= maxBytes {
		return part
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(part[cut]) {
		cut--
	}
	return part[:cut]
}

// relationLookup represents decoded name parts as the same spelling for to_regclass and for
// comparing names. Simple lower-case identifiers need no quotes in a regclass input string.
func relationLookup(parts ...string) string {
	var out strings.Builder
	for i, part := range parts {
		if i > 0 {
			out.WriteByte('.')
		}
		plain := len(part) > 0 && isIdentStart(part[0])
		for j := 0; plain && j < len(part); j++ {
			c := part[j]
			plain = isIdentCont(c) && c < 0x80 && !(c >= 'A' && c <= 'Z')
		}
		if plain {
			out.WriteString(part)
		} else {
			out.WriteByte('"')
			out.WriteString(strings.ReplaceAll(part, `"`, `""`))
			out.WriteByte('"')
		}
	}
	return out.String()
}

func normalizedRelationName(name string) string {
	var lookup string
	eachRelationName(name, func(_, key string) { lookup = key })
	return lookup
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
	// identity is how the snapshot names the table, even for a pending rename.
	identity string
	// renamed says whether the migration uses the pending new name.
	renamed bool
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
	return censusTables(ctx, q, text, matches, keys, nil)
}

// censusTables is CensusTables over a migration as the census reads it, following keys, the
// foreign keys the database holds by the time the migration applies.
func censusTables(ctx context.Context, q Querier, text migrationText, matches []touch, keys []foreignKey, renames pendingTableRenames) ([]TouchedTable, error) {
	var identities map[string]string
	if len(matches) > 0 {
		identities = make(map[string]string, len(matches))
		for _, touch := range matches {
			identities[touch.lookup] = ""
		}
		if err := resolveRelationKeys(ctx, q, identities, renames); err != nil {
			return nil, err
		}
	}
	writes := map[string]rowWrite{}
	named := map[string]TouchedTable{}
	add := func(table TouchedTable) {
		if kept, found := named[table.identity]; found {
			table = keepCensusTouch(kept, table)
		}
		named[table.identity] = table
	}
	for _, touch := range matches {
		renamed := renames[touch.lookup]
		key := cmp.Or(identities[touch.lookup], renamed.key, touch.lookup)
		writes[key] |= touch.writes
		add(TouchedTable{Name: touch.name, identity: cmp.Or(renamed.source, key), renamed: renamed.source != "", Conditional: text.conditionalAt(touch.offset)})
	}
	indexed, err := indexedTableTouches(ctx, q, text.code)
	if err != nil {
		return nil, err
	}
	for _, table := range indexed {
		add(TouchedTable{Name: table.name, identity: table.lookup, Conditional: text.conditionalAt(table.offset)})
	}
	for name, through := range reachedByForeignKeys(writes, keys) {
		renamed := renames[name]
		identity := cmp.Or(renamed.source, name)
		add(TouchedTable{Name: name, Through: through, identity: identity, renamed: renamed.source != ""})
	}
	tables := make([]TouchedTable, 0, len(named))
	for _, table := range named {
		// A direct touch can supply the spelling the migration used for the source of a
		// foreign key. A cascading touch from another indirect row keeps its catalog name.
		if through := table.Through; through != "" {
			if direct, ok := named[cmp.Or(renames[through].source, through)]; ok && direct.Through == "" {
				table.Through = direct.Name
			}
		}
		tables = append(tables, table)
	}
	slices.SortFunc(tables, func(a, b TouchedTable) int { return strings.Compare(a.Name, b.Name) })
	return tables, nil
}

// resolveRelationKeys returns one identity for all spellings of a table. The catalog prints its
// own unqualified spelling when the relation is visible, and a qualified spelling otherwise.
// Pending renames override the snapshot for those aliases, including in the foreign-key graph.
func resolveRelationKeys(ctx context.Context, q Querier, names map[string]string, renames pendingTableRenames) error {
	var lookups []string
	for name := range names {
		if renamed := renames[name]; renamed.key != "" {
			names[name] = renamed.key
		} else {
			lookups = append(lookups, name)
		}
	}
	if len(lookups) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `select name, coalesce(to_regclass(name)::text, name)
		from unnest($1::text[]) as t(name)`, lookups)
	if err != nil {
		return fmt.Errorf("resolve catalog relation names: %w", err)
	}
	var name, resolved string
	_, err = pgx.ForEachRow(rows, []any{&name, &resolved}, func() error {
		names[name] = normalizedRelationName(resolved)
		return nil
	})
	if err != nil {
		return fmt.Errorf("resolve catalog relation names: %w", err)
	}
	return nil
}

// keepCensusTouch chooses between two rows of one table. A direct touch wins over a
// foreign-key touch. For two direct touches, prefer a pending new name and mark the
// table conditional only if both touches are conditional. For two foreign-key touches,
// keep the smallest name, leaving the first row in place on a tie.
func keepCensusTouch(kept, next TouchedTable) TouchedTable {
	switch {
	case kept.Through != "":
		if next.Through == "" || next.Name < kept.Name {
			return next
		}
	case next.Through == "":
		conditional := kept.Conditional && next.Conditional
		if next.renamed && !kept.renamed {
			kept = next
		}
		kept.Conditional = conditional
	}
	return kept
}

// mergeCensusTouches combines both phases by catalog identity.
func mergeCensusTouches(before, after []TouchedTable) []TouchedTable {
	indices := make(map[string]int, len(before)+len(after))
	merged := before[:0]
	add := func(table TouchedTable) {
		i, found := indices[table.identity]
		if !found {
			indices[table.identity] = len(merged)
			merged = append(merged, table)
			return
		}
		merged[i] = keepCensusTouch(merged[i], table)
	}
	for _, table := range before {
		add(table)
	}
	for _, table := range after {
		add(table)
	}
	slices.SortFunc(merged, func(a, b TouchedTable) int { return strings.Compare(a.Name, b.Name) })
	return merged
}

// migrationTouches reads a pending migration and the foreign keys it adds. The part after a
// rename sees the new name and the keys added before it.
func (renames pendingTableRenames) migrationTouches(ctx context.Context, q Querier, sql string, text migrationText, matches []touch, keys []foreignKey, rename *tableRename) ([]TouchedTable, []foreignKey, error) {
	var tables []TouchedTable
	read := func(text migrationText, matches []touch) error {
		next, err := censusTables(ctx, q, text, matches, keys, renames)
		if err != nil {
			return err
		}
		keys, err = appendPendingKeys(ctx, q, keys, text.code, renames)
		if err != nil {
			return err
		}
		if tables == nil {
			tables = next
		} else {
			tables = mergeCensusTouches(tables, next)
		}
		return nil
	}
	var after string
	if rename != nil {
		after = sql[rename.end:]
		if after != "" {
			text = readMigration(sql[:rename.end])
			matches = matchedTouches(text.code)
		}
	}
	if err := read(text, matches); err != nil {
		return nil, nil, err
	}
	if rename != nil {
		renames.add(*rename, keys)
	}
	if after != "" {
		text := readMigration(after)
		if err := read(text, matchedTouches(text.code)); err != nil {
			return nil, nil, err
		}
	}
	return tables, keys, nil
}

// indexTable reads the table of the index resolved under q's search_path, or "" for an index
// the catalog does not hold. The pending migration that creates it names its table.
func indexTable(ctx context.Context, q Querier, index string) (string, error) {
	var table string
	err := q.QueryRow(ctx, "select indrelid::regclass::text from pg_index where indexrelid = to_regclass($1)", index).Scan(&table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve index %s: %w", index, err)
	}
	return normalizedRelationName(table), nil
}

// indexedTableTouches replaces each existing index name with the table behind it.
func indexedTableTouches(ctx context.Context, q Querier, code string) ([]matchedName, error) {
	indexes := indexMatches(code)
	tables := indexes[:0]
	for _, index := range indexes {
		table, err := indexTable(ctx, q, index.lookup)
		if err != nil {
			return nil, err
		}
		if table != "" {
			tables = append(tables, matchedName{name: table, lookup: table, offset: index.offset})
		}
	}
	return tables, nil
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

const foreignKeysQuery = `
		select conrelid::regclass::text, confrelid::regclass::text, confdeltype::text
		from pg_constraint where contype = 'f'
		order by 1, 2, conname`

func foreignKeys(ctx context.Context, q Querier) ([]foreignKey, error) {
	rows, err := q.Query(ctx, foreignKeysQuery)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var key foreignKey
		err := row.Scan(&key.from, &key.to, &key.onDelete)
		key.from, key.to = normalizedRelationName(key.from), normalizedRelationName(key.to)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

// statementTable is the table a create table or alter table statement is about.
var statementTable = touchPattern(`\b(?:create\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?|alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?)(` + relationNameRE + `)`)

var onDeleteCascade = regexp.MustCompile(`(?is)\bon\s+delete\s+cascade\b`)

// addedForeignKeys reads, from a migration's code, the foreign keys it adds: each references in a
// create table or alter table statement, from that statement's table. The statement is found
// anywhere in the text between two semicolons, as the lock patterns find theirs, so one inside a DO
// block's body counts, behind an if not exists over pg_constraint or not. A statement adding one
// with on delete cascade has every key it adds read as cascading, which reaches more tables, never
// fewer.
func addedForeignKeys(code string) []foreignKey {
	var keys []foreignKey
	for _, segment := range Statements(code) {
		from := matchedNames(segment, statementTable, nil)
		if len(from) == 0 {
			continue
		}
		statement := segment[from[0].offset:]
		onDelete := "a"
		if onDeleteCascade.MatchString(statement) {
			onDelete = "c"
		}
		for _, to := range matchedNames(statement, referencesPattern, nil) {
			keys = append(keys, foreignKey{from: from[0].lookup, to: to.lookup, onDelete: onDelete})
		}
	}
	return keys
}

// appendPendingKeys resolves the endpoints under the same rules as the writes that follow them.
func appendPendingKeys(ctx context.Context, q Querier, keys []foreignKey, code string, renames pendingTableRenames) ([]foreignKey, error) {
	added := addedForeignKeys(code)
	if len(added) == 0 {
		return keys, nil
	}
	names := make(map[string]string, len(added)*2)
	for _, key := range added {
		names[key.from], names[key.to] = "", ""
	}
	if err := resolveRelationKeys(ctx, q, names, renames); err != nil {
		return nil, err
	}
	for _, key := range added {
		key.from, key.to = names[key.from], names[key.to]
		keys = append(keys, key)
	}
	return keys, nil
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
func firstLockNames(ctx context.Context, q Querier, code string, matches []touch, keys []foreignKey, renames pendingTableRenames) ([]string, error) {
	var names []string
	dropped := map[string]rowWrite{}
	for _, touch := range matches {
		if touch.writes&(insertsRows|updatesRows|deletesRows) == 0 {
			names = append(names, touch.lookup)
		}
		if touch.writes&dropsTable != 0 {
			dropped[touch.lookup] = dropsTable
		}
	}
	indexed, err := indexedTableTouches(ctx, q, code)
	if err != nil {
		return nil, err
	}
	for _, table := range indexed {
		names = append(names, table.lookup)
	}
	if len(keys) > 0 && len(dropped) > 0 {
		identities := make(map[string]string, len(dropped))
		for name := range dropped {
			identities[name] = ""
		}
		if err := resolveRelationKeys(ctx, q, identities, renames); err != nil {
			return nil, err
		}
		clear(dropped)
		for _, key := range identities {
			dropped[key] = dropsTable
		}
		for table := range reachedByForeignKeys(dropped, keys) {
			names = append(names, table)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// tableRename is a rename of a table the census found in its catalog. source resolves before
// the pending migrations apply; name is the new name in the same schema.
type tableRename struct {
	source, database, schema, name string
	visible                        bool
	end                            int // byte offset after the rename statement in its migration
}

// pendingTableRenames resolves a pending migration's name to the name the census can read.
type pendingTableRenames map[string]renamedRelation

type renamedRelation struct {
	source string // name in the census's snapshot
	key    string // identity shared by all spellings of the pending new name
}

// add records the new name for size and first-lock reads and updates the names in existing keys.
func (renames pendingTableRenames) add(rename tableRename, keys []foreignKey) {
	qualified := relationLookup(rename.schema, rename.name)
	name := qualified
	if rename.visible {
		name = relationLookup(rename.name)
	}
	source := normalizedRelationName(rename.source)
	renamed := renamedRelation{source: source, key: name}
	renames[qualified] = renamed
	renames[relationLookup(rename.database, rename.schema, rename.name)] = renamed
	if rename.visible {
		renames[name] = renamed
	}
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
	names, err := firstLockNames(ctx, q, code, matches, keys, renames)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	if len(renames) != 0 {
		for i, name := range names {
			names[i] = cmp.Or(renames[name].source, name)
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
