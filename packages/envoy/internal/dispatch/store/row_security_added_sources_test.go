package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheKeyFillTakesTheRowsThatAnEarlierStampKeyed: a suggestion names a role of a project, which only the role's node
// tells. It got its keys from a release whose stamp did not read the nodes.
func TestTheKeyFillTakesTheRowsThatAnEarlierStampKeyed(t *testing.T) {
	t.Parallel()
	const nodesAreRead = 20261225204500
	database := openMigratedTestStore(t, nodesAreRead-1)
	seedContentProjects(t, database)
	for _, role := range []string{"legion-seedb-controller", "legion-seeda-controller"} {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('role', $1, 'agent', 'project', 'active', now(), '{"kind":"user","id":"carol"}', 0)`, role)
		changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
			values ('issue', 'KEYCASE-1', 'user', 'carol', 'related', 1, 'role', $1)`, role)
	}
	contentWant(t, database, `select string_agg(target_project_keys::text, ' ' order by suggested_id) from write_suggestions`, "{} {}")
	migrateAbove(t, database, nodesAreRead-1, latestVersion)
	changeRow(t, database, `update key_fill_control set paused = false`)
	fillRowSecurityKeys(t, database)
	contentWant(t, database, `select string_agg(target_project_keys::text, ' ' order by suggested_id) from write_suggestions`, "{SEEDA} {SEEDB}")
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, func(tx pgx.Tx) {
		var read string
		if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(suggested_id, ' ' order by suggested_id), '') from write_suggestions`).Scan(&read); err != nil {
			t.Fatal(err)
		}
		if read != "legion-seeda-controller" {
			t.Errorf("a person outside SEEDB reads the suggestions of %q, want the role of SEEDA alone", read)
		}
	})
}
