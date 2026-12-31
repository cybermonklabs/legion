package store

import (
	"context"
	"slices"
	"testing"
)

func TestAFilingsChangeNeedsItsFilingProjectBesideItsIssue(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	for _, project := range []string{"FILER", "HOME"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	plant(t, database, "delivery_changes", map[string]any{"seq": 1, "kind": "issue_filings", "repo": "FILER", "ref": "HOME-1"})
	registered := classes["delivery_changes"]
	issueOnly := registered
	issueOnly.Targets = slices.DeleteFunc(slices.Clone(registered.Targets), func(parent RowSecurityParent) bool { return parent.Table == "projects" })
	for _, targets := range []struct {
		name  string
		table RowSecurityTable
		want  string
	}{
		{"the registered targets", registered, `["FILER", "HOME"]`},
		{"the issue's target alone", issueOnly, `["HOME"]`},
	} {
		classes["delivery_changes"] = targets.table
		expression, err := classes.targetOfRow("delivery_changes", false, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", targets.name, err)
		}
		var held string
		if err := database.Pool.QueryRow(context.Background(), `select coalesce(to_jsonb(`+expression+`)::text, 'unknown') from delivery_changes t where t.seq = 1`).Scan(&held); err != nil {
			t.Fatalf("read %s: %v", targets.name, err)
		}
		if held != targets.want {
			t.Errorf("%s of a filing by FILER of HOME-1 are %s, want %s", targets.name, held, targets.want)
		}
	}
}
