package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func copyProtocolDaemon(t *testing.T, database *store.Store, project string) func(method, path string, body any) {
	t.Helper()
	send := copyProtocolWriter(t, database, project, true)
	return func(method, path string, body any) { send(method, path, body) }
}

func frameString(t *testing.T, frame model.GraphFrame, key string) string {
	t.Helper()
	var value string
	if err := json.Unmarshal(frame.Data[key], &value); err != nil {
		t.Fatalf("frame %d's %s is no string: %v", frame.Sequence, key, err)
	}
	return value
}

func copyProtocolWriter(t *testing.T, database *store.Store, project string, daemonOnly bool) func(method, path string, body any) []byte {
	t.Helper()
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "credentials")
	if err := mintMixCredentials(ctx, newStoreTestCopyTarget(t, database), copyRecord{
		Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: project, Issues: 1}},
	}, dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "introspections.json"))
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	const account = "dispatch-account"
	broker := httptest.NewServer((&stubBroker{
		token: account, introspections: answers, latency: time.Millisecond, lg: log.New(io.Discard, "", 0),
	}).handler())
	t.Cleanup(broker.Close)
	var handler http.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", writeSecretFile(t, dir, "account", []byte(account))),
		Origins:   []string{server.URL},
		Replay:    dpopreplay.NewDPoPProofs(database.Pool),
		Address:   func(*http.Request) string { return "127.0.0.1" },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler = newAgentTestServerWith(t, database, func(in *dispatchapi.DepsInput) { in.BrokerTokens = verifier })
	credentials, err := readMixCredentials(mixReplayOptions{
		brokerKeyFile:          filepath.Join(dir, "broker-key.pem"),
		daemonBrokerTokensFile: filepath.Join(dir, "daemon-broker-tokens.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	daemon := credentials[daemonCredentialKey(project)]
	if daemon == nil {
		t.Fatal("the credential fixture minted no project daemon")
	}
	if !daemonOnly {
		token, err := os.ReadFile(filepath.Join(dir, "broker-token"))
		if err != nil {
			t.Fatal(err)
		}
		daemon = &callerCredential{token: strings.TrimSpace(string(token)), key: daemon.key}
	}
	return func(method, path string, body any) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		if err := daemon.present(request.Header, request.Method, request.URL.String()); err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode/100 != 2 {
			t.Fatalf("%s %s -> %d: %s", method, path, response.StatusCode, answer)
		}
		return answer
	}
}

//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestH26PrivateRetroRatingEventIsScrubbed(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	const step, marker = "2c758016-982b-48da-b840-37be788d1e72", "H26RetroPrivateReasonQuokkaZebra"
	const reason = marker + " delayed the rollout."
	writeSmallCopySource(t, database, "RTR", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'RTR'`); err != nil {
		t.Fatal(err)
	}
	var eventID int64
	t.Run("write through the daemon API", func(t *testing.T) {
		send := copyProtocolDaemon(t, database, "RTR")
		path := "/api/v1/issues/RTR-1/steps/" + step
		send(http.MethodPut, path, map[string]any{
			"task": "default", "step": 0, "kind": "retro", "role": "retro", "generation": 1, "started_at": "2026-12-01T11:00:00Z",
		})
		send(http.MethodPut, path+"/rating", map[string]any{"rating": 3, "rating_reason": reason})
		var ownerless bool
		var raw []byte
		if err := database.Pool.QueryRow(ctx, `select id, issue_key is null and artifact_id is null and project_key is null, payload
			from events where type = 'step.recorded' and payload->>'id' = $1 and payload->'changed' ? 'rating_reason'`, step).
			Scan(&eventID, &ownerless, &raw); err != nil {
			t.Fatal(err)
		}
		var event model.StepRecordedEventPayload
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if !ownerless || event.Issue != "RTR-1" || event.RatingReason == nil || *event.RatingReason != reason {
			t.Fatalf("the HTTP rating did not write the ownerless private event: ownerless=%t %s", ownerless, raw)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	issue := record.PrivateProjects[0] + "-1"
	var raw []byte
	if err := database.Pool.QueryRow(ctx, `select payload from events where id = $1`, eventID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var event model.StepRecordedEventPayload
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(marker)) || event.Issue != issue || event.ID != step ||
		event.Rating == nil || *event.Rating != 3 || event.RatingReason == nil || len(*event.RatingReason) != len(reason) {
		t.Errorf("the copied rating event lost its typed state or kept private prose: %s", raw)
	}
	var owner, nodeReason string
	if err := database.Pool.QueryRow(ctx, `select p.owner, n.attributes->>'rating_reason'
		from workflow_nodes n
		join workflow_tuples tie on tie.from_kind = n.kind and tie.from_id = n.id and tie.kind = 'part_of' and tie.to_kind = 'issue' and tie.asserted
		join issues i on i.key = tie.to_id
		join projects p on p.key = i.project_key
		where n.kind = 'step' and n.id = $1 and tie.to_id = $2`, step, issue).Scan(&owner, &nodeReason); err != nil {
		t.Fatalf("the copied retro is not part of %s: %v", issue, err)
	}
	var read model.IssueSteps
	copyProtocolRead(t, newCopyTestServer(t, database), "/api/v1/issues/"+issue+"/steps", owner, &read)
	if len(read.Tasks) != 1 || len(read.Tasks[0].Steps) != 1 || read.Tasks[0].Steps[0].RatingReason == nil ||
		*read.Tasks[0].Steps[0].RatingReason != nodeReason || strings.Contains(strings.ToLower(nodeReason), strings.ToLower(marker)) {
		t.Errorf("the steps read of the copy answers %+v, want the retro's scrubbed reason %q", read, nodeReason)
	}
}

func TestH26GoingRunIsReadWithoutItsFramesInTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "H26GoingFrameSentinelQuokka"
	question, answer := "Where is "+marker+"?", "The answer is "+marker+"."
	writeSmallCopySource(t, database, "GOP", 1)
	var run, noModel string
	t.Run("write", func(t *testing.T) {
		if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}'::jsonb, '', $1, now() + interval '1 hour') returning id::text`, question).Scan(&run); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values
			($1::uuid, 1, 'text', jsonb_build_object('text', $2::text)),
			($1::uuid, 2, 'end', jsonb_build_object('words', 4, 'items', 0))`, run, answer); err != nil {
			t.Fatal(err)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if written, err := graphstore.WriteRun(ctx, tx, run); err != nil || !written.Held || written.Nodes == 0 {
			t.Fatalf("WriteRun = %+v, %v", written, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		handler := newAgentTestServer(t, database)
		var made struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(editTestOK(t, handler, http.MethodPost, "/api/v2/going-requests", "alice", map[string]any{"words": question}), &made); err != nil {
			t.Fatal(err)
		}
		noModel = made.ID
		stream := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+noModel+"/stream", nil)
		stream.Header.Set("X-Dispatch-User", "alice")
		streamed := httptest.NewRecorder()
		handler.ServeHTTP(streamed, stream)
		if streamed.Code != http.StatusOK {
			t.Fatalf("the no-model run's stream answered %d: %s", streamed.Code, streamed.Body.String())
		}
		if streamed.Header().Get("Content-Type") != "text/event-stream" ||
			!strings.Contains(streamed.Body.String(), "event: error\n") ||
			!strings.Contains(streamed.Body.String(), `"code":"NO_MODEL_CONFIGURED"`) {
			t.Fatalf("the no-model run's stream did not carry its error frame: %s", streamed.Body.String())
		}
		var before struct {
			Node model.GraphNode `json:"node"`
		}
		copyProtocolRead(t, handler, "/api/v2/references?to=dispatch://interaction/"+run, "alice", &before)
		if before.Node.Text != question || len(before.Node.Frames) != 2 || frameString(t, before.Node.Frames[0], "text") != answer {
			t.Fatalf("the source's references read answers %+v", before.Node)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	handler := newCopyTestServer(t, database)
	for id, names := range map[string][]string{run: {"text", "end"}, noModel: {"error"}} {
		var requests int
		if err := database.Pool.QueryRow(ctx, `select count(*) from going_requests`).Scan(&requests); err != nil || requests != 0 {
			t.Fatalf("the copy holds %d requests of the command bar, want none: %v", requests, err)
		}
		var reader string
		if err := database.Pool.QueryRow(ctx, `select made_by->>'id' from graph_nodes where kind = 'interaction' and id = $1`, id).Scan(&reader); err != nil {
			t.Fatal(err)
		}
		var read struct {
			Node model.GraphNode `json:"node"`
		}
		copyProtocolRead(t, handler, "/api/v2/references?to=dispatch://interaction/"+id, reader, &read)
		if read.Node.ID != id || len(read.Node.Frames) != 0 {
			t.Errorf("the copy's references read of %s answers the node %q with %d frames, want the node and no frame of a run that is over", id, read.Node.ID, len(read.Node.Frames))
		}
		rows, err := database.Pool.Query(ctx, `select to_id from graph_tuples where from_kind = 'interaction' and from_id = $1
			and kind = 'frame' and to_kind = 'value' and asserted order by (to_id::jsonb->>'sequence')::integer`, id)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if len(held) != len(names) {
			t.Fatalf("the node of %s holds %d frames, want %d", id, len(held), len(names))
		}
		for i, value := range held {
			var frame model.GraphFrame
			if err := json.Unmarshal([]byte(value), &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Sequence != i+1 || frame.Name != names[i] || strings.Contains(strings.ToLower(value), strings.ToLower(marker)) {
				t.Errorf("frame %d of %s = %s, want sequence %d and name %s without the private words", i, id, value, i+1, names[i])
			}
			if id == noModel {
				if code := frameString(t, frame, "code"); code != "NO_MODEL_CONFIGURED" {
					t.Errorf("the no-model frame's code = %q, want NO_MODEL_CONFIGURED", code)
				}
			}
		}
	}
}

//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestH26PrivatePlanAndObservedRoleKeepTheirConsumerIdentity(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	const project, issue, role = "RLS", "RLS-1", "release"
	const plan, run = "38e24502-274c-41db-b2c3-2fb213ee7b18", "b123182f-485c-41ed-bd4f-f338fa2e8ae2"
	writeSmallCopySource(t, database, project, 1)
	at := time.Now().UTC().Add(-time.Hour)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatal(err)
	}
	t.Run("write the plan and its run", func(t *testing.T) {
		send := copyProtocolDaemon(t, database, project)
		send(http.MethodPut, "/api/v1/issues/"+issue+"/plans/"+plan, map[string]any{
			"generation": 1, "source": "default",
			"tasks": []workflowstore.PlanTask{{ID: "work", Steps: []string{role + ":ship+tester"}}},
		})
		send(http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+run, map[string]any{
			"task": "work", "step": 1, "kind": "step", "role": role, "generation": 1, "result": "passed",
			"started_at": at.Format(time.RFC3339Nano), "ended_at": at.Add(time.Minute).Format(time.RFC3339Nano),
		})
	})
	if t.Failed() {
		t.FailNow()
	}
	state := legion.State{Issues: map[string]legion.Issue{issue: {
		Key: issue, Phase: legion.PhaseStep, StepRole: role, Tree: new(issue),
		Workers: map[string]legion.Worker{role: {Claim: legion.Claim{State: "running", InTurn: new(true)}}},
	}}}
	for _, observed := range state.Observations() {
		if observed.IssueKey != issue {
			continue
		}
		if _, err := database.Pool.Exec(ctx, `insert into legion_observations (project, issue_key, field, value, observed_at) values ($1, $2, $3, $4::jsonb, $5)`,
			project, issue, observed.Field, string(observed.Value), at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into issue_facts (project_key, issue_key, bars, idle_by_role, growth) values ($1, $2,
		'{"release":{"hours":2,"segments":{"idle":1}},"planner":{"hours":3}}', '{"release":1,"planner":2}',
		'{"bars.release.hours":1,"bars.release.segments.idle":1,"idle_by_role.release":1}')`, project, issue); err != nil {
		t.Fatal(err)
	}
	t.Run("write the verification check", func(t *testing.T) {
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/"+issue+"/artifacts",
			`{"name":"verification.md","content":":::check{#release-check surface=\"cli\" run=\"go test\" negative_control=\"Break it.\"}\nThe release behaves as requested.\n:::\n"}`)
	})
	var artifact, result string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and role = 'verification'`, issue).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ($1, $1, $2::uuid, 'release-check', 1, 'digest', $3, repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}', '', '') returning id::text`,
		issue, artifact, role).Scan(&result); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, roles, event_seq)
		values ($1, 'example/repo', repeat('a', 40), 'release-check', $2::uuid, 1, 'yes', array['release', 'tester'], 1)`, issue, artifact); err != nil {
		t.Fatal(err)
	}
	checkEvent, err := json.Marshal(model.CheckStateChangedEventPayload{
		Issue: issue, CheckArtifactID: &artifact, Repo: "example/repo", Head: strings.Repeat("a", 40),
		Checks: []string{"release-check"}, Check: new("release-check"), CheckVersion: new(1), State: new("yes"),
		Roles: []string{role, "tester"}, Results: []string{result}, Serial: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into events (seq, type, actor, payload, notify, issue_key, published_at)
		select coalesce(max(seq), 0) + 1, 'check.state_changed', '{"kind":"system","id":"check-states"}', $2::jsonb, false, $1, now()
		from events where issue_key = $1`, issue, string(checkEvent)); err != nil {
		t.Fatal(err)
	}

	_, ids, err := scrubPrivateData(ctx, database, nil, 31, nil)
	if err != nil {
		t.Fatal(err)
	}
	copiedProject := ids.key(project)
	key := copiedProject + "-1"
	var image, owner string
	if err := database.Pool.QueryRow(ctx, `select n.attributes->>'role', p.owner from workflow_nodes n
		join issues i on i.key = n.attributes->>'issue'
		join projects p on p.key = i.project_key
		where n.kind = 'step' and n.id = $1`, run).Scan(&image, &owner); err != nil {
		t.Fatal(err)
	}
	if image == role || len(image) != len(role) {
		t.Fatalf("the run's role reads %q after the scrub, want a made-up word of %s's length", image, role)
	}

	var steps model.IssueSteps
	copyProtocolRead(t, newCopyTestServer(t, database), "/api/v1/issues/"+key+"/steps", owner, &steps)
	if len(steps.Tasks) != 1 || len(steps.Tasks[0].Planned) != 2 || !strings.HasPrefix(steps.Tasks[0].Planned[0].Name, image+":") ||
		steps.Tasks[0].Planned[0].State != "passed" || steps.Tasks[0].Planned[1].Name != "tester" {
		t.Errorf("the steps read joins the plan and its run as %+v, want the renamed role's keyed step passed and tester not started", steps)
	}

	current, err := legion.ReadIssue(ctx, database.Pool, copiedProject, key)
	if err != nil {
		t.Fatal(err)
	}
	if current.State.Phase != legion.PhaseStep || !slices.Equal(current.State.Working(), []string{image}) {
		t.Errorf("the board reads phase %q with %v working, want %q with %s", current.State.Phase, current.State.Working(), legion.PhaseStep, image)
	}
	observations, err := database.Pool.Query(ctx, `select field, value from legion_observations where project = $1 and issue_key = $2`, copiedProject, key)
	if err != nil {
		t.Fatal(err)
	}
	observed := map[string]string{}
	var field string
	var value []byte
	if _, err := pgx.ForEachRow(observations, []any{&field, &value}, func() error {
		observed[field] = legion.JSONString(value)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if observed[legion.FieldTree] != key {
		t.Errorf("the copied tree names %q, want %s", observed[legion.FieldTree], key)
	}
	if observed[legion.FieldPhase] != legion.PhaseStep || observed[legion.FieldStepRole] != image {
		t.Errorf("the observations of %s hold %+v, want phase %s with step role %s", key, observed, legion.PhaseStep, image)
	}

	var barsRaw, idleRaw, growthRaw []byte
	if err := database.Pool.QueryRow(ctx, `select bars, idle_by_role, growth from issue_facts where issue_key = $1`, key).Scan(&barsRaw, &idleRaw, &growthRaw); err != nil {
		t.Fatal(err)
	}
	var bars map[string]struct {
		Hours    float64            `json:"hours"`
		Segments map[string]float64 `json:"segments"`
	}
	var idle, growth map[string]float64
	for _, held := range []struct {
		raw []byte
		out any
	}{{barsRaw, &bars}, {idleRaw, &idle}, {growthRaw, &growth}} {
		if err := json.Unmarshal(held.raw, held.out); err != nil {
			t.Fatal(err)
		}
	}
	wantIdle := map[string]float64{image: 1, "planner": 2}
	wantGrowth := map[string]float64{"bars." + image + ".hours": 1, "bars." + image + ".segments.idle": 1, "idle_by_role." + image: 1}
	if len(bars) != 2 || bars[image].Hours != 2 || bars[image].Segments["idle"] != 1 || bars["planner"].Hours != 3 ||
		!maps.Equal(idle, wantIdle) || !maps.Equal(growth, wantGrowth) {
		t.Errorf("the metric keys changed meaning: bars %s, idle %s, growth %s, want idle %v and growth %v", barsRaw, idleRaw, growthRaw, wantIdle, wantGrowth)
	}

	var stored []string
	var storedHead, storedCheck string
	var storedResultRole string
	var eventRaw []byte
	if err := database.Pool.QueryRow(ctx, `select roles, head_sha, check_block_id from check_states where issue_key = $1`, key).Scan(&stored, &storedHead, &storedCheck); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select role from check_results where id = $1::uuid`, result).Scan(&storedResultRole); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select payload from events where issue_key = $1 and type = 'check.state_changed'`, key).Scan(&eventRaw); err != nil {
		t.Fatal(err)
	}
	var event model.CheckStateChangedEventPayload
	if err := json.Unmarshal(eventRaw, &event); err != nil {
		t.Fatal(err)
	}
	if event.Issue != key || event.Repo == "" || event.Reason != "" || event.CICase != "" || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(event.Head) ||
		event.Head != storedHead || event.Check == nil || *event.Check != storedCheck ||
		!slices.Equal(event.Checks, []string{storedCheck}) || !slices.Equal(event.Results, []string{result}) {
		t.Errorf("the copied check event lost its decoder envelope: %s", eventRaw)
	}
	var nodeTask, runTask, nodeStep string
	if err := database.Pool.QueryRow(ctx, `select attributes->'tasks'->0->>'id', attributes->'tasks'->0->'steps'->>0 from workflow_nodes where kind = 'plan' and id = $1`, plan).Scan(&nodeTask, &nodeStep); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select attributes->>'task' from workflow_nodes where kind = 'step' and id = $1`, run).Scan(&runTask); err != nil {
		t.Fatal(err)
	}
	if nodeTask == "" || runTask != nodeTask {
		t.Fatalf("the copied plan's task %q differs from its run's scalar task %q", nodeTask, runTask)
	}
	rows, err := database.Pool.Query(ctx, `select type, payload from events where payload->>'issue' = $1 and type in ('step.recorded', 'plan.recorded')`, key)
	if err != nil {
		t.Fatal(err)
	}
	var plans, runs int
	var eventType string
	var payload []byte
	if _, err := pgx.ForEachRow(rows, []any{&eventType, &payload}, func() error {
		switch eventType {
		case "step.recorded":
			var recorded model.StepRecordedEventPayload
			if err := json.Unmarshal(payload, &recorded); err != nil {
				return err
			}
			runs++
			if recorded.Result != "passed" || !slices.Contains(recorded.Changed, "result") || recorded.Role != image ||
				recorded.Task != nodeTask || recorded.Issue != key || recorded.ID != run {
				t.Errorf("the copied step event changed the recorded run: %s", payload)
			}
		case "plan.recorded":
			var recorded model.PlanRecordedEventPayload
			if err := json.Unmarshal(payload, &recorded); err != nil {
				return err
			}
			plans++
			if recorded.Source != "default" || !slices.Contains(recorded.Changed, "source") ||
				len(recorded.Tasks) != 1 || recorded.Tasks[0].ID != nodeTask || recorded.Tasks[0].Steps[0] != nodeStep ||
				!strings.HasPrefix(nodeStep, image+":") || !strings.HasSuffix(nodeStep, "+tester") {
				t.Errorf("the copied plan event changed the recorded plan: %s", payload)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if plans != 1 || runs != 1 {
		t.Fatalf("copied record events: %d plans, %d runs; want one each", plans, runs)
	}
	want := []string{image, "tester"}
	if !slices.Equal(stored, want) || !slices.Equal(event.Roles, want) || storedResultRole != image {
		t.Errorf("the settled roles read %v, the event's %v and the result's %q, want %v and %s", stored, event.Roles, storedResultRole, want, image)
	}
	var events []struct {
		Type    string                              `json:"type"`
		Payload model.CheckStateChangedEventPayload `json:"payload"`
	}
	copyProtocolRead(t, newCopyTestServer(t, database), "/api/v1/issues/"+key+"/events", owner, &events)
	found := false
	for _, served := range events {
		if served.Type != "check.state_changed" {
			continue
		}
		found = true
		if served.Payload.Issue != key || !slices.Equal(served.Payload.Roles, want) {
			t.Errorf("the event read lost the renamed check identity: %+v", served.Payload)
		}
	}
	if !found {
		t.Fatal("the issue event read returned no check.state_changed event")
	}
}

//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestH26HolderCopiesKeepTheCompleteProvedSessionSet(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			writeSmallCopySource(t, database, "HLD", 1)
			checkID := "holder-check"
			if private {
				checkID = "quokkaholdercheck"
			}
			visibility := map[bool]string{false: "public", true: "private"}[private]
			if _, err := database.Pool.Exec(ctx, `update projects set proven_sessions = true, visibility = $1 where key = 'HLD'`, visibility); err != nil {
				t.Fatal(err)
			}
			t.Run("publish the proved complete set", func(t *testing.T) {
				send := copyProtocolDaemon(t, database, "HLD")
				send(http.MethodPut, "/api/v2/issues/HLD-1/role-holder-session-set", map[string]any{"holders": []map[string]any{
					{"role": "release", "session": "ses-winner", "claim": "legion-hld-hld-1-release", "works_step": true},
					{"role": "release", "session": "ses-other", "claim": "legion-hld-hld-1-assistant"},
				}})
				send(http.MethodPut, "/api/v1/issues/HLD-1/plans/7b7308f7-dc61-4423-a01d-81fe0ce140ed", map[string]any{
					"generation": 1, "source": "default", "tasks": []workflowstore.PlanTask{{ID: "work", Steps: []string{"release"}}},
				})
				send(http.MethodPut, "/api/v1/issues/HLD-1/steps/945415f6-fd52-4a6a-a74d-294f73f1e8ad", map[string]any{
					"generation": 1, "task": "work", "step": 1, "kind": "step", "role": "release", "type": "testing",
					"session": "ses-winner", "started_at": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
				})
			})
			if t.Failed() {
				t.FailNow()
			}
			t.Run("record the testing role's result", func(t *testing.T) {
				copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/HLD-1/artifacts",
					fmt.Sprintf(`{"name":"verification.md","content":":::check{#%s surface=\"cli\" run=\"PrivateRunQuokka7159\" negative_control=\"PrivateNegativeQuokka7159\"}\nPrivateBodyQuokka7159.\n:::\n"}`, checkID))
			})
			if _, err := database.Pool.Exec(ctx, `insert into check_results
				(issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role,
				 commit_sha, verdict, actor, check_subject, check_program, session, ci_absent)
				select 'HLD-1', 'HLD-1', a.id, $1, 1, 'digest', 'release',
					repeat('a', 40), 'pass', '{"kind":"session","id":"ses-winner"}', '', '', 'ses-winner', true
				from artifacts a where a.issue_key = 'HLD-1' and a.role = 'verification'`, checkID); err != nil {
				t.Fatal(err)
			}
			record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			project := "HLD"
			if private {
				project = record.PrivateProjects[0]
			}
			var owner, sourceRole string
			if err := database.Pool.QueryRow(ctx, `select p.owner, h.role from projects p join issue_role_holders h on h.issue_key = $1 || '-1' where p.key = $1`, project).Scan(&owner, &sourceRole); err != nil {
				t.Fatal(err)
			}
			if (sourceRole == "release") == private {
				t.Errorf("the copied holder role reads %q with private=%t", sourceRole, private)
			}
			type holder struct {
				role, session, claim string
				works, proved        bool
			}
			handler := newCopyTestServer(t, database)
			var claimAgents []string
			for replica := range 2 {
				key := replicaKey(t, project+"-1", 1, replica)
				rows, err := database.Pool.Query(ctx, `select role, session, claim, works_step, daemon_proven from issue_role_session_holders
					where issue_key = $1 order by works_step desc`, key)
				if err != nil {
					t.Fatal(err)
				}
				held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holder, error) {
					var h holder
					err := row.Scan(&h.role, &h.session, &h.claim, &h.works, &h.proved)
					return h, err
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(held) != 2 {
					t.Fatalf("%s holds %d sessions in the complete set, want 2: %+v", key, len(held), held)
				}
				agents := make([]string, len(held))
				for index, h := range held {
					claimProject, claimIssue, agent, ok := legionclaim.CutClaimToken(h.claim)
					agents[index] = agent
					if h.role != sourceRole || !h.proved || !ok || claimProject != strings.ToLower(project) || claimIssue != key ||
						(index == 0 && (!h.works || agent != sourceRole)) || (index == 1 && h.works) {
						t.Errorf("%s's holder %+v lost its role, claim or proof: claim names %s %s %s (%t)", key, h, claimProject, claimIssue, agent, ok)
					}
					if replica == 1 && !strings.HasSuffix(h.session, "-r1") {
						t.Errorf("%s's replica session reads %q, want the replica's -r1 form", key, h.session)
					}
				}
				if replica == 0 {
					claimAgents = agents
					if private && (agents[1] == "" || agents[1] == "assistant") {
						t.Errorf("the nonwinning private claim keeps its original agent: %v", agents)
					}
				} else if !slices.Equal(agents, claimAgents) {
					t.Errorf("the replica's claims name agents %v, want the source's %v", agents, claimAgents)
				}
				var fold string
				if err := database.Pool.QueryRow(ctx, `select session from issue_role_holders where issue_key = $1 and role = $2`, key, sourceRole).Scan(&fold); err != nil {
					t.Fatal(err)
				}
				if fold != held[0].session {
					t.Errorf("%s's fold names %s, want the session that works the step, %s", key, fold, held[0].session)
				}
				var read struct {
					Holders []json.RawMessage `json:"holders"`
				}
				copyProtocolRead(t, handler, "/api/v2/issues/"+key+"/role-holder-session-set", owner, &read)
				var steps model.IssueSteps
				copyProtocolRead(t, handler, "/api/v1/issues/"+key+"/steps", owner, &steps)
				if len(steps.Tasks) != 1 || len(steps.Tasks[0].Steps) != 1 || steps.Tasks[0].Steps[0].Session != held[0].session {
					t.Errorf("%s's step session differs from its holder: %+v, holders %+v", key, steps, held)
				}
				var copiedCheckID, copiedMarkdown string
				if err := database.Pool.QueryRow(ctx, `select r.check_block_id, v.markdown
					from check_results r join artifact_versions v on v.artifact_id = r.check_artifact_id and v.number = r.check_version
					where r.issue_key = $1`, key).Scan(&copiedCheckID, &copiedMarkdown); err != nil {
					t.Fatal(err)
				}
				if private && (copiedCheckID == checkID || strings.Contains(copiedMarkdown, "Quokka7159") || strings.Contains(copiedMarkdown, checkID)) {
					t.Errorf("%s's verification retains private check identity or prose: id=%q markdown=%q", key, copiedCheckID, copiedMarkdown)
				}
				var results struct {
					Checks []struct {
						BlockID string `json:"block_id"`
						Surface string `json:"surface"`
						Results []struct {
							Session    string `json:"session"`
							Role       string `json:"role"`
							NotCounted string `json:"not_counted"`
						} `json:"results"`
					} `json:"checks"`
				}
				copyProtocolRead(t, handler, "/api/v1/issues/"+key+"/results", owner, &results)
				if len(results.Checks) != 1 || results.Checks[0].BlockID != copiedCheckID ||
					results.Checks[0].Surface != "cli" || len(results.Checks[0].Results) != 1 ||
					results.Checks[0].Results[0].Session != held[0].session ||
					results.Checks[0].Results[0].Role != sourceRole || results.Checks[0].Results[0].NotCounted != "" {
					t.Errorf("%s's custom testing result lost its recording step: %+v", key, results)
				}
				if len(read.Holders) != 2 {
					t.Errorf("%s's role-holder-session-set answers %d holders, want 2", key, len(read.Holders))
				}
				var collaborators struct {
					Agents []struct {
						SessionID string `json:"session_id"`
						Legion    *struct {
							ReplacedBy *string `json:"replaced_by"`
						} `json:"legion"`
					} `json:"agents"`
				}
				copyProtocolRead(t, handler, "/api/v1/issues/"+key+"/collaborators", owner, &collaborators)
				if len(collaborators.Agents) != 2 {
					t.Errorf("%s's collaborators invents a historical session: %+v", key, collaborators.Agents)
				}
				for _, agent := range collaborators.Agents {
					if agent.SessionID == "" {
						t.Fatal("the collaborator has no session id")
					}
					if !slices.ContainsFunc(held, func(h holder) bool { return h.session == agent.SessionID }) ||
						agent.Legion == nil || agent.Legion.ReplacedBy != nil {
						t.Errorf("%s's current collaborator lost its holder/history identity: %+v", key, agent)
					}
				}
			}
		})
	}
}

func TestH26OccupiedUniqueKeptValuesAreRenamedAsAPermutation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "PRM", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRM'`); err != nil {
		t.Fatal(err)
	}
	for letter := 'a'; letter <= 'z'; letter++ {
		word := string(letter)
		if _, err := database.Pool.Exec(ctx, `insert into handoffs (issue_key, phase, version, body, author) values ('PRM-1', $1, 1, $1, '{"kind":"user","id":"alice"}')`, word); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('PRM-1', $1, 'ses-' || $1)`, word); err != nil {
			t.Fatal(err)
		}
	}
	if err := keepPrivateKeptCols(ctx, database.Pool, []string{"PRM"}, 17, nil); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct{ table, key, source string }{
		{"handoffs", "phase", "body"},
		{"issue_role_holders", "role", "session"},
	} {
		rows, err := database.Pool.Query(ctx, `select `+read.key+`, `+read.source+` from `+read.table+` where issue_key = 'PRM-1' order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
			var pair [2]string
			err := row.Scan(&pair[0], &pair[1])
			return pair, err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(held) != 26 {
			t.Fatalf("%s holds %d rows after the rename, want 26", read.table, len(held))
		}
		images := map[string]bool{}
		for _, pair := range held {
			source := strings.TrimPrefix(pair[1], "ses-")
			if len(pair[0]) != 1 || pair[0] == source {
				t.Errorf("%s's %s %q reads %q after the rename, want a different one-letter word", read.table, read.key, source, pair[0])
			}
			images[pair[0]] = true
		}
		if len(images) != 26 {
			t.Errorf("%s's %ss read as %d distinct words after the rename, want 26", read.table, read.key, len(images))
		}
	}
}

//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestPrivateActorOriginsAreScrubbedWithoutLosingIdentity(t *testing.T) {
	if copyReservedKindsHere(t) {
		return
	}
	database := storetest.Open(t)
	ctx := context.Background()
	const prose = "production data loss"
	writeSmallCopySource(t, database, "ORIG", 1)
	writeSmallCopySource(t, database, "OPEN", 1)
	var comments []string
	t.Run("write the session origins", func(t *testing.T) {
		send := copyProtocolWriter(t, database, "ORIG", false)
		for _, issue := range []string{"ORIG-1", "OPEN-1"} {
			var made struct {
				ID string `json:"id"`
			}
			raw := send(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "A private session's comment.",
				"actor": model.Actor{Kind: "session", ID: "ses_loadgen_replay", Origin: &model.ActorOrigin{
					Host: prose, Machine: prose, Cwd: prose, Tmux: prose, Pane: prose, SessionTitle: prose,
				}},
			})
			if err := json.Unmarshal(raw, &made); err != nil {
				t.Fatal(err)
			}
			comments = append(comments, made.ID)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'ORIG'`); err != nil {
		t.Fatal(err)
	}
	if tag, err := database.Pool.Exec(ctx, `update graph_nodes set visibility = 'author' where kind = 'issue' and id = 'OPEN-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make OPEN-1 author-only: %v, %d rows", err, tag.RowsAffected())
	}
	var before int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comments c join events e on e.payload->>'id' = c.id::text
		where c.id = any($1::uuid[]) and e.type = 'comment.created'
		  and c.author->'origin'->>'session_title' = $2 and e.actor->'origin'->>'session_title' = $2`, comments, prose).Scan(&before); err != nil || before != 2 {
		t.Fatalf("the real writer did not store both origins: count=%d, %v", before, err)
	}
	copyReservedKinds(t, database, reservedKindsCopy{Multiple: 1})
	rows, err := database.Pool.Query(ctx, `select c.issue_key, c.author, e.actor from comments c
		join events e on e.payload->>'id' = c.id::text
		where c.id = any($1::uuid[]) and e.type = 'comment.created' order by c.issue_key`, comments)
	if err != nil {
		t.Fatal(err)
	}
	type storedOrigin struct {
		issue         string
		author, actor []byte
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedOrigin, error) {
		var value storedOrigin
		err := row.Scan(&value.issue, &value.author, &value.actor)
		return value, err
	})
	if err != nil || len(stored) != 2 {
		t.Fatalf("copied actor records = %d, %v; want two", len(stored), err)
	}
	for _, value := range stored {
		for _, raw := range [][]byte{value.author, value.actor} {
			var actor model.Actor
			if err := json.Unmarshal(raw, &actor); err != nil {
				t.Fatal(err)
			}
			if actor.Kind != "session" || actor.ID == "" || !actor.Proven || actor.Origin == nil {
				t.Errorf("the copied actor lost its identity or proof: %s", raw)
			}
			for _, word := range strings.Fields(prose) {
				if strings.Contains(string(raw), word) {
					t.Errorf("the copied actor of %s keeps the private origin word %q: %s", value.issue, word, raw)
				}
			}
		}
		var owner string
		if err := database.Pool.QueryRow(ctx, `select p.owner from projects p join issues i on i.project_key = p.key where i.key = $1`, value.issue).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		var served []struct {
			Author model.Actor `json:"author"`
		}
		copyProtocolRead(t, newCopyTestServer(t, database), "/api/v1/issues/"+value.issue+"/comments", owner, &served)
		for _, comment := range served {
			if comment.Author.Origin != nil && strings.Contains(comment.Author.Origin.SessionTitle+comment.Author.Origin.Cwd, "production") {
				t.Errorf("the comments reader discloses the private origin on %s: %+v", value.issue, comment.Author.Origin)
			}
		}
	}
}

type copyMarkerHold struct {
	rows    int64
	samples []string
}

func copyMarkerRows(t *testing.T, ctx context.Context, pool *store.Pool, marker string) map[string]copyMarkerHold {
	t.Helper()
	rows, err := pool.Query(ctx, `select quote_ident(n.nspname) || '.' || quote_ident(c.relname),
			coalesce(array_agg(quote_ident(a.attname) order by a.attnum) filter (where a.atttypid = 'bytea'::regtype), '{}')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'
		group by n.nspname, c.relname order by 1`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	type table struct {
		name  string
		bytea []string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
		var value table
		err := row.Scan(&value.name, &value.bytea)
		return value, err
	})
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	held := map[string]copyMarkerHold{}
	for _, table := range tables {
		where := []string{"strpos(lower(t::text), lower($1)) > 0"}
		for _, col := range table.bytea {
			where = append(where, "strpos(lower(encode(t."+col+", 'escape')), lower($1)) > 0")
		}
		rows, err := pool.Query(ctx, fmt.Sprintf("select count(*) over (), left(t::text, 300) from %s t where %s limit 3", table.name, strings.Join(where, " or ")), marker)
		if err != nil {
			t.Fatalf("read the rows of %s holding %s: %v", table.name, marker, err)
		}
		var hold copyMarkerHold
		var sample string
		if _, err := pgx.ForEachRow(rows, []any{&hold.rows, &sample}, func() error {
			hold.samples = append(hold.samples, sample)
			return nil
		}); err != nil {
			t.Fatalf("read the rows of %s holding %s: %v", table.name, marker, err)
		}
		if hold.rows > 0 {
			held[table.name] = hold
		}
	}
	return held
}

// TestACopyOfTheSeedHoldsNoMarkerOfAPrivateProjectsText writes, through the server as a proven
// session, a private project's issue whose title and spec, comment, ask and its option, and message
// each hold the marker Predecessor, as does every member of the origin of the session's actor on
// each write, and stores the listener's answer that lists the session with the marker in its title
// and its directory (route_roster), and a mention in a public project's comment whose writer is that
// actor (item_person_mentions, a table with no timestamptz column). Predecessor is a word of the
// server's code (copy_vocabulary.txt), which the id rule keeps, so only the scrub of a private row's
// prose and of an actor's origin, and the copy's emptying of the roster, remove it. Before the copy
// at multiple 2 each table that stores those texts holds the marker; after it no row of any table
// holds it, as text or as bytes, and the session's own graph rows and the public mention, which no
// private project owns, keep their actor byte for byte outside its origin and each member of its
// origin at its length, the mention's replica naming the replica's session in the source's place.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestACopyOfTheSeedHoldsNoMarkerOfAPrivateProjectsText(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "Predecessor"
	writeSmallCopySource(t, database, "MARK", 1)
	writeSmallCopySource(t, database, "OPEN", 1)
	actor := model.Actor{Kind: "session", ID: "ses_loadgen_replay", Origin: &model.ActorOrigin{
		Host: marker, Machine: marker + "-box", Cwd: "/home/" + marker, Tmux: marker, Pane: marker, SessionTitle: marker + " rollout",
	}}
	t.Run("write the marked texts", func(t *testing.T) {
		send := copyProtocolWriter(t, database, "MARK", false)
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(send(http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "MARK", "title": "The " + marker + " ledger", "spec": "# " + marker + "\n\nThe " + marker + " plan.\n", "actor": actor,
		}), &issue); err != nil {
			t.Fatal(err)
		}
		send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "The " + marker + " comment.", "actor": actor})
		send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Ship the " + marker + "?", "actor": actor,
			"options": []map[string]string{{"label": marker + " first", "description": "The " + marker + " option."}},
		})
		send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "The " + marker + " message.", "actor": actor})
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'MARK'`); err != nil {
		t.Fatal(err)
	}
	roster, err := json.Marshal([]map[string]any{{
		"session_id": actor.ID, "title": marker + " rollout", "dir": "/home/" + marker, "machine_id": "m1",
		"host": "box", "roles": []string{}, "capabilities": []string{}, "last_seen": 0, "state": "live",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at)
		values (true, $1::jsonb, now(), now() + interval '30 seconds', '', '', now())`, roster); err != nil {
		t.Fatal(err)
	}
	if tag, err := database.Pool.Exec(ctx, `insert into item_person_mentions (comment_id, login, writer)
		select c.id, 'alice', n.made_by from comments c, graph_nodes n
		where c.issue_key = 'OPEN-1' and n.kind = 'session' and n.id = $1`, actor.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mention alice in OPEN-1's comment as the session wrote it: %v, %d rows", err, tag.RowsAffected())
	}
	actors := func() map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select 'graph_nodes ' || kind || ' ' || id, (made_by - 'origin')::text,
				coalesce((select jsonb_object_agg(o.key, octet_length(o.value #>> '{}')) from jsonb_each(made_by -> 'origin') o), '{}')::text
			from graph_nodes where kind = 'session' and id = $1
			union all
			select 'graph_tuples ' || seq, (who - 'origin')::text,
				coalesce((select jsonb_object_agg(o.key, octet_length(o.value #>> '{}')) from jsonb_each(who -> 'origin') o), '{}')::text
			from graph_tuples where from_kind = 'session' and from_id = $1
			union all
			select 'item_person_mentions ' || comment_id, (writer - 'origin')::text,
				coalesce((select jsonb_object_agg(o.key, octet_length(o.value #>> '{}')) from jsonb_each(writer -> 'origin') o), '{}')::text
			from item_person_mentions where comment_id is not null and writer ->> 'id' in ($1, $1 || '-r1')`, actor.ID)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var name, identity, lengths string
		if _, err := pgx.ForEachRow(rows, []any{&name, &identity, &lengths}, func() error {
			held[name] = identity + " origin " + lengths
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	actorsBefore := actors()
	if len(actorsBefore) == 0 {
		t.Fatalf("the seed wrote no graph row of the session %s", actor.ID)
	}
	before := copyMarkerRows(t, ctx, database.Pool, marker)
	for _, table := range []string{"public.issues", "public.artifact_versions", "public.comments", "public.asks", "public.messages", "public.events", "public.route_roster", "public.item_person_mentions"} {
		if before[table].rows == 0 {
			t.Errorf("the seed wrote no row of %s holding %s; the tables holding it: %v", table, marker, slices.Sorted(maps.Keys(before)))
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	after := copyMarkerRows(t, ctx, database.Pool, marker)
	var held int64
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		held += after[table].rows
		lines = append(lines, fmt.Sprintf("%s: %d rows, among them %s", table, after[table].rows, strings.Join(after[table].samples, " | ")))
	}
	if held > 0 {
		t.Errorf("the copy holds the private marker %s in %d rows:\n%s", marker, held, strings.Join(lines, "\n"))
	}
	actorsAfter := actors()
	for _, name := range slices.Sorted(maps.Keys(actorsBefore)) {
		if actorsAfter[name] != actorsBefore[name] {
			t.Errorf("the copy changed the actor of %s outside its origin or the length of a member of its origin:\nbefore %s\nafter  %s", name, actorsBefore[name], actorsAfter[name])
		}
	}
	var mentionBefore string
	var mentionsAfter []string
	for name, held := range actorsBefore {
		if strings.HasPrefix(name, "item_person_mentions ") {
			mentionBefore = held
		}
	}
	for name, held := range actorsAfter {
		if strings.HasPrefix(name, "item_person_mentions ") {
			mentionsAfter = append(mentionsAfter, held)
		}
	}
	if len(mentionsAfter) != 2 {
		t.Errorf("the copy holds %d mentions whose writer is the session or its replica, want the source's and its replica's", len(mentionsAfter))
	}
	replicaMention := strings.ReplaceAll(mentionBefore, fmt.Sprintf("%q", actor.ID), fmt.Sprintf("%q", actor.ID+"-r1"))
	want := []string{mentionBefore, replicaMention}
	slices.Sort(want)
	slices.Sort(mentionsAfter)
	if !slices.Equal(mentionsAfter, want) {
		t.Errorf("the copy's mentions whose writer is the session or its replica have the writers\n%s\nwant the source's before the copy and that writer naming %s-r1\n%s",
			strings.Join(mentionsAfter, "\n"), actor.ID, strings.Join(want, "\n"))
	}
	var scrub, shift float64
	if err := database.Pool.QueryRow(ctx, `select
			extract(epoch from max(done_at) filter (where step = $1) - max(done_at) filter (where step = $2))::float8,
			extract(epoch from min(done_at) filter (where step = any($3::text[])) - min(done_at) filter (where step = $4))::float8
		from loadtest_copy_progress`, copyStepScrub, copyStepOwed, []string{copyStepSeed, copyStepReplicate}, copyStepShift).Scan(&scrub, &shift); err != nil {
		t.Fatal(err)
	}
	t.Logf("scrub stage %.2f s; shift stage %.2f s", scrub, shift)
}

// TestACopyHoldsNoActorOriginOfAPublicProject writes, through the server as a proven session whose
// origin holds the marker Predecessor in each member, a public project's issue, comment, ask that
// the session then retracts, message, document and request for the spec's approval, and gives that
// request an approval whose approver is that actor. Each comment, event and graph tuple of a person
// names, in its act, a personal token called by the marker. It then writes the delivery records a session
// titled with the marker leaves: a message attempt and a mention attempt the listener refused, and
// their events, each naming the session by its title, and delivery session groups, one named with
// the marker, one with a name of 39 characters and 17 of one letter each. Predecessor is a word of
// the server's code, which the id rule keeps, and no row of a public project is a private row, so
// only the scrub of actor origins, token names and session titles removes it. Before the copy each table
// that stores the actor or its session's title holds the marker. After the scrub alone no column of any
// table holds it, and after the multiply by 2 no row does, as text or as bytes, and each group is named with a distinct word of lowercase
// hex of its name's length, but one of the one-letter groups, which takes two letters since only
// sixteen words of one letter exist.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestACopyHoldsNoActorOriginOfAPublicProject(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "Predecessor"
	writeSmallCopySource(t, database, "PUBO", 1)
	actor := model.Actor{Kind: "session", ID: "ses_loadgen_replay", Origin: &model.ActorOrigin{
		Host: marker, Machine: marker + "-box", Cwd: "/home/" + marker, Tmux: marker, Pane: marker, SessionTitle: marker + " rollout",
	}}
	var ask, request struct {
		ID string `json:"id"`
	}
	t.Run("write as the session", func(t *testing.T) {
		send := copyProtocolWriter(t, database, "PUBO", false)
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(send(http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "PUBO", "title": "The ledger", "spec": "# Ledger\n\nThe plan.\n", "actor": actor,
		}), &issue); err != nil {
			t.Fatal(err)
		}
		send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment.", "actor": actor})
		if err := json.Unmarshal(send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Ship it?", "actor": actor, "options": []map[string]string{{"label": "Yes", "description": "Ship."}},
		}), &ask); err != nil {
			t.Fatal(err)
		}
		send(http.MethodPost, "/api/v1/asks/"+ask.ID+"/resolve", map[string]any{"reason": "No longer needed.", "kind": "retracted", "actor": actor})
		send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "A message.", "actor": actor})
		send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "notes.md", "content": "# Notes\n\nSome notes.\n", "actor": actor})
		var spec string
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, issue.Key).Scan(&spec); err != nil {
			t.Fatal(err)
		}
		var requested struct {
			Ask *struct {
				ID string `json:"id"`
			} `json:"ask"`
		}
		if err := json.Unmarshal(send(http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{"actor": actor}), &requested); err != nil || requested.Ask == nil {
			t.Fatalf("request the spec's approval: %v", err)
		}
		request.ID = requested.Ask.ID
		var message, comment string
		if err := database.Pool.QueryRow(ctx, `select (select id::text from messages where issue_key = $1), (select id::text from comments where issue_key = $1)`,
			issue.Key).Scan(&message, &comment); err != nil {
			t.Fatal(err)
		}
		titled := fmt.Sprintf("session %s (%s) ", actor.ID, actor.Origin.SessionTitle)
		unadvertised := titled + "does not advertise steer"
		unreadable := "envoy listener answered: " + titled + "sent a delivery mode that cannot be read unambiguously"
		messageEvent, err := json.Marshal(model.MessageDeliveryEventPayload{MessageID: message, Attempt: 1, Delivery: "steer", SessionID: actor.ID,
			Target: "session:" + actor.ID, Title: actor.Origin.SessionTitle, State: "failed", Error: unreadable})
		if err != nil {
			t.Fatal(err)
		}
		commentEvent, err := json.Marshal(model.CommentDeliveryEventPayload{CommentID: comment, Target: "session:" + actor.ID, Attempt: 1, Delivery: "steer",
			SessionID: &actor.ID, State: "failed", Error: "envoy listener answered: " + unadvertised})
		if err != nil {
			t.Fatal(err)
		}
		for _, write := range [][]any{
			{`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error) values ($1, 1, 'steer', $2, 'failed', $3)`, message, actor.ID, unreadable},
			{`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, resolve_error)
				values ($1, 'session:' || $2::text, 1, 'steer', $2, 'failed', 'envoy listener answered: ' || $3::text, $3)`, comment, actor.ID, unadvertised},
			{`insert into events (seq, type, actor, payload, notify, issue_key)
				select max(seq) + 1, $2, '{"kind":"system","id":"loadtest"}', $3::jsonb, false, $1 from events where issue_key = $1`, issue.Key, "message.delivery", string(messageEvent)},
			{`insert into events (seq, type, actor, payload, notify, issue_key)
				select max(seq) + 1, $2, '{"kind":"system","id":"loadtest"}', $3::jsonb, false, $1 from events where issue_key = $1`, issue.Key, "comment.delivery", string(commentEvent)},
		} {
			if _, err := database.Pool.Exec(ctx, write[0].(string), write[1:]...); err != nil {
				t.Fatalf("write a delivery record: %v", err)
			}
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		names := []string{marker + " crew", "a session group whose name runs past 32"}
		for letter := 'g'; letter <= 'w'; letter++ {
			names = append(names, string(letter))
		}
		for i, name := range names {
			if _, err := delivery.CreateSessionGroup(ctx, tx, name, []string{fmt.Sprintf("ses-group-%02d", i)}, actor); err != nil {
				t.Fatalf("make the group %q: %v", name, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	approved, err := json.Marshal(model.AskApprovalApproved{Version: 1, At: time.Now().UTC().Format(time.RFC3339), By: actor})
	if err != nil {
		t.Fatal(err)
	}
	if tag, err := database.Pool.Exec(ctx, `update asks set approval = jsonb_set(approval, '{approved}', $2::jsonb) where id = $1`, request.ID, approved); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the request an approval by the session: %v, %d rows", err, tag.RowsAffected())
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = 'replica'`); err != nil {
			return err
		}
		for _, actor := range [][2]string{{"comments", "author"}, {"events", "actor"}, {"graph_tuples", "who"}} {
			tag, err := tx.Exec(ctx, fmt.Sprintf(`update %s set %[2]s = %[2]s - 'origin' || jsonb_build_object('act', jsonb_build_object('token_id', gen_random_uuid(), 'token_name', $1::text || ' laptop'))
				where %[2]s->>'kind' = 'user'`, actor[0], actor[1]), marker)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return fmt.Errorf("%s holds no actor who is a person", actor[0])
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := copyMarkerRows(t, ctx, database.Pool, marker)
	for _, table := range []string{"public.issues", "public.comments", "public.asks", "public.messages", "public.events", "public.session_titles", "public.graph_tuples",
		"public.message_deliveries", "public.comment_deliveries", "public.delivery_session_groups"} {
		if before[table].rows == 0 {
			t.Errorf("the seed wrote no row of %s holding %s; the tables holding it: %v", table, marker, slices.Sorted(maps.Keys(before)))
		}
	}
	var asks int
	if err := database.Pool.QueryRow(ctx, `select count(*) from asks where (id = $1 and resolution->'actor'->'origin'->>'cwd' = $3) or (id = $2 and approval->'approved'->'by'->'origin'->>'cwd' = $3)`,
		ask.ID, request.ID, actor.Origin.Cwd).Scan(&asks); err != nil || asks != 2 {
		t.Fatalf("the asks do not hold the session's origin in the retraction's resolution and the request's approval: %d of 2, %v", asks, err)
	}
	if t.Failed() {
		t.FailNow()
	}
	opts := copyOptions{ScrubOnly: true, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), Probe: ownServerProbe{pgCopyProbe{pool: database.Pool}, nil}}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatal(err)
	}
	if held := columnsHolding(t, ctx, database.Pool, marker); len(held) > 0 {
		t.Errorf("the scrub alone leaves the marker %s of a session or a token in the columns %v", marker, held)
	}
	opts.ScrubOnly, opts.Multiple = false, 2
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatal(err)
	}
	after := copyMarkerRows(t, ctx, database.Pool, marker)
	var held int64
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		held += after[table].rows
		lines = append(lines, fmt.Sprintf("%s: %d rows, among them %s", table, after[table].rows, strings.Join(after[table].samples, " | ")))
	}
	if held > 0 {
		t.Errorf("the copy holds the marker %s of an actor's origin or token in %d rows:\n%s", marker, held, strings.Join(lines, "\n"))
	}
	rows, err := database.Pool.Query(ctx, `select name from delivery_session_groups`)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	lengths := map[int]int{}
	for _, name := range groups {
		if strings.Trim(name, "0123456789abcdef") != "" {
			t.Errorf("the copy names a delivery session group %q, not a word of lowercase hex", name)
		}
		lengths[len(name)]++
	}
	if want := map[int]int{1: 16, 2: 1, 16: 1, 39: 1}; !maps.Equal(lengths, want) {
		t.Errorf("the copy's delivery session groups have names of these lengths (length: groups) %v, want %v", lengths, want)
	}
}
