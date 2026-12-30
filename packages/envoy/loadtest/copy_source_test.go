package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchidentity "github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

func newCopyTestServer(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := newCopyTestServerWith(t, database, func(*dispatchapi.DepsInput) {})
	return handler
}

func newCopyTestServerWith(t *testing.T, database *store.Store, set func(*dispatchapi.DepsInput)) (http.Handler, dispatchapi.Background) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	ident := dispatchidentity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("copy-test-signing-key"), nil)}
	docSvc := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: ident,
	})
	input := dispatchapi.DepsInput{
		Store:    database,
		Identity: ident,
		Docs:     docSvc,
		Events:   broker,
	}
	set(&input)
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		cancel()
		t.Fatalf("api.NewDeps: %v", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, ctx, deps)
	t.Cleanup(func() {
		cancel()
		bg.Wait()
		if err := docSvc.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown docs service: %v", err)
		}
	})
	return mux, bg
}

func copyTestPost(t *testing.T, handler http.Handler, path, body string) []byte {
	t.Helper()
	return copyTestSend(t, handler, http.MethodPost, path, body)
}

func copyTestSend(t *testing.T, handler http.Handler, method, path, body string) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("%s %s -> %d: %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

const copyTestMultiple = 3

func countTable(t testing.TB, ctx context.Context, pool *store.Pool, table string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

var copySmallTitles = []string{"Harbour crane calibration", "Glacier survey logistics", "Violin bridge repair", "Orchard pruning schedule"}

func writeSmallCopySource(t *testing.T, database *store.Store, key string, n int) {
	t.Helper()
	t.Run("write "+key, func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+key+`","name":"Copy source"}`)
		for i := 1; i <= n; i++ {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+key+`","title":"`+copySmallTitles[i-1]+`","spec":"# Spec\n\nCopied text.\n"}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"-"+strconv.Itoa(i)+"/comments", `{"body":"A comment on the copied issue."}`)
		}
	})
}

// taskWorkflowSource is one issue's workflow in the tables of the newer server, as rows of the
// project {P} that say {W} wherever a person or an agent wrote the words. The run's second report
// stands before its first in the table, a legacy inclusion names no attempt, and a removed
// document's room state names no document.
const taskWorkflowSource = `
insert into asks (id, issue_key, author, question) values (md5('{P}/ask')::uuid, '{P}-1', '{"kind":"session","id":"ses-{P}"}', 'Which lane?');
insert into events (issue_key, seq, type, actor, payload, notify, created_at)
	values ('{P}-1', 1000, 'workflow.wait.declared', '{"kind":"session","id":"ses-{P}"}', jsonb_build_object('wait_id', md5('{P}/people')::uuid), false, now());
insert into events (issue_key, seq, type, actor, payload, notify, created_at)
	select '{P}-1', 1001, 'workflow.wait.acknowledged', '{"kind":"session","id":"ses-{P}"}',
		jsonb_build_object('wait_id', md5('{P}/people')::uuid, 'deadline_event_id', max(id)), false, now() from events where issue_key = '{P}-1';
insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, plan_cancellation_answers)
	select kind, md5('{P}/' || name)::uuid::text, kind, 'project', 'live', attributes::jsonb, now(), '{"kind":"session","id":"ses-{P}"}', 0, answers::jsonb from (values
		('plan', 'plan', '{"issue":"{P}-1"}', '{"1":{"body":{"cancellations":[{"task":"old","reason":"{W} plans"}]}}}'),
		('step', 'step-1', '{"task":"build","generation":1,"started_at":"2026-12-01T00:00:00Z"}', '{}'),
		('step', 'step-2', '{"task":"build","generation":1,"started_at":"2026-12-02T00:00:00Z"}', '{}')) n (kind, name, attributes, answers);
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select kind, id, 'part_of', 'issue', '{P}-1', now(), made_by, 0 from workflow_nodes where made_by->>'id' = 'ses-{P}';
insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id, event_ids)
	select md5('{P}/plan')::uuid::text, 1, '{"cancellations":[{"task":"old","reason":"{W} stopped"}]}', '{"id":"old","why":"{W} answered"}', min(id), array[min(id), max(id)]
	from events where issue_key = '{P}-1';
insert into workflow_task_slots (issue_key, task_key, task_id, attempt, release_id, cancel_reason, result_attempt, fixes_defect, archive)
	values ('{P}-1', 'default/build', 'build', md5('{P}/attempt-2')::uuid, md5('{P}/release')::uuid, '{W} waits', md5('{P}/attempt-1')::uuid, md5('{P}/report-1')::uuid, '{"task":"build","commit":"{W}"}');
insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, previous_attempt, failure_round)
	select '{P}-1', md5('{P}/attempt-' || n)::uuid, 'default/build', 'build', md5('{P}/step-1')::uuid, '{P}', md5('{P}/plan')::uuid::text, 1,
		'{"id":"build","role":"tester","type":"testing","team_issue":"{P}-1","text":"{W} builds"}',
		case n when 2 then md5('{P}/attempt-1')::uuid end, case n when 2 then md5('{P}/round')::uuid end from generate_series(1, 2) n;
insert into workflow_task_attempt_inputs values ('{P}-1', md5('{P}/attempt-2')::uuid, md5('{P}/attempt-1')::uuid, true);
insert into workflow_task_take_requests values ('{P}-1', md5('{P}/take')::uuid, 'default/build', md5('{P}/step-1')::uuid, '{P}', 3, md5('{P}/attempt-2')::uuid);
insert into workflow_task_failure_rounds (issue_key, id, inputs, members, failed, reports)
	select '{P}-1', md5('{P}/round')::uuid, array[a], array[a], array[a], array[md5('{P}/report-1')::uuid] from (values (md5('{P}/attempt-1')::uuid)) v (a);
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, readiness_revision, placement, scope_end)
	values ('{P}-1', md5('{P}/attempt-2')::uuid, 1, md5('{P}/attempt-2')::uuid::text, 'step', 0, 1, 'ses-{P}', md5('{P}/binding')::uuid, 'claude', 3,
		'{"workspace":"issue","place_key":"{P}-1","repository":"octo/{W}"}', '{"kind":"stopped","session":"ses-{P}","generation":1,"at":"2026-12-01T00:00:00Z"}');
update workflow_run_launches set team_lifecycle_event_id = (select min(id) from events where issue_key = '{P}-1') where issue_key = '{P}-1';
insert into workflow_run_reports (id, issue_key, run_id, launch, after_receipt, summary, verdict, commit_id, failed_tasks, state, reason, historical_body, result_pull_request)
	select md5('{P}/report-' || n)::uuid, '{P}-1', md5('{P}/attempt-2')::uuid, 1, case n when 2 then md5('{P}/report-1')::uuid end, '{W} reports', 'fail', '', '{build}',
		case n when 1 then 'returned' else 'accepted' end, case n when 1 then '{W} returned' else '' end, '{W} history', '{"repository":"octo/{W}","number":7}' from generate_series(1, 2) n;
update workflow_run_reports set verdict = 'pass' where id = md5('{P}/report-1')::uuid;
insert into workflow_run_report_acceptances values ('daemon', 'forward-report-{P}', 'd', 'ses-{P}', md5('{P}/report-2')::uuid, '{"status":"accepted"}');
insert into workflow_run_report_refusals values ('daemon', 'forward-refusal-{P}', 'd', '{P}-1', md5('{P}/attempt-2')::uuid, 1, 'ses-{P}', 409, 'stale', '{W} refused');
insert into workflow_task_defects values ('{P}-1', md5('{P}/attempt-1')::uuid, md5('{P}/report-1')::uuid);
insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial, log_url, job_name)
	values ('{P}-1', md5('{P}/attempt-1')::uuid, md5('{P}/attempt-2')::uuid, md5('{P}/round')::uuid, 'octo/{W}', 'h', 'k1', 1, 'https://github.com/octo/{W}/actions/runs/1', '{W}');
insert into workflow_task_waits (issue_key, id, attempt, launch, session, waiting_on, wake_at, declared_at)
	values ('{P}-1', md5('{P}/wait')::uuid, md5('{P}/attempt-2')::uuid, 1, 'ses-{P}', '{W} waits', now(), now());
insert into workflow_people_waits select '{P}-1', md5('{P}/people')::uuid, md5('{P}/ask')::uuid, 1, (payload->>'deadline_event_id')::bigint, id
	from events where issue_key = '{P}-1' and type = 'workflow.wait.acknowledged';
insert into workflow_task_imports (issue_key, import_id, plan_id, contents)
	select '{P}-1', md5('{P}/import')::uuid, md5('{P}/plan')::uuid, jsonb_build_object('import_id', md5('{P}/import')::uuid, 'plan', jsonb_build_object('text', '{W} planned'),
		'attempts', jsonb_build_array(jsonb_build_object('id', md5('{P}/attempt-2')::uuid, 'team_run', md5('{P}/step-1')::uuid, 'launches', '[{"session":"ses-{P}"}]'::jsonb)),
		'waits', jsonb_build_array(jsonb_build_object('source_event_id', declaration_event))) from workflow_people_waits where issue_key = '{P}-1';
insert into workflow_task_import_continuations select issue_key, md5('{P}/attempt-2')::uuid, contents->'attempts'->0 from workflow_task_imports where issue_key = '{P}-1';
insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
	values ('{P}-1', md5('{P}/report-2')::uuid, 'octo/{W}', 7, 'main', 'b', 'h');
insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included, accepted_attempt, accepted_report)
	values ('octo/{W}', 'r', 'h', 'm', true, md5('{P}/attempt-2')::uuid, md5('{P}/report-2')::uuid), ('octo/{W}', 'r', 'h', 'm', true, default, default);
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, base_sha_ref, state, issue_key)
	values ('octo/{W}', 7, 'h', 'topic/{W}', '{W}/base', '{W}/base', 'open', '{P}-1');
insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_branch) values ('octo/{W}', 7, '{P}-1', 'default/build', 'topic/{W}');
insert into workflow_task_github_readiness_owed values ('{P}-1', 'octo/{W}', 7, 'h', '["main"]', true);
insert into workflow_task_readiness_base_tips values ('octo/{W}', 'main', 'b', now());
insert into workflow_task_readiness_repositories values ('octo/{W}');
insert into repository_default_branches (repo, default_branch, read_at) values ('octo/{W}', 'main', now());
insert into repository_default_branch_read_retries values ('octo/{W}', now());
insert into project_repository_ids (project, repo, repository_id) values ('{P}', 'octo/{W}', 1);
insert into merge_window_passes (repo, missing_facts) values ('octo/{W}', '{"judged_at":"2026-12-01T00:00:00Z","since":{"the owners of {W}/x.go in #7":"2026-12-01T00:00:00Z"}}');
insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, reason, revision, children, request_reason)
	values ('{P}-1', md5('{P}/close')::uuid, 1, '{"kind":"session","id":"ses-{P}"}', 'refused', '{W} open', 2, '["{P}-1"]', '{W} asks');
insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, run_branch)
	select md5('{P}/result-' || n)::uuid, '{P}-1', '{P}-1', a.id, 'k1', 1, '', '', repeat('a', 40), 'fail', '{"kind":"session","id":"ses-{P}"}', 'topic/{W}'
	from (select id from artifacts where issue_key = '{P}-1' order by is_primary desc limit 1) a, generate_series(1, 2) n;
insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
	values (md5('{P}/result-2')::uuid, md5('{P}/result-1')::uuid, '{W} reran', '{"branch":"topic/{W}","environment":"{W} laptop"}', '{"branch":"main","environment":"{W} host"}', '{"kind":"user","id":"alice"}');
insert into check_state_pull_scope_owed values ('{P}-1', '7'::xid8) on conflict do nothing;
insert into delivery_rank_order_wakes values (7, '{P}', true);
insert into doc_room_state (artifact_id, generation, head) select id, 1, 999 from (select id from artifacts where issue_key = '{P}-1' order by is_primary desc limit 1) a
	on conflict (artifact_id) do update set generation = 1, head = 999;
insert into doc_room_state (artifact_id, removed, removed_at) values (md5('{P}/removed')::uuid, true, now());
insert into issue_continuations values (md5('{P}/list')::uuid, 'alice', 'GET /api/v2/issues', '', repeat('a', 64), '{{P}}', 1, now(), now() + interval '15 minutes');
insert into issue_continuation_keys values (md5('{P}/list')::uuid, 0, '{{P}-1}');
insert into qualified_need_legacy_instances values (md5('{P}/server')::uuid);
`

func writeTaskWorkflow(t *testing.T, database *store.Store, project, word string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), strings.NewReplacer("{P}", project, "{W}", word).Replace(taskWorkflowSource)); err != nil {
		t.Fatalf("write the workflow of %s: %v", project, err)
	}
}

func replicaKey(t testing.TB, key string, np, r int) string {
	t.Helper()
	i := strings.LastIndexByte(key, '-')
	n, err := strconv.Atoi(key[i+1:])
	if i < 0 || err != nil {
		t.Fatalf("%q is no issue key", key)
	}
	return key[:i] + "-" + strconv.Itoa(n+r*np)
}

func writeResumeCopySource(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	t.Run("write resume source", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"RES","name":"Resume source"}`)
		for i := 1; i <= 4; i++ {
			key := "RES-" + strconv.Itoa(i)
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"RES","title":"`+copySmallTitles[i-1]+`","spec":"# Spec\n\nCopied text.\n"}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/comments", `{"body":"A comment on the copied issue."}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/messages", `{"body":"A message on the copied issue."}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/asks", `{"question":"Ship `+key+`?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
			checkID := "k" + strconv.Itoa(i)
			verification := ":::check{#" + checkID + " surface=\"cli\" run=\"go test ./...\" negative_control=\"Break the fixture check.\"}\nResume verification check.\n:::\n"
			artifactBody, err := json.Marshal(map[string]any{"name": "verification.md", "content": verification})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/artifacts", string(artifactBody))
			resultBody, err := json.Marshal(map[string]any{
				"check": checkID, "surface": "cli", "run": "go test ./...",
				"observed":         "fixture check " + checkID + " passed",
				"commit":           fmt.Sprintf("%040x", i),
				"negative_control": "fails when broken", "verdict": "pass",
			})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/results", string(resultBody))
		}
	})
	for i := 1; i <= 2; i++ {
		sid := "resume-session-" + strconv.Itoa(i)
		if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ($1, $2, now()) on conflict (session_id) do nothing`, sid, fmt.Sprintf("Resume session %d", i)); err != nil {
			t.Fatalf("insert session_titles: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into session_owners (session_id, login, first_at) values ($1, 'alice', now())`, sid); err != nil {
			t.Fatalf("insert session_owners: %v", err)
		}
	}
}

func recordRestoreSource(t *testing.T, conn *pgx.Conn, rec restoreRecord) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		return writeRestoreRecord(t.Context(), tx, restoreRecordSource, rec)
	}); err != nil {
		t.Fatal(err)
	}
}
