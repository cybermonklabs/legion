package store

import (
	"fmt"
	"testing"
)

const repositoryTargetColumns = "target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties"

func relationshipReadMigrations() []relationshipReadMigration {
	migrations := []relationshipReadMigration{
		{
			name:    "20261225190404_merge_bot_queue_read_entries.up.sql",
			grants:  []relationshipReadColumns{{"merge_bot_queue_reads", "entries"}},
			control: relationshipReadColumns{"merge_bot_queue_reads", "entries"},
		},
		{
			name: "20261225190405_delivery_relationships.up.sql",
			grants: []relationshipReadColumns{
				{"delivery_pull_requests", "deploy_id, deploy_merge_sha, deploy_attributed_at"},
				{"merge_bot_marks", "repo, kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal"},
			},
			control: relationshipReadColumns{"merge_bot_marks", "half_cursor_ordinal"},
		},
		{
			name: "20261225191803_repository_target_columns.up.sql",
			grants: []relationshipReadColumns{
				{"ci_check_runs", repositoryTargetColumns},
				{"ci_check_suites", repositoryTargetColumns},
				{"ci_commit_statuses", repositoryTargetColumns},
				{"ci_merged_head_runs", repositoryTargetColumns},
				{"ci_workflow_jobs", repositoryTargetColumns},
				{"ci_workflow_runs", repositoryTargetColumns},
				{"delivery_changes", repositoryTargetColumns},
				{"delivery_pull_requests", repositoryTargetColumns},
				{"delivery_run_jobs", repositoryTargetColumns},
				{"delivery_run_warnings", repositoryTargetColumns},
				{"delivery_runs", repositoryTargetColumns},
				{"deploys", repositoryTargetColumns},
				{"pull_request_attribution_moves", repositoryTargetColumns},
				{"pull_request_former_heads", repositoryTargetColumns},
				{"pull_request_link_reads", repositoryTargetColumns},
				{"pull_request_reads_owed", repositoryTargetColumns},
				{"pull_request_reviews", repositoryTargetColumns},
			},
			control: relationshipReadColumns{"ci_check_runs", "target_project_keys"},
		},
	}
	for index, table := range []string{
		"merge_bot_outcomes",
		"merge_bot_pull_request_claims",
		"merge_bot_staging_left",
		"merge_bot_tells",
		"merge_bot_tree_checks",
		"merge_window_events",
		"merge_window_label_writes",
		"merge_window_stack_lending",
		"pull_request_event_window_checks",
		"pull_request_heads",
		"pull_request_window_checks",
		"pull_request_window_facts",
		"pull_request_window_files",
	} {
		migrations = append(migrations, relationshipReadMigration{
			name:    fmt.Sprintf("202612251918%02d_repository_target_columns_%s.up.sql", index+4, table),
			grants:  []relationshipReadColumns{{table, repositoryTargetColumns}},
			control: relationshipReadColumns{table, "target_project_keys"},
		})
	}
	return migrations
}

func TestRelationshipAdditiveMigrationsPreserveReadLoginColumns(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261225190403, relationshipReadMigrations())
}

func TestBacklinkSourceReaderMigrationPreservesReadLoginColumn(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261225195418, []relationshipReadMigration{{
		name:    "20261225195419_graph_backlink_source_readers.up.sql",
		grants:  []relationshipReadColumns{{"backlink_counts", "source_restricted"}},
		control: relationshipReadColumns{"backlink_counts", "source_restricted"},
	}})
}
