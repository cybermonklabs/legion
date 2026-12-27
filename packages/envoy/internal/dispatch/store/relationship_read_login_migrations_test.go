package store

import "testing"

var relationshipReadMigrations = []relationshipReadMigration{
	{
		name: "20261225190405_delivery_relationships.up.sql",
		grants: []relationshipReadColumns{
			{"delivery_pull_requests", "deploy_id, deploy_merge_sha, deploy_attributed_at"},
			{"merge_bot_marks", "repo, kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal"},
			{"merge_bot_queue_reads", "entries"},
		},
		control: relationshipReadColumns{"merge_bot_marks", "half_cursor_ordinal"},
	},
	{
		name: "20261225191803_delivery_source_keys.up.sql",
		grants: []relationshipReadColumns{
			{"ci_check_runs", "target_project_keys"},
			{"ci_check_suites", "target_project_keys"},
			{"ci_commit_statuses", "target_project_keys"},
			{"ci_workflow_jobs", "target_project_keys"},
			{"ci_workflow_runs", "target_project_keys"},
			{"ci_merged_head_runs", "target_project_key"},
			{"delivery_changes", "target_project_key"},
			{"delivery_pull_requests", "target_project_key"},
			{"delivery_run_jobs", "target_project_key"},
			{"delivery_run_warnings", "target_project_key"},
			{"delivery_runs", "target_project_key"},
			{"deploys", "target_project_key"},
		},
		control: relationshipReadColumns{"ci_check_runs", "target_project_keys"},
	},
	{
		name: "20261225191957_merge_relationship_keys.up.sql",
		grants: []relationshipReadColumns{
			{"merge_bot_outcomes", "target_project_key"},
			{"merge_bot_pull_request_claims", "target_project_key"},
			{"merge_bot_staging_left", "target_project_key"},
			{"merge_bot_tells", "target_project_key"},
			{"merge_bot_tree_checks", "target_project_keys"},
			{"merge_window_events", "target_project_key"},
			{"merge_window_label_writes", "target_project_key"},
			{"merge_window_stack_lending", "target_project_keys"},
		},
		control: relationshipReadColumns{"merge_bot_tree_checks", "target_project_keys"},
	},
	{
		name: "20261225191958_pull_request_relationship_keys.up.sql",
		grants: []relationshipReadColumns{
			{"pull_request_attribution_moves", "target_project_keys"},
			{"pull_request_event_window_checks", "target_project_key"},
			{"pull_request_former_heads", "target_project_key"},
			{"pull_request_heads", "target_project_key"},
			{"pull_request_link_reads", "target_project_key"},
			{"pull_request_reads_owed", "target_project_key"},
			{"pull_request_reviews", "target_project_key"},
			{"pull_request_window_checks", "target_project_key"},
			{"pull_request_window_facts", "target_project_key"},
			{"pull_request_window_files", "target_project_key"},
		},
		control: relationshipReadColumns{"pull_request_attribution_moves", "target_project_keys"},
	},
	{
		name: "20261225195419_graph_backlink_source_readers.up.sql",
		grants: []relationshipReadColumns{
			{"backlink_counts", "source_restricted"},
		},
		control: relationshipReadColumns{"backlink_counts", "source_restricted"},
	},
}

func TestRelationshipAdditiveMigrationsPreserveReadLoginColumns(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261225190404, relationshipReadMigrations[:4])
}

func TestBacklinkSourceReaderMigrationPreservesReadLoginColumn(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261225195418, relationshipReadMigrations[4:])
}
