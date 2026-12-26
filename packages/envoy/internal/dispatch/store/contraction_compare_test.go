package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const contractionStartStagingSQL = `select not exists (
    select 1 from (
        select base_sha, members, started_mode, ended_mode
        from public.merge_bot_stagings
        where repo = $1 and ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict')
        order by ended_at desc, id desc limit 1
    ) e
    where e.base_sha = $2 and ($4 <> 'land' or (e.started_mode = 'land' and e.ended_mode = 'land'))
        and (select jsonb_agg(jsonb_build_array(m->'number', m->'head') order by ord)
            from jsonb_array_elements(e.members) with ordinality x(m, ord)) =
        (select jsonb_agg(jsonb_build_array(m->'number', m->'head') order by ord)
            from jsonb_array_elements($3::jsonb) with ordinality x(m, ord))
)`

const contractionCompareFixtureSQL = `insert into public.deploys
    (id, repo, program, commit_sha, deployed_at, source, recorded_by) values
    (101, 'acme/widgets', 'dispatch', repeat('a', 40), '2026-12-24 11:00:00+00', 'route', '{"kind":"system","id":"contraction-compare"}'),
    (102, 'acme/gadgets', 'dispatch', repeat('b', 40), '2026-12-24 11:00:01+00', 'route', '{"kind":"system","id":"contraction-compare"}');
insert into public.pull_request_deploys (repo, number, deploy_id, merge_sha, attributed_at) values
    ('acme/widgets', 7, 101, 'merge-seven', '2026-12-24 12:00:00.123456+00'),
    ('acme/gadgets', 9, 102, 'preserved-merge-nine', '2026-12-24 12:00:01.654321+00');
insert into public.delivery_pull_requests (repo, number, title, url, author, merge_commit_sha) values
    ('Acme/Widgets', 7, 'seven', 'https://example.com/7', 'author', 'merge-seven'),
    ('acme/gadgets', 9, 'nine', 'https://example.com/9', 'author', 'different-current-merge'),
    ('acme/widgets', 8, 'unattributed', 'https://example.com/8', 'author', 'merge-eight');
insert into public.merge_bot_judgements (repo, judgement) values ('acme/widgets', 41), ('acme/gadgets', 0);
insert into public.merge_bot_outcome_claims (repo, claimed_at) values
    ('acme/widgets', '2026-12-24 12:01:00.111111+00'), ('acme/gadgets', '2026-12-24 12:01:01.222222+00');
insert into public.merge_bot_staging_claims (repo, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal) values
    ('acme/widgets', '2026-12-24 12:02:00.111111+00', '2026-12-24 12:02:01.333333+00', '00000000-0000-0000-0000-000000000001', 2),
    ('acme/gadgets', '2026-12-24 12:02:02.222222+00', null, null, null);
insert into public.merge_bot_tree_claims (repo, claimed_at) values
    ('acme/widgets', '2026-12-24 12:03:00.111111+00'), ('acme/gadgets', '2026-12-24 12:03:01.222222+00');
insert into public.merge_window_queues (repo, read_at, entries) values
    ('acme/widgets', '2026-12-24 12:04:02.222222+00', '[{"number":7,"head":"head-seven","position":1,"state":"AWAITING_CHECKS","group":"group-a","against_held":true},{"number":8,"head":"head-eight","position":2,"state":"QUEUED","group":"group-b"},{"position":3,"state":"QUEUED","group":"group-a"}]'),
    ('acme/gadgets', '2026-12-24 12:04:01.111111+00', '[]');
insert into public.merge_bot_queue_reads (repo, read_at, groups) values
    ('acme/widgets', '2026-12-24 12:04:00+00', '[]'),
    ('acme/widgets', '2026-12-24 12:04:01.111111+00', '[{"entries":[{"number":6,"head":"old-head","position":1}]}]'),
    ('acme/widgets', '2026-12-24 12:04:02.222222+00', '[{"group_sha":"unfilled-history","entries":[]}]');
insert into public.merge_bot_stagings
    (repo, id, group_id, base_sha, members, sha, commits, ended_at, verdict, started_mode, ended_mode) values
    ('acme/widgets', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', 'base', '[{"number":7,"head":"head-seven","rank":{"known":true}},{"number":8,"head":"head-eight","lower":7}]', 'built-one', '[]', '2026-12-24 12:05:00+00', 'passed', 'stage', 'stage'),
    ('acme/widgets', '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000002', 'base', '[{"number":8,"head":"head-eight"},{"number":7,"head":"head-seven"}]', 'built-two', '[]', '2026-12-24 12:05:01+00', 'leaves', 'stage', 'stage'),
    ('acme/gadgets', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000003', 'base', '[{"number":9,"head":"unbuilt"}]', null, '[]', null, null, null, null),
    ('acme/gadgets', '00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000004', 'base', '[]', 'built-empty', '[]', '2026-12-24 12:05:02+00', null, null, null),
    ('acme/widgets', '00000000-0000-0000-0000-000000000005', '00000000-0000-0000-0000-000000000005', 'base', '[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]', 'built-five', '[]', '2026-12-24 12:05:02+00', 'passed', 'land', 'land'),
    ('acme/widgets', '00000000-0000-0000-0000-000000000006', '00000000-0000-0000-0000-000000000006', 'base', '[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]', 'built-six', '[]', '2026-12-24 12:05:02+00', 'passed', 'stage', 'stage'),
    ('acme/widgets', '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000007', 'base', '[{"number":70,"head":"unreadable"}]', null, '[]', '2026-12-24 12:05:03+00', 'unknown', null, null);`

func TestContractionComparisonPreservesMergedRecordsOrderAndPrefixes(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, 20261224044413)
	if _, err := db.Pool.Exec(t.Context(), contractionCompareFixtureSQL); err != nil {
		t.Fatalf("seed pre-cutover comparison fixture: %v", err)
	}
	for _, migration := range []string{
		"20261225190405_delivery_relationships.up.sql",
		"20261225193811_merge_bot_member_keys.up.sql",
	} {
		applyMigrationFile(t, db, migration)
	}
	var filled int64
	for {
		var written int64
		if err := db.Pool.QueryRow(t.Context(), `select public.delivery_fill_deploys(500)`).Scan(&written); err != nil {
			t.Fatalf("fill delivery deploy attributions: %v", err)
		}
		filled += written
		if written == 0 {
			break
		}
	}
	if filled != 2 {
		t.Fatalf("filled deploy attributions = %d; want 2", filled)
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into public.merge_bot_queue_reads (repo, read_at, groups, entries) values
		('acme/widgets', '2026-12-24 12:04:01.111111+00', '[{"entries":[{"number":6,"head":"old-head","position":1}]}]', '[{"number":6,"head":"old-head","position":1,"state":"QUEUED"}]'),
		('acme/widgets', '2026-12-24 12:04:03+00', '[]', null)
		on conflict (repo, read_at) do update set groups = excluded.groups, entries = excluded.entries`); err != nil {
		t.Fatalf("seed non-latest queue history: %v", err)
	}

	positive := []ContractionComparisonCount{
		{Comparison: "deploy_attributions", OldRows: 2, ReplacementRows: 2},
		{Comparison: "latest_queue", OldRows: 2, ReplacementRows: 2},
		{Comparison: "markers", OldRows: 8, ReplacementRows: 8},
		{Comparison: "queue_groups", OldRows: 3, ReplacementRows: 3},
		{Comparison: "staging_prefix_lookups", OldRows: 4, ReplacementRows: 4},
		{Comparison: "staging_prefixes", OldRows: 8, ReplacementRows: 8},
	}
	t.Run("equivalent", func(t *testing.T) {
		tx := contractionComparisonTx(t, db, pgx.ReadOnly)
		assertContractionComparisons(t, tx, positive)
		for _, tc := range []struct {
			name, base, members, mode string
			wantAllow                 bool
		}{
			{"same_members_in_stage", "base", `[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]`, "stage", false},
			{"same_members_in_land_after_stage_tiebreak", "base", `[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]`, "land", true},
			{"reordered_members", "base", `[{"number":8,"head":"head-eight"},{"number":7,"head":"head-seven"}]`, "stage", true},
			{"prefix_only_not_whole", "base", `[{"number":7,"head":"head-seven"}]`, "stage", true},
			{"different_base", "other-base", `[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]`, "stage", true},
			{"metadata_not_member_identity", "base", `[{"number":7,"head":"head-seven","rank":{"known":false}},{"number":8,"head":"head-eight","lower":99}]`, "stage", false},
		} {
			var allow bool
			if err := tx.QueryRow(t.Context(), contractionStartStagingSQL, "acme/widgets", tc.base, tc.members, tc.mode).Scan(&allow); err != nil || allow != tc.wantAllow {
				t.Fatalf("StartStaging %s = %t, %v; want %t", tc.name, allow, err, tc.wantAllow)
			}
		}
	})

	t.Run("serializable", func(t *testing.T) {
		tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(t.Context(), `set local search_path = pg_catalog, public`); err != nil {
			t.Fatal(err)
		}
		assertContractionComparisons(t, tx, positive)
	})

	t.Run("requires_one_transaction", func(t *testing.T) {
		got, err := ReadContractionComparison(t.Context(), db.Pool)
		if !errors.Is(err, ErrContractionComparisonUnavailable) || !reflect.DeepEqual(got, ContractionComparisonSnapshot{}) {
			t.Fatalf("comparison outside a transaction = %+v, %v; want no observation and refusal", got, err)
		}
	})

	for _, refusal := range []struct {
		name    string
		options pgx.TxOptions
		setup   string
	}{
		{"read_committed", pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}, ""},
		{"read_write", pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadWrite}, ""},
		{"unstable_search_path", pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, "set local search_path = public, pg_catalog"},
		{"not_owner", pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, "set local role pg_read_all_data"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			tx, err := db.Pool.BeginTx(t.Context(), refusal.options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if _, err := tx.Exec(t.Context(), `set local search_path = pg_catalog, public`); err != nil {
				t.Fatal(err)
			}
			if refusal.setup != "" {
				if _, err := tx.Exec(t.Context(), refusal.setup); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ReadContractionComparison(t.Context(), tx)
			if !errors.Is(err, ErrContractionComparisonUnavailable) || !reflect.DeepEqual(got, ContractionComparisonSnapshot{}) {
				t.Fatalf("unsafe comparison = %+v, %v; want no observation and refusal", got, err)
			}
		})
	}

	t.Run("missing_relations", func(t *testing.T) {
		empty := openEmptyTestStore(t)
		tx := contractionComparisonTx(t, empty, pgx.ReadOnly)
		got, err := ReadContractionComparison(t.Context(), tx)
		if !errors.Is(err, ErrContractionComparisonUnavailable) || !reflect.DeepEqual(got, ContractionComparisonSnapshot{}) {
			t.Fatalf("comparison without source or replacement tables = %+v, %v; want no observation and refusal", got, err)
		}
	})

	for _, refusal := range []struct {
		name, mutation string
	}{
		{"missing_old_table_api", `alter table public.merge_bot_tree_claims rename to contraction_hidden_tree_claims`},
		{"missing_replacement_table_api", `alter table public.merge_bot_marks rename to contraction_hidden_marks`},
		{"missing_replacement_column_api", `alter table public.merge_bot_queue_reads rename column entries to contraction_hidden_entries`},
		{"missing_member_keys_function_api", `alter function public.merge_bot_member_keys(jsonb) rename to contraction_hidden_member_keys`},
		{"missing_queue_groups_function_api", `alter function public.merge_window_queue_groups(jsonb) rename to contraction_hidden_queue_groups`},
		{"wrong_table_owner_api", `alter table public.merge_bot_tree_claims owner to pg_database_owner`},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			incomplete := openMigratedTestStore(t, 20261224044413)
			applyMigrationFile(t, incomplete, "20261225190405_delivery_relationships.up.sql")
			applyMigrationFile(t, incomplete, "20261225193811_merge_bot_member_keys.up.sql")
			if _, err := incomplete.Pool.Exec(t.Context(), refusal.mutation); err != nil {
				t.Fatal(err)
			}
			tx := contractionComparisonTx(t, incomplete, pgx.ReadOnly)
			got, err := ReadContractionComparison(t.Context(), tx)
			if err == nil || !reflect.DeepEqual(got, ContractionComparisonSnapshot{}) {
				t.Fatalf("incomplete comparison = %+v, %v; want no observation and refusal", got, err)
			}
		})
	}

	controls := []struct {
		name        string
		mutation    string
		comparisons []ContractionComparisonCount
	}{
		{"deploy_sha", `update public.delivery_pull_requests set deploy_merge_sha = 'wrong' where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 2, 1, 1}}},
		{"deploy_sha_not_invented_from_merge_commit", `update public.delivery_pull_requests set deploy_merge_sha = null where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 2, 1, 1}}},
		{"deploy_attribution_microsecond", `update public.delivery_pull_requests set deploy_attributed_at = deploy_attributed_at + interval '1 microsecond' where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 2, 1, 1}}},
		{"deploy_attribution_not_invented", `update public.delivery_pull_requests set deploy_attributed_at = null where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 2, 1, 1}}},
		{"deploy_identity", `update public.delivery_pull_requests set deploy_id = 102 where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 2, 1, 1}}},
		{"deploy_case_collision", `insert into public.delivery_pull_requests (repo,number,title,url,author,deploy_id,deploy_merge_sha,deploy_attributed_at) select 'acme/widgets',number,title,url,author,deploy_id,deploy_merge_sha,deploy_attributed_at from public.delivery_pull_requests where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 3, 0, 1}}},
		{"deploy_missing", `update public.delivery_pull_requests set deploy_id = null where number = 7`, []ContractionComparisonCount{{"deploy_attributions", 2, 1, 1, 0}}},
		{"deploy_unmatched_old", `insert into public.pull_request_deploys (repo, number, deploy_id, merge_sha, attributed_at) values ('acme/orphan', 99, 101, 'orphan-sha', '2026-12-24 12:00:02+00')`, []ContractionComparisonCount{{"deploy_attributions", 3, 2, 1, 0}}},
		{"judgement", `update public.merge_bot_marks set judgement = 42 where repo = 'acme/widgets' and kind = 'judgement'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"outcome_claim_time", `update public.merge_bot_marks set claimed_at = claimed_at + interval '1 microsecond' where repo = 'acme/widgets' and kind = 'outcome'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"staging_claim_time", `update public.merge_bot_marks set claimed_at = claimed_at + interval '1 microsecond' where repo = 'acme/widgets' and kind = 'staging'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"half_cursor_time", `update public.merge_bot_marks set half_cursor_at = half_cursor_at + interval '1 microsecond' where repo = 'acme/widgets' and kind = 'staging'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"half_cursor_id", `update public.merge_bot_marks set half_cursor_id = '00000000-0000-0000-0000-000000000002' where repo = 'acme/widgets' and kind = 'staging'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"half_cursor_ordinal", `update public.merge_bot_marks set half_cursor_ordinal = 1 where repo = 'acme/widgets' and kind = 'staging'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"half_cursor_null", `update public.merge_bot_marks set half_cursor_ordinal = null where repo = 'acme/widgets' and kind = 'staging'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"tree_claim_time", `update public.merge_bot_marks set claimed_at = claimed_at + interval '1 microsecond' where repo = 'acme/widgets' and kind = 'tree'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"marker_unexpected_field", `update public.merge_bot_marks set half_cursor_ordinal = 99 where repo = 'acme/widgets' and kind = 'tree'`, []ContractionComparisonCount{{"markers", 8, 8, 1, 1}}},
		{"queue_array_order", `update public.merge_bot_queue_reads set entries = jsonb_build_array(entries->1, entries->0, entries->2) where repo = 'acme/widgets' and read_at = '2026-12-24 12:04:02.222222+00'`, []ContractionComparisonCount{{"latest_queue", 2, 2, 1, 1}, {"queue_groups", 3, 3, 1, 1}}},
		{"queue_position", `update public.merge_bot_queue_reads set entries = jsonb_set(entries, '{0,position}', '99') where repo = 'acme/widgets' and read_at = '2026-12-24 12:04:02.222222+00'`, []ContractionComparisonCount{{"latest_queue", 2, 2, 1, 1}, {"queue_groups", 3, 3, 1, 1}}},
		{"queue_state", `update public.merge_bot_queue_reads set entries = jsonb_set(entries, '{0,state}', '"FAILED"') where repo = 'acme/widgets' and read_at = '2026-12-24 12:04:02.222222+00'`, []ContractionComparisonCount{{"latest_queue", 2, 2, 1, 1}}},
		{"queue_against_held", `update public.merge_bot_queue_reads set entries = jsonb_set(entries, '{0,against_held}', 'false') where repo = 'acme/widgets' and read_at = '2026-12-24 12:04:02.222222+00'`, []ContractionComparisonCount{{"latest_queue", 2, 2, 1, 1}}},
		{"queue_group", `update public.merge_bot_queue_reads set entries = jsonb_set(entries, '{0,group}', '"other-group"') where repo = 'acme/widgets' and read_at = '2026-12-24 12:04:02.222222+00'`, []ContractionComparisonCount{{"latest_queue", 2, 2, 1, 1}, {"queue_groups", 3, 3, 1, 1}}},
		{"queue_read_time", `update public.merge_bot_queue_reads set read_at = read_at + interval '1 microsecond' where repo = 'acme/widgets' and read_at = '2026-12-24 12:04:02.222222+00'`, []ContractionComparisonCount{{"latest_queue", 2, 2, 1, 1}}},
		{"queue_reverse_answer", `delete from public.merge_window_queues where repo = 'acme/gadgets'`, []ContractionComparisonCount{{"latest_queue", 1, 2, 0, 1}}},
		{"prefix_key", `update public.merge_bot_staging_prefixes set prefix_key = '[[7, "wrong"]]' where staging = '00000000-0000-0000-0000-000000000001' and prefix_length = 1`, []ContractionComparisonCount{{"staging_prefix_lookups", 5, 5, 2, 2}, {"staging_prefixes", 8, 8, 1, 1}}},
		{"prefix_length", `update public.merge_bot_staging_prefixes set prefix_length = 99 where staging = '00000000-0000-0000-0000-000000000001' and prefix_length = 1`, []ContractionComparisonCount{{"staging_prefixes", 8, 8, 1, 1}}},
		{"prefix_whole", `update public.merge_bot_staging_prefixes set is_whole = true where staging = '00000000-0000-0000-0000-000000000006' and prefix_length = 1`, []ContractionComparisonCount{{"staging_prefix_lookups", 4, 4, 1, 1}, {"staging_prefixes", 8, 8, 1, 1}}},
		{"prefix_reverse_answer", `delete from public.merge_bot_staging_prefixes where staging = '00000000-0000-0000-0000-000000000001' and prefix_length = 1`, []ContractionComparisonCount{{"staging_prefix_lookups", 4, 4, 1, 1}, {"staging_prefixes", 7, 8, 0, 1}}},
		{"prefix_unbuilt_staging", `insert into public.merge_bot_staging_prefixes (repo,prefix_key,staging,prefix_length,is_whole) values ('acme/gadgets','[[9, "unbuilt"]]','00000000-0000-0000-0000-000000000003',1,true)`, []ContractionComparisonCount{{"staging_prefix_lookups", 5, 5, 1, 1}, {"staging_prefixes", 9, 8, 1, 0}}},
		{"prefix_member_order", `update public.merge_bot_stagings set members = jsonb_build_array(members->1, members->0) where id = '00000000-0000-0000-0000-000000000006'`, []ContractionComparisonCount{{"staging_prefix_lookups", 4, 4, 4, 4}, {"staging_prefixes", 8, 8, 2, 2}}},
		{"member_keys_function", `create or replace function public.merge_bot_member_keys(members jsonb) returns text[] language sql immutable parallel safe as $$ select '{}'::text[] $$`, []ContractionComparisonCount{{"staging_prefix_lookups", 4, 4, 4, 4}, {"staging_prefixes", 8, 0, 8, 0}}},
		{"queue_groups_helper", `create or replace function public.merge_window_queue_groups(p_entries jsonb) returns jsonb language sql immutable parallel safe as $$ select '[]'::jsonb $$`, []ContractionComparisonCount{{"queue_groups", 3, 3, 2, 2}}},
		{"queue_groups_function", `update public.merge_bot_queue_reads set groups = '[]' where entries <> '[]'::jsonb`, []ContractionComparisonCount{{"queue_groups", 3, 3, 2, 2}}},
	}
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			tx := contractionComparisonTx(t, db, pgx.ReadWrite)
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				t.Fatalf("disable mirror triggers for independent mutation: %v", err)
			}
			if _, err := tx.Exec(t.Context(), control.mutation); err != nil {
				t.Fatalf("apply independent mutation: %v", err)
			}
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = origin`); err != nil {
				t.Fatalf("restore trigger mode before comparison: %v", err)
			}
			want := append([]ContractionComparisonCount(nil), positive...)
			for _, changed := range control.comparisons {
				for i := range want {
					if want[i].Comparison == changed.Comparison {
						want[i] = changed
					}
				}
			}
			assertContractionQueryComparisons(t, tx, want)
		})
	}

	t.Run("latest_ended_mode_and_tiebreak", func(t *testing.T) {
		tx := contractionComparisonTx(t, db, pgx.ReadWrite)
		if _, err := tx.Exec(t.Context(), `delete from public.merge_bot_stagings where id = '00000000-0000-0000-0000-000000000006'`); err != nil {
			t.Fatal(err)
		}
		var allow bool
		if err := tx.QueryRow(t.Context(), contractionStartStagingSQL, "acme/widgets", "base", `[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]`, "land").Scan(&allow); err != nil || allow {
			t.Fatalf("StartStaging in land after land-ended staging = %t, %v; want false", allow, err)
		}
		if _, err := tx.Exec(t.Context(), `update public.merge_bot_stagings set ended_mode = 'drain' where id = '00000000-0000-0000-0000-000000000005'`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), contractionStartStagingSQL, "acme/widgets", "base", `[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]`, "land").Scan(&allow); err != nil || !allow {
			t.Fatalf("StartStaging in land after drain-ended staging = %t, %v; want true", allow, err)
		}
	})

	t.Run("latest_unbuilt_result", func(t *testing.T) {
		tx := contractionComparisonTx(t, db, pgx.ReadWrite)
		if _, err := tx.Exec(t.Context(), `insert into public.merge_bot_stagings
			(repo, id, group_id, base_sha, members, commits, ended_at, verdict, started_mode, ended_mode)
			values ('acme/widgets', '00000000-0000-0000-0000-000000000008',
				'00000000-0000-0000-0000-000000000008', 'base', '[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]',
				'[]', '2026-12-24 12:05:04+00', 'conflict', 'stage', 'stage')`); err != nil {
			t.Fatal(err)
		}
		assertContractionQueryComparisons(t, tx, positive)
		var allow bool
		if err := tx.QueryRow(t.Context(), contractionStartStagingSQL, "acme/widgets", "base", `[{"number":7,"head":"head-seven"},{"number":8,"head":"head-eight"}]`, "stage").Scan(&allow); err != nil || allow {
			t.Fatalf("StartStaging after unbuilt conflict = %t, %v; want false", allow, err)
		}
		if err := tx.QueryRow(t.Context(), contractionStartStagingSQL, "acme/widgets", "base", `[{"number":8,"head":"head-eight"},{"number":7,"head":"head-seven"}]`, "stage").Scan(&allow); err != nil || !allow {
			t.Fatalf("StartStaging matching an older ended staging = %t, %v; want true", allow, err)
		}
	})

	for _, refusal := range []struct {
		name, mutation, code string
	}{
		{"missing_old_table", `drop table public.merge_bot_tree_claims`, "42P01"},
		{"missing_replacement_column", `drop trigger merge_bot_queue_reads_mirror on public.merge_bot_queue_reads; alter table public.merge_bot_queue_reads drop column entries`, "42703"},
		{"missing_member_keys_function", `drop function public.merge_bot_member_keys(jsonb)`, "42883"},
		{"missing_queue_groups_function", `drop function public.merge_window_queue_groups(jsonb)`, "42883"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			tx := contractionComparisonTx(t, db, pgx.ReadWrite)
			if _, err := tx.Exec(t.Context(), refusal.mutation); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(t.Context(), contractionCompareSQL, pgx.QueryExecModeExec)
			if err == nil {
				rows.Close()
				err = rows.Err()
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != refusal.code {
				t.Fatalf("comparison without its required input = %v, want SQLSTATE %s", err, refusal.code)
			}
		})
	}
}

func contractionComparisonTx(t *testing.T, db *Store, mode pgx.TxAccessMode) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: mode})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `set local search_path = pg_catalog, public; set local row_security = off; set local time zone 'UTC'`); err != nil {
		t.Fatal(err)
	}
	return tx
}

func assertContractionComparisons(t *testing.T, tx pgx.Tx, want []ContractionComparisonCount) {
	t.Helper()
	got, err := ReadContractionComparison(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Counts, want) {
		t.Fatalf("comparison counts = %+v, want %+v", got.Counts, want)
	}
	var database, snapshot, effectiveUser, login string
	var oid uint32
	if err := tx.QueryRow(t.Context(), `select current_database(), pg_current_snapshot()::text, current_user, session_user,
		(select oid from pg_catalog.pg_database where datname = current_database())`).Scan(
		&database, &snapshot, &effectiveUser, &login, &oid); err != nil {
		t.Fatal(err)
	}
	if got.Database != database || got.DatabaseOID != oid || got.Snapshot != snapshot ||
		got.EffectiveUser != effectiveUser || got.Login != login || got.ObservedAt.IsZero() ||
		got.TransactionStartedAt.IsZero() || got.ServerStartedAt.IsZero() || got.ServerVersion == "" ||
		got.SearchPath != "pg_catalog, public" ||
		got.TransactionIsolation != "repeatable read" && got.TransactionIsolation != "serializable" {
		t.Fatalf("comparison identity = %+v; want this database, snapshot, users and observation times", got)
	}
}

func assertContractionQueryComparisons(t *testing.T, tx pgx.Tx, want []ContractionComparisonCount) {
	t.Helper()
	rows, err := tx.Query(t.Context(), contractionCompareSQL, pgx.QueryExecModeExec)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ContractionComparisonCount])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("comparison counts = %+v, want %+v", got, want)
	}
}
