package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var pgDumpHexByteaRE = regexp.MustCompile(`\\x([0-9a-fA-F]{2,})`)

func dumpDataAsCopy(t *testing.T, ctx context.Context, database *store.Store) string {
	t.Helper()
	tables, err := database.Pool.Query(ctx, `select quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'
		order by 1`)
	if err != nil {
		t.Fatalf("list the tables to dump: %v", err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables to dump: %v", err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection to dump: %v", err)
	}
	defer conn.Release()
	var out bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&out, "COPY %s FROM stdin;\n", name)
		if _, err := conn.Conn().PgConn().CopyTo(ctx, &out, "copy "+name+" to stdout"); err != nil {
			t.Fatalf("copy %s to stdout: %v", name, err)
		}
		out.WriteString("\\.\n")
	}
	return out.String()
}

// TestNoTextOfAPrivateProjectSurvivesTheCopy implements Part B step 3's acceptance test:
// plants a marker in every column that can hold a private project's text, in every table a project
// owns (read from the schema, copy_owned_test.go, with a private row added where the table holds
// none), for private projects (both projects.visibility = 'private' and -private-projects) and
// author-visibility graph nodes, plus Yjs state, embeddings, search rows, and text_trees;
// copies at multiple 3; then verifies a data-only dump of every table (with every hex bytea literal decoded)
// and direct SQL reads (including convert_from(..., 'UTF8') on every bytea column) hold zero
// occurrences of the marker, while public non-author text survives and length/line/link counts
// are preserved.
func TestNoTextOfAPrivateProjectSurvivesTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)

	const (
		marker      = "PrivateSentinel7159Alpha"
		markerLower = "privatesentinel7159alpha"
		publicKeep  = "PublicKeep7159Bravo"
		privateRepo = "privrepo-" + markerLower + "/" + markerLower + "-app"
		proseDigits = "715971597159715971"
		proseUUID   = "e4a19d62-7c83-4d0b-9f15-6a2b30c7d891"
	)
	proseSum := sha1.Sum([]byte("prose " + marker))
	proseHex := hex.EncodeToString(proseSum[:])

	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PUB","name":"Public Project `+publicKeep+`"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIVDB","name":"Secret DB Project `+marker+`"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIVFLG","name":"Secret Flag Project `+marker+`"}`)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIVDB'`); err != nil {
		t.Fatalf("mark PRIVDB private: %v", err)
	}

	copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"PUB","title":"Public issue %s","spec":"Public spec %s."}`, publicKeep, publicKeep))

	rawAuthor := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"PUB","title":"Author only %s","spec":"Author spec %s."}`, marker, marker))
	var authorIssue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rawAuthor, &authorIssue); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update graph_nodes set visibility = 'author', attributes = jsonb_build_object('note', $2::text)
		where kind = 'issue' and id = $1
	`, authorIssue.Key, "author-node-"+marker); err != nil {
		t.Fatalf("set author visibility on %s: %v", authorIssue.Key, err)
	}

	origSpec := fmt.Sprintf("First line with %s and dispatch://PRIVDB-1 link.\nSecond line %s with dispatch://PRIVFLG-1 ref.\nThird line %s.\n", marker, marker, marker)
	origTitle := "Confidential title " + marker + " ref dispatch://PRIVDB-1"
	origComment := "Private comment line one " + marker + " dispatch://PRIVDB-1\nLine two " + marker

	rawPrivDB := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"PRIVDB","title":%q,"spec":%q,"labels":["lbl-%s-a","lbl-%s-b"]}`, origTitle, origSpec, marker, marker))
	var privDBIssue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rawPrivDB, &privDBIssue); err != nil {
		t.Fatal(err)
	}

	rawPrivFlg := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"PRIVFLG","title":"Flagged private %s","spec":"Flagged private spec %s.\n"}`, marker, marker))
	var privFlgIssue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rawPrivFlg, &privFlgIssue); err != nil {
		t.Fatal(err)
	}

	var privArtID string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, privDBIssue.Key).Scan(&privArtID); err != nil {
		t.Fatalf("find PRIVDB primary artifact: %v", err)
	}

	rawComment := copyTestPost(t, handler, "/api/v1/issues/"+privDBIssue.Key+"/comments", fmt.Sprintf(`{"body":%q}`, origComment))
	var commentResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawComment, &commentResp); err != nil {
		t.Fatal(err)
	}

	rawAsk := copyTestPost(t, handler, "/api/v1/issues/"+privDBIssue.Key+"/asks", fmt.Sprintf(`{
		"question":"Private question %s?",
		"urgency":"med",
		"options":[{"label":"Opt %s","description":"Desc %s"}]
	}`, marker, marker, marker))
	var askResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawAsk, &askResp); err != nil {
		t.Fatal(err)
	}

	copyTestPost(t, handler, "/api/v1/issues/"+privDBIssue.Key+"/artifacts", fmt.Sprintf(`{
		"name":"verification.md",
		"content":":::check{#k1 surface=\"cli\" run=\"check %s\" negative_control=\"neg %s\"}\nPrivate check %s.\n:::\n"
	}`, marker, marker, marker))
	rawRes := copyTestPost(t, handler, "/api/v1/issues/"+privDBIssue.Key+"/results", fmt.Sprintf(`{
		"check":"k1","surface":"cli","run":"run %s","observed":"obs %s",
		"commit":"0123456789abcdef0123456789abcdef01234567",
		"negative_control":"neg %s","verdict":"pass"
	}`, marker, marker, marker))
	var resResp struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawRes, &resResp); err != nil {
		t.Fatal(err)
	}
	copyTestPost(t, handler, "/api/v1/artifacts/"+privArtID+"/approval-requests", fmt.Sprintf(`{"summary":"Approve %s"}`, marker))

	origVec := make([]float32, stubEmbedDimension)
	origVec[0] = 1.0
	origVecStr := formatPgVector(origVec)

	yjsMarkerDoc := crdt.New()
	frag := yjsMarkerDoc.GetXmlFragment("prosemirror")
	if err := yjsMarkerDoc.TransactE(func(txn *crdt.Transaction) error {
		tree, err := pmdoc.ParseRendering(origSpec)
		if err != nil {
			return err
		}
		return pmdoc.UpdateHolding(txn, frag, tree, tree)
	}); err != nil {
		t.Fatalf("build marker Yjs doc: %v", err)
	}
	yjsMarkerBytes := crdt.EncodeStateAsUpdateV1(yjsMarkerDoc, nil)
	if !bytes.Contains(yjsMarkerBytes, []byte(marker)) {
		t.Fatalf("sanity check: Yjs update should contain marker bytes before copy")
	}

	treeSum := sha256.Sum256([]byte(origSpec))
	treeJSON := []byte(`{"type":"doc","text":"` + marker + `"}`)
	if err := store.EnsureTextTreePartition(ctx, database.Pool, 1); err != nil {
		t.Fatalf("make text_trees' partition of version 1: %v", err)
	}

	var msgID string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, replies_to_quote)
		values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2, $3)
		returning id::text
	`, privDBIssue.Key, "private msg "+marker, "msg quote "+marker).Scan(&msgID); err != nil {
		t.Fatalf("insert private message: %v", err)
	}

	planted := "planted " + marker
	binaryContent := "binary-content-" + marker
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`update artifact_versions set summary = $2, content = convert_to($3, 'UTF8') where artifact_id = $1::uuid`, []any{privArtID, planted, binaryContent}},
		{`update comments set anchor = jsonb_build_object('quote', $2::text), suggestion = jsonb_build_object('text', $2::text), replies_to_quote = $2 where id = $1::uuid`, []any{commentResp.ID, planted}},
		{`update asks set state = 'answered', anchor = jsonb_build_object('quote', $2::text), answer = jsonb_build_object('user', 'alice', 'text', $2::text, 'at', '2026-12-01T00:00:00Z') where id = $1::uuid`, []any{askResp.ID, planted}},
		{`insert into asks (issue_key, author, question, state, resolution) values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2, 'resolved', jsonb_build_object('reason', $2::text))`, []any{privDBIssue.Key, planted}},
		{`insert into handoffs (issue_key, phase, version, body, author) values ($1, 'implement', 1, $2, '{"kind":"user","id":"alice"}'::jsonb)`, []any{privDBIssue.Key, planted}},
		{`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values ($1::uuid, 'b-priv-1', 'n-priv-1', 'paragraph', 'h1', $2, 1, now()) on conflict (artifact_id, block_id) do update set excerpt = excluded.excerpt`, []any{privArtID, planted}},
		{`insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, 'b-priv-1', 1, $2) on conflict (artifact_id, block_id, version) do update set text = excluded.text`, []any{privArtID, planted}},
		{`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at) values ($1::uuid, 'cb-1', 'cn-1', 0, 'paragraph', 'h2', $2, now(), 1, now()) on conflict (comment_id, block_id) do update set excerpt = excluded.excerpt`, []any{commentResp.ID, planted}},
		{`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1::uuid, 'cb-1', 1, $2) on conflict (comment_id, block_id, revision) do update set text = excluded.text`, []any{commentResp.ID, planted}},
		{`insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, made_by, changed_revision, changed_at) values ($1::uuid, 'ab-1', 'ask/' || $1 || '#ab-1', 0, 'paragraph', 'h3', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 1, now()) on conflict (ask_id, block_id) do update set excerpt = excluded.excerpt`, []any{askResp.ID, planted}},
		{`insert into ask_block_texts (ask_id, block_id, revision, text) values ($1::uuid, 'ab-1', 1, $2) on conflict (ask_id, block_id, revision) do update set text = excluded.text`, []any{askResp.ID, planted}},
		{`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at) values ($1::uuid, 'mb-1', 'mn-1', 0, 'paragraph', 'h4', $2, now(), now()) on conflict (message_id, block_id) do update set excerpt = excluded.excerpt`, []any{msgID, planted}},
		{`insert into post_body_history (comment_id, body, edited_by) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb)`, []any{commentResp.ID, planted}},
		{`insert into check_result_retractions (result_id, reason, session, actor) values ($1::uuid, $2, 'ses-priv', '{"kind":"user","id":"alice"}'::jsonb)`, []any{resResp.Result.ID, planted}},
		{`update check_results set screenshots = array['shot-' || $2 || '.png'] where id = $1::uuid`, []any{resResp.Result.ID, planted}},
		{`update events set publish_error = $2 where issue_key = $1`, []any{privDBIssue.Key, planted}},
		{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key) values ('document_block', $1 || '#b-priv-1', $2, 'oldhash', 'oldhash', 'test-model', $3::vector, 'PRIVDB') on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, embedding = excluded.embedding`, []any{privArtID, planted, origVecStr}},
		{`insert into doc_snapshots (artifact_id, name, version, state) values ($1::uuid, 'snap-1', 1, $2) on conflict (artifact_id, name) do update set state = excluded.state`, []any{privArtID, yjsMarkerBytes}},
		{`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1::uuid, 1, $2) on conflict (artifact_id) do update set state = excluded.state`, []any{privArtID, yjsMarkerBytes}},
		{`insert into text_trees (sum, mode, version, tree) values ($1, 0, 1, $2) on conflict (sum, mode, version) do update set tree = excluded.tree`, []any{treeSum[:], treeJSON}},
		{`insert into document_search (artifact_id, number, created_at, search) values ($1::uuid, 1, now(), to_tsvector('english', $2)) on conflict (artifact_id) do update set search = excluded.search`, []any{privArtID, planted}},
		{`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search) values ('issue', $1, $1, 'PRIVDB', 1, 1, now(), $2, 'event', to_tsvector('english', $2)) on conflict (kind, id, event_seq) do update set body = excluded.body, search = excluded.search`, []any{privDBIssue.Key, planted}},
		{`insert into request_keys (login, idempotency_key, request_digest, method, path, attempt, leased_at, status, headers, response, committed_at) values ('alice', 'ik-priv', 'dig', 'POST', '/api/v1/issues', 1, null, 201, '{}'::jsonb, convert_to($1, 'UTF8'), now()) on conflict (login, idempotency_key) do update set response = excluded.response`, []any{planted}},
		{`insert into embedding_issue_sources (key, source) values ($1, $2) on conflict (key) do update set source = excluded.source`, []any{privDBIssue.Key, planted}},
		{`insert into legion_current (project, issue_key, field, value, observed_at) values ('PRIVDB', $1, 'note', jsonb_build_object('text', $2::text), now())`, []any{privDBIssue.Key, planted}},
		{`insert into going_requests (author, project, words, ends_at) values ('{"kind":"user","id":"alice"}'::jsonb, 'PRIVDB', $1, now() + interval '1 hour')`, []any{planted}},
		{`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title, url) values ($3, 42, 'deadbeef', 'feat/' || $2, 'main/' || $2, 'open', $1, $2, 'https://github.com/' || $3 || '/pull/42') on conflict (repo, number) do update set title = excluded.title, head_ref = excluded.head_ref, base_ref = excluded.base_ref, url = excluded.url`, []any{privDBIssue.Key, planted, privateRepo}},
		{`insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body, commit_messages) values ($2, 42, 'deadbeef', 'feat/' || $1, $2, 'main/' || $1, $1, $1, array[$1]) on conflict (repo, number) do update set title = excluded.title, body = excluded.body, commit_messages = excluded.commit_messages, head_ref = excluded.head_ref, base_ref = excluded.base_ref`, []any{planted, privateRepo}},
		{`insert into pull_request_heads (repo, number, head_sha, state) values ('pubowner/pubapp', 43, 'cafebabe', 'open')`, nil},
		{`insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo) values ('pubowner/pubapp', 43, 'cafebabe', $1, true)`, []any{privDBIssue.Key}},
		{`insert into repo_projects (repo, project, created_by) values ($1, 'PRIVDB', '{"kind":"user","id":"alice"}'::jsonb)`, []any{privateRepo}},
		{`update projects set default_repo = $1 where key = 'PRIVDB'`, []any{privateRepo}},
		{`update issues set repo = $2 where key = $1`, []any{privDBIssue.Key, privateRepo}},
		{`insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values ($2, 42, 'pull', 'https://github.com/' || $2 || '/pull/42', 'alice', $1)`, []any{privDBIssue.Key, privateRepo}},
		{`insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url) values ($1, 7, 'deploy', 'deadbeef', now(), now(), 'https://github.com/' || $1 || '/actions/runs/7')`, []any{privateRepo}},
		{`insert into delivery_run_jobs (repo, run_id, name) values ($1, 7, 'apply')`, []any{privateRepo}},
		{`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'deadbeef', '{}', now())`, []any{privateRepo}},
		{`insert into legion_event_cursors (project, state_url) values ('PRIVDB', 'https://example.invalid/state') on conflict (project) do nothing`, nil},
		{`insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events) values ('PRIVDB', 1, 1, 'run-1', 'state-1', now(), octet_length($1), $1) on conflict (project, first_seq) do update set events = excluded.events`, []any{planted}},
		{`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version) values (gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'test', $1, false, '{"projects":["PRIVDB"],"project_count":1}'::jsonb, true, 20, 0, 1, false, 'keyword', array['issue'], array[$2], '[]'::jsonb, 100, 'ok', 200, '1')`, []any{planted, privDBIssue.Key}},
		{`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version) values (gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'test', $1, false, '{"number_project":"PRIVDB"}'::jsonb, true, 20, 0, 0, false, 'keyword', array[]::text[], array[]::text[], '[]'::jsonb, 100, 'ok', 200, '1')`, []any{planted}},
		{`insert into core_outage_items (project, item, assignee, dispatch_issue) values ('PRIVDB', 1, 'legion', $1)`, []any{privDBIssue.Key}},
		{`insert into core_outage_effects (project, item, effect, operation, kind, subject, episode, last_error) values ('PRIVDB', 1, 1, 'join', 'kind-' || $1, 'subject-' || $1, 1, 'error-' || $1)`, []any{planted}},
		{`insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec, spec_sha256, refuse_score, nudge_score) values ('PRIVDB', 'user', 'alice', 'refused', false, $1, $1, 'sha', 1, 0)`, []any{planted}},
		{`insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results) values ($2, 1, 1, 'PRIVDB', '.github/workflows/check.yaml', 'pull_request', repeat('a', 40), 'refused', 'PLANTED', $1, 0)`, []any{planted, privateRepo}},
		{`insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, outcome_detail) values ('issue', $1, 'user', 'alice', 'related', 1, 'issue', $1, $2)`, []any{privDBIssue.Key, planted}},
		{`update issues set claimed_by = '{"kind":"user","id":"alice"}'::jsonb, claimed_at = now() where key = $1`, []any{privDBIssue.Key}},
		{`insert into going_request_posts (request_id, comment_id) select id, $1::uuid from going_requests where project = 'PRIVDB'`, []any{commentResp.ID}},
		{`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) select id, now(), '{"kind":"user","id":"alice"}'::jsonb from artifacts where issue_key = $1 and not is_primary`, []any{privDBIssue.Key}},
		{`update delivery_pull_requests set attribution_title_keys = '{}', attribution_cited_issues = '{}', attribution_branch_keys = '{}', attribution_commit_keys = '{}' where issue_key = $1`, []any{privDBIssue.Key}},
		{`update legion_event_cursors set skipped_state_ids = array['state-skipped'], skipped_seqs = array[1] where project = 'PRIVDB'`, nil},
		{`insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, refuse_score, nudge_score, issue_key) values ('PRIVDB', 'user', 'alice', 'passed', false, $1, 'sha', 0, 0, $2)`, []any{planted, privDBIssue.Key}},
		{`insert into related_checks (project_key, source_kind, source_artifact_id, source_block_id, actor_kind, actor_id, outcome, search, total_ms) values ('PRIVDB', 'decision_block', $1::uuid, 'b-priv-1', 'user', 'alice', 'none', 'keywords_only', 1)`, []any{privArtID}},
		{`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, []any{privDBIssue.Key, privFlgIssue.Key}},
		{`update comments set suggestion = suggestion || jsonb_build_object('replace_with', $2::text) where id = $1::uuid`, []any{commentResp.ID, proseHex}},
		{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ('interaction', '3d1f6c2a-7b4e-4f0a-9c8d-2e5b6a7f8091', 'interaction', 'author', 'live',
				jsonb_build_object('words', $1::text, 'ends_at', '2026-12-01T10:20:30.123456789Z', 'source', 'going_requests'),
				now(), '{"kind":"user","id":"alice"}', 0, 'PRIVDB')`, []any{proseHex}},
		{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('interaction', '3d1f6c2a-7b4e-4f0a-9c8d-2e5b6a7f8091', 'words', 'value', $1, now(), '{"kind":"user","id":"alice"}', 0, true)`, []any{proseHex}},
	} {
		if _, err := database.Pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("plant private marker (%s): %v", stmt.sql, err)
		}
	}

	retro, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := workflowstore.PutStep(ctx, retro, workflowstore.StepWrite{
		ID: "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f", Issue: privDBIssue.Key, Project: new("PRIVDB"), Task: new("default"),
		Kind: new(workflowstore.StepKindRetro), Place: new(0), Role: new("retro"), Generation: new(int64(1)),
		Rating: &workflowstore.StepRating{Rating: 3, Reason: planted + " held the plan back."},
	}, model.Actor{Kind: "session", ID: "legion-daemon:PRIVDB"}, time.Now()); err != nil {
		_ = retro.Rollback(ctx)
		t.Fatalf("write PRIVDB's retro through workflowstore: %v", err)
	}
	if err := retro.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`update workflow_nodes set attributes = attributes || jsonb_build_object('planted_digits', $2::text, 'planted_uuid', $3::text) where id = $1`,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select n.kind, n.id, v.kind, 'value', v.value, now(), n.made_by, 0, true from workflow_nodes n
			cross join (values ('planted_digits', $2::text), ('planted_uuid', $3::text)) v(kind, value) where n.id = $1`,
	} {
		want := int64(1)
		if strings.HasPrefix(stmt, "insert") {
			want = 2
		}
		if tag, err := database.Pool.Exec(ctx, stmt, "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f", proseDigits, proseUUID); err != nil || tag.RowsAffected() != want {
			t.Fatalf("plant shaped prose in the retro's node (%s): %v, %d rows", stmt, err, tag.RowsAffected())
		}
	}

	privateKeys := []string{"PRIVDB", "PRIVFLG"}
	owned := readOwnedSchema(t, ctx, database)
	censusOfPrivateText(t, owned)
	plantedCols := plantEveryOwnedTable(t, ctx, database, owned, privateKeys, privateKeys, privDBIssue.Key, marker, privateRepo)
	valueTuples := plantPrivateValueTuples(t, ctx, database, owned, []string{"PRIVDB", "PRIVFLG"}, marker)
	if len(valueTuples) == 0 {
		t.Error("no rule names a tuple table's node table (ValueTuplesOf), so the test plants no value tuple")
	}
	for _, table := range slices.Sorted(maps.Keys(valueTuples)) {
		if valueTuples[table] == 0 {
			t.Errorf("%s: no private node got a value tuple, so the test checks none of its values", table)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	var allByteaCols []struct{ table, col string }
	for _, table := range owned.tables {
		for _, c := range owned.cols[table] {
			if strings.EqualFold(c.DataType, "bytea") || strings.EqualFold(c.UDTName, "bytea") {
				allByteaCols = append(allByteaCols, struct{ table, col string }{table, c.Name})
			}
		}
	}

	var storedSpecBefore, titleBefore, commentBefore string
	var labelsBefore []string
	if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, privArtID).Scan(&storedSpecBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select title, labels from issues where key = $1`, privDBIssue.Key).Scan(&titleBefore, &labelsBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select body from comments where id = $1::uuid`, commentResp.ID).Scan(&commentBefore); err != nil {
		t.Fatal(err)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        3,
		PrivateProjects: []string{"PRIVFLG"},
		OutDir:          t.TempDir(),
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 2 {
		t.Fatalf("copyRecord.PrivateProjects = %v, want the two private projects", rec.PrivateProjects)
	}
	for i, key := range rec.PrivateProjects {
		var held bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, key).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(privateKeys, key) || !held {
			t.Errorf("copyRecord.PrivateProjects[%d] = %s, want the copy's own key of %s, which its projects hold", i, key, privateKeys[i])
		}
	}
	privDBKey := rec.PrivateProjects[0] + strings.TrimPrefix(privDBIssue.Key, "PRIVDB")

	var gotSpec, gotTitle, gotComment string
	var gotLabels []string
	if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, privArtID).Scan(&gotSpec); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select title, labels from issues where key = $1`, privDBKey).Scan(&gotTitle, &gotLabels); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select body from comments where id = $1::uuid`, commentResp.ID).Scan(&gotComment); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, orig, got string
	}{
		{"artifact_versions.markdown", storedSpecBefore, gotSpec},
		{"issues.title", titleBefore, gotTitle},
		{"comments.body", commentBefore, gotComment},
	} {
		if len(tc.got) != len(tc.orig) {
			t.Errorf("%s byte length = %d, want %d", tc.name, len(tc.got), len(tc.orig))
		}
		if strings.Count(tc.got, "\n") != strings.Count(tc.orig, "\n") {
			t.Errorf("%s newline count = %d, want %d", tc.name, strings.Count(tc.got, "\n"), strings.Count(tc.orig, "\n"))
		}
		if strings.Count(tc.got, "dispatch://") != strings.Count(tc.orig, "dispatch://") {
			t.Errorf("%s dispatch:// count = %d, want %d", tc.name, strings.Count(tc.got, "dispatch://"), strings.Count(tc.orig, "dispatch://"))
		}
		if strings.Contains(strings.ToLower(tc.got), markerLower) {
			t.Errorf("%s still contains marker: %q", tc.name, tc.got)
		}
	}
	if len(gotLabels) != len(labelsBefore) {
		t.Errorf("issues.labels len = %d, want %d", len(gotLabels), len(labelsBefore))
	}

	var gotVecStr string
	if err := database.Pool.QueryRow(ctx, `select embedding::text from embeddings where kind = 'document_block' and id like $1 || '#%' and project_key = $2`, privArtID, rec.PrivateProjects[0]).Scan(&gotVecStr); err != nil {
		t.Fatalf("read scrubbed embedding vector: %v", err)
	}
	if gotVecStr == origVecStr {
		t.Errorf("private embedding vector was not replaced with seeded vector")
	}

	var textTreeRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from text_trees`).Scan(&textTreeRows); err != nil {
		t.Fatal(err)
	}
	if textTreeRows != 0 {
		t.Errorf("text_trees has %d rows after copy, want 0", textTreeRows)
	}

	persist := docs.NewPgVersioned(database)
	loaded, err := persist.Load(ctx, privArtID)
	if err != nil {
		t.Fatalf("load reseeded private document room: %v", err)
	}
	rebuiltDoc := crdt.New()
	if err := crdt.ApplyUpdateV1(rebuiltDoc, loaded.Update, nil); err != nil {
		t.Fatalf("apply reseeded Yjs update: %v", err)
	}
	rebuiltTree, err := pmdoc.Read(rebuiltDoc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read reseeded Yjs tree: %v", err)
	}
	rendered, err := pmdoc.Render(rebuiltTree)
	if err != nil {
		t.Fatalf("render reseeded Yjs tree: %v", err)
	}
	if strings.Contains(strings.ToLower(rendered), markerLower) {
		t.Errorf("reseeded Yjs room still contains marker: %q", rendered)
	}

	for _, p := range plantedCols {
		if p.held == "" {
			t.Logf("%s.%s takes no marker: %s", p.table, p.column, p.reason)
			continue
		}
		var left int
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s t where %s", quoteIdent(p.table), p.held)).Scan(&left); err != nil {
			t.Fatalf("read what %s.%s holds after the copy: %v", p.table, p.column, err)
		}
		if left > 0 {
			t.Errorf("%s.%s: %d rows still hold what the test planted in a private row (%s)", p.table, p.column, left, p.held)
		}
	}

	dumpText := dumpDataAsCopy(t, ctx, database)
	linesHolding := func(holds func(line string) bool) []string {
		var hits []string
		curCopy := ""
		for _, line := range strings.Split(dumpText, "\n") {
			if strings.HasPrefix(line, "COPY ") {
				curCopy = line
			}
			if holds(line) {
				hits = append(hits, curCopy+" => "+line)
			}
		}
		return hits
	}
	keyRE := regexp.MustCompile(copyPlantedKeyRE(privateKeys))
	if hits := linesHolding(keyRE.MatchString); len(hits) > 0 {
		t.Errorf("the data-only dump still names a private project by its key (%d lines):\n%s", len(hits), strings.Join(hits, "\n"))
	}
	for _, token := range []string{proseHex, proseDigits, proseUUID} {
		if hits := linesHolding(func(line string) bool { return strings.Contains(line, token) }); len(hits) > 0 {
			t.Errorf("the data-only dump still holds %s, which private prose held as its whole value (%d lines):\n%s", token, len(hits), strings.Join(hits, "\n"))
		}
	}
	if hits := linesHolding(func(line string) bool { return strings.Contains(strings.ToLower(line), markerLower) }); len(hits) > 0 {
		t.Fatalf("the data-only dump still contains private marker (%d lines):\n%s", len(hits), strings.Join(hits, "\n"))
	}
	for _, m := range pgDumpHexByteaRE.FindAllStringSubmatch(dumpText, -1) {
		decoded, decErr := hex.DecodeString(m[1])
		if decErr != nil {
			continue
		}
		if bytes.Contains(bytes.ToLower(decoded), []byte(markerLower)) {
			t.Fatalf("decoded bytea literal in the data-only dump still contains private marker")
		}
	}

	for _, bc := range allByteaCols {
		rows, err := database.Pool.Query(ctx, fmt.Sprintf(`select %s from %s where %s is not null`, quoteIdent(bc.col), quoteIdent(bc.table), quoteIdent(bc.col)))
		if err != nil {
			t.Fatalf("select bytea %s.%s: %v", bc.table, bc.col, err)
		}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				t.Fatalf("scan bytea %s.%s: %v", bc.table, bc.col, err)
			}
			if bytes.Contains(bytes.ToLower(raw), []byte(markerLower)) {
				rows.Close()
				t.Fatalf("bytea column %s.%s raw bytes still contain private marker", bc.table, bc.col)
			}
			if utf8.Valid(raw) {
				var asUTF8 string
				if err := database.Pool.QueryRow(ctx, `select convert_from($1::bytea, 'UTF8')`, raw).Scan(&asUTF8); err == nil {
					if strings.Contains(strings.ToLower(asUTF8), markerLower) {
						rows.Close()
						t.Fatalf("bytea column %s.%s convert_from(..., 'UTF8') still contains private marker", bc.table, bc.col)
					}
				}
			}
		}
		rows.Close()
	}

	if !strings.Contains(dumpText, publicKeep) {
		t.Errorf("the data-only dump lost public text marker %q", publicKeep)
	}
}

// TestTheScrubsSearchOfAnIssueHoldsTheWordsOfItsSpecVersionStoredAsADelta writes an issue whose
// spec the server edits once, stores the spec's first version as a delta (storeVersionAsDelta),
// fills search_text_versions, empties the issue's vectors and recomputes them as the scrub does
// for a private project (recomputePrivateSearchTextVersions): each of the issue's rows that names
// the first version holds "quokka", the word that version's text alone holds, and no row that
// names the second does.
func TestTheScrubsSearchOfAnIssueHoldsTheWordsOfItsSpecVersionStoredAsADelta(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var spec string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"SCRD","name":"Scrubbed delta"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"SCRD","title":"Harbour crane calibration","spec":"# Spec\n\nQuokka line.\n"}`)
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'SCRD-1' and is_primary`).Scan(&spec); err != nil {
			t.Fatalf("read the spec of SCRD-1: %v", err)
		}
		copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"Quokka line.","with":"Wombat line."}]}`)
	})
	if t.Failed() {
		t.FailNow()
	}
	storeVersionAsDelta(t, ctx, database.Pool, spec, 1)
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("FillToHorizon: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update search_text_versions set search = ''::tsvector where project_key = 'SCRD'`); err != nil {
		t.Fatalf("empty SCRD's search vectors: %v", err)
	}
	if err := recomputePrivateSearchTextVersions(ctx, database.Pool, []string{"SCRD"}); err != nil {
		t.Fatalf("recomputePrivateSearchTextVersions: %v", err)
	}
	for _, named := range []struct {
		number int
		holds  bool
	}{{1, true}, {2, false}} {
		var rows, matched int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where search @@ plainto_tsquery('english', 'quokka'))
			from search_text_versions
			where kind = 'issue' and id = 'SCRD-1' and spec_version = $1
		`, named.number).Scan(&rows, &matched); err != nil {
			t.Fatalf("read the rows of SCRD-1 that name version %d of its spec: %v", named.number, err)
		}
		want := 0
		if named.holds {
			want = rows
		}
		if rows == 0 || matched != want {
			t.Errorf("%d of the %d rows of SCRD-1 that name version %d of its spec hold the word \"quokka\", want %d", matched, rows, named.number, want)
		}
	}
}

// TestEachKeptIssueReferenceIsATypedIssueEventField holds copyIssueReferences to the server's type
// of a whole-issue event's payload: each path names, through model.IssueEventPayload's JSON fields,
// a string, a pointer to one or a list of them, so a renamed or retyped field fails here.
func TestEachKeptIssueReferenceIsATypedIssueEventField(t *testing.T) {
	t.Parallel()
	for _, path := range slices.Sorted(maps.Keys(copyIssueReferences)) {
		typ := reflect.TypeFor[model.IssueEventPayload]()
		for name := range strings.SplitSeq(path, ".") {
			field, ok := jsonFieldType(typ, name)
			if !ok {
				t.Errorf("%s: %s holds no JSON field %s", path, typ, name)
				typ = nil
				break
			}
			typ = field
			for typ.Kind() == reflect.Pointer {
				typ = typ.Elem()
			}
		}
		if typ == nil {
			continue
		}
		if typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.String {
			t.Errorf("%s is of type %s, which holds no issue key", path, typ)
		}
	}
}

func jsonFieldType(typ reflect.Type, name string) (reflect.Type, bool) {
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && tag == "" {
			embedded := field.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if found, ok := jsonFieldType(embedded, name); ok {
				return found, true
			}
			continue
		}
		if tag == name {
			return field.Type, true
		}
	}
	return nil, false
}

// TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition copies at multiple 2 a private project
// QZXP whose meaning vectors stand in a partition of their own, with its graphs, whose name, check,
// index names and bound the server makes from the project's key (store.EnsureMeaningVectorPartitions,
// store.BuildMeaningVectorIndexes). The copy renames the project: no spelling of QZXP, as the rows
// hold it or as the schema writes it (lower case in a name, quoted in a check or a bound), stands in
// the schema of the copy (a catalog read of its relations, types, constraints, indexes, partition
// bounds, defaults, triggers, statistics, rules, policies and comments) or in any of its rows; its
// issues and their replicas take the new key; and its meaning vectors, the replicas' among them,
// stand in the partition of the new key, whose check names the new key and to which a new row of
// the key routes.
func TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const private, spelled = "QZXP", "qzxp"
	writeSmallCopySource(t, database, private, 2)
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select 'issue', i.key, 'text', 'h', 'h', 'm', array_fill(0.025::real, array[1536])::vector, i.project_key, now()
		  from issues i where i.project_key = $1
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		private); err != nil {
		t.Fatalf("embed %s's issues: %v", private, err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	schemaSpelling := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select s.kind || ' ' || s.text from (
			  select 'relation', c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'type', t.typname::text from pg_type t where t.typnamespace = 'public'::regnamespace
			  union all
			  select 'constraint', c.conname || ' ' || pg_get_constraintdef(c.oid) from pg_constraint c where c.connamespace = 'public'::regnamespace
			  union all
			  select 'index', pg_get_indexdef(i.indexrelid) from pg_index i join pg_class c on c.oid = i.indexrelid where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'bound', c.relname || ' ' || pg_get_expr(c.relpartbound, c.oid) from pg_class c where c.relispartition and c.relnamespace = 'public'::regnamespace
			  union all
			  select 'default', c.relname || '.' || a.attname || ' ' || pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d
			    join pg_class c on c.oid = d.adrelid join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
			   where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'trigger', t.tgname::text from pg_trigger t join pg_class c on c.oid = t.tgrelid where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'statistics', s.stxname::text from pg_statistic_ext s where s.stxnamespace = 'public'::regnamespace
			  union all
			  select 'rule', r.rulename::text from pg_rewrite r join pg_class c on c.oid = r.ev_class where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'policy', p.polname::text from pg_policy p join pg_class c on c.oid = p.polrelid where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'comment', d.description from pg_description d join pg_class c on c.oid = d.objoid and d.classoid = 'pg_class'::regclass
			   where c.relnamespace = 'public'::regnamespace
			) s (kind, text)
			where strpos(lower(s.text), $1) > 0
			order by 1`, spelled)
		if err != nil {
			t.Fatalf("read the schema's names, definitions and bounds: %v", err)
		}
		named, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the schema's names, definitions and bounds: %v", err)
		}
		return named
	}
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.meaning_vectors_p_qzxp`).Scan(&copies); err != nil || copies != 2 {
		t.Fatalf("the source's partition of %s holds %d copies (%v), want its 2 issues'", private, copies, err)
	}
	if named := schemaSpelling(); len(named) < 4 {
		t.Fatalf("the source's schema spells %s in %d places, want its partition's name, check, indexes and bound: %v", private, len(named), named)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{private}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	key := rec.PrivateProjects[0]
	if key == private {
		t.Errorf("the copy keeps the private key %s", private)
	}
	if named := schemaSpelling(); len(named) > 0 {
		t.Errorf("the copy's schema spells the private key %s in %d places:\n%s", private, len(named), strings.Join(named, "\n"))
	}
	var held []string
	cur := ""
	for _, line := range strings.Split(dumpDataAsCopy(t, ctx, database), "\n") {
		if strings.HasPrefix(line, "COPY ") {
			cur = line
		} else if strings.Contains(strings.ToLower(line), spelled) {
			held = append(held, cur+" => "+line)
		}
	}
	if len(held) > 0 {
		t.Errorf("the copy's rows spell the private key %s in %d lines:\n%s", private, len(held), strings.Join(held[:min(len(held), 20)], "\n"))
	}
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1 and key like $1 || '-%'`, key).Scan(&issues); err != nil || issues != 4 {
		t.Errorf("the copy holds %d issues of %s keyed by it (%v), want the 2 renamed and their 2 replicas", issues, key, err)
	}
	var partition, check string
	var tables []string
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1),
		coalesce((select pg_get_constraintdef(c.oid) from pg_constraint c join pg_class r on r.oid = c.conrelid
		  where r.relnamespace = 'public'::regnamespace and r.relname = public.meaning_vectors_partition_name($1)
		    and c.conname = r.relname || '_project_check'), ''),
		coalesce((select array_agg(distinct m.tableoid::regclass::text) from meaning_vectors m where m.project_key = $1), '{}'),
		(select count(*) from meaning_vectors m where m.project_key = $1)`, key).Scan(&partition, &check, &tables, &copies); err != nil {
		t.Fatal(err)
	}
	if want := "CHECK ((project_key = '" + key + "'::text))"; check != want {
		t.Errorf("the copy's partition %s checks %q, want %q", partition, check, want)
	}
	if len(tables) != 1 || tables[0] != partition || copies != 4 {
		t.Errorf("the copy holds %d copies of %s in %v, want the 2 renamed and their 2 replicas' in %s", copies, key, tables, partition)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var routed string
	if err := tx.QueryRow(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ($1, 'issue', $1 || '-99', $1 || '-99', 'user', 'm', array_fill(0.025::real, array[1536])::vector::halfvec)
		returning tableoid::regclass::text`, key).Scan(&routed); err != nil || routed != partition {
		t.Errorf("a new copy of %s goes to %q (%v), want %s", key, routed, err, partition)
	}
}
