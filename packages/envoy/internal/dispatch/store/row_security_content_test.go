package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestContentServerRowsExposeNoUnauthorizedData(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "search_items", map[string]any{"kind": "message", "id": "private-index-item", "name": "secret name", "text": "secret indexed words", "search": ""})
	plant(t, database, "going_run_grants", map[string]any{"kind": "header", "login": "carol"})
	plant(t, database, "doc_settlements_pending", map[string]any{})
	plant(t, database, "podview_metric_cache", map[string]any{"metric": "spend", "session_id": "server-cache-session", "asked_at": "2026-12-26T00:00:00Z", "spend_usd": 19.5})
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		for _, viewer := range []Viewer{{}, {Open: true, Person: "carol"}} {
			if err := SetViewer(ctx, tx, viewer); err != nil {
				return err
			}
			for _, name := range []string{"search_items", "going_run_grants", "doc_settlements_pending", "podview_metric_cache"} {
				requireClosedToRequest(t, tx, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_items where id = 'private-index-item'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("owner positive control reads %d index rows (%v), want 1", count, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from podview_metric_cache where session_id = 'server-cache-session'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("owner positive control reads %d metric cache rows (%v), want 1", count, err)
	}
}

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

func oldWriterUpdatesUnfilledMessage(t *testing.T) {
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const id, reply = "44444444-4444-4444-8444-444444444444", "44444444-4444-4444-8444-444444444445"
	plant(t, database, "messages", map[string]any{
		"id": id, "issue_key": "ALPHA-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "before",
	})
	plant(t, database, "messages", map[string]any{
		"id": reply, "target": "session:replied-to", "author": map[string]any{"kind": "user", "id": "carol"}, "in_reply_to": id,
	})
	changeRow(t, database, `update messages set body = 'after' where id = $1`, id)
	var body, project string
	if err := database.Pool.QueryRow(ctx, `select body, project_key from messages where id = $1`, id).Scan(&body, &project); err != nil || body != "after" || project != "ALPHA" {
		t.Fatalf("old writer update stored body=%q project=%q (%v), want after ALPHA", body, project, err)
	}
	// A message can have any number of replies, so a write that filled them too would hold a request for all of them.
	var waiting bool
	if err := database.Pool.QueryRow(ctx, `select project_key is null and owner is null from messages where id = $1`, reply).Scan(&waiting); err != nil || !waiting {
		t.Errorf("the write to a message gave its reply keys: %t (%v), want them left to the fill", !waiting, err)
	}
}

func TestSessionPolicyFunctionsUseCanonicalMetadataAndKeepNamedCompatibility(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, function := range []string{
		"public.dispatch_session_visible(text,jsonb)",
		"public.dispatch_session_content_visible(text,jsonb)",
	} {
		var definition string
		var definer bool
		var config []string
		if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef(oid), prosecdef, coalesce(proconfig, '{}')
			from pg_proc where oid = $1::regprocedure`, function).Scan(&definition, &definer, &config); err != nil {
			t.Fatal(err)
		}
		for _, legacy := range []string{"session_projects", "session_reached_projects", "route_roster_session_projects", "session_projects_filled"} {
			if strings.Contains(definition, legacy) {
				t.Errorf("%s still reads retired %s", function, legacy)
			}
		}
		if !definer || !slices.Contains(config, "search_path=pg_catalog, public, pg_temp") {
			t.Errorf("%s definer=%t settings=%v, want bounded owner metadata access", function, definer, config)
		}
	}
	for _, function := range []string{
		"public.session_clause_visible(text,jsonb,boolean)",
		"public.session_content_visible(text,jsonb)",
	} {
		var definer, open, app bool
		var config []string
		if err := database.Pool.QueryRow(ctx, `select prosecdef, coalesce(proconfig, '{}'), has_function_privilege('public'::name, oid, 'EXECUTE'),
			has_function_privilege($2::name, oid, 'EXECUTE') from pg_proc where oid = $1::regprocedure`, function, RequestRole).Scan(&definer, &config, &open, &app); err != nil {
			t.Fatal(err)
		}
		if !definer || !slices.Contains(config, "search_path=pg_catalog, public, pg_temp") || open || !app {
			t.Errorf("%s, which the servers of earlier builds ask, has definer=%t settings=%v PUBLIC=%t %s=%t; want the owner's rights, a pinned search path, and %s alone",
				function, definer, config, open, RequestRole, app, RequestRole)
		}
	}
	for _, trigger := range []string{
		"projects_made_private_reached", "route_roster_session_projects_sync", "projects_session_projects_swept",
		"project_access_grant_removed_reached", "projects_owner_changed_reached",
	} {
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from pg_trigger where tgname = $1 and not tgisinternal)`, trigger).Scan(&exists); err != nil || !exists {
			t.Errorf("rolling compatibility trigger %s exists=%t (%v)", trigger, exists, err)
		}
	}
}
