//go:build !race

// The guard is static, as issue_route_writer_guard_test.go's is: it reads the repository's source,
// so the race detector adds nothing to it.

package api

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// searchLabelColumns names, for each table whose rows decide the project label of an item's row of
// search_items (store.searchItemSources), the columns that decide it: the project of an issue or a
// document, the issue or the document a comment, an ask or a message hangs on, and a project's or
// an issue's key. A search scoped to a project tests that label before its owner probes
// (searchBM25Label).
var searchLabelColumns = map[string][]string{
	"issues":    {"project_key", "key"},
	"artifacts": {"project_key"},
	"comments":  {"issue_key", "artifact_id"},
	"asks":      {"issue_key", "artifact_id", "block_artifact_id"},
	"messages":  {"issue_key"},
	"projects":  {"key"},
}

// searchLabelUpdate matches the head of an update of one of those tables, lower-cased with its
// whitespace collapsed, up to its set; searchLabelSetEnd ends its set list.
var (
	searchLabelUpdate = regexp.MustCompile(`\bupdate (?:only )?(?:public\.)?(issues|artifacts|comments|asks|messages|projects)\b(?: (?:as )?\w+)? set `)
	searchLabelSetEnd = regexp.MustCompile(`\b(?:where|from|returning)\b|;`)
)

// searchLabelColumnWrite matches, for each table, an entry of a set list that writes one of its
// columns in searchLabelColumns.
var searchLabelColumnWrite = func() map[string]*regexp.Regexp {
	writes := make(map[string]*regexp.Regexp, len(searchLabelColumns))
	for table, columns := range searchLabelColumns {
		writes[table] = regexp.MustCompile(`(?:^|, ?)(?:\w+\.)?(?:` + strings.Join(columns, "|") + `) ?=`)
	}
	return writes
}()

// movesSearchLabel reports whether statement, lower-cased with its whitespace collapsed, holds an
// update whose set list writes a column of searchLabelColumns: a move of an item search_items holds,
// or of its owner, to another owner, which could leave its project label behind. An insert creates
// an item and moves none.
func movesSearchLabel(statement string) bool {
	for _, at := range searchLabelUpdate.FindAllStringSubmatchIndex(statement, -1) {
		list := statement[at[1]:]
		if end := searchLabelSetEnd.FindStringIndex(list); end != nil {
			list = list[:end[0]]
		}
		if searchLabelColumnWrite[statement[at[2]:at[3]]].MatchString(list) {
			return true
		}
	}
	return false
}

// searchLabelSetCalls names each call in file of a function named set whose first argument is a
// string literal naming a column of searchLabelColumns: the SET-list builder an update assembles at
// run time (issue_patch.go's set(column, value), joined into `update issues set ...`), which the
// statement scan reads only as `update issues set , ...`. routeSetCalls reads the same shape.
func searchLabelSetCalls(file *ast.File) []string {
	guarded := map[string]bool{}
	for _, columns := range searchLabelColumns {
		for _, column := range columns {
			guarded[column] = true
		}
	}
	var columns []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "set" {
			if value, ok := goStringLiteral(call.Args[0]); ok && guarded[value] {
				columns = append(columns, value)
			}
		}
		return true
	})
	return columns
}

// searchLabelMoveAllowed names each place that writes one of those columns and why it moves no item
// to another project: for Go source the module-relative file and the function that holds the
// statement, as the module scan assembles it, and for every other file the file, read as text.
var searchLabelMoveAllowed = map[string]string{
	// moveRows points a restored ask at its block in the spec of the same issue it was asked on
	// (issueRestore.spec is that issue's), so the ask's project stays the issue's.
	"internal/dispatch/docs/decision_restore.go: moveRows": "an ask moves to a block of its own issue's spec",
	// The migration that added artifacts.project_key fills the new column from each artifact's
	// issue, the project it already belonged to, long before search_items existed (20261201082431).
	"internal/dispatch/store/migrations/0009_project_artifacts.up.sql": "fills a new column with the project an artifact already had",
}

// TestNothingMovesASearchItemToAnotherProject holds what a search scoped to a project rests on
// when it tests an item's project label before its owner probes: the label search_items holds is
// the project of the item's owner when the item was written, and nothing moves an item, or its
// owner, to another project afterwards (api/project_scope.go: no route writes project_key or
// issue_key), so the label is the owner's project for every row. The guard holds that to the envoy
// module: no Go statement and no other file of it (SQL, shell, Python, TypeScript, JavaScript;
// migrations, seeds and scripts included) may write a column that decides an item's owner, but the
// places searchLabelMoveAllowed names with their reason. A move belongs behind the same rule: write a
// queue row of search_items_queue for each moved item in its transaction, which the worker takes
// under the search items lock, or have every reader of the label read the moved items live, as the
// term picker reads a queued item's row live (pickRelatedTerms), then name it here. A relabel of
// search_items in the move's transaction would write search_items in a person's write, outside that
// lock (TestNoRouteReachesAWriteOfSearchItems).
func TestNothingMovesASearchItemToAnotherProject(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	var offences []string
	seen := map[string]bool{}
	// note records a move at where: seen where searchLabelMoveAllowed names it, an offence otherwise.
	note := func(where, offence string) {
		if _, allowed := searchLabelMoveAllowed[where]; allowed {
			seen[where] = true
			return
		}
		offences = append(offences, offence)
	}
	for _, source := range sources {
		path := moduleRelative(source.path)
		for _, located := range sqlStatementsByFunction(source.file, constants) {
			if movesSearchLabel(located.statement) {
				where := path + ": " + cmp.Or(located.function, located.value)
				note(where, where+": "+located.statement)
			}
		}
		for _, column := range searchLabelSetCalls(source.file) {
			offences = append(offences, path+": set(\""+column+"\", ...)")
		}
	}
	scanned := readModuleText(t, func(path, text string) {
		if filepath.Ext(path) != ".go" && movesSearchLabel(text) {
			note(path, path)
		}
	})
	if len(offences) > 0 {
		t.Fatalf("these move an item search_items holds, or its owner, to another owner:\n\t%s\n"+
			"A search scoped to a project tests the item's project label first, so a move that leaves the "+
			"label behind hides the item from its new project's searches. Write a row of search_items_queue "+
			"for each moved item in the move's transaction, which the worker takes under the search items "+
			"lock and relabels from, or have every reader of the label read the moved items live, as the term "+
			"picker reads a queued item's row live (pickRelatedTerms): a relabel "+
			"of search_items in the move would write it in a person's write, outside that lock. Then name "+
			"the writer in searchLabelMoveAllowed.",
			strings.Join(offences, "\n\t"))
	}
	for where := range searchLabelMoveAllowed {
		if !seen[where] {
			t.Errorf("searchLabelMoveAllowed names %s, which the scan no longer sees writing an owner: remove it", where)
		}
	}
	if len(sources) < 500 || scanned < 500 {
		t.Fatalf("the module scan parsed %d Go files and read %d files as text, want the module: %s is not its root",
			len(sources), scanned, moduleRoot)
	}
	t.Logf("%d Go files of the module parsed and %d files read as text; the writers allowed are %v", len(sources), scanned, searchLabelMoveAllowed)
}

// TestTheSearchLabelGuardSeesAPlantedMove plants a move in each shape the guard reads and checks it
// is seen, and that what it must not count is not: an insert, an update of another column, and a
// read of an owner.
func TestTheSearchLabelGuardSeesAPlantedMove(t *testing.T) {
	t.Parallel()
	planted := `package planted

func move(tx tx, key string) error {
	_, err := tx.Exec(ctx, ` + "`" + `
		UPDATE issues
		   SET project_key = $2, updated_at = now()
		 WHERE key = $1` + "`" + `, key, "OTHER")
	return err
}
`
	file, err := parser.ParseFile(token.NewFileSet(), "planted.go", planted, 0)
	if err != nil {
		t.Fatal(err)
	}
	if statements := sqlStatements(file, map[string]string{}); !slices.ContainsFunc(statements, movesSearchLabel) {
		t.Fatalf("the planted Go update reads as %q, none of which the guard counts as a move", statements)
	}
	builder, err := parser.ParseFile(token.NewFileSet(), "planted_patch.go", `package planted

func patch(sets []string, set func(string, any)) {
	set("title", "Renamed")
	set("project_key", "OTHER")
}
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := searchLabelSetCalls(builder); !slices.Equal(got, []string{"project_key"}) {
		t.Errorf("the guard reads the planted SET-list builder's guarded columns as %q, want project_key alone", got)
	}
	for _, text := range []string{
		"update artifacts a set project_key = $2 where a.id = $1;",
		"update comments set artifact_id = $2 where id = $1;",
		"update asks as k set block_artifact_id = $3, block_id = $2 where k.id = $1;",
		"update only messages set issue_key = $2 where id = $1;",
		"update projects set key = 'NEW' where key = 'OLD';",
		"update public.issues set key = 'B-1' where key = $1;",
	} {
		if !movesSearchLabel(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")) {
			t.Errorf("the guard does not count %q as a move", text)
		}
	}
	for _, text := range []string{
		"insert into issues (key, project_key, title) values ('A-1', 'A', 'x');",
		"update issues set title = $2 where key = $1;",
		"update comments set body = $2, edited_at = now() where id = $1;",
		"select project_key from issues where key = $1;",
		"update projects set owner = $2 where key = $1;",
		"update artifacts set issue_key = $2 where id = $1;",
	} {
		if movesSearchLabel(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")) {
			t.Errorf("the guard counts %q as a move", text)
		}
	}
}
