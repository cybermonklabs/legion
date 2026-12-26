package store

import "testing"

func TestGraphForwardMigrationPreservesNamedReaderColumns(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261226065702, []relationshipReadMigration{{
		name: "20261226074005_graph_reader_grants.up.sql",
		grants: []relationshipReadColumns{
			{"issue_resolved", "project_key"},
			{"priority_nodes", "project_key, owner, parties"},
			{"priority_tuples", "project_key, owner, parties, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties"},
			{"workflow_nodes", "project_key, owner, parties, writer_project, writer_person, writer_recorded, writer_decides, writer_project_known, writer_origin, recipient_project"},
		},
		control:         relationshipReadColumns{"priority_tuples", "copied_project_keys"},
		existingColumns: true,
	}})
}
