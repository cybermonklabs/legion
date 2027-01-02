//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestRetainedRepositoryMappingMetadataKeepsItsStoredProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "repo_projects", map[string]any{"repo": "example/" + project, "project": project})
	}
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "repo_projects")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), `select t.project, k.key_project, (`+metadata.Placement.RowProject+`), (`+metadata.Complete+`)
		from public.repo_projects t cross join lateral (`+metadata.ExpectedKeys+`) k order by t.project`)
	if err != nil {
		t.Fatal(err)
	}
	type heldMapping struct {
		Project   string
		Expected  string
		Placement string
		Complete  bool
	}
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[heldMapping])
	if err != nil {
		t.Fatal(err)
	}
	want := []heldMapping{{"ALPHA", "ALPHA", "ALPHA", true}, {"BETA", "BETA", "BETA", true}}
	if !slices.Equal(held, want) {
		t.Fatalf("retained mapping protection = %+v, want %+v", held, want)
	}
	predicate, err := RowSecurityPredicate(RowSecurityClasses, "repo_projects", "t", RowSecurityViewer{
		Projects: "$1::text[]", Open: "false", Parties: "'{}'::text[]",
	})
	if err != nil {
		t.Fatal(err)
	}
	var projects []string
	if err := database.Pool.QueryRow(t.Context(), `select array(select t.project from public.repo_projects t where `+predicate+` order by t.project)`, []string{"ALPHA"}).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(projects, []string{"ALPHA"}) {
		t.Fatalf("stored-project predicate admits %v, want ALPHA without BETA", projects)
	}
	metadata, err = RowSecurityMetadataFor(RowSecurityClasses, "pull_request_heads")
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Placement.RowProject != "null::text" || strings.Contains(metadata.ExpectedKeys, "repo_projects") ||
		slices.ContainsFunc(metadata.Columns, func(column RowSecurityColumn) bool { return column.Name == "project_key" || column.Name == "owner" }) {
		t.Fatalf("retained mapping metadata authorized repository-derived ownership: %+v", metadata)
	}
}
