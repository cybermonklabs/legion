package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigratedContentStampsOldWritersAndRefusesMissingParents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	changeRow(t, database, `insert into messages (issue_key, author, body) values ('ALPHA-1', '{"kind":"user","id":"carol"}', 'old writer')`)
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from messages where body = 'old writer'`).Scan(&project); err != nil || project != "ALPHA" {
		t.Fatalf("old writer project = %q (%v), want ALPHA", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into messages (issue_key, author, body) values ('MISSING-1', '{"kind":"user","id":"carol"}', 'missing parent')`); err == nil {
		t.Fatal("a writer naming a missing issue was accepted")
	}
}

func TestGoingStoredContentRefusesMissingRequestsAndPlanRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, statement := range []string{
		`insert into going_request_sources (request_id, kind, item_id)
			values ('99000000-0000-4000-8000-000000000001', 'issue', 'MISSING-1')`,
		`insert into going_plan_landings (run_id, plan, row, step, call, answer)
			values ('99000000-0000-4000-8000-000000000001', 1, 0, 1, 1, '{"ok":true}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); !ReadSQLState(err).Is("23503") {
			t.Errorf("missing Going parent returned %v, want foreign_key_violation", err)
		}
	}
}

func TestMigratedQuotesKeepSourceProtectionInEventsAndDeliveries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	const source = "11111111-1111-4111-8111-111111111111"
	const reply = "22222222-2222-4222-8222-222222222222"
	changeRow(t, database, `insert into messages (id, author, target, body) values ($1, '{"kind":"session","id":"writer","project":"ALPHA"}', 'session:recipient', 'source')`, source)
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote) values ($1, '{"kind":"session","id":"writer","project":"BETA"}', 'session:recipient', 'reply', $2, 'source')`, reply, source)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'recipient', 'sent')`, reply)
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.created', '{"kind":"session","id":"writer","project":"BETA"}', jsonb_build_object('id', $1::text), false, 1)`, reply)
	for _, statement := range []string{
		`select target_project_keys from messages where id = '` + reply + `'`,
		`select target_project_keys from message_deliveries where message_id = '` + reply + `'`,
		`select target_project_keys from events where type = 'message.created'`,
	} {
		var targets []string
		if err := database.Pool.QueryRow(ctx, statement).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA"}) {
			t.Fatalf("%s: targets = %v (%v), want [ALPHA]", statement, targets, err)
		}
	}
}

func TestLiveTargetReplacementDropsOldProjectAndKeepsCopiedSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, key := range []string{"HOME", "ALPHA", "BETA", "COPY"} {
		plant(t, database, "projects", map[string]any{"key": key})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	changeRow(t, database, `insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_project_key, copied_project_keys)
		values ('issue', 'HOME-1', 'user', 'carol', 'related', 1, 'project', 'ALPHA', 'ALPHA', '{COPY}')`)
	changeRow(t, database, `update write_suggestions set suggested_id = 'BETA', suggested_project_key = 'BETA'`)
	var targets []string
	if err := database.Pool.QueryRow(context.Background(), `select target_project_keys from write_suggestions`).Scan(&targets); err != nil || !slices.Equal(targets, []string{"BETA", "COPY"}) {
		t.Fatalf("live target replacement retained %v (%v), want [BETA COPY]", targets, err)
	}
}

func TestCopiedOwnerProtectionIsConjoinedWithDestinationProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA", "visibility": "private", "owner": "alice"})
	changeRow(t, database, `insert into going_requests
		(author, project, words, ends_at, copied_owner_required, copied_parties)
		values ('{"kind":"user","id":"carol"}', 'ALPHA', 'copied owner words', now() + interval '1 hour', true, '{person:carol}')`)
	for _, row := range []struct {
		person string
		open   bool
		sees   string
		want   int
	}{
		{"carol", false, "ALPHA", 1},
		{"carol", false, "", 0},
		{"dave", false, "ALPHA", 0},
		{"dave", true, "ALPHA", 1},
		{"dave", true, "", 0},
	} {
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_open', $2, true), set_config('dispatch.viewer_sees', $3, true)`,
				row.person, map[bool]string{false: "false", true: "true"}[row.open], row.sees); err != nil {
				return err
			}
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from going_requests where words = 'copied owner words'`).Scan(&count); err != nil {
				return err
			}
			if count != row.want {
				t.Errorf("person=%s full=%t sees=%q reads %d rows, want %d", row.person, row.open, row.sees, count, row.want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestContentMaintenanceFunctionsRunAsOwnerAndStayPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, name := range []string{
		"block_grammar_owe", "item_blocks_owe", "search_items_queue_by_id",
		"issues_search_items_queue", "messages_search_items_queue", "document_search_items_queue",
		"meaning_vectors_owner_changed", "search_coverage_count_embeddings", "search_coverage_count_rows",
		"search_coverage_artifact_versions_refresh", "search_coverage_artifacts_refresh", "search_coverage_issue_classes",
		"search_coverage_issues_refresh", "comments_watermark", "comment_side_table_watermark",
		"check_states_owe_external_link",
		"events_issue_last_event_delete", "events_issue_last_event_insert", "events_issue_last_event_truncate",
		"issue_folds_truncate", "issue_folds_write", "issues_never_appended_truncate", "issues_never_appended_write",
	} {
		var definer, pinned, public bool
		if err := database.Pool.QueryRow(ctx, `select p.prosecdef,
				coalesce(p.proconfig, '{}') @> array['search_path=pg_catalog, public, pg_temp'],
				exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) granted
					where granted.grantee = 0 and granted.privilege_type = 'EXECUTE')
			from pg_proc p where p.oid = ('public.' || $1 || '()')::regprocedure`, name).Scan(&definer, &pinned, &public); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !definer || !pinned || public {
			t.Errorf("%s definer=%t pinned path=%t public execute=%t, want an owner-run function closed to PUBLIC", name, definer, pinned, public)
		}
	}
}
