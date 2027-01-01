//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func relationshipRepositoryMappingKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:              "retained-repository-project",
		Tables:            []string{"repo_projects"},
		MoveNotApplicable: "repo_projects.project is the original NOT NULL project identity, not a project inherited from a repository owner or writing credential.",
		Seed: func(t *testing.T, database *Store) {
			graphRelationshipExec(t, database.Pool, `
				insert into projects (key, name, default_assignee, owner, visibility)
				values ('MAPVISIBLE', 'Visible mapping', 'mapper', 'mapper', 'public'),
				       ('MAPHIDDEN', 'Hidden mapping', 'mapper', 'mapper', 'private');
				insert into repo_projects (repo, project, created_by) values
					('example/visible', 'MAPVISIBLE', '{"kind":"user","id":"mapper"}'),
					('example/hidden', 'MAPHIDDEN', '{"kind":"user","id":"mapper"}');
			`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			graphRelationshipExec(t, database.Pool, `update repo_projects set is_default = true`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			t.Helper()
			rows, err := database.Pool.Query(t.Context(), `select concat_ws(' ', repo, project) from public.repo_projects order by repo`)
			if err != nil {
				t.Fatal(err)
			}
			mappings, err := pgx.CollectRows(rows, pgx.RowTo[string])
			wantMappings := []string{"example/hidden MAPHIDDEN", "example/visible MAPVISIBLE"}
			if err != nil || !slices.Equal(mappings, wantMappings) {
				t.Errorf("%s: retained mapping identities=%v (%v), want %v", phase, mappings, err, wantMappings)
			}
			var defaults int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from repo_projects where is_default`).Scan(&defaults); err != nil {
				t.Fatal(err)
			}
			wantDefaults := 0
			if phase == "old-write" {
				wantDefaults = 2
			}
			if defaults != wantDefaults {
				t.Errorf("%s: retained default mappings=%d, want %d", phase, defaults, wantDefaults)
			}
			predicate, err := RowSecurityPredicate(RowSecurityClasses, "repo_projects", "t", RowSecurityViewer{
				Projects: "$1::text[]", Open: "false", Parties: "'{}'::text[]",
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, control := range []struct {
				projects []string
				want     []string
			}{
				{[]string{"MAPVISIBLE"}, []string{"example/visible"}},
				{[]string{"MAPHIDDEN"}, []string{"example/hidden"}},
				{[]string{"MAPHIDDEN", "MAPVISIBLE"}, []string{"example/hidden", "example/visible"}},
				{nil, nil},
			} {
				tx := graphRelationshipViewerOpen(t, database, strings.Join(control.projects, ","), false)
				var role string
				if err := tx.QueryRow(t.Context(), `select current_user::text`).Scan(&role); err != nil || role != RequestRole {
					t.Fatalf("retained mapping predicate role=%q (%v), want %s", role, err, RequestRole)
				}
				rows, err := tx.Query(t.Context(), `select t.repo from public.repo_projects t where `+predicate+` order by t.repo`, control.projects)
				if err != nil {
					t.Fatal(err)
				}
				held, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || !slices.Equal(held, control.want) {
					t.Errorf("%s: stored-project predicate for viewer %q reads retained mappings %v (%v), want %v", phase, control.projects, held, err, control.want)
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
}
