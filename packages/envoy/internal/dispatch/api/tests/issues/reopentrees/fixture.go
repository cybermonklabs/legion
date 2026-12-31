//go:build testhooks

package reopentrees

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	// TemplateName is the template database the fixture action leaves on its server, in the
	// snapshot //bazel/postgres:server_dispatch_reopen starts from.
	TemplateName = "reopen_authority_trees"
	// RowsEnv names the runfiles path of the file of the rows the API path wrote (WriteRows), which
	// the postgres_dispatch_reopen service gives the test.
	RowsEnv = "DISPATCH_REOPEN_TREES_ROWS"
	// RowsOutEnv names the file the fixture action has BuildFixture write those rows to.
	RowsOutEnv = "DISPATCH_REOPEN_TREES_ROWS_OUT"
	// LivePrefix begins the titles of the trees RequireLiveTreesAsRestored files.
	LivePrefix = "live check: "
)

// Restore returns a store on a new database cloned from the fixture's template, dropped after t
// ends. It skips t where no test database is set, as every Postgres-backed test here does, and fails
// t where the target gives it no rows file (RowsEnv): the case runs on the fixture alone.
func Restore(t *testing.T) *store.Store {
	t.Helper()
	storetest.SkipWithoutDatabase(t)
	rowsPath(t)
	return storetest.OpenSnapshotTemplate(t, TemplateName)
}

// RequireRowsAsWritten fails t, with the rows that differ, unless database holds every row of every
// table and sequence that the API path wrote, as the fixture action read them (RowsEnv), and no
// other: each column of each row, each copy of a row, and each relation. Restore's clone is a copy
// of the action's database, so no field differs by design.
func RequireRowsAsWritten(t *testing.T, database *store.Store) {
	t.Helper()
	path := rowsPath(t)
	want, err := LoadRows(path)
	if err != nil {
		t.Fatalf("read the rows the API path wrote: %v", err)
	}
	got, err := ReadRows(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the restored rows: %v", err)
	}
	if diff := Diff(want, got, PrimaryKeys(t.Context(), database)); diff != "" {
		t.Fatalf("the database restored from %s does not hold the rows the API path wrote (%s):\n%s", TemplateName, filepath.Base(path), diff)
	}
	rows := 0
	for _, relation := range got {
		rows += len(relation.Rows)
	}
	t.Logf("the database restored from %s holds the %d rows of %d relations that the API path wrote", TemplateName, rows, len(got))
}

// rowsPath is the file RowsEnv names: a runfiles path under RUNFILES_DIR or TEST_SRCDIR, or an
// absolute path.
func rowsPath(t *testing.T) string {
	t.Helper()
	path := os.Getenv(RowsEnv)
	if path == "" {
		t.Fatalf("%s is unset: this case restores the trees that //bazel/postgres:dispatch_reopen_snapshot filed, which the postgres_dispatch_reopen service of its Bazel target gives it", RowsEnv)
	}
	if filepath.IsAbs(path) {
		return path
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" {
		t.Fatalf("%s names the runfile %s, and neither RUNFILES_DIR nor TEST_SRCDIR is set", RowsEnv, path)
	}
	return filepath.Join(root, filepath.FromSlash(path))
}

// Restored holds the keys of each row's tree in a restored database, by the row's label.
type Restored map[string]Keys

// restoredIssue is an issue of a restored database, as ReadRestored reads it.
type restoredIssue struct {
	key, project, status string
	parent               *string
}

// ReadRestored reads the keys of each row's tree from database, which holds the trees and no other
// issue, and fails t unless each tree has its row's shape: its issues' projects, their parents and
// the statuses Build left them at.
func ReadRestored(t *testing.T, database *store.Store) Restored {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select key, title, project_key, status, parent_key from issues`)
	if err != nil {
		t.Fatalf("read the restored issues: %v", err)
	}
	byTitle := map[string]restoredIssue{}
	for rows.Next() {
		var issue restoredIssue
		var title string
		if err := rows.Scan(&issue.key, &title, &issue.project, &issue.status, &issue.parent); err != nil {
			rows.Close()
			t.Fatalf("read the restored issues: %v", err)
		}
		if held, ok := byTitle[title]; ok {
			rows.Close()
			t.Fatalf("the restored issues %s and %s are both titled %q", held.key, issue.key, title)
		}
		byTitle[title] = issue
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the restored issues: %v", err)
	}
	restored := Restored{}
	var problems []string
	issues := 0
	for _, row := range Rows() {
		keys, held, err := treeOf(byTitle, row)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		restored[row.Label()] = keys
		issues += held
	}
	if len(problems) > 0 {
		t.Fatalf("the restored trees do not have their rows' shapes:\n%s", strings.Join(problems, "\n"))
	}
	if len(byTitle) != issues {
		t.Fatalf("the restored database holds %d issues, and the %d trees of the rows hold %d", len(byTitle), len(restored), issues)
	}
	return restored
}

// treeOf answers the keys of row's tree in byTitle and how many issues it holds, or why the tree is
// not the one Build files for row.
func treeOf(byTitle map[string]restoredIssue, row Row) (Keys, int, error) {
	label := row.Label()
	issue := func(role, project, status string, parent *string) (restoredIssue, error) {
		found, ok := byTitle[label+" "+role]
		switch {
		case !ok:
			return found, fmt.Errorf("%s: no restored issue is its %s", label, role)
		case found.project != project || found.status != status || deref(found.parent) != deref(parent):
			return found, fmt.Errorf("%s: its %s %s is in %s at %s under %q, want %s at %s under %q",
				label, role, found.key, found.project, found.status, deref(found.parent), project, status, deref(parent))
		}
		return found, nil
	}
	parent, err := issue("parent", row.Tree.ParentProject, row.Tree.ParentStatus, nil)
	if err != nil {
		return Keys{}, 0, err
	}
	keys := Keys{Parent: parent.key}
	held := 2
	if row.Tree.ParentProject != row.Tree.ChildProject {
		middle, err := issue("middle", row.Tree.ChildProject, "done", &keys.Parent)
		if err != nil {
			return Keys{}, 0, err
		}
		keys.Middle = middle.key
		held++
	} else if middle, ok := byTitle[label+" middle"]; ok {
		return Keys{}, 0, fmt.Errorf("%s: its parent and child are in one project, and %s is its middle", label, middle.key)
	}
	under := keys.Under()
	child, err := issue("child", row.Tree.ChildProject, "done", &under)
	if err != nil {
		return Keys{}, 0, err
	}
	keys.Child = child.key
	return keys, held, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
