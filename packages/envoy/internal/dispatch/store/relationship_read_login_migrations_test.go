package store

import (
	"regexp"
	"strings"
	"testing"
)

func relationshipReadMigrations(t *testing.T) []relationshipReadMigration {
	t.Helper()
	migrations := []relationshipReadMigration{
		{
			name:    "20261225190403_delivery_pull_request_deploys.up.sql",
			grants:  []relationshipReadColumns{{"delivery_pull_requests", "deploy_id, deploy_merge_sha, deploy_attributed_at"}},
			control: relationshipReadColumns{"delivery_pull_requests", "deploy_id"},
		},
		{
			name:    "20261225190404_merge_bot_queue_read_entries.up.sql",
			grants:  []relationshipReadColumns{{"merge_bot_queue_reads", "entries"}},
			control: relationshipReadColumns{"merge_bot_queue_reads", "entries"},
		},
		{
			name: "20261225190405_delivery_relationships.up.sql",
			grants: []relationshipReadColumns{
				{"merge_bot_marks", "repo, kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal"},
			},
			control: relationshipReadColumns{"merge_bot_marks", "half_cursor_ordinal"},
		},
	}
	stage, err := RowSecurityRepositoryColumnMigrations()
	if err != nil {
		t.Fatal(err)
	}
	changed := regexp.MustCompile(`(?m)^alter table "public"\."(\w+)"`)
	for _, migration := range stage {
		read := relationshipReadMigration{name: migration.Name + ".up.sql"}
		for _, table := range changed.FindAllStringSubmatch(migration.Up, -1) {
			if !repositoryRowRegistry[table[1]].sourceRuled() {
				continue
			}
			var columns []string
			for _, column := range rowSecurityStoredColumns(repositoryRowRegistry, table[1]) {
				columns = append(columns, column.Name)
			}
			read.grants = append(read.grants, relationshipReadColumns{table[1], strings.Join(columns, ", ")})
			read.control = relationshipReadColumns{table[1], "target_project_keys"}
		}
		if len(read.grants) != 0 {
			migrations = append(migrations, read)
		}
	}
	return migrations
}

func TestRelationshipAdditiveMigrationsPreserveReadLoginColumns(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261225190402, relationshipReadMigrations(t))
}

func TestBacklinkSourceReaderMigrationPreservesReadLoginColumn(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261225195418, []relationshipReadMigration{{
		name:    "20261225195419_graph_backlink_source_readers.up.sql",
		grants:  []relationshipReadColumns{{"backlink_counts", "source_restricted"}},
		control: relationshipReadColumns{"backlink_counts", "source_restricted"},
	}})
}
