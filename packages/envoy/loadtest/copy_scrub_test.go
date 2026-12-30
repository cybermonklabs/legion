package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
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
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var pgDumpHexByteaRE = regexp.MustCompile(`\\x([0-9a-fA-F]{2,})`)

// TestNoTextOfAPrivateProjectSurvivesTheCopy implements Part B step 3's acceptance test:
// plants a marker in every column that can hold a private project's text, in every table a project
// owns (read from the schema, copy_owned_test.go, with a private row added where the table holds
// none), for private projects (both projects.visibility = 'private' and -private-projects) and
// author-visibility graph nodes, plus Yjs state, embeddings, search rows, and text_trees;
// copies at multiple 3; then verifies a data-only dump of every table (with every hex bytea literal decoded)
// and direct SQL reads (including convert_from(..., 'UTF8') on every bytea column) hold zero
// occurrences of the marker, while public non-author text survives and length/line/link counts
// are preserved. The display trees it holds are the ones the server's fill stores for the copy's
// texts, and no other. It copies this branch's schema, which holds each table and column that
// a rule names. The source's server stops before the planting, since the settlement of a document
// deletes rows of it. Before the copy each marker is read back from a private row, and no row that
// the copy's rule of private words counts as public holds one, since such a row keeps the word in
// every table.
func TestNoTextOfAPrivateProjectSurvivesTheCopy(t *testing.T) {
	t.Parallel()
	if copyReservedKindsHere(t) {
		return
	}
	database := storetest.Open(t)
	ctx := context.Background()
	handler, stop := newStoppableCopyTestServer(t, database)
	t.Cleanup(stop)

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

	stop()
	if owing := countTable(t, ctx, database.Pool, "doc_settlements_pending"); owing != 0 {
		t.Fatalf("the stopped server left %d documents owing a settlement, which would delete rows that the test plants", owing)
	}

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
		{`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
			select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, repeat('b', 40), verdict, actor
			from check_results where id = $1::uuid`, []any{resResp.Result.ID}},
		{`insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
			select id, $2::uuid, $3, '{}', '{}', '{"kind":"user","id":"alice"}'::jsonb from check_results where issue_key = $1 and id <> $2::uuid`, []any{privDBIssue.Key, resResp.Result.ID, planted}},
		{`insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('plan', '7a2d4e5f-6b7c-4d8e-9f0a-1b2c3d4e5f60', 'plan', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0)`, nil},
		{`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('plan', '7a2d4e5f-6b7c-4d8e-9f0a-1b2c3d4e5f60', 'part_of', 'issue', $1, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)`, []any{privDBIssue.Key}},
		{`insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id)
			select '7a2d4e5f-6b7c-4d8e-9f0a-1b2c3d4e5f60', 1, '{}', '{}', min(id) from events where issue_key = $1`, []any{privDBIssue.Key}},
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
	wantPlantedRowsPrivate(t, ctx, database, owned, privateKeys, marker)
	wantPlantedHeld(t, ctx, database, owned, privateKeys, plantedCols)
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

	var channelsBefore []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(channel) from projects, unnest(slack_channels) channel where key = any($1)`, privateKeys).Scan(&channelsBefore); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	copyReservedKinds(t, database, reservedKindsCopy{Multiple: 3, PrivateProjects: []string{"PRIVFLG"}, OutDir: outDir})
	rec, err := readCopyRecordFile(outDir)
	if err != nil {
		t.Fatalf("read the copy's record: %v", err)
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

	storedTrees := func() string {
		t.Helper()
		var trees string
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws(' ', encode(sum, 'hex'), mode, version, md5(tree)), e'\n' order by sum, mode, version), '') from text_trees`).Scan(&trees); err != nil {
			t.Fatal(err)
		}
		return trees
	}
	copiedTrees := storedTrees()
	if strings.Contains(copiedTrees, hex.EncodeToString(treeSum[:])) {
		t.Error("text_trees still holds the tree of a private document's text")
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
	for _, token := range append([]string{proseHex, proseDigits, proseUUID}, channelsBefore...) {
		if hits := linesHolding(func(line string) bool { return strings.Contains(line, token) }); len(hits) > 0 {
			t.Errorf("the data-only dump still holds %s, a whole value that only private rows held (%d lines):\n%s", token, len(hits), strings.Join(hits, "\n"))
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

	for _, statement := range []string{`truncate text_trees`, `delete from text_tree_rebuild`} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := runCopyDisplayTreeFill(t, ctx, database); err != nil {
		t.Fatalf("the server's display tree fill: %v", err)
	}
	if filled := storedTrees(); copiedTrees == "" || copiedTrees != filled {
		t.Errorf("the copy holds the display trees\n%s\nthe server's fill stores\n%s", copiedTrees, filled)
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

func embedProjectIssues(t *testing.T, ctx context.Context, database *store.Store, key string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select 'issue', i.key, 'text', 'h', 'h', 'm', array_fill(0.025::real, array[1536])::vector, i.project_key, now()
		  from issues i where i.project_key = $1
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		key); err != nil {
		t.Fatalf("embed %s's issues: %v", key, err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
}

func copySchemaSpelling(t *testing.T, ctx context.Context, database *store.Store, spelled string) []string {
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

func copyRowsSpelling(t *testing.T, ctx context.Context, database *store.Store, spelled string) []string {
	t.Helper()
	var held []string
	cur := ""
	for _, line := range strings.Split(dumpDataAsCopy(t, ctx, database), "\n") {
		if strings.HasPrefix(line, "COPY ") {
			cur = line
		} else if strings.Contains(strings.ToLower(line), spelled) {
			held = append(held, cur+" => "+line)
		}
	}
	return held
}

func meaningVectorsHNSWOn(t *testing.T, ctx context.Context, database *store.Store, key, graph string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_index i
		join pg_class x on x.oid = i.indexrelid join pg_class c on c.oid = i.indrelid join pg_am a on a.oid = x.relam
		where c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name($1)
		  and x.relnamespace = c.relnamespace and x.relname = $2 and a.amname = 'hnsw'
		  and i.indisvalid and i.indisready and i.indislive)`, key, graph).Scan(&held); err != nil {
		t.Fatalf("read the HNSW graph %s of %s's meaning vector partition: %v", graph, key, err)
	}
	return held
}

func meaningVectorPartitionOf(t *testing.T, ctx context.Context, database *store.Store, key string) (partition, check string, tables []string, copies int64) {
	t.Helper()
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1),
		coalesce((select pg_get_constraintdef(c.oid) from pg_constraint c join pg_class r on r.oid = c.conrelid
		  where r.relnamespace = 'public'::regnamespace and r.relname = public.meaning_vectors_partition_name($1)
		    and c.conname = r.relname || '_project_check'), ''),
		coalesce((select array_agg(distinct m.tableoid::regclass::text) from meaning_vectors m where m.project_key = $1), '{}'),
		(select count(*) from meaning_vectors m where m.project_key = $1)`, key).Scan(&partition, &check, &tables, &copies); err != nil {
		t.Fatal(err)
	}
	return partition, check, tables, copies
}

// TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition copies at multiple 2 a private project
// QZXP whose meaning vectors stand in a partition of their own, with an HNSW graph for each kind
// of store.MeaningGraphKinds, whose name, check, graph names and bound the server makes from the
// project's key (store.EnsureMeaningVectorPartitions, store.BuildMeaningVectorIndexes). The copy
// renames the project: no spelling of QZXP, as the rows hold it or as the schema writes it (lower
// case in a name, quoted in a check or a bound), stands in the schema of the copy or in any of its
// rows; its issues and their replicas take the new key; and its meaning vectors, the replicas'
// among them, stand in the partition of the new key, whose check names the new key, to which a new
// row of the key routes and on which the server's build makes the graph of each kind. No vector of
// embeddings or of meaning_vectors is near the source's, which is made from the private text; a
// replica's vector is its source's with a small change, so an equal vector is not the only leak.
// PostgreSQL makes the other vector columns of meaning_vectors from its embedding.
func TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const private, spelled = "QZXP", "qzxp"
	writeSmallCopySource(t, database, private, 2)
	embedProjectIssues(t, ctx, database, private)
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.meaning_vectors_p_qzxp`).Scan(&copies); err != nil || copies != 2 {
		t.Fatalf("the source's partition of %s holds %d copies (%v), want its 2 issues'", private, copies, err)
	}
	for _, kind := range store.MeaningGraphKinds {
		graph := store.MeaningGraphName("meaning_vectors_p_qzxp", kind.Key)
		if !meaningVectorsHNSWOn(t, ctx, database, private, graph) {
			t.Fatalf("the source's partition of %s holds no HNSW graph %s, so the copy would rename none of that kind", private, graph)
		}
	}
	if named := copySchemaSpelling(t, ctx, database, spelled); len(named) < 4 {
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
	if named := copySchemaSpelling(t, ctx, database, spelled); len(named) > 0 {
		t.Errorf("the copy's schema spells the private key %s in %d places:\n%s", private, len(named), strings.Join(named, "\n"))
	}
	if held := copyRowsSpelling(t, ctx, database, spelled); len(held) > 0 {
		t.Errorf("the copy's rows spell the private key %s in %d lines:\n%s", private, len(held), strings.Join(held[:min(len(held), 20)], "\n"))
	}
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1 and key like $1 || '-%'`, key).Scan(&issues); err != nil || issues != 4 {
		t.Errorf("the copy holds %d issues of %s keyed by it (%v), want the 2 renamed and their 2 replicas", issues, key, err)
	}
	partition, check, tables, copies := meaningVectorPartitionOf(t, ctx, database, key)
	if want := "CHECK ((project_key = '" + key + "'::text))"; check != want {
		t.Errorf("the copy's partition %s checks %q, want %q", partition, check, want)
	}
	if len(tables) != 1 || tables[0] != partition || copies != 4 {
		t.Errorf("the copy holds %d copies of %s in %v, want the 2 renamed and their 2 replicas' in %s", copies, key, tables, partition)
	}
	var embeddings, meanings int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from embeddings e where (e.embedding <=> source.v) < 0.5),
			(select count(*) from meaning_vectors m where (m.embedding <=> source.v::halfvec(1536)) < 0.5)
		  from (select array_fill(0.025::real, array[1536])::vector(1536) as v) source`).Scan(&embeddings, &meanings); err != nil {
		t.Fatal(err)
	}
	if embeddings != 0 || meanings != 0 {
		t.Errorf("%d vectors of embeddings and %d of meaning_vectors are near the private source's, want none", embeddings, meanings)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var routed string
	if err := tx.QueryRow(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ($1, 'issue', $1 || '-99', $1 || '-99', 'user', 'm', array_fill(0.025::real, array[1536])::vector::halfvec)
		returning tableoid::regclass::text`, key).Scan(&routed); err != nil || routed != partition {
		t.Errorf("a new copy of %s goes to %q (%v), want %s", key, routed, err, partition)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the copy's meaning vector indexes: %v", err)
	}
	for _, kind := range store.MeaningGraphKinds {
		graph := store.MeaningGraphName(partition, kind.Key)
		if !meaningVectorsHNSWOn(t, ctx, database, key, graph) {
			t.Errorf("the server's build makes no HNSW graph %s on the copy's partition %s", graph, partition)
		}
	}
}

// wantHiddenMeaningVectors runs the server's build of the graphs and then wants the vectors of a project that the
// server hides in the default partition alone, with no graph there, and no name or bound that holds the key.
func wantHiddenMeaningVectors(t *testing.T, ctx context.Context, database *store.Store, key string, want int64) {
	t.Helper()
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the copy's meaning vector indexes: %v", err)
	}
	const standing = "meaning_vectors_default"
	partition, _, tables, copies := meaningVectorPartitionOf(t, ctx, database, key)
	if !slices.Equal(tables, []string{standing}) || copies != want {
		t.Errorf("the copy holds %d vectors of the hidden project %s in %v, want %d in %s", copies, key, tables, want, standing)
	}
	if held, err := database.MeaningVectorNamesHoldKey(ctx, key); err != nil || held {
		t.Errorf("a name or a bound of meaning_vectors holds the hidden key %s = %t (%v), such as the partition %s", key, held, err, partition)
	}
	var graphs int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_index i join pg_class x on x.oid = i.indexrelid join pg_am a on a.oid = x.relam
		where i.indrelid = 'public.meaning_vectors_default'::regclass and a.amname = 'hnsw'`).Scan(&graphs); err != nil || graphs != 0 {
		t.Errorf("%s has %d graphs (%v), want none", standing, graphs, err)
	}
}

// TestTheCopyGivesAHiddenProjectNoMeaningVectorPartition copies at multiple 2 a project whose partition stands and
// that only its switch to private hides, as the server decides it (store.HiddenProjectSQL): the newest one counts, and
// a cancelled one hides nothing. A project whose switch stands is private for the copy although projects.visibility
// is still public.
func TestTheCopyGivesAHiddenProjectNoMeaningVectorPartition(t *testing.T) {
	t.Parallel()
	const key, spelled = "QZXP", "qzxp"
	for _, switches := range [][]string{{"cancelled", "preparing"}, {"preparing", "committed"}, {"preparing", "cancelled"}} {
		newest := switches[len(switches)-1]
		t.Run(newest, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			writeSmallCopySource(t, database, key, 2)
			embedProjectIssues(t, ctx, database, key)
			for i, state := range switches {
				if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
					values ($1, $2, $3, 'alice', now())`, key, i+1, state); err != nil {
					t.Fatal(err)
				}
			}
			rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
			if err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			if newest == "cancelled" {
				partition, _, tables, copies := meaningVectorPartitionOf(t, ctx, database, key)
				if len(rec.PrivateProjects) != 0 || !slices.Equal(tables, []string{partition}) || copies != 4 {
					t.Errorf("the copy takes %v as private and holds %d vectors of %s in %v, want none private and 4 in %s", rec.PrivateProjects, copies, key, tables, partition)
				}
				return
			}
			if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == key {
				t.Fatalf("the copy names the private projects %v, want one new key for %s", rec.PrivateProjects, key)
			}
			if named := copySchemaSpelling(t, ctx, database, spelled); len(named) > 0 {
				t.Errorf("the copy's schema spells %s:\n%s", key, strings.Join(named, "\n"))
			}
			if held := copyRowsSpelling(t, ctx, database, spelled); len(held) > 0 {
				t.Errorf("the copy's rows spell %s in %d lines:\n%s", key, len(held), strings.Join(held[:min(len(held), 20)], "\n"))
			}
			wantHiddenMeaningVectors(t, ctx, database, rec.PrivateProjects[0], 4)
		})
	}
}

// TestTheCopyRefusesASourceWithAMoveOfMeaningVectorsLeftHalfway plants what the source's server leaves of a move of a
// project's vectors that it had not ended at the recovery point. A copy of either kind refuses, and leaves each row and
// each partition as it was, those of meaning_vectors too.
func TestTheCopyRefusesASourceWithAMoveOfMeaningVectorsLeftHalfway(t *testing.T) {
	t.Parallel()
	const private, spelled = "QZXP", "qzxp"
	const detach = `alter table public.meaning_vectors detach partition public.meaning_vectors_p_qzxp`
	for name, left := range map[string]string{
		"detached from a hidden project": detach + `; update projects set visibility = 'private' where key = 'QZXP'`,
		"detached from a public project": detach,
		"unchecked":                      `create table public.meaning_vectors_p_qzxp_unchecked as select ''::text as kind, ''::text as id`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			writeSmallCopySource(t, database, private, 2)
			embedProjectIssues(t, ctx, database, private)
			if _, err := database.Pool.Exec(ctx, left, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			state := func() string {
				return strings.Join(copySchemaSpelling(t, ctx, database, spelled), "\n") + "\n" + dumpDataAsCopy(t, ctx, database)
			}
			before := state()
			for _, imageMigrated := range []bool{false, true} {
				_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
					Multiple: 2, SkipMigrate: true, ImageMigrated: imageMigrated, RecoveryPoint: time.Now().UTC(),
				})
				if err == nil || !strings.Contains(err.Error(), "left a move of meaning vectors halfway") {
					t.Errorf("the copy (image-migrated %t) ended with %v, want the source refused", imageMigrated, err)
				}
				if state() != before {
					t.Fatalf("the refused copy (image-migrated %t) changed the source", imageMigrated)
				}
			}
		})
	}
}

// TestARefusedCopyNamesNoPrivateKey stops a copy at each of its checks on the partitions of meaning_vectors, whose names
// and bounds hold the private project's key. Neither the error nor the output of the copy holds it, and no rename is
// committed.
//
//nolint:paralleltest // it captures the process's standard error and its default logger's output.
func TestARefusedCopyNamesNoPrivateKey(t *testing.T) {
	const private = "QZXP"
	const stillHeld = "still holds the old key of a private project"
	for _, tc := range []struct {
		name, plant, says string
		parted            bool
	}{
		{"a name that the rename leaves", `create sequence public.meaning_vectors_p_qzxp_left`, stillHeld, false},
		{"a bound that the rename leaves", `create table public.copy_odd_bound partition of public.meaning_vectors for values in ('QZXP')`, stillHeld, false},
		{"a partition that does not drop", `create view public.copy_odd_view as select id from public.meaning_vectors_p_qzxp`, "of a private project, whose rows its new key holds: SQLSTATE 2BP01", true},
		{"a move left halfway", `alter table public.meaning_vectors detach partition public.meaning_vectors_p_qzxp`, "left a move of meaning vectors halfway", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			writeSmallCopySource(t, database, private, 1)
			if tc.parted {
				embedProjectIssues(t, ctx, database, private)
			}
			if _, err := database.Pool.Exec(ctx, tc.plant); err != nil {
				t.Fatal(err)
			}
			output, err := os.Create(filepath.Join(t.TempDir(), "output"))
			if err != nil {
				t.Fatal(err)
			}
			refused := func() error {
				stderr, logged := os.Stderr, log.Writer()
				defer func() {
					os.Stderr = stderr
					log.SetOutput(logged)
				}()
				os.Stderr = output
				log.SetOutput(output)
				_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
					Multiple: 2, PrivateProjects: []string{private}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
				})
				return err
			}()
			if refused == nil || !strings.Contains(refused.Error(), tc.says) {
				t.Fatalf("the copy ended with %v, want a refusal that says %q", refused, tc.says)
			}
			if err := output.Close(); err != nil {
				t.Fatal(err)
			}
			printed, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(printed), "target guard passed") {
				t.Fatalf("the test captured %q, want the copy's own output", printed)
			}
			for from, text := range map[string]string{"error": refused.Error(), "output": string(printed)} {
				if strings.Contains(strings.ToLower(text), strings.ToLower(private)) {
					t.Errorf("the refused copy's %s holds the private key %s:\n%s", from, private, text)
				}
			}
			var kept bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from projects where key = $1)`, private).Scan(&kept); err != nil || !kept {
				t.Errorf("the refused copy keeps the project %s = %t (%v), want the rename not committed", private, kept, err)
			}
		})
	}
}

// TestTheCopyRenamesAPrivateKeyThatIsAWordToAKeyNoProjectHolds copies at multiple 2 a private
// project AZURE, whose key is a word of the server's code (copy_vocabulary.txt), with its meaning
// vectors in the partition it had while it was public, beside a public project whose key is the
// made-up key the id rule first draws for AZURE, and a copy.json whose ranking of the source names
// issues of both projects. The copy renames AZURE to a key neither project held: no spelling of
// AZURE stands in the copy's schema or rows, the public project keeps its key and its issue,
// AZURE's issues and their replicas take the new key, and its meaning vectors and the replicas'
// stand in the default partition, since the server hides the project. The copy's record ranks
// AZURE's issues by the new key and the public project's by its own, so the copy's ranking
// (rankCopyLargest) finds each replica of a ranked issue at the key the copy gave it.
func TestTheCopyRenamesAPrivateKeyThatIsAWordToAKeyNoProjectHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const private, spelled = "AZURE", "azure"
	if !copyServerVocabulary[private] {
		t.Fatalf("%s is no word of the server's code, so the test names no vocabulary key", private)
	}
	drawn, err := (&copyPrivateIDs{seed: copyDefaultScrubSeed, taken: map[string]bool{}}).image(private, 0)
	if err != nil {
		t.Fatal(err)
	}
	writeSmallCopySource(t, database, private, 2)
	writeSmallCopySource(t, database, drawn, 1)
	embedProjectIssues(t, ctx, database, private)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, private); err != nil {
		t.Fatal(err)
	}
	if held, err := database.MeaningVectorNamesHoldKey(ctx, private); err != nil || !held {
		t.Fatalf("the source holds a partition of %s = %t (%v), want the one it had while it was public", private, held, err)
	}
	outDir := t.TempDir()
	if err := writeCopyRecordFile(outDir, &copyRecord{Schema: copySchema, Largest: copyLargest{Rule: copyLargestRule, Candidates: 20, Clone: []copyLargeIssue{
		{Key: private + "-1", AnswerBytes: 900}, {Key: private + "-2", AnswerBytes: 800}, {Key: drawn + "-1", AnswerBytes: 700},
	}}}); err != nil {
		t.Fatal(err)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, OutDir: outDir, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 1 {
		t.Fatalf("the copy names the private projects %v, want AZURE's one", rec.PrivateProjects)
	}
	key := rec.PrivateProjects[0]
	if key == private || key == drawn {
		t.Fatalf("the copy names its private project %s, want a key neither %s nor the public %s", key, private, drawn)
	}
	if named := copySchemaSpelling(t, ctx, database, spelled); len(named) > 0 {
		t.Errorf("the copy's schema spells the private key %s in %d places:\n%s", private, len(named), strings.Join(named, "\n"))
	}
	if held := copyRowsSpelling(t, ctx, database, spelled); len(held) > 0 {
		t.Errorf("the copy's rows spell the private key %s in %d lines:\n%s", private, len(held), strings.Join(held[:min(len(held), 20)], "\n"))
	}
	for project, want := range map[string]int{key: 4, drawn: 2} {
		var issues int
		if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1 and key like $1 || '-%'`, project).Scan(&issues); err != nil || issues != want {
			t.Errorf("the copy holds %d issues of %s keyed by it (%v), want %d", issues, project, err, want)
		}
	}
	wantHiddenMeaningVectors(t, ctx, database, key, 4)

	var ranked []string
	for _, issue := range rec.Largest.Clone {
		ranked = append(ranked, issue.Key)
	}
	if want := []string{key + "-1", key + "-2", drawn + "-1"}; !slices.Equal(ranked, want) {
		t.Fatalf("the copy's record ranks the source's issues %v, want %v", ranked, want)
	}
	if err := rankCopyLargest(ctx, database.Pool, rec, 20, func(_ context.Context, key string) (int64, error) { return int64(len(key)), nil }); err != nil {
		t.Fatalf("rankCopyLargest: %v", err)
	}
	for _, issue := range rec.Largest.Clone {
		span := 2
		if strings.HasPrefix(issue.Key, drawn+"-") {
			span = 1
		}
		if want := replicaKey(t, issue.Key, span, 1); len(issue.Replicas) != 1 || issue.Replicas[0].Key != want {
			t.Errorf("the copy's ranking finds the replicas %+v of %s, want %s", issue.Replicas, issue.Key, want)
		}
	}
}

// TestAnAuthorOnlyGoingRunIsReplacedWhateverItsProject asks the command bar three questions, two in
// the public project PUBGO and one under no project, each stored as the server stores a run: its
// going_requests row; its interaction node, with its words, its end and its source, and the value
// tuples of its words and its source; and three frames of its answer, each a going_events row and a
// value tuple. One run of PUBGO is swept, as an hour old run is: its node is gone, its request and
// its events are deleted, and its tuples stay. A run is read by its author alone, so after the
// private scrub, with no private project, no row of any table holds what was written, each question
// keeps its byte length wherever it stands, and each run's node and its source tuple still name the
// source by which the hour's sweep removes a run (graphstore.SourceGoingRequests).
func TestAnAuthorOnlyGoingRunIsReplacedWhateverItsProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker, lower = "GoingSentinelQuokka", "goingsentinelquokka"
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('PUBGO', 'Public', 'alice', 'public')`); err != nil {
		t.Fatal(err)
	}
	questions := map[string]string{}
	swept := map[string]bool{}
	for _, asked := range []struct {
		project string
		swept   bool
	}{{project: "PUBGO"}, {project: ""}, {project: "PUBGO", swept: true}} {
		project := asked.project
		question, answer := "Where does "+marker+" ship from in "+project+"?", "It ships from "+marker+"."
		var run string
		if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}'::jsonb, $1, $2, now() + interval '1 hour') returning id::text`, project, question).Scan(&run); err != nil {
			t.Fatalf("ask under the project %q: %v", project, err)
		}
		questions[run], swept[run] = question, asked.swept
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				values ('interaction', $1, 'interaction', 'author', 'live',
					jsonb_build_object('words', $2::text, 'ends_at', '2026-12-01T10:20:30.123456789Z', 'source', $3::text),
					now(), '{"kind":"user","id":"alice"}', 0, nullif($4::text, ''))`, []any{run, question, graphstore.SourceGoingRequests, project}},
			{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
				('interaction', $1, 'words', 'value', $2, now(), '{"kind":"user","id":"alice"}', 0, true),
				('interaction', $1, 'source', 'value', $3, now(), '{"kind":"user","id":"alice"}', 0, true)`, []any{run, question, graphstore.SourceGoingRequests}},
			{`insert into going_events (request_id, sequence, name, data) values
				($1::uuid, 1, 'item', jsonb_build_object('kind', 'comment', 'text', $2::text)),
				($1::uuid, 2, 'text', jsonb_build_object('text', $2::text)),
				($1::uuid, 3, 'end', jsonb_build_object('state', 'done'))`, []any{run, answer}},
			{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select 'interaction', e.request_id::text, 'frame', 'value', ` + graphstore.FrameValueSQL("e.sequence", "e.name", "e.data") + `,
					e.created_at, '{"kind":"system","id":"going"}', 0, true
				from going_events e where e.request_id = $1::uuid`, []any{run}},
		} {
			if _, err := database.Pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
				t.Fatalf("store the run %s (%s): %v", run, stmt.sql, err)
			}
		}
		if asked.swept {
			for _, stmt := range []string{
				`update graph_nodes set state = 'gone' where kind = 'interaction' and id = $1`,
				`delete from going_requests where id::text = $1`,
			} {
				if _, err := database.Pool.Exec(ctx, stmt, run); err != nil {
					t.Fatalf("sweep the run %s (%s): %v", run, stmt, err)
				}
			}
		}
	}

	if _, _, err := scrubPrivateData(ctx, database, nil, 17, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	table := ""
	for _, line := range strings.Split(dumpDataAsCopy(t, ctx, database), "\n") {
		if strings.HasPrefix(line, "COPY ") {
			table = line
		}
		if strings.Contains(strings.ToLower(line), lower) {
			t.Errorf("a row holds %s after the scrub: %s => %s", marker, table, line)
		}
	}
	for run, question := range questions {
		var nodeWords, wordsTuple, source, sourceTuple string
		var frameTuples int
		if err := database.Pool.QueryRow(ctx, `select coalesce(n.attributes->>'words', ''), coalesce(n.attributes->>'source', ''),
				coalesce((select t.to_id from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id and t.kind = 'words'), ''),
				coalesce((select t.to_id from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id and t.kind = 'source'), ''),
				(select count(*) from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id and t.kind = 'frame')
			from graph_nodes n where n.kind = 'interaction' and n.id = $1`, run).Scan(&nodeWords, &source, &wordsTuple, &sourceTuple, &frameTuples); err != nil {
			t.Fatalf("read the node of the run %s after the scrub: %v", run, err)
		}
		if len(nodeWords) != len(question) || len(wordsTuple) != len(question) {
			t.Errorf("the run %s holds the words %q in its node and %q in its tuple after the scrub, want %d bytes in each", run, nodeWords, wordsTuple, len(question))
		}
		if frameTuples != 3 {
			t.Errorf("the run %s holds %d frame tuples after the scrub, want its 3", run, frameTuples)
		}
		if source != graphstore.SourceGoingRequests || sourceTuple != graphstore.SourceGoingRequests {
			t.Errorf("the run %s names the source %q in its node and %q in its tuple after the scrub, want %s, which the hour's sweep reads", run, source, sourceTuple, graphstore.SourceGoingRequests)
		}
		if swept[run] {
			continue
		}
		var words string
		var frames []string
		if err := database.Pool.QueryRow(ctx, `select r.words,
				coalesce((select array_agg(e.data::text order by e.sequence) from going_events e where e.request_id = r.id), '{}')
			from going_requests r where r.id = $1::uuid`, run).Scan(&words, &frames); err != nil {
			t.Fatalf("read the run %s after the scrub: %v", run, err)
		}
		if strings.Contains(strings.ToLower(words), lower) || len(words) != len(question) {
			t.Errorf("the run %s asks %q after the scrub, want %d bytes without %s", run, words, len(question), marker)
		}
		if len(frames) != 3 {
			t.Errorf("the run %s holds %d frames after the scrub, want its 3", run, len(frames))
		}
		for _, frame := range frames {
			if strings.Contains(strings.ToLower(frame), lower) {
				t.Errorf("a frame of the run %s holds %s after the scrub: %s", run, marker, frame)
			}
		}
	}
}

// TestAPrivateUploadKeepsOnlyItsMediaType uploads, through the server, a file to the issue of the
// private project PRIVUP twice under one name, declaring the Content-Type
// application/octet-stream; name="Proprietary Harbor", which the server keeps as sent for a file:
// the store holds two versions of the file, each with that type, and their artifact.created and
// artifact.version events, each naming it. After the private scrub each version, and each mime
// field of the two events, holds the media type alone, application/octet-stream, and neither event
// holds the parameter's words.
func TestAPrivateUploadKeepsOnlyItsMediaType(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const declared, mediaType = `application/octet-stream; name="Proprietary Harbor"`, "application/octet-stream"
	writeSmallCopySource(t, database, "PRIVUP", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIVUP'`); err != nil {
		t.Fatal(err)
	}
	handler := newCopyTestServer(t, database)
	for i := range 2 {
		var form bytes.Buffer
		mw := multipart.NewWriter(&form)
		_ = mw.WriteField("name", "notes.bin")
		part, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="notes.bin"`},
			"Content-Type":        {declared},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(bytes.Repeat([]byte{0xa5, byte(i)}, 64))
		_ = mw.Close()
		upload := httptest.NewRequest(http.MethodPost, "/api/v1/issues/PRIVUP-1/artifacts", &form)
		upload.Header.Set("Content-Type", mw.FormDataContentType())
		upload.Header.Set("X-Dispatch-User", "alice")
		answer := httptest.NewRecorder()
		if handler.ServeHTTP(answer, upload); answer.Code/100 != 2 {
			t.Fatalf("upload %d answered %d: %s", i+1, answer.Code, answer.Body.String())
		}
	}
	var artifact string
	var stored []string
	if err := database.Pool.QueryRow(ctx, `select a.id::text, array(select v.mime from artifact_versions v where v.artifact_id = a.id order by v.number)
		from artifacts a where a.issue_key = 'PRIVUP-1' and a.name = 'notes.bin'`).Scan(&artifact, &stored); err != nil {
		t.Fatalf("read the upload: %v", err)
	}
	if !slices.Equal(stored, []string{declared, declared}) {
		t.Fatalf("the upload's versions hold the types %q, want %q twice", stored, declared)
	}
	readEvents := func() map[string][]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select e.type || ' ' || e.payload::text,
				array(select v #>> '{}' from jsonb_path_query(e.payload, 'strict $.**.mime') v)
			from events e where e.type in ('artifact.created', 'artifact.version')
			  and (e.artifact_id::text = $1::text or e.payload->>'artifact_id' = $1::text or e.payload #>> '{artifact,id}' = $1::text)`, artifact)
		if err != nil {
			t.Fatalf("read the upload's events: %v", err)
		}
		out := map[string][]string{}
		var event string
		var mimes []string
		if _, err := pgx.ForEachRow(rows, []any{&event, &mimes}, func() error {
			out[event] = slices.Clone(mimes)
			return nil
		}); err != nil {
			t.Fatalf("read the upload's events: %v", err)
		}
		return out
	}
	if before := readEvents(); len(before) != 2 {
		t.Fatalf("the upload has the events %v, want its artifact.created and its artifact.version", before)
	}

	if _, _, err := scrubPrivateData(ctx, database, nil, 19, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select array(select v.mime from artifact_versions v where v.artifact_id = $1::uuid order by v.number)`, artifact).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stored, []string{mediaType, mediaType}) {
		t.Errorf("the upload's versions hold the types %q after the scrub, want %q twice", stored, mediaType)
	}
	after := readEvents()
	if len(after) != 2 {
		t.Errorf("the upload has %d events after the scrub, want its 2", len(after))
	}
	for event, mimes := range after {
		if len(mimes) != 1 || mimes[0] != mediaType {
			t.Errorf("the event %s names the types %q after the scrub, want %q", event, mimes, mediaType)
		}
		for _, word := range []string{"Proprietary", "Harbor"} {
			if strings.Contains(event, word) {
				t.Errorf("the event %s holds %s after the scrub", event, word)
			}
		}
	}
}

// TestAPrivateWritersPhaseAndRoleAreReplacedOneForOne copies at multiple 2 the private project
// PHASEX, whose issue holds two handoffs of the phase acme-merger, a slug its writer chose, and one
// of implement, a handoff word the Legion daemon writes, each with its handoff.recorded event; and
// whose Legion state holds, in legion_current and in legion_observations, a wait of the role
// acme-merger and one of the role planner. After the copy no handoff event or Legion row of the
// issue or of its replica names acme-merger; implement and planner stay as written; and
// acme-merger reads as one made-up slug of its length in every place it stood, so a reader that
// groups by phase or by role still sees one where the source had one. The replay's handoff-phase
// draw (loadMixPhases) reads two phases of each of the copy's issues from the handoffs it holds,
// each the phase its events name, and the server answers the newest handoff of each by that phase
// (GET /api/v1/issues/{key}/handoffs/{phase}/latest, the read the replay sends).
func TestAPrivateWritersPhaseAndRoleAreReplacedOneForOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const custom = "acme-merger"
	writeSmallCopySource(t, database, "PHASEX", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PHASEX'`); err != nil {
		t.Fatal(err)
	}
	for _, h := range []struct {
		phase   string
		version int
	}{{custom, 1}, {custom, 2}, {"implement", 1}} {
		if _, err := database.Pool.Exec(ctx, `with h as (
				insert into handoffs (issue_key, phase, version, body, author)
				values ('PHASEX-1', $1, $2, '{}', '{"kind":"session","id":"ses-phase"}'::jsonb) returning id
			)
			insert into events (seq, type, actor, payload, notify, issue_key, project_key, published_at)
			select (select max(e.seq) + 1 from events e where e.issue_key = 'PHASEX-1'), 'handoff.recorded',
				'{"kind":"session","id":"ses-phase"}'::jsonb, jsonb_build_object('handoff_id', h.id::text, 'phase', $1::text, 'version', $2::int),
				false, 'PHASEX-1', (select e.project_key from events e where e.issue_key = 'PHASEX-1' order by e.seq limit 1), now()
			from h`, h.phase, h.version); err != nil {
			t.Fatalf("write the %s handoff %d: %v", h.phase, h.version, err)
		}
	}
	for _, wait := range []struct{ field, role string }{{"waiting_on", custom}, {"held_on", "planner"}} {
		value := `{"kind":"ask","role":"` + wait.role + `"}`
		if _, err := database.Pool.Exec(ctx, `insert into legion_current (project, issue_key, field, value, observed_at) values ('PHASEX', 'PHASEX-1', $1, $2::jsonb, now())`, wait.field, value); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into legion_observations (project, issue_key, field, value) values ('PHASEX', 'PHASEX-1', $1, $2::jsonb)`, wait.field, value); err != nil {
			t.Fatal(err)
		}
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	key := rec.PrivateProjects[0]
	issues := []string{key + "-1", replicaKey(t, key+"-1", 1, 1)}
	images := map[string]bool{}
	for _, issue := range issues {
		for what, read := range map[string]struct {
			sql, kept string
		}{
			"handoff phases": {`select payload->>'phase' from events where issue_key = $1 and type = 'handoff.recorded'`, "implement"},
			"wait roles": {`select value->>'role' from legion_current where issue_key = $1
				union all select value->>'role' from legion_observations where issue_key = $1`, "planner"},
		} {
			rows, err := database.Pool.Query(ctx, read.sql, issue)
			if err != nil {
				t.Fatal(err)
			}
			held, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			counts := map[string]int{}
			for _, value := range held {
				counts[value]++
			}
			kept := counts[read.kept]
			delete(counts, read.kept)
			if kept == 0 || len(counts) != 1 {
				t.Errorf("%s's %s are %v after the copy, want %s kept and one other value", issue, what, held, read.kept)
				continue
			}
			for value, n := range counts {
				if value == custom || len(value) != len(custom) || n != 2 {
					t.Errorf("%s's %s are %v after the copy, want %s twice as one made-up slug of its length", issue, what, held, custom)
				}
				images[value] = true
			}
		}
	}
	if len(images) != 1 {
		t.Errorf("the copy replaces %s by %d values across its issues, phases and roles, want one: %v", custom, len(images), images)
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pools := mixPools{phases: map[string][]string{}}
	if err := loadMixPhases(ctx, conn.Conn(), &pools, issues); err != nil {
		t.Fatalf("loadMixPhases: %v", err)
	}
	handler := newCopyTestServer(t, database)
	for _, issue := range issues {
		phases := pools.phases[issue]
		if len(phases) != 2 || !slices.Contains(phases, "implement") || slices.Contains(phases, custom) {
			t.Errorf("the replay's handoff-phase draw reads the phases %v of %s, want implement and one made-up phase", phases, issue)
		}
		for _, phase := range phases {
			if phase != "implement" && !images[phase] {
				t.Errorf("%s's handoffs hold the phase %q and its events name %v, want the one phase in both", issue, phase, slices.Collect(maps.Keys(images)))
			}
			read := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+issue+"/handoffs/"+phase+"/latest", nil)
			read.Header.Set("X-Dispatch-User", "alice")
			answer := httptest.NewRecorder()
			if handler.ServeHTTP(answer, read); answer.Code != http.StatusOK {
				t.Errorf("GET %s's handoff of the phase %s answered %d: %s", issue, phase, answer.Code, answer.Body.String())
			}
		}
	}
}

// TestAPrivateCustomRoleReadsAsOneWordWhereverTheCopyHoldsIt gives the private project ROLEX's
// issue one role its writer chose, acme-merger, in each place the copy holds a step's or a claim's
// role: a result.recorded event's role, a retro step's role attribute and its role tuple, a
// Legion claim field (claim.acme-merger), the Legion step_role value and a key of the issue's
// idle_by_role, beside the daemon's role planner. After the private scrub each place reads one
// same made-up word of acme-merger's length, so a reader that joins them still finds one role,
// planner stays as written, and neither acme nor merger stands in any of them.
func TestAPrivateCustomRoleReadsAsOneWordWhereverTheCopyHoldsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const custom, step = "acme-merger", "7a1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	writeSmallCopySource(t, database, "ROLEX", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'ROLEX'`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: step, Issue: "ROLEX-1", Project: new("ROLEX"), Task: new("default"),
		Kind: new(workflowstore.StepKindRetro), Place: new(0), Role: new(custom), Generation: new(int64(1)),
	}, model.Actor{Kind: "session", ID: "legion-daemon:ROLEX"}, time.Now()); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("write ROLEX-1's step through workflowstore: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`insert into events (seq, type, actor, payload, notify, issue_key, project_key, published_at)
			select (select max(e.seq) + 1 from events e where e.issue_key = 'ROLEX-1'), 'result.recorded', '{"kind":"session","id":"ses-role"}'::jsonb,
				jsonb_build_object('role', 'acme-merger'::text, 'verdict', 'pass'), false, 'ROLEX-1',
				(select e.project_key from events e where e.issue_key = 'ROLEX-1' order by e.seq limit 1), now()`,
		`insert into legion_current (project, issue_key, field, value, observed_at) values
			('ROLEX', 'ROLEX-1', 'claim.acme-merger', '"working"', now()), ('ROLEX', 'ROLEX-1', 'step_role', '"acme-merger"', now())`,
		`insert into issue_facts (project_key, issue_key, idle_by_role) values ('ROLEX', 'ROLEX-1', '{"acme-merger": 5, "planner": 2}')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	_, ids, err := scrubPrivateData(ctx, database, nil, 31, nil)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	issue := ids.key("ROLEX") + "-1"
	read := map[string]string{
		"the event's role":       `select coalesce(string_agg(payload->>'role', ','), '') from events where issue_key = $1 and type = 'result.recorded'`,
		"the step's attribute":   `select coalesce(string_agg(attributes->>'role', ','), '') from workflow_nodes where id = $2`,
		"the step's tuple":       `select coalesce(string_agg(to_id, ','), '') from workflow_tuples where from_id = $2 and kind = 'role' and to_kind = 'value'`,
		"the claim field":        `select coalesce(string_agg(substr(field, length('claim.') + 1), ','), '') from legion_current where issue_key = $1 and starts_with(field, 'claim.')`,
		"the step_role value":    `select coalesce(string_agg(value #>> '{}', ','), '') from legion_current where issue_key = $1 and field = 'step_role'`,
		"the idle_by_role key":   `select coalesce(string_agg(k, ','), '') from issue_facts f cross join lateral jsonb_object_keys(f.idle_by_role) k where f.issue_key = $1 and k <> 'planner'`,
		"the daemon's role kept": `select coalesce(string_agg(k, ','), '') from issue_facts f cross join lateral jsonb_object_keys(f.idle_by_role) k where f.issue_key = $1 and k = 'planner'`,
	}
	images := map[string][]string{}
	for _, where := range slices.Sorted(maps.Keys(read)) {
		var held string
		if err := database.Pool.QueryRow(ctx, "select ("+read[where]+") from (select $1::text, $2::text) p", issue, step).Scan(&held); err != nil {
			t.Fatalf("read %s after the scrub: %v", where, err)
		}
		if where == "the daemon's role kept" {
			if held != "planner" {
				t.Errorf("%s reads %q after the scrub, want planner", where, held)
			}
			continue
		}
		if held == custom || len(held) != len(custom) || strings.Contains(held, "acme") || strings.Contains(held, "merger") {
			t.Errorf("%s reads %q after the scrub, want one made-up word of %s's length", where, held, custom)
		}
		images[held] = append(images[held], where)
	}
	if len(images) != 1 {
		t.Errorf("the copy reads %s as %d values across its places, want one: %v", custom, len(images), images)
	}
}

// TestTheCopyKeepsNoPersonsRefreshToken copies a source in which two people hold a sealed sign-in
// refresh token and its confirmation, as production's people rows do: the copy keeps both people
// and holds no refresh token and no confirmation, so no production credential reaches the copy
// and each person a run names signs in again through the run's own issuer.
func TestTheCopyKeepsNoPersonsRefreshToken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "TOKS", 1)
	if _, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at, sub, name)
		values ('ann@example.com', 'v1:sealed-ann', now(), 'sub-ann', 'Ann'), ('bob@example.com', 'v1:sealed-bob', now(), 'sub-bob', 'Bob')
		on conflict (email) do update set refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	var kept, signedIn int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where email in ('ann@example.com', 'bob@example.com')),
		count(*) filter (where refresh_token is not null or confirmed_at is not null) from people`).Scan(&kept, &signedIn); err != nil {
		t.Fatal(err)
	}
	if kept != 2 || signedIn != 0 {
		t.Errorf("the copy keeps %d of the 2 people and %d sign-ins with a refresh token or a confirmation, want 2 and 0", kept, signedIn)
	}
}

// TestMeasurePoolCost is a measurement, not for main.
func TestMeasurePoolCost(t *testing.T) {
	ctx := t.Context()
	one := func(old bool) (time.Duration, error) {
		database := storetest.Open(t)
		writeSmallCopySource(t, database, "QZXP", 1)
		if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private'`); err != nil {
			return 0, err
		}
		start := time.Now()
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{"QZXP"}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
		return time.Since(start), err
	}
	for round := range 5 {
		for _, width := range []int{1, 6} {
			for _, old := range []bool{round%2 == 0, round%2 != 0} {
				measureTestPool = old
				type result struct {
					took time.Duration
					err  error
				}
				results := make(chan result, width)
				for range width {
					go func() {
						took, err := one(old)
						results <- result{took, err}
					}()
				}
				for range width {
					r := <-results
					t.Logf("MEASURE round=%d width=%d old=%t ms=%d err=%v", round, width, old, r.took.Milliseconds(), r.err)
				}
			}
		}
	}
	t.Fatal("MEASURE ended")
}
