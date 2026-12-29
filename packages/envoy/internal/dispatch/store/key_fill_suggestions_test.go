package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// storeSuggestedNote stores an issue of NOTEHOME whose writer was shown a note of NOTESOURCE.
func storeSuggestedNote(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"NOTEHOME", "NOTESOURCE"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "NOTEHOME-1", "project_key": "NOTEHOME"})
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
		values ('note', 'suggested-node', 'note', 'project', 'live', 'NOTESOURCE', now(), '{"kind":"user","id":"carol"}', 0)`)
	changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
		values ('issue', 'NOTEHOME-1', 'session', 'writer', 'related', 1, 'note', 'suggested-node')`)
}

// TestASuggestionFromBeforeTheNodesHadKeysTakesThoseOfItsNode stores a suggestion under the stamp of the content stages. The
// control runs every fill but the last.
func TestASuggestionFromBeforeTheNodesHadKeysTakesThoseOfItsNode(t *testing.T) {
	t.Parallel()
	const beforeTheJoinedStamps = 20261227143658
	database := openMigratedTestStore(t, beforeTheJoinedStamps)
	storeSuggestedNote(t, database)
	migrateAbove(t, database, beforeTheJoinedStamps, latestVersion)
	const held = `select concat_ws(' ', project_key, target_project_keys) from write_suggestions`
	contentWant(t, database, held, "NOTEHOME {}")
	fills := rowSecurityKeyFills()
	last := len(fills) - 1
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, slices.Clone(fills[:last])); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, held, "NOTEHOME {}")
	if err := database.FillKeys(testwait.Context(t), discardLog); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, held, "NOTEHOME {NOTESOURCE}")
}
