package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closureMessage   = "99000000-0000-4000-8000-000000000001"
	closureSource    = "99000000-0000-4000-8000-000000000002"
	closureBroadcast = "99000000-0000-4000-8000-000000000003"
	closureRequest   = "99000000-0000-4000-8000-000000000004"
	closureLateReply = "99000000-0000-4000-8000-000000000005"
	closureArtifact  = "99000000-0000-4000-8000-000000000006"
	closureAsk       = "99000000-0000-4000-8000-000000000007"
	closureComment   = "99000000-0000-4000-8000-000000000008"
	closureFirst     = "99000000-0000-4000-8000-000000000012"
	closureSecond    = "99000000-0000-4000-8000-000000000011"
	closureAbsent    = "99000000-0000-4000-8000-000000000099"
)

func seedMessageClosure(t *testing.T, database *Store, reverse bool) {
	t.Helper()
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'ALPHA', 'message-closure', 'Message closure', 'doc', '{"kind":"user","id":"carol"}')`, closureArtifact)
	changeRow(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'Message closure?')`, closureAsk)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'Message closure')`, closureComment)
	changeRow(t, database, `insert into broadcasts (id, author, body, delivery)
		values ($1, '{"kind":"user","id":"carol","project":"ALPHA"}', 'summary', 'btw')`, closureBroadcast)
	changeRow(t, database, `insert into messages (id, author, target, body, created_at)
		values ($1, '{"kind":"user","id":"carol","project":"ALPHA"}', 'session:closure', 'quoted source', '2026-01-01T00:00:00Z')`, closureSource)
	changeRow(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote, broadcast_id, broadcast_position, created_at)
		values ($1, 'session:closure', '{"kind":"user","id":"carol","project":"ALPHA"}', 'filled summary', $2, 'quoted source', $3, 1, '2026-01-02T00:00:00Z')`,
		closureMessage, closureSource, closureBroadcast)
	replies := []string{closureFirst, closureSecond}
	if reverse {
		slices.Reverse(replies)
	}
	for _, reply := range replies {
		at := "2026-01-02T01:00:00Z"
		if reply == closureSecond {
			at = "2026-01-02T02:00:00Z"
		}
		changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote, created_at)
			values ($1, '{"kind":"user","id":"dave","project":"GAMMA"}', 'session:closure', 'captured reply', $2, 'filled summary', $3)`,
			reply, closureMessage, at)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, closureMessage),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA"],"copied_project_keys":["ALPHA"]}`)
}

func messageClosureRefreshSQL(t *testing.T, classes RowSecurityList) string {
	t.Helper()
	targets, err := classes.targetRowsFrom("messages", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := classes.ownerGuardRowsFrom("messages", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	projects := "select unnest(t.copied_project_keys) as project union all select project from (" + targets + ") source where project is not null" +
		" union all select null::text where not (" + classes.copiedSourcesReady("messages") + ")"
	parties := owners + " union all select t.copied_parties as parties where t.copied_owner_required"
	copies := []string{
		"array(select distinct project from (" + projects + ") copied where project is distinct from '' order by project)",
		"exists (select from (" + parties + ") required)",
		ownerIntersection(parties),
	}
	name := pgx.Identifier{"public", "messages"}.Sanitize()
	return "update " + name + " t set copied_project_keys = " + copies[0] + ", copied_owner_required = " + copies[1] + ", copied_parties = " + copies[2] + " where t.ctid = any($1::text[]::tid[])"
}

func messageClosurePlace(t *testing.T, database *Store) []string {
	t.Helper()
	var place string
	if err := database.Pool.QueryRow(t.Context(), `select ctid::text from messages where id = $1`, closureMessage).Scan(&place); err != nil {
		t.Fatal(err)
	}
	return []string{place}
}

func TestAFilledMessagePassesLateCopiedProtectionThroughItsCanonicalEdges(t *testing.T) {
	t.Parallel()
	database, classes := openTestStore(t), graphPropagationClasses()
	names := []string{
		"ask_block_refs", "block_refs", "broadcasts", "comment_block_refs", "delivery_intents", "embedding_window_states", "embeddings",
		"events", "going_events", "going_request_posts", "going_request_sources", "graph_nodes", "graph_tuples", "item_person_mentions",
		"kept_delivery_expiries", "message_block_refs", "message_block_state", "message_blocks", "message_deliveries", "message_send_request_keys",
		"messages", "post_body_history", "refs", "request_keys", "search_items", "search_text_versions", "user_agent_thread_dismissed", "user_threads",
		"workflow_tuples", "write_suggestions",
	}
	var canonical []string
	for name, table := range RowSecurityClasses {
		if slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool { return edge.Table == "messages" }) ||
			slices.ContainsFunc(RowSecurityClasses["messages"].Changes, func(edge RowSecurityParent) bool { return edge.Table == name }) {
			canonical = append(canonical, name)
		}
	}
	slices.Sort(canonical)
	if !slices.Equal(canonical, names) {
		t.Fatalf("canonical message consumers = %v, want %v", canonical, names)
	}
	installed := slices.Concat(slices.Clone(graphRowSecurityTables), names, []string{"going_requests"})
	slices.Sort(installed)
	installed = slices.Compact(installed)
	installPropagation(t, database, classes, installed...)
	seedMessageClosure(t, database, false)
	changeRow(t, database, `insert into going_requests (id, author, project, words, ends_at)
		values ($1, '{"kind":"user","id":"carol"}', 'ALPHA', 'retained answer', now() + interval '1 hour')`, closureRequest)
	changeRow(t, database, `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('task', 'message-closure', 'task', 'project', 'live', now(), '{"kind":"user","id":"carol","project":"ALPHA"}', 0)`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('attribute', 'message-closure', 'attribute', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)

	const (
		alpha         = `{"project_key":"ALPHA","target_project_keys":["ALPHA"]}`
		widened       = `{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"]}`
		targetAlpha   = `{"target_project_keys":["ALPHA"]}`
		targetWidened = `{"target_project_keys":["ALPHA","BETA"]}`
	)
	type child struct {
		table, label, insert, query, before, after string
		args                                       []any
	}
	blockID := "message/" + closureMessage + "#closure"
	children := []child{
		{"message_block_state", "body state", `insert into message_block_state (message_id) values ($1::uuid) on conflict (message_id) do update set body_sha256 = 'closure'`,
			`where message_id = '` + closureMessage + `'`, alpha, widened, []any{closureMessage}},
		{"message_blocks", "current block", `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, 'closure', $2, 0, 'paragraph', 'closure', 'current block', now(), now())`,
			`where message_id = '` + closureMessage + `' and block_id = 'closure'`, alpha, widened, []any{closureMessage, blockID}},
		{"message_send_request_keys", "send identity", `insert into message_send_request_keys (message_id, send_request_key) values ($1::uuid, 'message-closure')`,
			`where message_id = '` + closureMessage + `'`, alpha, widened, []any{closureMessage}},
		{"item_person_mentions", "mention", `insert into item_person_mentions (message_id, login, writer) values ($1::uuid, 'erin', '{"kind":"user","id":"carol"}')`,
			`where message_id = '` + closureMessage + `'`, alpha, widened, []any{closureMessage}},
		{"kept_delivery_expiries", "kept identity", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('message-closure', 'reviewer', 'message', $1::uuid)`,
			`where post_id = '` + closureMessage + `'`, alpha, widened, []any{closureMessage}},
		{"embedding_window_states", "window state", `insert into embedding_window_states (kind, owner_key, block_state) values ('message_block', 'message/' || $1, 'closure')`,
			`where kind = 'message_block' and owner_key = 'message/` + closureMessage + `'`, alpha, widened, []any{closureMessage}},
		{"embeddings", "current window", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('message_block', $1, 'current block', 'closure')`,
			`where kind = 'message_block' and id = '` + blockID + `'`, alpha, widened, []any{blockID}},
		{"search_items", "current search", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('message', $1, now(), 'message', $1, 'filled summary', ''::tsvector)`,
			`where kind = 'message' and id = '` + closureMessage + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{closureMessage}},
		{"search_text_versions", "text version", `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ('message', $1, 'ALPHA', 1, 1, now(), 'filled summary', 'row', ''::tsvector)`,
			`where kind = 'message' and id = '` + closureMessage + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{closureMessage}},
		{"user_agent_thread_dismissed", "dismissal", `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('erin', $1::uuid, now())`,
			`where message_id = '` + closureMessage + `' and login = 'erin'`, alpha, widened, []any{closureMessage}},
		{"user_threads", "thread", `insert into user_threads (login, thread_id, kind, project_key, read_through)
			values ('erin', $1::uuid, 'message', 'ALPHA', now()) on conflict (login, thread_id) do update set read_through = excluded.read_through`,
			`where thread_id = '` + closureMessage + `' and login = 'erin'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{closureMessage}},
		{"message_deliveries", "captured delivery", `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, 1, 'btw', 'recipient', 'sent')`,
			`where message_id = '` + closureMessage + `' and attempt = 1`, alpha, alpha, []any{closureMessage}},
		{"delivery_intents", "captured intent", `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
			values ('message', $1::uuid, 'person:erin', 1, 'person:erin', 'message-closure', 'direct', 'btw')`,
			`where post_id = '` + closureMessage + `' and dedupe_id = 'message-closure'`, alpha, alpha, []any{closureMessage}},
		{"events", "captured event", `insert into events (type, actor, payload, notify, seq)
			values ('message.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1)`,
			`where type = 'message.created' and payload ->> 'id' = '` + closureMessage + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, []any{closureMessage}},
		{"post_body_history", "captured old body", `insert into post_body_history (message_id, body, edited_by) values ($1::uuid, 'filled summary', '{"kind":"user","id":"carol"}')`,
			`where message_id = '` + closureMessage + `' and body = 'filled summary'`, alpha, alpha, []any{closureMessage}},
		{"request_keys", "captured response", `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, source_relation, source_id)
			values ('carol', 'message-closure', 'digest', 'POST', '/api/v2/messages', jsonb_build_object('message_id', $1::text), 'messages', $1::text)`,
			`where source_id = '` + closureMessage + `' and idempotency_key = 'message-closure'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, []any{closureMessage}},
		{"going_request_posts", "live and captured post", `insert into going_request_posts (request_id, message_id) values ($1::uuid, $2::uuid)`,
			`where message_id = '` + closureMessage + `'`, alpha, widened, []any{closureRequest, closureMessage}},
		{"going_request_sources", "live and captured source", `insert into going_request_sources (request_id, kind, item_id) values ($1::uuid, 'message', $2)`,
			`where kind = 'message' and item_id = '` + closureMessage + `'`, alpha, widened, []any{closureRequest, closureMessage}},
		{"going_events", "live and captured frame", `insert into going_events (request_id, sequence, name, data)
			values ($1::uuid, 1, 'item', jsonb_build_object('kind', 'message', 'id', $2::text))`,
			`where name = 'item' and data ->> 'id' = '` + closureMessage + `'`, alpha, widened, []any{closureRequest, closureMessage}},
	}
	for index, kind := range []string{"message", "message_block"} {
		id := closureMessage
		if kind == "message_block" {
			id = blockID
		}
		children = append(children,
			child{"graph_nodes", kind + " node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ($1, $2, $1, 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`,
				`where kind = '` + kind + `' and id = '` + id + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{kind, id}},
			child{"refs", kind + " source reference", `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, 'issue', 'ALPHA-2')`,
				`where from_kind = '` + kind + `' and from_id = '` + id + `'`, alpha, widened, []any{kind, id}},
			child{"refs", kind + " target reference", `insert into refs (from_kind, from_id, to_kind, to_id) values ('issue', 'ALPHA-2', $1, $2)`,
				`where from_kind = 'issue' and to_kind = '` + kind + `' and to_id = '` + id + `'`, alpha, widened, []any{kind, id}},
			child{"graph_tuples", kind + " target tuple", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('attribute', 'message-closure', 'mentions', $1, $2, now(), '{"kind":"user","id":"carol"}', 0)`,
				`where from_kind = 'attribute' and from_id = 'message-closure' and to_kind = '` + kind + `' and to_id = '` + id + `'`, targetAlpha, targetWidened, []any{kind, id}},
			child{"workflow_tuples", kind + " workflow target", `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('task', 'message-closure', 'mentions', $1, $2, now(), '{"kind":"user","id":"carol"}', 0)`,
				`where from_id = 'message-closure' and to_kind = '` + kind + `' and to_id = '` + id + `'`, targetAlpha, targetWidened, []any{kind, id}},
			child{"write_suggestions", kind + " suggestion", `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
				values ('issue', 'ALPHA-2', 'user', 'carol', 'related', $1, $2, $3)`,
				`where suggested_kind = '` + kind + `' and suggested_id = '` + id + `'`, alpha, widened, []any{index + 1, kind, id}},
		)
		for _, ref := range []struct{ table, column, owner string }{
			{"ask_block_refs", "ask_id", closureAsk}, {"block_refs", "artifact_id", closureArtifact},
			{"comment_block_refs", "comment_id", closureComment}, {"message_block_refs", "message_id", closureMessage},
		} {
			columns, values := "", ""
			if ref.table == "block_refs" {
				columns, values = ", created_version", ", 1"
			}
			children = append(children, child{ref.table, kind + " block reference",
				"insert into " + ref.table + " (" + ref.column + ", block_id, from_node, to_kind, to_id" + columns + ") values ($1::uuid, $2, 'message-closure/' || $2, $2, $3" + values + ")",
				`where to_kind = '` + kind + `' and to_id = '` + id + `'`, alpha, widened, []any{ref.owner, kind, id}})
		}
	}
	children = append(children,
		child{"graph_tuples", "live source tuple", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('message', $1, 'mentions', 'issue', 'ALPHA-2', now(), '{"kind":"user","id":"carol"}', 0)`,
			`where from_kind = 'message' and from_id = '` + closureMessage + `' and to_kind = 'issue'`, alpha, widened, []any{closureMessage}},
		child{"graph_tuples", "captured value tuple", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('message', $1, 'state', 'value', 'live', now(), '{"kind":"user","id":"carol"}', 0)`,
			`where from_kind = 'message' and from_id = '` + closureMessage + `' and to_kind = 'value'`, alpha, alpha, []any{closureMessage}},
	)
	for _, child := range children {
		changeRow(t, database, child.insert, child.args...)
	}
	check := func(after bool) {
		t.Helper()
		for _, child := range children {
			want := child.before
			if after {
				want = child.after
			}
			t.Run(fmt.Sprintf("%s/%s/after=%t", child.table, child.label, after), func(t *testing.T) {
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from "+child.table+" t "+child.query), want)
			})
		}
	}
	check(false)
	if t.Failed() {
		t.FailNow()
	}
	changeRow(t, database, `update messages set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`, closureSource)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, closureMessage),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA"],"copied_project_keys":["ALPHA"]}`)
	changeRow(t, database, `create table message_closure_updates (relation text not null);
		create function message_closure_count() returns trigger language plpgsql as $$
		begin insert into message_closure_updates values (tg_table_name); return null; end $$`)
	for _, name := range append(slices.Clone(names), "going_requests") {
		changeRow(t, database, "create trigger message_closure_count after update on "+name+" for each row execute function message_closure_count()")
	}
	changeRow(t, database, messageClosureRefreshSQL(t, classes), messageClosurePlace(t, database))
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, closureMessage),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)
	check(true)
	for _, reply := range []string{closureFirst, closureSecond} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, reply),
			`{"project_key":"GAMMA","target_project_keys":["ALPHA"],"copied_project_keys":["ALPHA"]}`)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from broadcasts t where id = $1`, closureBroadcast),
		`{"target_project_keys":["ALPHA","BETA"]}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from going_requests t where id = $1`, closureRequest),
		`{"target_project_keys":["ALPHA","BETA"]}`)
	for _, table := range []string{"going_request_posts", "going_request_sources", "going_events"} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from "+table+" t where request_id = $1", closureRequest),
			`{"copied_project_keys":["ALPHA"]}`)
	}
	rows, err := database.Pool.Query(t.Context(), `select distinct relation from message_closure_updates order by relation`)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	wantUpdated := slices.DeleteFunc(append(slices.Clone(names), "going_requests"), func(name string) bool {
		return slices.Contains([]string{"delivery_intents", "events", "message_deliveries", "post_body_history", "request_keys"}, name)
	})
	slices.Sort(wantUpdated)
	slices.Sort(updated)
	if !slices.Equal(updated, wantUpdated) {
		t.Errorf("late maintenance restamped %v, want %v", updated, wantUpdated)
	}
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote, created_at)
		values ($1, '{"kind":"user","id":"dave","project":"GAMMA"}', 'session:closure', 'later reply', $2, 'filled summary', '2026-01-02T03:00:00Z')`,
		closureLateReply, closureMessage)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, closureLateReply),
		`{"project_key":"GAMMA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('message', $1, 'mentions', 'issue', 'ALPHA-1', now(), '{"kind":"user","id":"carol"}', 0)`, closureMessage)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t
		where from_kind = 'message' and from_id = $1 and to_kind = 'issue' and to_id = 'ALPHA-1'`, closureMessage),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)
}

func TestRequiredMessageStampsWaitForLateProtectionAndRejectMissingSources(t *testing.T) {
	t.Parallel()
	for _, child := range []struct {
		table, insert, query string
		required             bool
	}{
		{"message_send_request_keys", `insert into message_send_request_keys (message_id, send_request_key) values ($1::uuid, 'late-stamp')`, `where send_request_key = 'late-stamp'`, true},
		{"user_agent_thread_dismissed", `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('erin', $1::uuid, now())`, `where login = 'erin'`, true},
		{"embedding_window_states", `insert into embedding_window_states (kind, owner_key, block_state) values ('message_block', 'message/' || $1, 'late-stamp')`, `where block_state = 'late-stamp'`, false},
	} {
		t.Run(child.table, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), contentSQLRegistry()
			installPropagation(t, database, classes, "messages", "broadcasts", child.table)
			seedMessageClosure(t, database, false)
			changeRow(t, database, `update messages set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`, closureSource)
			places := messageClosurePlace(t, database)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select from messages where id = $1 for update`, closureMessage); err != nil {
				t.Fatal(err)
			}
			writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			written := startRowSecurityStatement(t, ctx, writer, child.insert, closureMessage)
			if err, early := awaitBlockedBy(t, database, holderPID, writerPID, written); early {
				t.Fatalf("the stamp did not wait for mutable message protection: %v", err)
			}
			if _, err := holder.Exec(ctx, messageClosureRefreshSQL(t, classes), places); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the message child after late protection commits", written); err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, "select to_jsonb(t) from "+child.table+" t "+child.query),
				`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"]}`)
			if !child.required {
				return
			}
			_, err := database.Pool.Exec(ctx, child.insert, closureAbsent)
			if !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
				t.Errorf("a required stamp accepted an absent message or returned the wrong error: %v", err)
			}
		})
	}
}

func TestLateMessageProtectionTakesRepliesInCreationOrder(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		name := "stored in creation order"
		if reverse {
			name = "stored against creation order"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), contentSQLRegistry()
			installPropagation(t, database, classes, "messages", "broadcasts")
			seedMessageClosure(t, database, reverse)
			// A message's new keys reach only its replies without a project, which name the person that it is from.
			changeRow(t, database, `update messages set author = '{"kind":"user","id":"dave"}' where in_reply_to = $1`, closureMessage)
			changeRow(t, database, `update messages set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`, closureSource)
			places := messageClosurePlace(t, database)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select from messages where id = $1 for update`, closureFirst); err != nil {
				t.Fatal(err)
			}
			editor, editorPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
				"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
				if _, err := editor.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			edited := startRowSecurityStatement(t, ctx, editor, messageClosureRefreshSQL(t, classes), places)
			if err, early := awaitBlockedBy(t, database, holderPID, editorPID, edited); early {
				t.Fatalf("late maintenance did not wait for the earlier reply: %v", err)
			}
			_, holderErr := holder.Exec(ctx, `select from messages where id = $1 for update`, closureSecond)
			if holderErr == nil {
				holderErr = holder.Commit(ctx)
			} else if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			editErr := testwait.Receive(t, "late maintenance after the reply holder ends", edited)
			if editErr == nil {
				editErr = editor.Commit(ctx)
			}
			if holderErr != nil || editErr != nil {
				t.Fatalf("creation-ordered replies could not both commit: holder %v, maintenance %v", holderErr, editErr)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, closureMessage),
				`{"target_project_keys":["ALPHA","BETA"]}`)
		})
	}
}
