package store

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// backlinkMarksVersion is the first of the backlink count's migrations
// (20261222060000_issue_backlink_counts), which creates the functions the fourteen after it run in
// the triggers that mark each write of what the count reads, one counted relation each. The count's
// migrations are the ones whose file name holds backlinkCountMigrationName.
const backlinkMarksVersion = 20261222060000

// backlinkCountMigrationName is the part of a file name every migration of the backlink count
// holds, as the glob *_issue_backlink_*.up.sql reads it.
const backlinkCountMigrationName = "_issue_backlink_"

// migrationsBeforeTheBacklinkCount is the committed list of the migrations numbered below
// backlinkMarksVersion, which the census leaves out; its header says how it is made again.
const migrationsBeforeTheBacklinkCount = "testdata/migrations_before_the_backlink_count.txt"

// backlinkMarkTrigger is a mark's insert trigger as a migration creates it, which names the
// relation it marks: the counted relations are the ones a migration gives such a trigger.
var backlinkMarkTrigger = regexp.MustCompile(`(?is)\bcreate\s+trigger\s+"?issue_backlink_mark_\w+_insert"?\s+after\s+insert\s+on\s+(?:only\s+)?(?:"?public"?\.)?"?(\w+)"?`)

// backlinkMarkEveryIssueCall recognizes the standalone SELECT form migrations use, with a literal
// reason. Matching the whole statement excludes quoted text, unexecuted bodies and filtered calls.
// pgmigrate.Statements removes comments and the terminating semicolon before this match.
var backlinkMarkEveryIssueCall = regexp.MustCompile(`(?s)^(?i:select)\s+(?:(?:(?i:public)|"public")\s*\.\s*)?(?:(?i:issue_backlink_mark_every_issue)|"issue_backlink_mark_every_issue")\s*\(\s*'(?:[^']|'')*'\s*\)$`)

// The statement forms that change a relation's rows, or what its name holds, with no trigger of it
// firing: a drop of it, a rename to or from its name, a change of a column's type (a rewrite, whose
// USING can change a value and keep the type), and its triggers disabled; and, for the whole
// migration, session_replication_role set, under which no ordinary trigger fires for any write.
// The names are as the migration writes them; backlinkRelationName reads each.
var (
	backlinkDropTable      = regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`)
	backlinkRenameTable    = regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+)\s+rename\s+to\s+([\w."]+)`)
	backlinkCreateTable    = regexp.MustCompile(`(?is)\bcreate\s+(?:(?:global|local)\s+)?(?:(?:temporary|temp|unlogged)\s+)?table\s+(?:if\s+not\s+exists\s+)?([\w."]+)`)
	backlinkAlterTable     = regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+)\s`)
	backlinkAlterType      = regexp.MustCompile(`(?is)\balter\s+(column\s+)?([\w"]+)\s+(?:set\s+data\s+)?type\s`)
	backlinkDisableTrigger = regexp.MustCompile(`(?is)\bdisable\s+trigger\b`)
	backlinkReplicationOff = regexp.MustCompile(`(?is)\bsession_replication_role\b`)
)

// backlinkRelationName is a relation as a statement names it, as the count's relations are named:
// lower case, with no public. qualifier and no quotes.
func backlinkRelationName(written string) string {
	name := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(written), `"`, ""))
	return strings.TrimPrefix(name, "public.")
}

// backlinkChangesAType says statement, an alter table, changes a column's type: `alter [column] c
// [set data] type`, where an alter with no `column` names the column, so `alter column type set
// not null`, of a column named type, changes none.
func backlinkChangesAType(statement string) bool {
	for _, match := range backlinkAlterType.FindAllStringSubmatch(statement, -1) {
		if match[1] != "" || !slices.Contains([]string{"column", "table"}, strings.ToLower(match[2])) {
			return true
		}
	}
	return false
}

// backlinkCountedRelations is every relation migrations give a mark trigger of, by name.
func backlinkCountedRelations(migrations []pgmigrate.Migration) map[string]bool {
	counted := map[string]bool{}
	for _, migration := range migrations {
		for _, match := range backlinkMarkTrigger.FindAllStringSubmatch(pgmigrate.WithoutComments(migration.SQL), -1) {
			counted[strings.ToLower(match[1])] = true
		}
	}
	return counted
}

// readMigrationsBeforeTheBacklinkCount reads migrationsBeforeTheBacklinkCount, lines of `#`
// comments and file names, and fails t where a name is not a migration of migrations numbered
// below backlinkMarksVersion: a list made before the count's migrations were numbered again, or
// of another set.
func readMigrationsBeforeTheBacklinkCount(t *testing.T, migrations []pgmigrate.Migration) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(migrationsBeforeTheBacklinkCount)
	if err != nil {
		t.Fatalf("read %s: %v", migrationsBeforeTheBacklinkCount, err)
	}
	versions := make(map[string]int, len(migrations))
	for _, migration := range migrations {
		versions[migration.Name] = migration.Version
	}
	before := map[string]bool{}
	for number, line := range strings.Split(string(raw), "\n") {
		name := strings.TrimSpace(line)
		if name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		version, ok := versions[name]
		switch {
		case !ok:
			t.Errorf("%s:%d names %s, which is no migration of migrations/", migrationsBeforeTheBacklinkCount, number+1, name)
		case version >= backlinkMarksVersion:
			t.Errorf("%s:%d names %s, numbered at or above the backlink count's first migration, %d: make the list again (its header says how)",
				migrationsBeforeTheBacklinkCount, number+1, name, backlinkMarksVersion)
		}
		before[name] = true
	}
	if len(before) == 0 {
		t.Errorf("%s names no migration", migrationsBeforeTheBacklinkCount)
	}
	return before
}

// backlinkStatementChanges is each counted relation statement changes: each it writes, alters,
// drops, truncates or locks above a read (pgmigrate.TouchedTables), each it makes under a counted
// name, and each a rename gives a counted name.
func backlinkStatementChanges(statement string, counted map[string]bool) []string {
	changed := map[string]bool{}
	for _, name := range pgmigrate.TouchedTables(statement) {
		if counted[name] {
			changed[name] = true
		}
	}
	for _, match := range backlinkCreateTable.FindAllStringSubmatch(statement, -1) {
		if name := backlinkRelationName(match[1]); counted[name] {
			changed[name] = true
		}
	}
	for _, match := range backlinkRenameTable.FindAllStringSubmatch(statement, -1) {
		for _, written := range match[1:] {
			if name := backlinkRelationName(written); counted[name] {
				changed[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(changed))
}

// backlinkStatementRewrites says what statement does to a counted relation that fires none of its
// triggers, and "" where it does nothing of the kind.
func backlinkStatementRewrites(statement string, counted map[string]bool) string {
	for _, match := range backlinkDropTable.FindAllStringSubmatch(statement, -1) {
		for _, written := range strings.Split(match[1], ",") {
			if name := backlinkRelationName(written); counted[name] {
				return "it drops " + name
			}
		}
	}
	for _, match := range backlinkRenameTable.FindAllStringSubmatch(statement, -1) {
		from, to := backlinkRelationName(match[1]), backlinkRelationName(match[2])
		if counted[from] || counted[to] {
			return "it renames " + from + " to " + to
		}
	}
	if match := backlinkAlterTable.FindStringSubmatch(statement); match != nil {
		if name := backlinkRelationName(match[1]); counted[name] {
			switch {
			case backlinkChangesAType(statement):
				return "it changes a column type of " + name + ", which rewrites it"
			case backlinkDisableTrigger.MatchString(statement):
				return "it disables triggers of " + name
			}
		}
	}
	return ""
}

// backlinkRewriteProblem is what the census finds wrong with a migration's text: "" where it
// replaces or rewrites no counted relation, or where it calls issue_backlink_mark_every_issue
// before its first statement that changes a counted relation and as its last statement; otherwise
// what it rewrites and which call it lacks.
func backlinkRewriteProblem(text string, counted map[string]bool) string {
	statements := pgmigrate.Statements(text)
	rewrites, replicationOff := "", false
	firstChange, firstCall := -1, -1
	var firstChanged []string
	for index, statement := range statements {
		if firstCall < 0 && backlinkMarkEveryIssueCall.MatchString(statement) {
			firstCall = index
		}
		if changed := backlinkStatementChanges(statement, counted); len(changed) > 0 && firstChange < 0 {
			firstChange, firstChanged = index, changed
		}
		if rewrites == "" {
			rewrites = backlinkStatementRewrites(statement, counted)
		}
		replicationOff = replicationOff || backlinkReplicationOff.MatchString(statement)
	}
	if rewrites == "" && replicationOff && firstChange >= 0 {
		rewrites = "it sets session_replication_role and changes " + strings.Join(firstChanged, ", ")
	}
	switch {
	case rewrites == "":
		return ""
	case firstCall < 0 || firstCall > firstChange:
		return fmt.Sprintf("%s, and calls issue_backlink_mark_every_issue before none of its statements up to statement %d, its first change of a counted relation (%s), "+
			"so the keys the old relation names that the new one does not are marked by no call", rewrites, firstChange+1, strings.Join(firstChanged, ", "))
	case !backlinkMarkEveryIssueCall.MatchString(statements[len(statements)-1]):
		return rewrites + ", and its last statement is no call of issue_backlink_mark_every_issue, so the keys only the new relation names are marked by no call"
	}
	return ""
}

// A migration that drops a counted relation, renames one or a relation to a counted name,
// changes a column type of one, disables its triggers, or sets session_replication_role and
// changes one fires none of that relation's mark triggers. Every such migration a database can
// apply once the count's triggers exist, every migration that migrationsBeforeTheBacklinkCount
// does not list, must call issue_backlink_mark_every_issue before its first statement that changes
// a counted relation, while the old relations name every key they can, and as its last statement,
// for every key the new ones name. So a migration of a pull request that merges after the count
// with a number below the count's is checked too. The counted relations are the ones those
// migrations give a mark trigger of, read from them, and the count's own migrations, the ones
// whose name holds backlinkCountMigrationName from backlinkMarksVersion on, give the 14 their
// triggers between them. Its controls are in testdata/backlink_rewrites: a replacement of
// issue_links with both calls, which it admits, and the same with no first call, with no last
// call, and with its first call after a change of issue_links, each of which it refuses.
func TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	before := readMigrationsBeforeTheBacklinkCount(t, migrations)
	var checked, count []pgmigrate.Migration
	var countNames []string
	for _, migration := range migrations {
		if !before[migration.Name] {
			checked = append(checked, migration)
		}
		if strings.Contains(migration.Name, backlinkCountMigrationName) {
			count = append(count, migration)
			countNames = append(countNames, migration.Name)
		}
	}
	if len(count) == 0 || count[0].Version != backlinkMarksVersion {
		t.Fatalf("the backlink count's migrations, the ones whose name holds %q, are %v: want the first numbered %d (backlinkMarksVersion)",
			backlinkCountMigrationName, countNames, backlinkMarksVersion)
	}
	counted, marked := backlinkCountedRelations(checked), backlinkCountedRelations(count)
	if len(marked) != 14 || !marked["issues"] || !marked["issue_links"] {
		t.Fatalf("the backlink count's migrations %v give mark triggers to %v, want 14 relations, issues and issue_links among them",
			countNames, slices.Sorted(maps.Keys(marked)))
	}
	for _, migration := range checked {
		problem := backlinkRewriteProblem(migration.SQL, counted)
		switch {
		case problem == "":
		case migration.Version < backlinkMarksVersion:
			t.Errorf("migration %s rewrites a relation the backlink count reads: %s; it is numbered below the count's first migration and %s does not list it, "+
				"so where it applies before the count's triggers on every database, make that list again (its header says how)", migration.Name, problem, migrationsBeforeTheBacklinkCount)
		default:
			t.Errorf("migration %s rewrites a relation the backlink count reads: %s", migration.Name, problem)
		}
	}

	for _, control := range []struct {
		file string
		// refusal is a word the census's problem must hold, "" for a file it admits.
		refusal string
	}{
		{"marks-before-and-after.sql", ""},
		{"lacks-the-first-call.sql", "before none of its statements"},
		{"lacks-the-last-call.sql", "last statement"},
		{"first-call-after-a-change.sql", "before none of its statements"},
	} {
		text, err := os.ReadFile(filepath.Join("testdata", "backlink_rewrites", control.file))
		if err != nil {
			t.Fatalf("read the control %s: %v", control.file, err)
		}
		rewrites := ""
		for _, statement := range pgmigrate.Statements(string(text)) {
			if rewrites == "" {
				rewrites = backlinkStatementRewrites(statement, counted)
			}
		}
		if rewrites == "" {
			t.Errorf("the control %s replaces issue_links, and the census reads no rewrite of a counted relation in it", control.file)
		}
		problem := backlinkRewriteProblem(string(text), counted)
		switch {
		case control.refusal == "" && problem != "":
			t.Errorf("the census refuses the control %s, which marks every issue before its first change and as its last statement: %s", control.file, problem)
		case control.refusal != "" && !strings.Contains(problem, control.refusal):
			t.Errorf("the census answers %q of the control %s, want a refusal naming %q", problem, control.file, control.refusal)
		}
	}
}

// Text naming the marking function is not an executed call at either required position.
func TestTheRewriteCensusCountsOnlyStandaloneMarkingCalls(t *testing.T) {
	t.Parallel()
	counted := map[string]bool{"issue_links": true}
	const mark = `select public.issue_backlink_mark_every_issue('issue_links replaced')`
	rewrite := func(before, after string) string {
		return before + ";\ndrop table public.issue_links;\n" + after + ";"
	}
	t.Run("standalone", func(t *testing.T) {
		t.Parallel()
		// Comments are SQL whitespace; a quoted reason can itself hold escaped quotes.
		before := `select /* before the rewrite */ public.issue_backlink_mark_every_issue('the ''old'' keys')`
		after := `SELECT "public"."issue_backlink_mark_every_issue"('the new keys')`
		if problem := backlinkRewriteProblem(rewrite(before, after), counted); problem != "" {
			t.Errorf("the census refuses two standalone marking calls: %s", problem)
		}
	})
	for _, control := range []struct{ name, statement string }{
		{"quoted-text", `select 'public.issue_backlink_mark_every_issue(''not run'')'`},
		{"unexecuted-body", `create function unused_issue_backlink_mark() returns void language sql as $body$ select public.issue_backlink_mark_every_issue('not run'); $body$`},
		{"suppressed-call", `select public.issue_backlink_mark_every_issue('not run') where false`},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			for _, site := range []struct{ name, before, after string }{
				{"first", control.statement, mark},
				{"last", mark, control.statement},
			} {
				t.Run(site.name, func(t *testing.T) {
					t.Parallel()
					if problem := backlinkRewriteProblem(rewrite(site.before, site.after), counted); problem == "" {
						t.Errorf("the census accepts %s at the %s marking position, want the migration rejected", control.name, site.name)
					}
				})
			}
		})
	}
}
