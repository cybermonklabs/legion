//go:build !race

// The guard is static, as issue_route_writer_guard_test.go's is: it reads the repository's files,
// so the race detector adds nothing to it.

package api

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/searchlabel"
)

// searchLabelMoveAllowed names each file outside the Go source allowed to write an ownership
// column in searchlabel.Columns, and why that write is safe. The list protects both the search
// project label and the owner fields that historical session answers read from current rows.
// The analyzer checks Go source against searchlabel.Allowed.
var searchLabelMoveAllowed = map[string]string{
	// The migration that added artifacts.project_key fills the new column from each artifact's
	// issue, the project it already belonged to, long before search_items existed (20261201082431).
	"internal/dispatch/store/migrations/0009_project_artifacts.up.sql": "fills a new column with the project an artifact already had",
}

// TestNoMigrationOrScriptMovesASearchItemToAnotherProject checks that non-Go files preserve the
// ownership columns that project search and historical session answers rely on. A project move
// must write a search_items_queue row for each moved item in the same transaction, which the worker
// takes under the search items lock, or have every reader of the label read the moved items live, as
// pickRelatedTerms reads a queued item's row: a relabel of search_items in the move would write it in
// a person's write, outside that lock (the code-rule analyzer searchitemswriters). An artifact's
// session ID must stay fixed: the historical answer read uses it when the historical artifact row is
// missing.
// The test calls searchlabel.Moves, the same predicate the Go analyzer uses, and checks what
// it accepts and rejects before scanning the module's migrations, scripts and seeds.
func TestNoMigrationOrScriptMovesASearchItemToAnotherProject(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"update artifacts a set project_key = $2 where a.id = $1;",
		"update comments set artifact_id = $2 where id = $1;",
		"update asks as k set block_artifact_id = $3, block_id = $2 where k.id = $1;",
		"update only messages set issue_key = $2 where id = $1;",
		"update projects set key = 'NEW' where key = 'OLD';",
		"update public.issues set key = 'B-1' where key = $1;",
		"UPDATE issues\n   SET project_key = $2, updated_at = now()\n WHERE key = $1",
	} {
		if !searchlabel.Moves(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")) {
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
		if searchlabel.Moves(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")) {
			t.Errorf("the guard counts %q as a move", text)
		}
	}
	var offences []string
	seen := map[string]bool{}
	scanned := readModuleText(t, func(path, text string) {
		if !searchlabel.Moves(text) {
			return
		}
		if _, allowed := searchLabelMoveAllowed[path]; allowed {
			seen[path] = true
			return
		}
		offences = append(offences, path)
	})
	if len(offences) > 0 {
		t.Fatalf("these move an item search_items holds, or its owner, to another owner:\n\t%s\n"+
			"A search scoped to a project tests the item's project label first, so a move that leaves the "+
			"label behind hides the item from its new project's searches. Write a row of search_items_queue "+
			"for each moved item in the move's transaction, which the worker takes under the search items "+
			"lock and relabels from, or have every reader of the label read the moved items live, as the term "+
			"picker reads a queued item's row live (pickRelatedTerms): a relabel of search_items in the move "+
			"would write it in a person's write, outside that lock. Then name the file in searchLabelMoveAllowed.",
			strings.Join(offences, "\n\t"))
	}
	for path := range searchLabelMoveAllowed {
		if !seen[path] {
			t.Errorf("searchLabelMoveAllowed names %s, which the scan no longer sees writing an owner: remove it", path)
		}
	}
	if scanned < 500 {
		t.Fatalf("the module scan read %d files as text, want the module: %s is not its root", scanned, moduleRoot)
	}
	t.Logf("%d files of the module read as text; the files allowed are %v", scanned, searchLabelMoveAllowed)
}
