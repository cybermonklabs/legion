package store

import (
	"context"
	"strings"
	"testing"
)

// Every kind of write on every table that carries a kept trigger, all of them enabled; the tables of
// the older upkeep are compared whole. "own" is the table that the statement itself writes.
func TestScratchNoKindOfWriteReachesTheOlderTablesOnceSwitched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, upkeepSwitchFunctionsVersion)
	seedSwitchProject(t, store)
	switchExec(t, store.Pool, switchFixture)
	switchExec(t, store.Pool, `insert into search_coverage_counts (kind, model, matched, dead, items)
		select k, '', false, false, 7 from unnest(array['document_version','document_block','comment_block','message_block','ask_part',
			'component','result','handoff','issue']) k on conflict (kind, model, matched, dead) do update set items = 7`)
	old := []string{"embeddings", "search_coverage_issues", "search_coverage_deltas", "search_coverage_counts", "search_upkeep_state"}
	checkResult := olderTriggerWrites["search_coverage_check_results_insert"].statement
	const bareIssue = `insert into issues (key, project_key, number, title, created_by, rank)
		values ('SWIT-3', 'SWIT', 3, 'A bare issue', '{"kind":"user","id":"alice"}', 'U3')`
	prepare := map[string][]string{
		"issues delete": {bareIssue},
	}
	writes := []struct{ name, own, statement string }{
		{"issues insert", "", switchIssueWrite},
		{"issues update title", "", `update issues set title = 'Another title' where key = 'SWIT-1'`},
		{"issues update created_at", "", `update issues set created_at = created_at - interval '1 day' where key = 'SWIT-1'`},
		{"issues delete", "", `delete from issues where key = 'SWIT-3'`},
		{"issues truncate", "", `truncate issues cascade`},
		{"artifacts update is_primary", "", `update artifacts set is_primary = false`},
		{"artifacts truncate", "", `truncate artifacts cascade`},
		{"artifact_versions insert", "", switchVersionWrite},
		{"artifact_versions update markdown", "", `update artifact_versions set markdown = 'Changed in place.'`},
		{"artifact_versions delete", "", `delete from artifact_versions`},
		{"artifact_versions truncate", "", `truncate artifact_versions cascade`},
		{"embeddings insert", "embeddings", olderTriggerWrites["search_coverage_embeddings_insert"].statement},
		{"embeddings update", "embeddings", olderTriggerWrites["search_coverage_embeddings_update"].statement},
		{"embeddings delete", "embeddings", `delete from embeddings`},
		{"embeddings truncate", "embeddings", `truncate embeddings`},
		{"components insert", "", olderTriggerWrites["search_coverage_components_insert"].statement},
		{"components delete", "", `delete from components`},
		{"components truncate", "", `truncate components cascade`},
		{"check_results insert", "", checkResult},
		{"check_results delete", "", `delete from check_results`},
		{"check_results truncate", "", `truncate check_results cascade`},
		{"handoffs insert", "", olderTriggerWrites["search_coverage_handoffs_insert"].statement},
		{"handoffs delete", "", `delete from handoffs`},
		{"handoffs truncate", "", `truncate handoffs cascade`},
		{"search_coverage_issues insert", "search_coverage_issues", olderTriggerWrites["search_coverage_issue_classes"].statement},
		{"search_coverage_issues update", "search_coverage_issues", `update search_coverage_issues set matched = not matched, has_text = true`},
		{"search_coverage_issues delete", "search_coverage_issues", `delete from search_coverage_issues`},
		{"server_processes insert", "", registerOlderProcess},
	}
	reached := map[string]bool{}
	for _, write := range writes {
		for _, switched := range []bool{false, true} {
			name := write.name + ", switched=false"
			if switched {
				name = write.name + ", switched=true"
			}
			t.Run(name, func(t *testing.T) {
				tx, err := store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				for _, statement := range prepare[write.name] {
					switchExec(t, tx, statement)
				}
				if switched {
					switchExec(t, tx, activateUpkeep)
				}
				read := func(table string) string {
					var text string
					if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(r) order by to_jsonb(r)::text), '[]')::text from `+table+` r`).Scan(&text); err != nil {
						t.Fatalf("read %s: %v", table, err)
					}
					return text
				}
				before := map[string]string{}
				for _, table := range old {
					before[table] = read(table)
				}
				marks := func() string {
					var text string
					if err := tx.QueryRow(ctx, `select coalesce(string_agg(source || ' ' || n, ', ' order by source), 'none') from (
						select source, count(*) n from search_upkeep_marks where xid = pg_current_xact_id() group by source) m`).Scan(&text); err != nil {
						t.Fatalf("read the marks: %v", err)
					}
					return text
				}
				marked := marks()
				switchExec(t, tx, write.statement)
				t.Logf("switched=%t %s: marks of this transaction %s, then %s", switched, write.name, marked, marks())
				var changed []string
				for _, table := range old {
					if table != write.own && read(table) != before[table] {
						changed = append(changed, table)
						reached[table] = reached[table] || !switched
					}
				}
				t.Logf("changed: %s", strings.Join(changed, " "))
				if switched && len(changed) > 0 {
					t.Errorf("%s changed %s after the switch", write.name, strings.Join(changed, " "))
				}
				if !switched && len(changed) == 0 {
					t.Errorf("%s reached no table of the older upkeep before the switch, so it proves nothing after it", write.name)
				}
			})
		}
	}
	for _, table := range old {
		if !reached[table] {
			t.Errorf("no write reached %s before the switch", table)
		}
	}
}
