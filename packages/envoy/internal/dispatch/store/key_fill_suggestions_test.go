package store

import (
	"slices"
	"testing"
)

// TestASuggestionFromBeforeTheNodesHadKeysTakesThoseOfItsNode stores a suggestion under the stamp of the content stages. The
// control runs every fill but the last.
func TestASuggestionFromBeforeTheNodesHadKeysTakesThoseOfItsNode(t *testing.T) {
	t.Parallel()
	const beforeTheJoinedStamps = 20261227143658
	database := openMigratedTestStore(t, beforeTheJoinedStamps)
	for _, project := range []string{"HOME", "SOURCE"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
		values ('note', 'suggested-node', 'note', 'project', 'live', 'SOURCE', now(), '{"kind":"user","id":"carol"}', 0)`)
	changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
		values ('issue', 'HOME-1', 'session', 'writer', 'related', 1, 'note', 'suggested-node')`)
	migrateAbove(t, database, beforeTheJoinedStamps, latestVersion)
	const held = `select concat_ws(' ', project_key, target_project_keys) from write_suggestions`
	contentWant(t, database, held, "HOME {}")
	fills := rowSecurityKeyFills()
	last := len(fills) - 1
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, slices.Clone(fills[:last])); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, held, "HOME {}")
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, held, "HOME {SOURCE}")
}
