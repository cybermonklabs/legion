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

// backlinkMarksVersion is the migration that makes the backlink count's marks, the triggers that
// mark each write of what the count reads (20261207084500_backlink_counts). The census below holds
// every migration numbered after it.
const backlinkMarksVersion = 20261207084500

// backlinkMarkTrigger is a mark's insert trigger as a migration creates it, which names the
// relation it marks: the counted relations are the ones a migration gives such a trigger.
var backlinkMarkTrigger = regexp.MustCompile(`(?is)\bcreate\s+trigger\s+"?backlink_mark_\w+_insert"?\s+after\s+insert\s+on\s+(?:only\s+)?(?:"?public"?\.)?"?(\w+)"?`)

// backlinkMarkEveryIssueCall recognizes the standalone SELECT form migrations use, with a literal
// reason. Matching the whole statement excludes quoted text, unexecuted bodies and filtered calls.
// pgmigrate.Statements removes comments and the terminating semicolon before this match.
var backlinkMarkEveryIssueCall = regexp.MustCompile(`(?s)^(?i:select)\s+(?:(?:(?i:public)|"public")\s*\.\s*)?(?:(?i:backlink_mark_every_issue)|"backlink_mark_every_issue")\s*\(\s*'(?:[^']|'')*'\s*\)$`)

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

// backlinkCountedRelations is every relation migrations give a mark trigger of, from the
// migration that makes the marks on, by name.
func backlinkCountedRelations(migrations []pgmigrate.Migration) map[string]bool {
	counted := map[string]bool{}
	for _, migration := range migrations {
		if migration.Version < backlinkMarksVersion {
			continue
		}
		for _, match := range backlinkMarkTrigger.FindAllStringSubmatch(pgmigrate.WithoutComments(migration.SQL), -1) {
			counted[strings.ToLower(match[1])] = true
		}
	}
	return counted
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
// replaces or rewrites no counted relation, or where it calls backlink_mark_every_issue before its
// first statement that changes a counted relation and as its last statement; otherwise what it
// rewrites and which call it lacks.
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
		return fmt.Sprintf("%s, and calls backlink_mark_every_issue before none of its statements up to statement %d, its first change of a counted relation (%s), "+
			"so the keys the old relation names that the new one does not are marked by no call", rewrites, firstChange+1, strings.Join(firstChanged, ", "))
	case !backlinkMarkEveryIssueCall.MatchString(statements[len(statements)-1]):
		return rewrites + ", and its last statement is no call of backlink_mark_every_issue, so the keys only the new relation names are marked by no call"
	}
	return ""
}

// TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue is the census of R5's "a migration
// that replaces or rewrites a relation that the count reads, rather than writing it by DML, ends by
// marking every issue that the old or the new relation can name" (decision 17): every migration
// numbered after the one that makes the marks that drops a counted relation, renames one or a
// relation to a counted name, changes a column type of one, disables its triggers, or sets
// session_replication_role and changes one, fires none of that relation's mark triggers, so it
// must call backlink_mark_every_issue before its first statement that changes a counted relation,
// while the old relations name every key they can, and as its last statement, for every key the
// new ones name. The counted relations are the ones the migrations give a mark trigger of, read
// from them. Its controls are in testdata/backlink_rewrites: a replacement of issue_links with both
// calls, which it admits, and the same with no first call, with no last call, and with its first
// call after a change of issue_links, each of which it refuses.
func TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	counted := backlinkCountedRelations(migrations)
	var marking []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version == backlinkMarksVersion {
			marking = append(marking, migration)
		}
	}
	if len(marking) != 1 || len(backlinkCountedRelations(marking)) != 14 || !counted["issues"] || !counted["issue_links"] {
		t.Fatalf("the counted relations read from the migrations are %v, and migration %d's alone %d of them, want its 14, issues and issue_links among them",
			slices.Sorted(maps.Keys(counted)), backlinkMarksVersion, len(backlinkCountedRelations(marking)))
	}
	for _, migration := range migrations {
		if migration.Version <= backlinkMarksVersion {
			continue
		}
		if problem := backlinkRewriteProblem(migration.SQL, counted); problem != "" {
			t.Errorf("migration %d_%s rewrites a relation the backlink count reads: %s", migration.Version, migration.Name, problem)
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
	const mark = `select public.backlink_mark_every_issue('issue_links replaced')`
	rewrite := func(before, after string) string {
		return before + ";\ndrop table public.issue_links;\n" + after + ";"
	}
	t.Run("standalone", func(t *testing.T) {
		t.Parallel()
		// Comments are SQL whitespace; a quoted reason can itself hold escaped quotes.
		before := `select /* before the rewrite */ public.backlink_mark_every_issue('the ''old'' keys')`
		after := `SELECT "public"."backlink_mark_every_issue"('the new keys')`
		if problem := backlinkRewriteProblem(rewrite(before, after), counted); problem != "" {
			t.Errorf("the census refuses two standalone marking calls: %s", problem)
		}
	})
	for _, control := range []struct{ name, statement string }{
		{"quoted-text", `select 'public.backlink_mark_every_issue(''not run'')'`},
		{"unexecuted-body", `create function unused_backlink_mark() returns void language sql as $body$ select public.backlink_mark_every_issue('not run'); $body$`},
		{"suppressed-call", `select public.backlink_mark_every_issue('not run') where false`},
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
