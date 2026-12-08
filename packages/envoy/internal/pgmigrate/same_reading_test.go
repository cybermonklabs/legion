package pgmigrate

//ci:reads packages/envoy/internal/dispatch/store/migrations/* TestTheCensusReadsEveryStoreMigrationAsMainDid reads the Dispatch store's migrations through Load and applies each in a database of its own
//ci:reads packages/envoy/internal/cipher/store/migrations/* TestTheCensusReadsEveryStoreMigrationAsMainDid reads the broker store's migrations through Load and applies each in a database of its own

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// readOtherwise is one store migration the census reads otherwise than main's reader did: the
// set (storeMigrationSets) and the migration's file name, main's reading and the census's, each
// as readingText writes it, and why main's reading was wrong. withoutExtension names an extension
// the replay database must lack before its first migration for this entry to hold. The test reads
// pg_extension once per set; where that extension is already installed, the migration must read
// as main read it.
type readOtherwise struct {
	set, migration   string
	atMain, atHead   string
	why              string
	withoutExtension string
}

func (e readOtherwise) expected(holdsExtension bool) bool {
	return e.withoutExtension == "" || !holdsExtension
}

// readsOtherwiseThanMain lists each store migration whose reading by CensusTables differs from
// main's (atMainCensusTables). TestTheCensusReadsEveryStoreMigrationAsMainDid holds each entry to
// the two readings it names and fails for an entry no migration meets, so the list stays true.
// An entry naming withoutExtension holds only where its replay database lacks that extension.
var readsOtherwiseThanMain = []readOtherwise{
	{
		set:              "dispatch",
		migration:        "0072_embeddings_core.up.sql",
		atMain:           "[embeddings]",
		atHead:           "[embeddings]; error: the census cannot read the code that statement 1 of the migration (\"create extension if not exists vector\") runs: statement 1 creates the extension vector: the census cannot read the extension's install script; the census cannot read the code that statement 2 of the migration (\"create table embeddings (\") runs: statement 2 holds an untyped literal, which Postgres can read as any type: the types of the extension vector, which a pending create extension creates, whose input functions the census does not read; the census cannot read the code that statement 5 of the migration (\"create table embeddings_backfill_progress (\") runs: statement 5 holds an untyped literal, which Postgres can read as any type: the types of the extension vector, which a pending create extension creates, whose input functions the census does not read",
		why:              "the census cannot read vector's install script, so it refuses the create extension and the untyped literals of statements 2 and 5, which can take types that script creates (the untyped-literal candidate rule, cmd/dispatch/README.md, \"the input functions a literal runs\"); main read no script or type input; production recorded 0072 long ago, and the census does not check an empty database, so the refusal costs nothing in production",
		withoutExtension: "vector",
	},
	{
		set:              "dispatch",
		migration:        "20261125125703_btree_gin.up.sql",
		atMain:           "[]",
		atHead:           "[]; error: the census cannot read the code that statement 1 of the migration (\"create extension if not exists btree_gin\") runs: statement 1 creates the extension btree_gin: the census cannot read the extension's install script",
		why:              "the census cannot read btree_gin's install script, so it refuses the create extension; main read no script; production recorded this migration, and the census does not check an empty database, so the refusal costs nothing in production",
		withoutExtension: "btree_gin",
	},
	{
		set:       "dispatch",
		migration: "0109_delivery_production_job_names.up.sql",
		atMain:    "[delivery_settings]",
		atHead:    "[delivery_changes (conditional), delivery_settings]",
		why:       "its update of delivery_settings fires the trigger delivery_settings_changed of 0106, whose function, from 0100, calls delivery_change_log, which inserts into delivery_changes inside an if; main read no trigger body",
	},
	{
		set:       "dispatch",
		migration: "0114_delivery_deployed_event.up.sql",
		atMain:    "[delivery_pull_requests, issues through delivery_pull_requests]",
		atHead:    "[delivery_changes (conditional), delivery_pull_requests, issues through delivery_pull_requests]",
		why:       "its update of delivery_pull_requests fires the trigger delivery_pull_requests_changed of 0101, whose function, from 0100, calls delivery_change_log, which inserts into delivery_changes inside an if; main read no trigger body",
	},
	{
		set:       "dispatch",
		migration: "20261105145242_issues_search_spec.up.sql",
		atMain:    "[artifacts through issues, asks through issues, check_results through issues, comments through issues, delivery_pull_requests through issues, events through issues, handoffs through issues, issue_components through issues, issue_external_links through issues, issue_links through issues, issues, messages through issues, projects through issues, pull_request_heads through issues, related_checks through issues, repo_projects through issues, user_issue_state through issues, write_suggestions through issues]",
		atHead:    "[artifacts through issues, asks through issues, check_results through issues, comments through issues, delivery_pull_requests through issues, events through issues, handoffs through issues, issue_components through issues, issue_external_links through issues, issue_links through issues, issues, messages through issues, projects through issues, pull_request_heads through issues, related_checks through issues, repo_projects through issues, search_term_queue (conditional), user_issue_state through issues, write_suggestions through issues]",
		why:       "its update of issues sets search, which fires the trigger issues_search_term_queue of 20261101182522, whose two inserts into search_term_queue are each inside a branch of an if; main read no trigger body",
	},
}

// storeMigrationSets are the migration sets of the stores, each by the directory Load reads its
// migrations directory from, relative to this package's.
var storeMigrationSets = []struct{ name, dir string }{
	{"dispatch", "../dispatch/store"},
	{"cipher", "../cipher/store"},
}

// readingText writes one reading of a migration, tables and error, as the test compares and
// prints it: each table by name, with the table a foreign key reaches it through and whether only
// a DO block's body names it, then the error's text where there is one.
func readingText(tables []TouchedTable, err error) string {
	parts := make([]string, len(tables))
	for i, table := range tables {
		parts[i] = table.Name
		if table.Through != "" {
			parts[i] += " through " + table.Through
		}
		if table.Conditional {
			parts[i] += " (conditional)"
		}
	}
	text := "[" + strings.Join(parts, ", ") + "]"
	if err != nil {
		text += "; error: " + err.Error()
	}
	return text
}

// The census reads every migration of the Dispatch store and of the broker's store as main's
// reader read it, but for each migration readsOtherwiseThanMain lists, where main's reading was
// wrong. Each set applies in a database of its own, in version order, each migration as a runner
// applies it: a transactional one with Exec in a transaction that also records its version, a
// non-transactional one with ExecNonTransactional and then the record, and then ResetSession.
// Before the first migration, the test reads the set's installed extensions from pg_extension.
// An entry naming withoutExtension is expected only where that extension is absent; where it is
// installed, the entry's migration must read as main read it, and the test logs that it does.
// Before each migration applies, the test reads it with CensusTables and with main's reader
// (atMainCensusTables) against the catalog as the earlier migrations left it, which is the catalog
// a census of that migration reads, and compares the two readings. A migration whose readings
// differ and that the list does not name, or names only for a database without an extension that
// the database holds, fails the test, with both readings; one an expected entry names must give the
// entry's two readings, and the test logs the entry. An expected entry no migration meets fails
// the test. The test logs, for each set, how many migrations it read, how many read as main read
// them, and how many are on the list.
func TestTheCensusReadsEveryStoreMigrationAsMainDid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := fixtureServer(t, "DISPATCH_TEST_DATABASE_URL must be set to run the census's reading of the store migrations")
	listed := map[[2]string]readOtherwise{}
	for _, entry := range readsOtherwiseThanMain {
		listed[[2]string{entry.set, entry.migration}] = entry
	}
	met := map[[2]string]bool{}
	// heldExtensions are each set's extensions before its first migration.
	heldExtensions := map[string][]string{}
	for _, set := range storeMigrationSets {
		t.Run(set.name, func(t *testing.T) {
			migrations, err := Load(os.DirFS(set.dir), "migrations")
			if err != nil {
				t.Fatalf("load %s/migrations: %v", set.dir, err)
			}
			conn := connect(t, ctx, testdb.DatabaseOn(t, server, "", "pgmigrate_main_reading"))
			rows, err := conn.Query(ctx, "select extname::text from pg_extension")
			if err != nil {
				t.Fatalf("read the database's extensions: %v", err)
			}
			extensions, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the database's extension names: %v", err)
			}
			heldExtensions[set.name] = extensions
			if _, err := conn.Exec(ctx, "create table schema_migrations (version bigint primary key)"); err != nil {
				t.Fatalf("create schema_migrations: %v", err)
			}
			equal, onList := 0, 0
			for _, migration := range migrations {
				head := readingText(CensusTables(ctx, conn, migration.SQL))
				atMain := readingText(atMainCensusTables(ctx, conn, migration.SQL))
				key := [2]string{set.name, migration.Name}
				entry, ok := listed[key]
				expected := ok && entry.expected(slices.Contains(extensions, entry.withoutExtension))
				switch {
				case expected:
					met[key] = true
					onList++
					if entry.atMain != atMain || entry.atHead != head {
						t.Errorf("%s %s: main reads %s and the census %s; readsOtherwiseThanMain says main reads %s and the census %s",
							set.name, migration.Name, atMain, head, entry.atMain, entry.atHead)
					} else {
						t.Logf("%s %s: main reads %s and the census %s: %s", set.name, migration.Name, atMain, head, entry.why)
					}
				case head == atMain:
					equal++
					if ok {
						t.Logf("%s %s: main and the census each read %s on a database that held %s before its first migration, where readsOtherwiseThanMain's entry for a database without it is not expected",
							set.name, migration.Name, head, entry.withoutExtension)
					}
				case ok:
					t.Errorf("%s %s: main reads %s and the census %s on a database that held %s before its first migration, where readsOtherwiseThanMain's entry for a database without it is not expected; read it as main did there",
						set.name, migration.Name, atMain, head, entry.withoutExtension)
				default:
					t.Errorf("%s %s: main reads %s and the census %s; list it in readsOtherwiseThanMain with why main's reading was wrong, or read it as main did",
						set.name, migration.Name, atMain, head)
				}
				applyAsARunner(t, ctx, conn, migration)
			}
			t.Logf("%s: %d migrations read, %d read as main read them, %d on readsOtherwiseThanMain", set.name, len(migrations), equal, onList)
		})
	}
	for _, entry := range readsOtherwiseThanMain {
		if !entry.expected(slices.Contains(heldExtensions[entry.set], entry.withoutExtension)) {
			continue
		}
		if !met[[2]string{entry.set, entry.migration}] {
			t.Errorf("readsOtherwiseThanMain lists %s %s, which no migration of the sets meets", entry.set, entry.migration)
		}
	}
}

// applyAsARunner applies migration on conn as a runner applies it: a transactional migration with
// Exec in a transaction that also inserts its version into schema_migrations, a non-transactional
// one with ExecNonTransactional and then the insert, and then the reset of the session
// (ResetSession). It fails the test where any step fails, since every later migration needs it.
func applyAsARunner(t *testing.T, ctx context.Context, conn *pgx.Conn, migration Migration) {
	t.Helper()
	const record = "insert into schema_migrations (version) values ($1)"
	if migration.NonTransactional {
		if err := ExecNonTransactional(ctx, conn, migration, nil); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		if _, err := conn.Exec(ctx, record, migration.Version); err != nil {
			t.Fatalf("record %s: %v", migration.Name, err)
		}
	} else {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", migration.Name, err)
		}
		if err := Exec(ctx, tx, migration, nil); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		if _, err := tx.Exec(ctx, record, migration.Version); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("record %s: %v", migration.Name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", migration.Name, err)
		}
	}
	if err := ResetSession(ctx, conn); err != nil {
		t.Fatalf("reset the session after %s: %v", migration.Name, err)
	}
}

// What follows, every name of it starting atMain, is main's reader at
// ad514705991b18e8d0997ff5c80fca92e62a7c39: CensusTables and the text reader and catalog reads it
// calls, as touched.go held them there, each renamed and otherwise unchanged, kept so the test can
// compare the census's reading of each store migration with main's. It uses nothing of the
// package but scanSQL and sqlToken (scan.go), and the exported TouchedTable and Querier.

// atMainRowWrite is what a statement does to the rows of the table it names.
type atMainRowWrite int

const (
	atMainInsertsRows atMainRowWrite = 1 << iota
	atMainUpdatesRows
	atMainDeletesRows
	atMainTruncatesRows
	atMainDropsTable
)

// atMainTouchedTablePatterns are the statement forms the repository's migrations lock a table
// above ACCESS SHARE with, each with what it does to that table's rows.
var atMainTouchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    atMainRowWrite
	skipFirst []string
}{
	{regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?[\w."]+\s+)?on\s+(?:only\s+)?([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), atMainDropsTable, nil},
	{regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), atMainTruncatesRows, []string{"on", "or"}},
	{regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+[\w."]+.*?\bon\s+([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`), 0, nil},
	{regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?([\w."]+)(?:\s+(?:as\s+)?[\w"]+)?\s+set\b`), atMainUpdatesRows, nil},
	{regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?([\w."]+)`), atMainDeletesRows, nil},
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), atMainInsertsRows, nil},
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)[^;]*?\bon\s+conflict\b[^;]*?\bdo\s+update\b`), atMainUpdatesRows, nil},
	{regexp.MustCompile(`(?is)\block\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), 0, nil},
	{atMainReferencesPattern, 0, nil},
}

var atMainReferencesPattern = regexp.MustCompile(`(?is)\breferences\s+(?:only\s+)?([\w."]+)`)

// atMainTouchedIndexPatterns name the index a drop index drops or an alter index alters.
var atMainTouchedIndexPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)\bdrop\s+index\s+(?:concurrently\s+)?(?:if\s+exists\s+)?([\w."]+)`),
	regexp.MustCompile(`(?is)\balter\s+index\s+(?:if\s+exists\s+)?([\w."]+)`),
}

// atMainTouch is one table a statement of a migration names, with what the statement does to its
// rows.
type atMainTouch struct {
	name   string
	writes atMainRowWrite
	offset int
}

func atMainMatchedTouches(code string) []atMainTouch {
	var out []atMainTouch
	for _, form := range atMainTouchedTablePatterns {
		for _, match := range atMainMatchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, atMainTouch{name: match.name, writes: form.writes, offset: match.offset})
		}
	}
	return out
}

type atMainMatchedName struct {
	name   string
	offset int
}

func atMainIndexMatches(code string) []atMainMatchedName {
	var out []atMainMatchedName
	for _, pattern := range atMainTouchedIndexPatterns {
		out = append(out, atMainMatchedNames(code, pattern, nil)...)
	}
	return out
}

// atMainMatchedNames names the tables pattern's first group names in code, passing over a match
// whose first name, trimmed and lower-cased with its quotes kept, is one of skipFirst.
func atMainMatchedNames(code string, pattern *regexp.Regexp, skipFirst []string) []atMainMatchedName {
	var names []atMainMatchedName
	for _, match := range pattern.FindAllStringSubmatchIndex(code, -1) {
		raws := strings.Split(code[match[2]:match[3]], ",")
		if len(skipFirst) != 0 && slices.Contains(skipFirst, strings.ToLower(strings.TrimSpace(raws[0]))) {
			continue
		}
		for _, raw := range raws {
			name := strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"`))
			name = strings.TrimPrefix(name, "public.")
			if name != "" {
				names = append(names, atMainMatchedName{name: name, offset: match[0]})
			}
		}
	}
	return names
}

// atMainCensusTables is main's CensusTables: the census's one reading of the tables a migration
// locks above ACCESS SHARE, sorted by name.
func atMainCensusTables(ctx context.Context, q Querier, sql string) ([]TouchedTable, error) {
	text := atMainReadMigration(sql)
	matches := atMainMatchedTouches(text.code)
	var keys []atMainForeignKey
	if atMainWritesRows(matches) {
		var err error
		keys, err = atMainForeignKeys(ctx, q)
		if err != nil {
			return nil, err
		}
	}
	return atMainCensusTablesOf(ctx, q, text, matches, keys)
}

// atMainCensusTablesOf is main's censusTables: atMainCensusTables over a migration as the census
// reads it, following keys, the foreign keys the database holds by the time the migration applies.
func atMainCensusTablesOf(ctx context.Context, q Querier, text atMainMigrationText, matches []atMainTouch, keys []atMainForeignKey) ([]TouchedTable, error) {
	writes := map[string]atMainRowWrite{}
	unconditional := map[string]bool{}
	for _, touch := range matches {
		writes[touch.name] |= touch.writes
		if !text.conditionalAt(touch.offset) {
			unconditional[touch.name] = true
		}
	}
	for _, index := range atMainIndexMatches(text.code) {
		table, err := atMainIndexTable(ctx, q, index.name)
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
	for name, through := range atMainReachedByForeignKeys(writes, keys) {
		if _, named := writes[name]; !named {
			tables = append(tables, TouchedTable{Name: name, Through: through})
		}
	}
	slices.SortFunc(tables, func(a, b TouchedTable) int { return strings.Compare(a.Name, b.Name) })
	return tables, nil
}

// atMainIndexTable names the table of the index named index, as its regclass prints it under q's
// search_path with a public. qualifier stripped, or "" where the database holds no index of that
// name.
func atMainIndexTable(ctx context.Context, q Querier, index string) (string, error) {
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

func atMainWritesRows(matches []atMainTouch) bool {
	for _, match := range matches {
		if match.writes != 0 {
			return true
		}
	}
	return false
}

// atMainForeignKey is one foreign key of the database: the table that holds it, the table it
// references, and its on delete action (pg_constraint.confdeltype: c is cascade).
type atMainForeignKey struct {
	from, to, onDelete string
}

func atMainForeignKeys(ctx context.Context, q Querier) ([]atMainForeignKey, error) {
	rows, err := q.Query(ctx, `
		select conrelid::regclass::text, confrelid::regclass::text, confdeltype::text
		from pg_constraint where contype = 'f'
		order by 1, 2, conname`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (atMainForeignKey, error) {
		var key atMainForeignKey
		err := row.Scan(&key.from, &key.to, &key.onDelete)
		key.from, key.to = strings.TrimPrefix(key.from, "public."), strings.TrimPrefix(key.to, "public.")
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

// atMainReachedByForeignKeys names each table a foreign key reaches from the rows writes says the
// migration writes, with the table it is reached from.
func atMainReachedByForeignKeys(writes map[string]atMainRowWrite, keys []atMainForeignKey) map[string]string {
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
			if w&(atMainInsertsRows|atMainUpdatesRows|atMainDropsTable) != 0 && key.from == table {
				reach(key.to, table)
			}
			if w&atMainUpdatesRows != 0 && key.to == table {
				reach(key.from, table)
			}
		}
		if w&atMainDeletesRows != 0 {
			removals = append(removals, removal{table: table})
		}
		if w&atMainTruncatesRows != 0 {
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

// atMainMigrationText is a migration's SQL as main's census read it.
type atMainMigrationText struct {
	// code is the text of the statements the migration runs, a DO block's body among them.
	code string
	// conditional holds each range of code that a DO block's body supplied.
	conditional []atMainConditionalSpan
}

type atMainConditionalSpan struct{ start, end int }

func (m atMainMigrationText) conditionalAt(offset int) bool {
	for _, span := range m.conditional {
		if offset >= span.start && offset < span.end {
			return true
		}
	}
	return false
}

func atMainReadMigration(sql string) atMainMigrationText {
	var code strings.Builder
	var conditional []atMainConditionalSpan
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
			body := atMainReadMigration(strings.TrimSuffix(text[open:], text[:open]))
			code.WriteByte(' ')
			bodyStart := code.Len()
			code.WriteString(body.code)
			conditional = append(conditional, atMainConditionalSpan{start: bodyStart, end: code.Len()})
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
	return atMainMigrationText{code: code.String(), conditional: conditional}
}
