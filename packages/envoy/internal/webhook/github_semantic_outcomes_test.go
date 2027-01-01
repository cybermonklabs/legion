package webhook

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestGitHubSemanticHeadOutcomesUseRealRecordDecisions(t *testing.T) {
	const (
		owner   = "example-org"
		repo    = "example-repo"
		sha     = "2222222222222222222222222222222222222222"
		suiteID = "131569172323"
	)
	ctx := testnats.Context(t)
	conn := bustest.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	store, err := cistore.Open(ctx, conn, logging.New("semantic-outcomes"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := cistore.OpenReader(ctx, conn, js)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := cistore.OpenWriter(conn, js, logging.New("semantic-writer"), cistore.NewVerifyWatch(logging.New("semantic-writer")))
	if err != nil {
		t.Fatal(err)
	}
	head := func(number string) contracts.CIHead {
		return contracts.CIHead{Owner: owner, Repo: repo, Number: number, SHA: sha}
	}
	read := func(number string) cistore.State {
		t.Helper()
		st, present, err := reader.Head(ctx, owner, repo, number, sha)
		if err != nil || !present {
			t.Fatalf("read PR%s: present=%t error=%v", number, present, err)
		}
		return st
	}
	for i, number := range []string{"42", "43"} {
		if _, err := store.Record(ctx, contracts.CIObservation{
			Owner: owner, Repo: repo, Number: number, SHA: sha,
			CheckName: "unit", CheckRunID: uint64(23001 + i), AppID: contracts.GithubActionsAppID,
			SuiteID: suiteID, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-10T23:25:00Z",
		}); err != nil {
			t.Fatal(err)
		}
		if before := read(number); !before.Webhook || len(before.SuiteFacts) != 0 {
			t.Fatalf("PR%s must be marked and lack suite facts: %+v", number, before)
		}
	}
	awaitHeads := func() {
		t.Helper()
		if err := store.Rewatch(ctx, conn); err != nil {
			t.Fatal(err)
		}
		if err := store.WaitForCacheReady(ctx); err != nil {
			t.Fatal(err)
		}
	}
	lines := eventlinetest.Install(t, eventline.Listener, "semantic-outcomes", time.Hour)
	logged := captureLog(t)
	publisher := &mockPublisher{}
	handler := GitHubHandler("s", "@legion", "77", publisher, store,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(false, nil, nil), WithCILane(nil, nil), WithStatusApp(webhookApp))
	sequence := 0
	post := func(event string, body map[string]any, result, effect string, recorded int, topics ...string) {
		t.Helper()
		before := len(publisher.published)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		sequence++
		hook := fmt.Sprint(93000 + sequence)
		logged.Reset()
		request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw))).WithContext(ctx)
		request.Header.Set("X-GitHub-Delivery", "semantic-"+hook)
		request.Header.Set("X-GitHub-Event", event)
		request.Header.Set("X-GitHub-Hook-ID", hook)
		request.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
		request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		request.Header.Set("X-GitHub-Hook-Installation-Target-ID", webhookApp)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Body.String() != "ok" {
			t.Fatalf("%s delivery answered %d %q", event, response.Code, response.Body.String())
		}
		var matching []map[string]any
		for _, entry := range lines.Entries(t) {
			if entry["event"] == "envoy.webhook" && entry["hook"] == hook {
				matching = append(matching, entry)
			}
		}
		if len(matching) != 1 {
			t.Fatalf("%s wrote %d matching webhook lines: %v", event, len(matching), matching)
		}
		_, observed := matching[0]["observation"]
		if matching[0]["result"] != result || matching[0]["webhook_event"] != event || observed {
			t.Errorf("%s line=%v, want result=%s without observation", event, matching[0], result)
		}
		outcomes := linesStarting(logged.String(), "github delivery outcome ")
		if len(outcomes) != 1 || !strings.Contains(outcomes[0], "effect="+fmt.Sprintf("%q", effect)) {
			t.Errorf("%s legacy outcomes=%v, want effect=%q", event, outcomes, effect)
		}
		if got := linesStarting(logged.String(), "github recorded "); len(got) != recorded {
			t.Errorf("%s wrote %d legacy recorded lines, want %d: %v", event, len(got), recorded, got)
		}
		var published []string
		for _, item := range publisher.published[before:] {
			published = append(published, item.Topic)
		}
		if !slices.Equal(published, topics) {
			t.Fatalf("%s published on %q, want %q", event, published, topics)
		}
	}
	runTopic := func(number string) string {
		return "notifications.github." + owner + "." + repo + ".pr_workflow." + number + ".ci_yml.completed"
	}
	body := githubFixture(t, "workflow-run-with-pr")
	run := body["workflow_run"].(map[string]any)
	run["check_suite_id"], run["event"] = 131569172323, "pull_request"
	run["run_attempt"], run["run_started_at"] = 2, "2026-12-10T23:21:56Z"
	run["pull_requests"] = []any{map[string]any{"number": 42}, map[string]any{"number": 43}}
	post("workflow_run", body, "stored", "published", 2, runTopic("42"), runTopic("43"))
	wantFacts := cistore.SuiteFacts{Name: "CI", Path: ".github/workflows/ci.yml", Event: "pull_request", RunID: "3001", Attempts: []cistore.Attempt{{Number: 2, StartedAt: "2026-12-10T23:21:56Z"}}}
	for _, number := range []string{"42", "43"} {
		if facts := read(number).SuiteFacts[suiteID]; !reflect.DeepEqual(facts, wantFacts) {
			t.Fatalf("PR%s facts=%+v, want %+v", number, facts, wantFacts)
		}
	}
	post("workflow_run", body, "stored", "published", 2, runTopic("42"), runTopic("43"))
	run["run_attempt"], run["run_started_at"] = 3, "2026-12-10T23:31:56Z"
	post("workflow_run", body, "stored", "published", 2, runTopic("42"), runTopic("43"))
	observation := contracts.GithubSuiteEventObservations("workflow_run", body)[0]
	observation.Number = "44"
	if changed, err := writer.RecordWorkflowRuns(ctx, head("44"), []contracts.SuiteEventObservation{observation}, nil); err != nil || !changed {
		t.Fatalf("seed unmarked suite facts: changed=%t error=%v", changed, err)
	}
	if read("44").Webhook {
		t.Fatal("read-seeded PR44 is already webhook-marked")
	}
	run["pull_requests"] = []any{map[string]any{"number": 44}}
	post("workflow_run", body, "stored", "published", 1, runTopic("44"))
	if !read("44").Webhook {
		t.Fatal("mark-only workflow delivery did not mark PR44")
	}
	awaitHeads()
	run["pull_requests"] = []any{}
	delete(run, "path")
	post("workflow_run", body, "duplicate", "ignored", 0)
	run["run_attempt"], run["run_started_at"] = 4, "2026-12-10T23:41:56Z"
	post("workflow_run", body, "stored", "ci-recorded", 3)
	post("workflow_run", body, "duplicate", "ignored", 0)
	run["head_sha"] = strings.Repeat("9", 40)
	post("workflow_run", body, "ignored", "ignored", 0)
	run["head_sha"], run["event"] = sha, ""
	post("workflow_run", body, "ignored", "ignored", 0)
	status := map[string]any{
		"id": 4021, "sha": sha, "context": "ci/preview", "state": "success",
		"created_at": "2026-12-17T03:10:00Z", "target_url": "https://ci.example.com/preview/4021",
		"description": "preview success", "repository": heldRepository(),
		"branches": []any{map[string]any{"name": "feature", "commit": map[string]any{"sha": sha}}},
	}
	post("status", status, "stored", "ci-recorded", 1)
	post("status", status, "duplicate", "ignored", 0)
	status["id"], status["state"], status["created_at"] = 4022, "failure", "2026-12-17T03:11:00Z"
	post("status", status, "stored", "ci-recorded", 1)
	status["id"], status["state"], status["created_at"] = 4020, "success", "2026-12-17T03:09:00Z"
	post("status", status, "duplicate", "ignored", 0)
	status["state"] = "pending"
	post("status", status, "ignored", "ignored", 0)
	status["state"] = "success"
	status["branches"] = []any{map[string]any{"name": "feature", "commit": map[string]any{"sha": strings.Repeat("8", 40)}}}
	post("status", status, "ignored", "ignored", 0)
	status["sha"], status["branches"] = strings.Repeat("9", 40), []any{}
	post("status", status, "ignored", "ignored", 0)
	for _, number := range []string{"42", "43", "44"} {
		if got := read(number).Statuses["ci/preview"]; got.ID != "4022" || got.State != "failure" {
			t.Fatalf("PR%s status=%+v after skipped deliveries, want failure 4022", number, got)
		}
	}
	job := map[string]any{"action": "completed", "repository": heldRepository(), "workflow_job": map[string]any{"id": 500, "head_sha": sha, "run_attempt": 2}}
	post("workflow_job", job, "stored", "ignored", 0)
	post("workflow_job", job, "duplicate", "ignored", 0)
	job["workflow_job"].(map[string]any)["run_attempt"] = 3
	post("workflow_job", job, "stored", "ignored", 0)
	for _, number := range []string{"42", "43", "44"} {
		if got := read(number).JobAttempts[500]; got != 3 {
			t.Fatalf("PR%s job500 attempt=%d, want3", number, got)
		}
	}
	job["workflow_job"].(map[string]any)["run_attempt"] = 1
	post("workflow_job", job, "ignored", "ignored", 0)
	job["workflow_job"].(map[string]any)["run_attempt"] = 2
	job["workflow_job"].(map[string]any)["head_sha"] = strings.Repeat("9", 40)
	post("workflow_job", job, "ignored", "ignored", 0)
	post("workflow_job", job, "ignored", "ignored", 0)
	pendingKey := "example-org.example-repo.jobs." + strings.Repeat("9", 40)
	kv, err := bus.OpenKeyValue(ctx, conn, js, bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := kv.Get(pendingKey)
	if err != nil {
		t.Fatalf("pending-only job delivery persisted no staging entry: %v", err)
	}
	var staged struct {
		Kind string         `json:"kind"`
		Jobs map[string]int `json:"jobs"`
	}
	if err := json.Unmarshal(pending.Value(), &staged); err != nil || staged.Kind != "pending-jobs" || staged.Jobs["500"] != 2 {
		t.Fatalf("pending-only job staging=%+v, error=%v, want job500 attempt2 without a head contribution", staged, err)
	}
	dropped := heldRunBody("tester", contracts.GithubActionsAppID, "feature", []any{map[string]any{"number": 42}, map[string]any{"number": 43}})
	dropped["check_run"].(map[string]any)["head_sha"] = sha
	post("check_run", dropped, "stored", "ignored", 0)
	post("check_run", dropped, "duplicate", "ignored", 0)
	dropped["check_run"].(map[string]any)["pull_requests"] = []any{}
	post("check_run", dropped, "stored", "ignored", 0)
	post("check_run", dropped, "duplicate", "ignored", 0)
	dropped["check_run"].(map[string]any)["check_suite"] = map[string]any{}
	post("check_run", dropped, "ignored", "ignored", 0)
	dropped["check_run"].(map[string]any)["check_suite"] = map[string]any{"id": 900, "head_branch": "feature"}
	dropped["check_run"].(map[string]any)["head_sha"] = strings.Repeat("9", 40)
	post("check_run", dropped, "ignored", "ignored", 0)
	for _, number := range []string{"42", "43", "44"} {
		if st := read(number); len(st.DroppedRuns["900"]) != 1 || st.DroppedRuns["900"][0] != 500 {
			t.Fatalf("PR%s dropped runs=%v, want suite900 run500", number, st.DroppedRuns)
		}
	}
}
