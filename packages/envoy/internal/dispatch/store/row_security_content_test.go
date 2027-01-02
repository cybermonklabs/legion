//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestMigratedContentStampsOldWritersAndRefusesMissingParents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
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
		if _, err := database.Pool.Exec(t.Context(), statement); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
			t.Errorf("missing Going parent returned %v, want foreign_key_violation", err)
		}
	}
}

func TestMigratedQuotesKeepSourceProtectionInEventsAndDeliveries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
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

func TestMigratedContentRawRequestRoleFailsClosedAndUsesPersonParties(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	messagesAlone(t, database)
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
		open   bool
		want   int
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
	facts.LetRowsDiffer(t, database.Pool)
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

// TestACopyOfARowWithoutKeysIsServedOnlyOnceItsSourceHasThem: a null among the copied projects marks the copy, so a
// reader from whom a project may be hidden does not get the row before the fill has reached its source.
func TestACopyOfARowWithoutKeysIsServedOnlyOnceItsSourceHasThem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedContentProjects(t, database)
	turnRowSecurityOnForTest(t, database)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	outsider := Viewer{Person: "dave", Sees: []string{"SEEDA"}}
	insider := Viewer{Person: "dave", Sees: []string{"SEEDA", "SEEDB"}}
	quote := func(quoted, reply string) {
		t.Helper()
		plant(t, database, "messages", map[string]any{"id": quoted, "target": "session:conversation",
			"author": map[string]any{"kind": "user", "id": "carol", "project": "SEEDB"}, "body": "hidden words"})
		changeRow(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote)
			values ($1, 'session:conversation', '{"kind":"user","id":"carol","project":"SEEDA"}', 'a reply', $2, 'hidden words')`, reply, quoted)
	}
	const reply = "96000000-0000-4000-8000-000000000002"
	quote("96000000-0000-4000-8000-000000000001", reply)
	var event string
	if err := database.Pool.QueryRow(t.Context(), `insert into events (type, actor, payload, notify, seq)
		values ('message.created', '{"kind":"user","id":"carol","project":"SEEDA"}', jsonb_build_object('id', $1::text), false, 1) returning id::text`, reply).Scan(&event); err != nil {
		t.Fatal(err)
	}
	want := func(copied, target string, outside, inside bool) {
		t.Helper()
		for table, id := range map[string]string{"messages": reply, "events": event} {
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+table+` t where id::text = $1`, id),
				`{"copied_project_keys":`+copied+`,"target_project_keys":`+target+`}`)
			requireRecipientReads(t, request, outsider, table, id, outside)
			requireRecipientReads(t, request, insider, table, id, inside)
		}
	}
	want(`[null]`, `null`, false, false)
	keyRows(t, database, RowSecurityClasses, "messages", "events")
	want(`["SEEDB"]`, `["SEEDB"]`, false, true)

	editStoredFunction(t, database, "a stamp that leaves out the mark", functionEdit{"public.messages_row_security_stamp()",
		`array_append(new.copied_project_keys, null::text)`, `new.copied_project_keys`})
	const unmarked = "96000000-0000-4000-8000-000000000004"
	quote("96000000-0000-4000-8000-000000000003", unmarked)
	requireRecipientReads(t, request, outsider, "messages", unmarked, true)
}

func TestCopiedOwnerProtectionIsConjoinedWithDestinationProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA", "visibility": "private", "owner": "alice"})
	facts.Exec(t, database.Pool, `insert into going_requests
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

// TestTheSessionFunctionsAnswerForTheViewerOfTheTransaction: a caller names a session and no viewer, so a wrong argument
// shows nobody a title. A title is given where the policy of session_titles shows its row.
func TestTheSessionFunctionsAnswerForTheViewerOfTheTransaction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`insert into agent_sessions (id, project_key, placed_by_broker, person, owner, parties) values
				('carols', null, null, 'carol', 'session:carols', '{person:carol}'), ('hidden', 'SEEDB', true, 'erin', null, null), ('open', 'SEEDA', true, 'erin', null, null)`,
			`insert into session_titles (session_id, title, titled_at, project_key, owner, parties) values
				('carols', 'Her own', now(), null, 'session:carols', '{person:carol}'), ('hidden', 'A secret', now(), 'SEEDB', null, null), ('open', 'A plan', now(), 'SEEDA', null, null)`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, reader := range []struct {
		name                        string
		viewer                      Viewer
		titled, listed, transcripts []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true},
			[]string{"carols", "hidden", "open"}, []string{"carols", "hidden", "open"}, []string{"carols", "hidden", "open"}},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true},
			[]string{"carols", "open"}, []string{"carols", "open"}, []string{"carols", "open"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, []string{"open"}, []string{"open"}, []string{}},
		{"a limited member with a session of her own", Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, []string{"carols", "open"}, []string{"carols", "open"}, []string{"carols"}},
		{"a session of no project", Viewer{Session: "carols"}, []string{}, []string{"carols"}, []string{}},
		{"no viewer", Viewer{}, []string{}, []string{}, []string{}},
	} {
		readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
			var titled, policed, listed, transcripts []string
			if err := tx.QueryRow(t.Context(), `select
				coalesce(array_agg(asked.id order by asked.id) filter (where (select held.title is not null from public.session_title_readable(asked.id) held)), '{}'),
				(select coalesce(array_agg(session_id order by session_id), '{}') from public.session_titles),
				coalesce(array_agg(asked.id order by asked.id) filter (where public.dispatch_session_visible(asked.id)), '{}'),
				coalesce(array_agg(asked.id order by asked.id) filter (where public.dispatch_session_content_visible(asked.id)), '{}')
				from unnest(array['carols', 'hidden', 'open']) asked(id)`).Scan(&titled, &policed, &listed, &transcripts); err != nil {
				t.Fatalf("%s: %v", reader.name, err)
			}
			if !slices.Equal(titled, reader.titled) || !slices.Equal(policed, reader.titled) {
				t.Errorf("%s gets the titles of %q, and the policy shows those of %q, want %q from both", reader.name, titled, policed, reader.titled)
			}
			if !slices.Equal(listed, reader.listed) || !slices.Equal(transcripts, reader.transcripts) {
				t.Errorf("%s sees the sessions %q and the transcripts of %q, want %q and %q", reader.name, listed, transcripts, reader.listed, reader.transcripts)
			}
		})
	}
}

func TestSessionPolicyFunctionsUseCanonicalMetadataAndKeepNamedCompatibility(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, function := range []string{
		"public.dispatch_session_recorded(text)",
		"public.dispatch_session_visible(text)",
		"public.dispatch_session_content_visible(text)",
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
	for _, trigger := range []string{"projects_made_private_reached", "projects_session_projects_swept"} {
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

// A person asks from a page, and names an issue. The request takes both as they come, so the run can stand on a page of one
// project and name an issue of another.
func TestARunBelongsToItsPageAndToTheIssueThatItNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"SEEN", "SHUT"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	for _, run := range []struct{ context, keys string }{
		{`{"project":"SHUT","issue":"SEEN-1"}`, `{"project_key":"SEEN","target_project_keys":["SHUT"]}`},
		{`{"project":"SEEN","issue":"SHUT-1"}`, `{"project_key":"SHUT","target_project_keys":["SEEN"]}`},
		{`{"project":"SHUT"}`, `{"project_key":"SHUT","target_project_keys":["SHUT"]}`},
	} {
		var asked string
		facts.Row(t, database.Pool, &asked, `insert into going_runs (id, author_login, words, context)
			values (gen_random_uuid(), 'carol', 'what is late?', $1) returning id::text`, run.context)
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(r) from going_runs r where r.id = $1::uuid`, asked), run.keys)
	}
}

// The event of a child stands on the parent and names the child, so it shows something of both. A writer who may not see the
// parent stores it with the same keys.
func TestTheEventOfAChildBelongsToTheParentToo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"SEEN", "SHUT"} {
		plant(t, database, "projects", map[string]any{"key": project})
		for number, issue := range []string{"-1", "-2"} {
			plant(t, database, "issues", map[string]any{"key": project + issue, "project_key": project, "number": number + 1})
		}
	}
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	event := classes["events"]
	event.EveryProjectReader = false
	classes["events"] = event
	readers := []struct {
		name, projects string
		open, both     bool
	}{
		{name: "a full member outside SHUT", projects: "{SEEN}", open: true},
		{name: "a limited member of SEEN", projects: "{SEEN}"},
		{name: "a full member of both", projects: "{SEEN,SHUT}", open: true, both: true},
		{name: "a limited member of both", projects: "{SEEN,SHUT}", both: true},
	}
	reads := func(t *testing.T, id int64, projects string, open bool) bool {
		t.Helper()
		predicate, err := RowSecurityPredicate(classes, "events", "t", RowSecurityViewer{
			Projects: quoteLiteral(projects) + "::text[]", Open: strconv.FormatBool(open), Parties: "'{}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var admitted bool
		if err := database.Pool.QueryRow(t.Context(), `select (`+predicate+`) is true from events t where t.id = $1`, id).Scan(&admitted); err != nil {
			t.Fatal(err)
		}
		return admitted
	}
	seq := 0
	write := func(t *testing.T, kind, parent, child string) (id int64) {
		t.Helper()
		seq++
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_open', 'false', true), set_config('dispatch.viewer_project', '', true),
				set_config('dispatch.viewer_person', 'carol', true), set_config('dispatch.viewer_sees', $1, true)`, strings.TrimRight(child, "-12")); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, $2, $3, '{"kind":"user","id":"carol"}', jsonb_build_object('child_key', $4::text), false) returning id`,
				parent, seq, kind, child).Scan(&id)
		}); err != nil {
			t.Fatalf("store %s of %s on %s: %v", kind, child, parent, err)
		}
		return id
	}
	keys := `select to_jsonb(t) from events t where t.id = $1`
	for _, kind := range []string{"child.added", "child.status", "child.removed"} {
		for _, place := range []struct {
			name, parent, child, keys string
			hidden                    bool
		}{
			{"the parent is hidden", "SHUT-1", "SEEN-1", `{"subject_project":"SEEN","target_project_keys":["SHUT"]}`, true},
			{"the child is hidden", "SEEN-1", "SHUT-1", `{"subject_project":"SHUT","target_project_keys":["SEEN"]}`, true},
			{"both are visible", "SEEN-1", "SEEN-2", `{"subject_project":"SEEN","target_project_keys":["SEEN"]}`, false},
		} {
			t.Run(kind+"/"+place.name, func(t *testing.T) {
				id := write(t, kind, place.parent, place.child)
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), keys, id), place.keys)
				for _, reader := range readers {
					if got, want := reads(t, id, reader.projects, reader.open), reader.both || !place.hidden; got != want {
						t.Errorf("%s reads the event: %t, want %t", reader.name, got, want)
					}
				}
			})
		}
	}

	event = classes["events"]
	event.Targets = slices.DeleteFunc(event.Targets, func(edge RowSecurityParent) bool { return strings.HasSuffix(edge.On, "p.key = t.issue_key") })
	classes["events"] = event
	stamp, err := classes.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	if !reads(t, write(t, "child.status", "SHUT-1", "SEEN-1"), "{SEEN}", true) {
		t.Error("without the parent among its targets the event is still hidden, so the rows above prove nothing")
	}
}

// The person asks about a word of a public question, and Dispatch asks the agent that wrote it. The agent works in another
// project by the time it answers, and its answer can say what stands there.
func TestAnAgentsAnswerInADefinitionIsOfTheAgentsProjectToo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	for _, project := range []string{"SEEN", "SHUT"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "SEEN-1", "project_key": "SEEN"})
	const ask = "7a000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into asks (id, issue_key, author, question) values ($1, 'SEEN-1', '{"kind":"session","id":"agent"}', 'Which lane?')`, ask)
	reads := func(table, row string) bool {
		t.Helper()
		predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", RowSecurityViewer{
			Projects: "'{SEEN}'::text[]", Open: "true", Parties: "'{person:carol}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var admitted bool
		if err := database.Pool.QueryRow(t.Context(), `select (`+predicate+`) is true from `+table+` t where `+row).Scan(&admitted); err != nil {
			t.Fatal(err)
		}
		return admitted
	}
	define := func(id string) {
		t.Helper()
		changeRow(t, database, `insert into definitions (id, person, ask_id, words, writer, agent_question) values ($1, 'carol', $2, '{lane}', 'agent', 'What is a lane?')`, id, ask)
		changeRow(t, database, `insert into word_questions (source, text_key, person, project, written_at, day) values ('define', 'define:' || $1, 'carol', 'SEEN', now(), current_date)`, id)
	}
	answer := func(id string) {
		t.Helper()
		changeRow(t, database, `update definitions set agent_answer = 'The lane of the hidden launch.', agent_answered_at = now() where id = $1`, id)
	}
	require := func(id, keys string, read bool) {
		t.Helper()
		for table, row := range map[string]string{"definitions": `t.id = '` + id + `'`, "word_questions": `t.text_key = 'define:` + id + `'`} {
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+table+` t where `+row), keys)
			if got := reads(table, row); got != read {
				t.Errorf("a full member outside SHUT reads the row of %s: %t, want %t", table, got, read)
			}
		}
	}

	const answered, unruled = "7d000000-0000-4000-8000-000000000001", "7d000000-0000-4000-8000-000000000002"
	define(answered)
	require(answered, `{"subject_project":"SEEN","target_project_keys":[]}`, true)
	changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker) values ('agent', 'dave', 'SHUT', true)`)
	require(answered, `{"subject_project":"SEEN","target_project_keys":[]}`, true)
	answer(answered)
	require(answered, `{"subject_project":"SEEN","target_project_keys":["SHUT"]}`, false)
	changeRow(t, database, `update definitions set definitions = '[{"word":"lane"}]' where id = $1`, answered)
	require(answered, `{"subject_project":"SEEN","target_project_keys":["SHUT"]}`, false)

	stamp, err := RowSecurityClasses.stampSQL("definitions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stamp, answerAuthorStep) {
		t.Fatal("the stamp of definitions holds no step for the agent's answer")
	}
	changeRow(t, database, strings.Replace(stamp, answerAuthorStep, "", 1))
	define(unruled)
	answer(unruled)
	if !reads("definitions", `t.id = '`+unruled+`'`) {
		t.Error("without the step for the agent's answer the definition is hidden all the same, so the rows above prove nothing")
	}
}

func TestEveryContentRelationHasItsRequiredPolicy(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	closeTheLaterTables(t, database)
	beginKeyFills(t, database)
	catalog := readCatalogRelations(t, database)
	required, infrastructure := contentPolicyProofManifest(t)
	for _, name := range contentRelations {
		required[name] = true
	}
	for name, table := range RowSecurityClasses {
		if table.Surface == "content" {
			required[name] = true
		}
	}
	for name := range catalog {
		for _, prefix := range []string{"project_access", "project_privacy_", "legion_", "design_gate", "core_outage_"} {
			if strings.HasPrefix(name, prefix) {
				required[name] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(required)) {
		t.Run(name, func(t *testing.T) {
			table, found := RowSecurityClasses[name]
			if !found {
				t.Errorf("allocated content relation %s has no canonical class", name)
				return
			}
			relation, found := catalog[name]
			if !found {
				if name == "text_trees_legacy" && table.Retirable && table.PartitionOf == "text_trees" {
					if _, parentPresent := catalog["text_trees"]; parentPresent {
						t.Log("normal text-tree retention removed the legacy partition; its canonical class remains recorded")
						return
					}
				}
				t.Errorf("allocated content relation %s is absent from the migrated catalog", name)
				return
			}
			if infrastructure[name] {
				if table.Class != RowSecurityNone || table.Keyed() {
					t.Errorf("no-project infrastructure %s has class=%s keyed=%t, want none with no fabricated content key", name, table.Class, table.Keyed())
				}
				var protected bool
				if err := database.Pool.QueryRow(t.Context(), `
					select relrowsecurity or exists (select from pg_policy where polrelid = pg_class.oid)
					from pg_class where oid = $1::regclass`, pgx.Identifier{"public", name}.Sanitize()).Scan(&protected); err != nil {
					t.Fatal(err)
				}
				if !protected && !slices.Contains(contentRelations, name) {
					return
				}
			} else {
				if name == "podview_metric_refreshes" || name == "server_process_excerpts_owed_by_document" {
					if table.Class != RowSecurityNone && table.Class != RowSecurityServer || table.Keyed() {
						t.Errorf("coordination metadata %s has class=%s keyed=%t, want canonical server/no-project metadata without a content key", name, table.Class, table.Keyed())
					}
				} else if table.Class == RowSecurityNone {
					t.Errorf("content relation %s is classed as holding no project's rows", name)
				}
				if table.Surface != "content" {
					t.Errorf("allocated content relation %s has canonical surface %q, want content", name, table.Surface)
				}
				if table.Unkeyed {
					t.Errorf("allocated content relation %s remains unkeyed", name)
				}
			}
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
			if err != nil {
				t.Errorf("canonical metadata for %s: %v", name, err)
				return
			}
			for _, column := range metadata.Columns {
				if !slices.Contains(relation.Columns, column.Name) {
					t.Errorf("%s lacks migrated key %s", name, column.Name)
				}
			}
			var enabled, forced bool
			if err := database.Pool.QueryRow(t.Context(), `
				select relrowsecurity, relforcerowsecurity from pg_class
				where oid = $1::regclass`, pgx.Identifier{"public", name}.Sanitize()).Scan(&enabled, &forced); err != nil {
				t.Fatal(err)
			}
			if !enabled || forced {
				t.Errorf("%s RLS enabled=%t forced=%t, want enabled and not forced", name, enabled, forced)
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
				for _, difference := range differences {
					t.Error(difference)
				}
				return err
			}); err != nil {
				t.Fatalf("compare all policies of %s: %v", name, err)
			}
		})
	}
	requireContentCatalogConsumers(t, database, required)
	facts.LoadHandWrittenRows(t, database.Pool)
	requireContentPolicyRows(t, database, required)
}

func contentPolicyProofManifest(t *testing.T) (map[string]bool, map[string]bool) {
	t.Helper()
	groups := []string{
		"artifacts artifact_versions artifact_version_counts artifact_version_forms artifact_reviews artifact_deletions artifact_retirements file_text document_blocks document_block_texts document_block_versions document_edit_notices document_indexed_versions document_search decision_keeps user_document_reads question_document_revisions question_owner_revisions question_project_revisions question_version_revisions",
		"question_document_removals",
		"doc_ask_block_authors doc_checkpoints doc_closed_edit_sources doc_conditional_edit_queue doc_guarded_ranges doc_pending_authors doc_refused_clients doc_retired_clients doc_room_state doc_snapshots doc_updates",
		"asks answer_agreements ask_block_state ask_block_texts ask_blocks ask_followers ask_rewrites definitions user_ask_snooze user_threads word_questions item_person_mentions",
		"projects project_access project_access_changes project_controllers project_privacy_acks project_privacy_preparations project_rank_orders project_role_holder_marks",
		"legion_current legion_event_cursors legion_event_parts legion_fences legion_observations legion_reads legion_settings",
		"design_gates design_gate_changes design_gate_publications",
		"core_outage_items core_outage_effects user_issue_state",
		"comments comment_acceptances comment_block_state comment_block_texts comment_block_texts_owed comment_blocks comment_fallback_copies comment_list_marks comment_mentions comment_parties_cursor comment_send_request_keys comment_thread_follows comment_watermarks messages moved_posts_copy message_block_state message_blocks message_send_request_keys broadcasts post_body_history write_suggestions",
		"comment_deliveries message_deliveries delivery_intents",
		"agent_sessions session_owners session_titles issue_sessions user_agent_pin user_agent_read user_agent_reply_read user_agent_state user_agent_comment_thread_dismissed user_agent_thread_dismissed",
		"events event_write_ids going_requests going_events going_request_posts going_request_sources going_runs going_run_events going_run_steps going_plans going_plan_rows going_plan_landings",
		"check_results check_result_retractions check_result_supersessions check_states check_state_sets check_state_serials spec_check_results spec_check_run_reads handoffs",
		"architecture_sources architecture_snapshots components component_facts component_depends issue_components issue_component_members spec_sources",
		"issue_external_links issue_facts issue_filings issue_role_holder_revisions issue_role_holders issue_role_session_holders issue_task_progress_rules issue_links",
		"embedding_issue_sources embedding_window_states embeddings meaning_vectors meaning_vectors_default near_copy_checks related_checks search_coverage_issues search_opened_hits search_records search_term_queue search_term_stats search_term_totals search_text_versions search_text_versions_spec",
		"block_grammar_owed check_state_pull_scope_owed check_states_owed doc_compaction_owed doc_settlements_pending dpop_proofs embedding_queue going_run_grants key_fill_control key_fills meaning_vectors_fill meaning_vectors_owner_repairs row_security_switch search_coverage_counts search_coverage_deltas search_items search_items_bm25_terms search_items_bm25_terms_fill search_items_queue search_upkeep_counts search_upkeep_enqueues search_upkeep_issues search_upkeep_mark_texts search_upkeep_marks search_upkeep_state search_upkeep_window_ages session_moves text_tree_rebuild text_trees text_trees_legacy writing_check_events",
		"session_projects session_reached_projects route_roster_session_projects",
		"podview_metric_cache podview_metric_refreshes reference_excerpt_freshness reference_excerpt_owed reference_excerpt_backoff server_process_excerpts_owed_by_document request_keys request_key_steps",
	}
	required := map[string]bool{}
	for _, group := range groups {
		for _, name := range strings.Fields(group) {
			if required[name] {
				t.Errorf("approved minimum content proof repeats %s", name)
			}
			required[name] = true
		}
	}
	infrastructure := map[string]bool{}
	for _, name := range strings.Fields("block_index_event_cursors embedder_active embeddings_rate_limit embeddings_write_counts event_delivery_rollout event_horizon meaning_vectors_residency_epochs search_text_versions_fill search_upkeep_switched search_upkeep_window_slots server_process_fence_protocols server_process_keyword_spec_vectors server_process_search_upkeep server_process_version_forms suggestion_outcome_cursor text_tree_builds session_projects_filled") {
		required[name], infrastructure[name] = true, true
	}
	return required, infrastructure
}

func readContentPolicies(ctx context.Context, tx pgx.Tx, relation string) ([]RowSecurityPolicy, error) {
	rows, err := tx.Query(ctx, `select p.polname::text,
		case p.polcmd when '*' then 'ALL' when 'r' then 'SELECT' when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' end,
		p.polpermissive,
		array(select case when role = 0 then 'public' else pg_get_userbyid(role)::text end
			from unnest(p.polroles) role order by 1),
		coalesce(pg_get_expr(p.polqual, p.polrelid), ''),
		coalesce(pg_get_expr(p.polwithcheck, p.polrelid), '')
		from pg_policy p where p.polrelid = $1::regclass order by p.polname`, relation)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RowSecurityPolicy])
}

func contentPolicyDifferences(ctx context.Context, tx pgx.Tx, name string, policies []RowSecurityPolicy) ([]string, error) {
	relation := pgx.Identifier{"public", name}.Sanitize()
	normalized := pgx.Identifier{"pg_temp", name}.Sanitize()
	if _, err := tx.Exec(ctx, "create temporary table "+normalized+" (like "+relation+") on commit drop"); err != nil {
		return nil, err
	}
	for _, policy := range policies {
		switch policy.Command {
		case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
		default:
			return nil, fmt.Errorf("%s policy %s has invalid canonical command %q", name, policy.Name, policy.Command)
		}
		roles := make([]string, len(policy.Roles))
		for index, role := range policy.Roles {
			if role == "public" {
				roles[index] = "public"
			} else {
				roles[index] = pgx.Identifier{role}.Sanitize()
			}
		}
		mode := "restrictive"
		if policy.Permissive {
			mode = "permissive"
		}
		statement := "create policy " + pgx.Identifier{policy.Name}.Sanitize() + " on " + normalized +
			" as " + mode + " for " + policy.Command + " to " + strings.Join(roles, ", ")
		if policy.Using != "" {
			statement += " using (" + policy.Using + ")"
		}
		if policy.WithCheck != "" {
			statement += " with check (" + policy.WithCheck + ")"
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("normalize canonical %s policy %s: %w", name, policy.Name, err)
		}
	}
	want, err := readContentPolicies(ctx, tx, normalized)
	if err != nil {
		return nil, err
	}
	held, err := readContentPolicies(ctx, tx, relation)
	if err != nil {
		return nil, err
	}
	equal := func(first, second RowSecurityPolicy) bool {
		return first.Name == second.Name && first.Command == second.Command && first.Permissive == second.Permissive &&
			slices.Equal(first.Roles, second.Roles) && first.Using == second.Using && first.WithCheck == second.WithCheck
	}
	if slices.EqualFunc(held, want, equal) {
		return nil, nil
	}
	return []string{fmt.Sprintf("%s installed policies differ from PostgreSQL-normalized canonical metadata\ninstalled: %+v\ncanonical: %+v", name, held, want)}, nil
}

// viewProofs names the test that reads a view of content as a request does.
var viewProofs = map[string]string{
	"ask_answers":                   "TestEachViewOfAQuestionsFactsIsReadByTheRuleOfItsQuestion",
	"ask_follows":                   "TestEachViewOfAQuestionsFactsIsReadByTheRuleOfItsQuestion",
	"document_block_history":        "TestEachViewOfBlockTextsIsReadByTheRuleOfItsDocument",
	"document_block_text_store":     "TestEachViewOfBlockTextsIsReadByTheRuleOfItsDocument",
	"event_delivery":                "TestTheDeliveryViewsReadTheEventLogByItsRule",
	"event_delivery_outstanding":    "TestTheDeliveryViewsReadTheEventLogByItsRule",
	"event_delivery_published":      "TestTheDeliveryViewsReadTheEventLogByItsRule",
	"workflow_task_issue_lifecycle": "TestATasksStatusEventsAreReadByTheRuleOfTheirEvents",
}

func requireContentCatalogConsumers(t *testing.T, database *Store, owned map[string]bool) {
	t.Helper()
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(owned)), func(name string) bool { return name == "projects" })
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `select distinct child.relname::text, parent.relname::text
		from pg_constraint constraint_row join pg_class child on child.oid = constraint_row.conrelid
		join pg_class parent on parent.oid = constraint_row.confrelid
		where constraint_row.contype = 'f' and child.relnamespace = 'public'::regnamespace
			and parent.relnamespace = 'public'::regnamespace and parent.relname = any($1::text[])
		order by 1, 2`, names)
	if err != nil {
		t.Fatal(err)
	}
	type consumer struct{ Child, Parent string }
	children, err := pgx.CollectRows(rows, pgx.RowToStructByPos[consumer])
	if err != nil {
		t.Fatal(err)
	}
	siblings := map[string]string{
		"ask_block_refs": "relationships", "block_refs": "relationships",
		"comment_block_refs": "relationships", "message_block_refs": "relationships", "workflow_run_reports": "relationships",
		"request_invocation_steps": "ids alone", "document_version_totals": "counts and the hash of a text alone", "push_waits": "live transport", "push_deliveries": "live transport", "push_subscriptions": "live transport",
		"comment_acceptances": "the part for direct posts gives it a rule, and the switch refuses until then", "comment_block_texts_owed": "the part for direct posts gives it a rule, and the switch refuses until then", "comment_send_request_keys": "the part for direct posts gives it a rule, and the switch refuses until then",
		"person_answers": "a later part gives it the keys of its question, and the switch refuses until then",
	}
	for _, child := range children {
		if _, found := RowSecurityClasses[child.Child]; !found {
			t.Errorf("catalog consumer %s of owned %s has no canonical class", child.Child, child.Parent)
		}
		if !owned[child.Child] && siblings[child.Child] == "" {
			t.Errorf("catalog consumer %s of owned %s has no explicit content or sibling proof owner", child.Child, child.Parent)
		}
	}
	views, err := database.Pool.Query(ctx, `select distinct view_row.relname::text, source.relname::text,
		exists (select from pg_options_to_table(view_row.reloptions) option
			where option.option_name = 'security_invoker' and option.option_value::boolean)
		from pg_rewrite rewrite join pg_class view_row on view_row.oid = rewrite.ev_class
		join pg_depend dependency on dependency.classid = 'pg_rewrite'::regclass and dependency.objid = rewrite.oid
		join pg_class source on dependency.refclassid = 'pg_class'::regclass and source.oid = dependency.refobjid
		where view_row.relnamespace = 'public'::regnamespace and view_row.relkind in ('v', 'm')
			and source.relnamespace = 'public'::regnamespace and source.relname = any($1::text[])
			and source.oid <> view_row.oid order by 1, 2`, names)
	if err != nil {
		t.Fatal(err)
	}
	type viewConsumer struct {
		Name, Source string
		Invoker      bool
	}
	consumers, err := pgx.CollectRows(views, pgx.RowToStructByPos[viewConsumer])
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range consumers {
		entry, found := RowSecurityClasses[view.Name]
		if !found || !entry.View || entry.Surface == "" && viewProofs[view.Name] == "" {
			t.Errorf("view consumer %s of %s has no canonical view class, or no surface and no entry in viewProofs", view.Name, view.Source)
		}
		if !view.Invoker {
			t.Errorf("view consumer %s of %s reads past its caller's row policies", view.Name, view.Source)
		}
	}
}

func TestContentPolicyProofDetectsMissingAndBroadenedSearchPolicies(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, mutation := range []struct{ name, statement string }{
		{"missing specialized insert", `drop policy dispatch_search_opened_hits_insert on public.search_opened_hits`},
		{"broadened specialized read", `alter policy dispatch_search_opened_hits_read on public.search_opened_hits using (true)`},
		{"broadened specialized check", `alter policy dispatch_search_opened_hits_insert on public.search_opened_hits with check (true)`},
		{"extra permissive policy", `create policy content_proof_extra on public.search_opened_hits to dispatch_app using (true)`},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, mutation.statement); err != nil {
				t.Fatal(err)
			}
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "search_opened_hits")
			if err != nil {
				t.Fatal(err)
			}
			differences, err := contentPolicyDifferences(ctx, tx, "search_opened_hits", metadata.Policies)
			if err != nil || len(differences) == 0 {
				t.Fatalf("changed migrated policy produced differences=%v err=%v, want a detected policy mismatch", differences, err)
			}
		})
	}
}

func TestContentServerRowsExposeNoUnauthorizedData(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	closeTheLaterTables(t, database)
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
