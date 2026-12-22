//go:build !race

// The guard is static: it reads the repository's files, so the race detector adds nothing to it.

package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/searchlabel"
)

// searchLabelMoveAllowed names each file of the module, other than its Go source, that writes a
// column that decides an item's project label (searchlabel.Columns), with why it moves no item to
// another project. The code-rule analyzer searchlabel holds the Go source, with its own list
// (searchlabel.Allowed).
var searchLabelMoveAllowed = map[string]string{
	// The migration that added artifacts.project_key fills the new column from each artifact's
	// issue, the project it already belonged to, long before search_items existed (20261201082431).
	"internal/dispatch/store/migrations/0009_project_artifacts.up.sql": "fills a new column with the project an artifact already had",
}

// TestNoMigrationOrScriptMovesASearchItemToAnotherProject holds what a search scoped to a project
// rests on when it tests an item's project label before its owner probes: the label search_items
// holds is the project of the item's owner when the item was written, and nothing moves an item, or
// its owner, to another project afterwards (api/project_scope.go: no route writes project_key or
// issue_key), so the label is the owner's project for every row. The code-rule analyzer
// searchlabel holds the module's Go code to that. This test holds every other file of the envoy
// module (SQL, shell, Python, TypeScript, JavaScript; migrations, seeds and scripts included, as
// moduleTextScanSkipped reads them) to it through the analyzer's own reading of a move
// (searchlabel.Moves): no file may write a column that decides an item's owner, but the files
// searchLabelMoveAllowed names with their reason. Its reading is first held to what it must and
// must not count as a move, so a pattern that missed one fails here. A move belongs behind the
// same rule: relabel the moved items' rows of search_items in its transaction, then name it here.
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
			"label behind hides the item from its new project's searches. Relabel the moved items' rows "+
			"of search_items in the move's transaction, then name the file in searchLabelMoveAllowed.",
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

// moduleTextScanSkipped says which files of the module the guard's text scan leaves out, and why:
// tests write rows directly on purpose, a fixture's or a red proof's; Go source is the code-rule
// analyzers' (internal/lint), which read each statement as the Go code assembles it; and documents
// and other data hold no writer.
func moduleTextScanSkipped(path string, entry fs.DirEntry) bool {
	if entry.IsDir() {
		return entry.Name() == "node_modules"
	}
	if strings.HasSuffix(path, "_test.go") || strings.Contains(entry.Name(), ".test.") {
		return true
	}
	switch filepath.Ext(path) {
	case ".sql", ".sh", ".py", ".ts", ".js":
		return false
	}
	return true
}

// readModuleText reads every file of the module the text scan reads (moduleTextScanSkipped) and
// hands read each one's module-relative path and its text, lower-cased with its whitespace
// collapsed. It answers how many files it read.
func readModuleText(t *testing.T, read func(path, text string)) int {
	t.Helper()
	scanned := 0
	if err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if moduleTextScanSkipped(path, entry) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		read(moduleRelative(path), sqlWhitespace.ReplaceAllString(strings.ToLower(string(text)), " "))
		return nil
	}); err != nil {
		t.Fatalf("scan the module: %v", err)
	}
	return scanned
}

// moduleRelative is a path under moduleRoot, relative to the module.
func moduleRelative(path string) string {
	return strings.TrimPrefix(filepath.ToSlash(path), "../../../")
}
