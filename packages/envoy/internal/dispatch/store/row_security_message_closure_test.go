//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closurePost      = "99000000-0000-4000-8000-000000000001"
	closureSource    = "99000000-0000-4000-8000-000000000002"
	closureBroadcast = "99000000-0000-4000-8000-000000000003"
	closureRequest   = "99000000-0000-4000-8000-000000000004"
	closureLateReply = "99000000-0000-4000-8000-000000000005"
	closureFirst     = "99000000-0000-4000-8000-000000000012"
	closureSecond    = "99000000-0000-4000-8000-000000000011"
	closureAbsent    = "99000000-0000-4000-8000-000000000099"
)

func seedPostClosure(t *testing.T, database *Store, reverse bool) {
	t.Helper()
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into broadcasts (id, author, body, delivery)
		values ($1, '{"kind":"user","id":"carol","project":"ALPHA"}', 'summary', 'btw')`, closureBroadcast)
	changeRow(t, database, `insert into comments (id, author, direct_session_id, body, created_at)
		values ($1, '{"kind":"user","id":"carol","project":"ALPHA"}', 'closure', 'quoted source', '2026-01-01T00:00:00Z')`, closureSource)
	changeRow(t, database, `insert into comments (id, direct_session_id, author, body, answers, reply_to, replies_to_quote, broadcast_id, broadcast_position, created_at)
		values ($1, 'closure', '{"kind":"user","id":"carol","project":"ALPHA"}', 'filled summary', $2, $2, 'quoted source', $3, 1, '2026-01-02T00:00:00Z')`,
		closurePost, closureSource, closureBroadcast)
	replies := []string{closureFirst, closureSecond}
	if reverse {
		slices.Reverse(replies)
	}
	for _, reply := range replies {
		at := "2026-01-02T01:00:00Z"
		if reply == closureSecond {
			at = "2026-01-02T02:00:00Z"
		}
		changeRow(t, database, `insert into comments (id, author, direct_session_id, body, answers, reply_to, replies_to_quote, created_at)
			values ($1, '{"kind":"user","id":"dave","project":"GAMMA"}', 'closure', 'captured reply', $2, $3, 'filled summary', $4)`,
			reply, closurePost, closureSource, at)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, closurePost),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA"],"copied_project_keys":["ALPHA"]}`)
}

func postClosureRefreshSQL(t *testing.T, classes RowSecurityList) string {
	t.Helper()
	targets, err := classes.targetRowsFrom("comments", true, inPlace{})
	if err != nil {
		t.Fatal(err)
	}
	owners, err := classes.ownerGuardRowsFrom("comments", true, inPlace{})
	if err != nil {
		t.Fatal(err)
	}
	projects := "select unnest(t.copied_project_keys) as project union all select project from (" + targets + ") source where project is not null" +
		" union all select null::text where not (" + classes.copiedSourcesReady("comments") + ")"
	parties := owners + " union all select t.copied_parties as parties where t.copied_owner_required"
	copies := []string{
		"array(select distinct project from (" + projects + ") copied where project is distinct from '' order by project)",
		"exists (select from (" + parties + ") required)",
		ownerIntersection(parties),
	}
	name := pgx.Identifier{"public", "comments"}.Sanitize()
	return "update " + name + " t set copied_project_keys = " + copies[0] + ", copied_owner_required = " + copies[1] + ", copied_parties = " + copies[2] + " where t.ctid = any($1::text[]::tid[])"
}

func postClosurePlace(t *testing.T, database *Store) []string {
	t.Helper()
	var place string
	if err := database.Pool.QueryRow(t.Context(), `select ctid::text from comments where id = $1`, closurePost).Scan(&place); err != nil {
		t.Fatal(err)
	}
	return []string{place}
}

func TestAFilledPostPassesLateCopiedProtectionThroughItsCanonicalEdges(t *testing.T) {
	t.Parallel()
	database, classes := openTestStore(t), graphPropagationClasses()
	facts.LoadHandWrittenRows(t, database.Pool)
	names := []string{
		"ask_block_refs", "block_refs", "broadcasts", "comment_acceptances", "comment_block_refs", "comment_block_state", "comment_block_texts",
		"comment_blocks", "comment_deliveries", "comment_fallback_copies", "comment_mentions", "comment_send_request_keys", "comment_thread_follows",
		"comments", "delivery_intents", "embedding_window_states", "embeddings", "events", "going_events", "going_request_posts",
		"going_request_sources", "graph_nodes", "graph_tuples", "item_person_mentions", "kept_delivery_expiries", "post_body_history", "refs",
		"request_keys", "search_items", "search_text_versions", "text_editions", "text_links", "user_agent_comment_thread_dismissed", "user_threads",
		"workflow_tuples", "write_suggestions",
	}
	var canonical []string
	for name, table := range RowSecurityClasses {
		if slices.Contains(messageTables, name) {
			continue
		}
		if slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool { return edge.Table == "comments" }) ||
			slices.ContainsFunc(RowSecurityClasses["comments"].Changes, func(edge RowSecurityParent) bool { return edge.Table == name }) {
			canonical = append(canonical, name)
		}
	}
	slices.Sort(canonical)
	if !slices.Equal(canonical, names) {
		t.Fatalf("canonical consumers of a post = %v, want %v", canonical, names)
	}
	installed := slices.Concat(slices.Clone(graphRowSecurityTables), names, []string{"going_requests"})
	slices.Sort(installed)
	installed = slices.Compact(installed)
	installPropagation(t, database, classes, installed...)
	changeRow(t, database, `alter table search_items disable trigger search_items_comment_owner`)
	seedPostClosure(t, database, false)
	facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at)
		values ($1, '{"kind":"user","id":"carol"}', 'ALPHA', 'retained answer', now() + interval '1 hour')`, closureRequest)
	changeRow(t, database, `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('task', 'post-closure', 'task', 'project', 'live', now(), '{"kind":"user","id":"carol","project":"ALPHA"}', 0)`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('attribute', 'post-closure', 'attribute', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)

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
	blockID := "comment/" + closurePost + "#closure"
	children := []child{
		{"comment_block_state", "body state", `insert into comment_block_state (comment_id) values ($1::uuid) on conflict (comment_id) do update set body_sha256 = 'closure'`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"comment_blocks", "current block", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
			values ($1::uuid, 'closure', $2, 0, 'paragraph', 'closure', 'current block', now(), 1, now())`,
			`where comment_id = '` + closurePost + `' and block_id = 'closure'`, alpha, widened, []any{closurePost, blockID}},
		{"comment_block_texts", "older text of a block", `insert into comment_block_texts (comment_id, block_id, revision, text) values ($1::uuid, 'closure', 1, 'older block')`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"text_editions", "edition", `insert into text_editions (comment_id, place, words_in) values ($1::uuid, 900, 'lost')`,
			`where comment_id = '` + closurePost + `' and place = 900`, alpha, widened, []any{closurePost}},
		{"comment_send_request_keys", "send identity", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1::uuid, 'post-closure')`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"comment_acceptances", "acceptance", `insert into comment_acceptances (comment_id) values ($1::uuid)`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"comment_mentions", "address", `insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, 'person:erin', 'btw')`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"comment_thread_follows", "follow, which left the key fill", `with link as (insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', $1, 'followed_by', 'session', 'closure', now(), '{"kind":"user","id":"carol"}', 0))
			insert into comment_thread_follows (comment_id, session_id, follows, since) values ($1::uuid, 'closure', true, now())`,
			`where comment_id = '` + closurePost + `'`, alpha, alpha, []any{closurePost}},
		{"comment_fallback_copies", "fallback copy", `insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1::uuid, 'session:closure', 1, 'closure')`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"item_person_mentions", "mention", `insert into item_person_mentions (comment_id, login, writer) values ($1::uuid, 'erin', '{"kind":"user","id":"carol"}')`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"kept_delivery_expiries", "kept identity", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('post-closure', 'reviewer', 'comment', $1::uuid)`,
			`where post_id = '` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"embedding_window_states", "window state", `insert into embedding_window_states (kind, owner_key, block_state) values ('comment_block', 'comment/' || $1, 'closure')`,
			`where kind = 'comment_block' and owner_key = 'comment/` + closurePost + `'`, alpha, widened, []any{closurePost}},
		{"embeddings", "current window", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', $1, 'current block', 'closure')`,
			`where kind = 'comment_block' and id = '` + blockID + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{blockID}},
		{"search_items", "current search", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('comment', $1, now(), 'comment', $1, 'filled summary', ''::tsvector)`,
			`where kind = 'comment' and id = '` + closurePost + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{closurePost}},
		{"search_text_versions", "text version", `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ('comment', $1, 'ALPHA', 1, 1, now(), 'filled summary', 'row', ''::tsvector)`,
			`where kind = 'comment' and id = '` + closurePost + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{closurePost}},
		{"user_agent_comment_thread_dismissed", "dismissal", `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('erin', $1::uuid, now())`,
			`where comment_id = '` + closurePost + `' and login = 'erin'`, alpha, widened, []any{closurePost}},
		{"user_threads", "thread", `insert into user_threads (login, thread_id, kind, project_key, read_through)
			values ('erin', $1::uuid, 'comment', 'ALPHA', now()) on conflict (login, thread_id) do update set read_through = excluded.read_through`,
			`where thread_id = '` + closurePost + `' and login = 'erin'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA","BETA"]}`, []any{closurePost}},
		{"comment_deliveries", "captured delivery", `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:closure', 1, 'btw', 'sent')`,
			`where comment_id = '` + closurePost + `' and attempt = 1`, alpha, alpha, []any{closurePost}},
		{"delivery_intents", "captured intent", `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
			values ('comment', $1::uuid, 'person:erin', 1, 'person:erin', 'post-closure', 'direct', 'btw')`,
			`where post_id = '` + closurePost + `' and dedupe_id = 'post-closure'`, alpha, alpha, []any{closurePost}},
		{"events", "captured event", `insert into events (type, actor, payload, notify, seq)
			values ('comment.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1)`,
			`where type = 'comment.created' and payload ->> 'id' = '` + closurePost + `'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, []any{closurePost}},
		{"post_body_history", "captured old body", `insert into post_body_history (comment_id, body, edited_by) values ($1::uuid, 'filled summary', '{"kind":"user","id":"carol"}')`,
			`where comment_id = '` + closurePost + `' and body = 'filled summary'`, alpha, alpha, []any{closurePost}},
		{"request_keys", "captured response", `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, source_relation, source_id)
			values ('carol', 'post-closure', 'digest', 'POST', '/api/v2/comments', jsonb_build_object('comment_id', $1::text), 'comments', $1::text)`,
			`where source_id = '` + closurePost + `' and idempotency_key = 'post-closure'`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, `{"subject_project":"ALPHA","target_project_keys":["ALPHA"]}`, []any{closurePost}},
		{"going_request_posts", "live and captured post", `insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`,
			`where comment_id = '` + closurePost + `'`, alpha, widened, []any{closureRequest, closurePost}},
		{"going_request_sources", "live and captured source", `insert into going_request_sources (request_id, kind, item_id) values ($1::uuid, 'comment', $2)`,
			`where kind = 'comment' and item_id = '` + closurePost + `'`, alpha, widened, []any{closureRequest, closurePost}},
		{"going_events", "live and captured frame", `insert into going_events (request_id, sequence, name, data)
			values ($1::uuid, 1, 'item', jsonb_build_object('kind', 'comment', 'id', $2::text))`,
			`where name = 'item' and data ->> 'id' = '` + closurePost + `'`, alpha, widened, []any{closureRequest, closurePost}},
	}
	for index, kind := range []string{"comment", "comment_block"} {
		id := closurePost
		if kind == "comment_block" {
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
				values ('attribute', 'post-closure', 'mentions', $1, $2, now(), '{"kind":"user","id":"carol"}', 0)`,
				`where from_kind = 'attribute' and from_id = 'post-closure' and to_kind = '` + kind + `' and to_id = '` + id + `'`, targetAlpha, targetWidened, []any{kind, id}},
			child{"workflow_tuples", kind + " workflow target", `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('task', 'post-closure', 'mentions', $1, $2, now(), '{"kind":"user","id":"carol"}', 0)`,
				`where from_id = 'post-closure' and to_kind = '` + kind + `' and to_id = '` + id + `'`, targetAlpha, targetWidened, []any{kind, id}},
			child{"write_suggestions", kind + " suggestion", `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
				values ('issue', 'ALPHA-2', 'user', 'carol', 'related', $1, $2, $3)`,
				`where suggested_kind = '` + kind + `' and suggested_id = '` + id + `'`, alpha, widened, []any{index + 1, kind, id}},
		)
		for _, ref := range []struct{ table, column, owner string }{
			{"ask_block_refs", "ask_id", racedAsk}, {"block_refs", "artifact_id", racedFile},
			{"comment_block_refs", "comment_id", racedComment}, {"comment_block_refs", "comment_id", closurePost},
		} {
			columns, values := "", ""
			if ref.table == "block_refs" {
				columns, values = ", created_version", ", 1"
			}
			children = append(children, child{ref.table, kind + " block reference from " + ref.owner,
				"insert into " + ref.table + " (" + ref.column + ", block_id, from_node, to_kind, to_id" + columns + ") values ($1::uuid, $2, 'post-closure/' || $2, $2, $3" + values + ")",
				"where " + ref.column + " = '" + ref.owner + "' and to_kind = '" + kind + "' and to_id = '" + id + "'", alpha, widened, []any{ref.owner, kind, id}})
		}
	}
	children = append(children,
		child{"graph_tuples", "live source tuple", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', $1, 'mentions', 'issue', 'ALPHA-2', now(), '{"kind":"user","id":"carol"}', 0)`,
			`where from_kind = 'comment' and from_id = '` + closurePost + `' and to_kind = 'issue'`, alpha, widened, []any{closurePost}},
		child{"graph_tuples", "captured value tuple", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', $1, 'state', 'value', 'live', now(), '{"kind":"user","id":"carol"}', 0)`,
			`where from_kind = 'comment' and from_id = '` + closurePost + `' and to_kind = 'value'`, alpha, alpha, []any{closurePost}},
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
	changeRow(t, database, `update comments set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`, closureSource)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, closurePost),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA"],"copied_project_keys":["ALPHA"]}`)
	changeRow(t, database, `create table post_closure_updates (relation text not null);
		create function post_closure_count() returns trigger language plpgsql as $$
		begin insert into post_closure_updates values (tg_table_name); return null; end $$`)
	for _, name := range append(slices.Clone(names), "going_requests") {
		changeRow(t, database, "create trigger post_closure_count after update on "+name+" for each row execute function post_closure_count()")
	}
	changeRow(t, database, postClosureRefreshSQL(t, classes), postClosurePlace(t, database))
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, closurePost),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)
	check(true)
	for _, reply := range []string{closureFirst, closureSecond} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, reply),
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
	rows, err := database.Pool.Query(t.Context(), `select distinct relation from post_closure_updates order by relation`)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	wantUpdated := slices.DeleteFunc(append(slices.Clone(names), "going_requests"), func(name string) bool {
		return slices.Contains([]string{"comment_deliveries", "comment_thread_follows", "delivery_intents", "events", "post_body_history", "request_keys"}, name)
	})
	slices.Sort(wantUpdated)
	slices.Sort(updated)
	if !slices.Equal(updated, wantUpdated) {
		t.Errorf("late maintenance restamped %v, want %v", updated, wantUpdated)
	}
	changeRow(t, database, `insert into comments (id, author, direct_session_id, body, answers, reply_to, replies_to_quote, created_at)
		values ($1, '{"kind":"user","id":"dave","project":"GAMMA"}', 'closure', 'later reply', $2, $3, 'filled summary', '2026-01-02T03:00:00Z')`,
		closureLateReply, closurePost, closureSource)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, closureLateReply),
		`{"project_key":"GAMMA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('comment', $1, 'mentions', 'issue', 'ALPHA-1', now(), '{"kind":"user","id":"carol"}', 0)`, closurePost)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t
		where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = 'ALPHA-1'`, closurePost),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)
}

func TestRequiredPostStampsWaitForLateProtectionAndCloseRowsOfMissingSources(t *testing.T) {
	t.Parallel()
	for _, child := range []struct {
		table, insert, query string
		storedAlone          bool
	}{
		{"comment_send_request_keys", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1::uuid, 'late-stamp')`, `where send_request_key = 'late-stamp'`, false},
		{"user_agent_comment_thread_dismissed", `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('erin', $1::uuid, now())`, `where login = 'erin'`, true},
		{"embedding_window_states", `insert into embedding_window_states (kind, owner_key, block_state) values ('comment_block', 'comment/' || $1, 'late-stamp')`, `where block_state = 'late-stamp'`, false},
	} {
		t.Run(child.table, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), contentNewestRegistry()
			facts.LoadHandWrittenRows(t, database.Pool)
			installPropagation(t, database, classes, "comments", "broadcasts", child.table)
			seedPostClosure(t, database, false)
			changeRow(t, database, `update comments set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`, closureSource)
			places := postClosurePlace(t, database)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select from comments where id = $1 for update`, closurePost); err != nil {
				t.Fatal(err)
			}
			writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			written := startRowSecurityStatement(t, ctx, writer, child.insert, closurePost)
			if err, early := awaitBlockedBy(t, database, holderPID, writerPID, written); early {
				t.Fatalf("the stamp did not wait for mutable protection of the post: %v", err)
			}
			if _, err := holder.Exec(ctx, postClosureRefreshSQL(t, classes), places); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the row below the post after late protection commits", written); err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, "select to_jsonb(t) from "+child.table+" t "+child.query),
				`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"]}`)
			if !child.storedAlone {
				return
			}
			changeRow(t, database, child.insert, closureAbsent)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, "select to_jsonb(t) from "+child.table+" t where comment_id = $1::uuid", closureAbsent),
				`{"project_key":"`+NobodyTarget+`","target_project_keys":["`+NobodyTarget+`"]}`)
		})
	}
}

func TestLatePostProtectionTakesRepliesInCreationOrder(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		name := "stored in creation order"
		if reverse {
			name = "stored against creation order"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), contentNewestRegistry()
			facts.LoadHandWrittenRows(t, database.Pool)
			installPropagation(t, database, classes, "comments", "broadcasts")
			seedPostClosure(t, database, reverse)
			beginKeyFills(t, database)
			changeRow(t, database, `update comments set author = '{"kind":"user","id":"dave"}' where answers = $1`, closurePost)
			changeRow(t, database, `update comments set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`, closureSource)
			places := postClosurePlace(t, database)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select from comments where id = $1 for update`, closureFirst); err != nil {
				t.Fatal(err)
			}
			editor, editorPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
				"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
				if _, err := editor.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			edited := startRowSecurityStatement(t, ctx, editor, postClosureRefreshSQL(t, classes), places)
			if err, early := awaitBlockedBy(t, database, holderPID, editorPID, edited); early {
				t.Fatalf("late maintenance did not wait for the earlier reply: %v", err)
			}
			_, holderErr := holder.Exec(ctx, `select from comments where id = $1 for update`, closureSecond)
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
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, closurePost),
				`{"target_project_keys":["ALPHA","BETA"]}`)
		})
	}
}
