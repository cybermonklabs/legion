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
			{"branch_commits", "project_key, owner, parties"},
			{"ci_check_map_heads", "project_key, owner, parties"},
			{"ci_check_maps", "project_key, owner, parties"},
			{"ci_check_runs", "project_key, owner, parties, target_project_keys"},
			{"ci_check_suites", "project_key, owner, parties, target_project_keys"},
			{"ci_commit_statuses", "project_key, owner, parties, target_project_keys"},
			{"ci_workflow_jobs", "project_key, owner, parties, target_project_keys"},
			{"ci_workflow_runs", "project_key, owner, parties, target_project_keys"},
			{"ci_merged_head_runs", "project_key, owner, parties, target_project_key"},
			{"commit_holds", "project_key, owner, parties"},
			{"commit_pull_reads", "project_key, owner, parties"},
			{"delivery_changes", "project_key, owner, parties, target_project_key"},
			{"delivery_pull_requests", "project_key, owner, parties, target_project_key"},
			{"delivery_run_jobs", "project_key, owner, parties, target_project_key"},
			{"delivery_run_warnings", "project_key, owner, parties, target_project_key"},
			{"delivery_runs", "project_key, owner, parties, target_project_key"},
			{"delivery_session_group_members", "project_key, owner, parties"},
			{"deploys", "project_key, owner, parties, target_project_key"},
		},
		control: relationshipReadColumns{"ci_check_runs", "target_project_keys"},
	},
	{
		name: "20261225191957_merge_relationship_keys.up.sql",
		grants: []relationshipReadColumns{
			{"merge_bot_groups", "project_key, owner, parties"},
			{"merge_bot_merges", "project_key, owner, parties"},
			{"merge_bot_queue_reads", "project_key, owner, parties"},
			{"merge_bot_run_causes", "project_key, owner, parties"},
			{"merge_bot_staging_cancels", "project_key, owner, parties"},
			{"merge_bot_staging_pushes", "project_key, owner, parties"},
			{"merge_bot_stagings", "project_key, owner, parties"},
			{"merge_bot_outcomes", "project_key, owner, parties, target_project_key"},
			{"merge_bot_pull_request_claims", "project_key, owner, parties, target_project_key"},
			{"merge_bot_staging_left", "project_key, owner, parties, target_project_key"},
			{"merge_bot_tells", "project_key, owner, parties, target_project_key"},
			{"merge_bot_tree_checks", "project_key, owner, parties, target_project_keys"},
			{"merge_window_code_owners", "project_key, owner, parties"},
			{"merge_window_merge_groups", "project_key, owner, parties"},
			{"merge_window_repositories", "project_key, owner, parties"},
			{"merge_window_events", "project_key, owner, parties, target_project_key"},
			{"merge_window_label_writes", "project_key, owner, parties, target_project_key"},
			{"merge_window_stack_lending", "project_key, owner, parties, target_project_keys"},
		},
		control: relationshipReadColumns{"merge_bot_tree_checks", "target_project_keys"},
	},
	{
		name: "20261225191958_pull_request_relationship_keys.up.sql",
		grants: []relationshipReadColumns{
			{"pull_request_attribution_moves", "project_key, owner, parties, target_project_keys"},
			{"pull_request_event_window_checks", "project_key, owner, parties, target_project_key"},
			{"pull_request_former_heads", "project_key, owner, parties, target_project_key"},
			{"pull_request_heads", "project_key, owner, parties, target_project_key"},
			{"pull_request_link_reads", "project_key, owner, parties, target_project_key"},
			{"pull_request_reads_owed", "project_key, owner, parties, target_project_key"},
			{"pull_request_reviews", "project_key, owner, parties, target_project_key"},
			{"pull_request_window_checks", "project_key, owner, parties, target_project_key"},
			{"pull_request_window_facts", "project_key, owner, parties, target_project_key"},
			{"pull_request_window_files", "project_key, owner, parties, target_project_key"},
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
