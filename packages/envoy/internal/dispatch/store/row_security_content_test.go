package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestEveryContentRelationHasItsRequiredPolicy(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	catalog := readCatalogRelations(t, database)
	for _, name := range contentRelations {
		table, found := RowSecurityClasses[name]
		if !found {
			t.Errorf("allocated content relation %s has no canonical class", name)
			continue
		}
		relation, found := catalog[name]
		if !found {
			t.Errorf("allocated content relation %s is absent from the migrated catalog", name)
			continue
		}
		for _, column := range RowSecurityColumns(RowSecurityClasses, name) {
			if !slices.Contains(relation.Columns, column.Name) {
				t.Errorf("%s lacks migrated key %s", name, column.Name)
			}
		}
		var enabled, forced, policy bool
		if err := database.Pool.QueryRow(context.Background(), `
			select c.relrowsecurity, c.relforcerowsecurity, exists (
				select from pg_policy p where p.polrelid = c.oid and p.polname = $2
					and 'dispatch_app'::regrole::oid = any(p.polroles)
					and p.polqual is not null and p.polwithcheck is not null)
			from pg_class c where c.oid = ('public.' || $1)::regclass`, name, RowSecurityPolicyName).
			Scan(&enabled, &forced, &policy); err != nil {
			t.Fatal(err)
		}
		if !enabled || forced || !policy {
			t.Errorf("%s RLS enabled=%t forced=%t required policy=%t", name, enabled, forced, policy)
		}
		if table.Unkeyed {
			t.Errorf("allocated content relation %s remains unkeyed", name)
		}
	}
}

func TestContentServerRowsExposeNoUnauthorizedData(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "search_items", map[string]any{"kind": "message", "id": "private-index-item", "name": "secret name", "text": "secret indexed words", "search": ""})
	plant(t, database, "going_run_grants", map[string]any{"kind": "header", "login": "carol"})
	plant(t, database, "doc_settlements_pending", map[string]any{})
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		for _, name := range []string{"search_items", "going_run_grants", "doc_settlements_pending"} {
			var count int
			if err := tx.QueryRow(ctx, "select count(*) from public."+name).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				t.Errorf("request role reads %d server rows from %s without viewer settings", count, name)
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

func TestMigratedQuotesKeepSourceProtectionInEventsAndDeliveries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, key := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": key})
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
	changeRow(t, database, `update messages set author = '{"kind":"session","id":"writer","project":"BETA"}' where id = $1`, source)
	var targets []string
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from messages where id = $1`, reply).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA"}) {
		t.Fatalf("source move changed copied targets to %v (%v)", targets, err)
	}
}

func TestMigratedContentRawRequestRoleFailsClosedAndUsesPersonParties(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	changeRow(t, database, `insert into messages (author, target, body) values ('{"kind":"user","id":"carol"}', 'person:dave', 'party words')`)
	read := func(person string, open bool) int {
		t.Helper()
		var count int
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_open', $2, true)`, person, map[bool]string{true: "true", false: "false"}[open]); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select count(*) from messages where body = 'party words'`).Scan(&count)
		})
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	for _, row := range []struct {
		person string
		open bool
		want int
	}{{"", false, 0}, {"carol", false, 1}, {"dave", false, 1}, {"other", false, 0}, {"other", true, 1}} {
		if got := read(row.person, row.open); got != row.want {
			t.Errorf("person %q full=%t reads %d rows, want %d", row.person, row.open, got, row.want)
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

func TestContentRevocationHidesOnlyTheRevokedProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, key := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": key})
		plant(t, database, "issues", map[string]any{"key": key + "-1", "project_key": key})
		changeRow(t, database, `insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"carol"}', $1)`, key+"-1")
	}
	read := func(projects string) []string {
		t.Helper()
		var held []string
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', 'false', true), set_config('dispatch.viewer_person', 'carol', true)`, projects); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select coalesce(array_agg(body order by body), '{}') from messages`).Scan(&held)
		})
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if got := read("ALPHA,BETA"); !slices.Equal(got, []string{"ALPHA-1", "BETA-1"}) {
		t.Fatalf("authorized positive control reads %v", got)
	}
	if got := read("BETA"); !slices.Equal(got, []string{"BETA-1"}) {
		t.Fatalf("revoked reader reads %v, want still-visible BETA-1 alone", got)
	}
}

func TestAuthorOnlyContentIsHiddenFromOtherFullMembers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	changeRow(t, database, `insert into comments (issue_key, author, body, reader_person)
		values ('ALPHA-1', '{"kind":"user","id":"carol"}', 'reserved words', 'carol'),
			('ALPHA-1', '{"kind":"user","id":"carol"}', 'shared words', null)`)
	for _, row := range []struct {
		person string
		want   []string
	}{
		{"carol", []string{"reserved words", "shared words"}},
		{"dave", []string{"shared words"}},
	} {
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true),
				set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_sees', 'ALPHA', true)`, row.person); err != nil {
				return err
			}
			var bodies []string
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(body order by body), '{}') from comments`).Scan(&bodies); err != nil {
				return err
			}
			if !slices.Equal(bodies, row.want) {
				t.Errorf("full member %s reads %v, want %v", row.person, bodies, row.want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func oldWriterUpdatesUnfilledMessage(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const id = "44444444-4444-4444-8444-444444444444"
	plant(t, database, "messages", map[string]any{
		"id": id, "issue_key": "ALPHA-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "before",
	})
	changeRow(t, database, `update messages set body = 'after' where id = $1`, id)
	var body, project string
	if err := database.Pool.QueryRow(ctx, `select body, project_key from messages where id = $1`, id).Scan(&body, &project); err != nil || body != "after" || project != "ALPHA" {
		t.Fatalf("old writer update stored body=%q project=%q (%v), want after ALPHA", body, project, err)
	}
}

func TestCopiedOwnerProtectionIsConjoinedWithDestinationProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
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

func TestAskEditEventKeepsThePreviousWritersProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, key := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": key})
	}
	const file = "55555555-5555-4555-8555-555555555555"
	const ask = "66666666-6666-4666-8666-666666666666"
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, file)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'previous private wording')`, ask, file)
	changeRow(t, database, `update asks set author = '{"kind":"user","id":"carol","project":"BETA"}', question = 'new wording' where id = $1`, ask)
	changeRow(t, database, `insert into events (artifact_id, type, actor, payload, notify, seq)
		values ($1, 'ask.edited', '{"kind":"user","id":"carol","project":"BETA"}',
			jsonb_build_object('id', $2::text, 'previous', jsonb_build_object('question', 'previous private wording')), false, 1)`, file, ask)
	var current string
	if err := database.Pool.QueryRow(ctx, `select project_key from asks where id = $1`, ask).Scan(&current); err != nil || current != "BETA" {
		t.Fatalf("current ask project=%q (%v), want BETA", current, err)
	}
	var targets []string
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from events where type = 'ask.edited'`).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA"}) {
		t.Fatalf("edit event targets=%v (%v), want previous ALPHA", targets, err)
	}
}

func TestSessionPolicyFunctionsUseCanonicalMetadataAndKeepNamedCompatibility(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, function := range []string{
		"public.session_clause_visible(text,jsonb,boolean)",
		"public.session_content_visible(text,jsonb)",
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
	for _, trigger := range []string{"projects_made_private_reached", "route_roster_session_projects_sync", "projects_session_projects_swept"} {
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from pg_trigger where tgname = $1 and not tgisinternal)`, trigger).Scan(&exists); err != nil || !exists {
			t.Errorf("rolling compatibility trigger %s exists=%t (%v)", trigger, exists, err)
		}
	}
}

func TestContentMaintenanceFunctionsRunAsOwnerAndStayPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, name := range []string{
		"content_reader_person_sync", "block_grammar_owe", "item_blocks_owe", "search_items_queue_by_id",
		"issues_search_items_queue", "messages_search_items_queue", "document_search_items_queue",
		"meaning_vectors_owner_changed", "search_coverage_count_embeddings", "search_coverage_count_rows",
		"search_coverage_artifact_versions_refresh", "search_coverage_artifacts_refresh", "search_coverage_issue_classes",
		"search_coverage_issues_refresh", "comments_watermark", "comment_side_table_watermark",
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
