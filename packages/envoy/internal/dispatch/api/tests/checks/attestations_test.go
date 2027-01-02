//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func putAttestationAt(rig *testserver.BrokerTokenRig, daemon func(string, string, any) *http.Request, prefix, issue, key string, body any) *httptest.ResponseRecorder {
	return rig.Serve(daemon(http.MethodPut, prefix+"/issues/"+issue+"/attestations/"+key, body))
}

// The daemon writes an attestation at /api/v1 and at /api/v2, each answering it as it stands, and a
// person reads every attestation of the issue at /api/v2, in key order. A write that leaves out a
// member, a place that is no whole number and a verdict outside its words are 400 STEP_INPUT naming
// each. A key of no issue resolves to no project the daemon may write and gets 403 PROJECT_SCOPE.
func TestTheDaemonWritesAnAttestationAndAReaderListsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, daemon := rig.Handler, rig.DaemonOf(t, "LEG")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Attested work")
	v1Step, v2Step := uuid.NewString(), uuid.NewString()

	first := putAttestationAt(rig, daemon, "/api/v1", issue, "1/a/c/1", apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), v1Step, "pass"))
	if first.Code != http.StatusOK {
		t.Fatalf("the v1 write: status=%d body=%s, want 200", first.Code, first.Body.String())
	}
	record := apitest.DecodeBody[model.AttestationRecord](t, first)
	if record.Issue != issue || record.Generation != 1 || record.Task != "a" || record.Attester != "c" || record.Place != 1 ||
		record.Step != v1Step || record.Entry != 1 || record.Attempt != 1 || record.SourceHead != apitest.HexOf("a") ||
		record.ReadHead != apitest.HexOf("c") || record.Verdict != "pass" || record.Report == nil ||
		record.Writer.ID != "legion-daemon:LEG" || record.WrittenAt.IsZero() {
		t.Fatalf("the v1 write answered %s, want the attestation it wrote", apitest.AsJSON(t, record))
	}
	second := putAttestationAt(rig, daemon, "/api/v2", issue, "1/a/b/2", apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), v2Step, "read"))
	if second.Code != http.StatusOK {
		t.Fatalf("the v2 write: status=%d body=%s, want 200", second.Code, second.Body.String())
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("the read: status=%d body=%s, want 200", read.Code, read.Body.String())
	}
	listed := apitest.DecodeBody[model.IssueAttestations](t, read)
	if listed.Issue != issue || len(listed.Attestations) != 2 ||
		listed.Attestations[0].Attester != "b" || listed.Attestations[0].Step != v2Step || listed.Attestations[0].Verdict != "read" ||
		listed.Attestations[1].Attester != "c" || listed.Attestations[1].Step != v1Step {
		t.Fatalf("the read answered %s, want b's step 2, then c's step 1", apitest.AsJSON(t, listed))
	}
	empty := testserver.CreateTestIssue(t, handler, "EMP", "Nothing attested")
	if read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+empty+"/attestations", nil, "alice"); read.Code != http.StatusOK ||
		!strings.Contains(read.Body.String(), `"attestations":[]`) {
		t.Fatalf("the read of an issue nothing attested: status=%d body=%s, want 200 and []", read.Code, read.Body.String())
	}

	for _, tc := range []struct {
		name, key, named string
		body             map[string]any
	}{
		{"a member left out", "1/a/c/1", "verdict", func() map[string]any {
			body := apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), v1Step, "pass")
			delete(body, "verdict")
			return body
		}()},
		{"a place that is no whole number", "1/a/c/first", "place", apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), v1Step, "pass")},
		{"a verdict outside its words", "1/a/c/1", "verdict", apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), v1Step, "approved")},
	} {
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			refused := putAttestationAt(rig, daemon, prefix, issue, tc.key, tc.body)
			if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.StepInput.V1Name() || !strings.Contains(text, tc.named) {
				t.Errorf("%s at %s: status=%d body=%s, want 400 STEP_INPUT naming %s", tc.name, prefix, refused.Code, refused.Body.String(), tc.named)
			}
		}
	}
	missing := putAttestationAt(rig, daemon, "/api/v1", "LEG-999", "1/a/c/1", apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), v1Step, "pass"))
	if code, _ := testserver.RefusalOf(t, missing); missing.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() {
		t.Fatalf("an issue Dispatch does not hold: status=%d body=%s, want 403 PROJECT_SCOPE", missing.Code, missing.Body.String())
	}
}

func TestAnAttestationOfAHiddenProjectNamesDispatchAsItsWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Work with an earlier foreign attestation", nil)
	const token = "source-attestation-daemon"
	rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	apitest.RequireTaken(t, "the source daemon records its attestation", rig.Send(t, token, http.MethodPut, "/api/v1/issues/"+issue+"/attestations/1/a/b/1",
		apitest.AttestationBody(apitest.DaemonSessionOf(apitest.BrokerTestProject), uuid.NewString(), "pass")), http.StatusOK)

	foreignProject := apitest.PrivateTestProject
	ctx := t.Context()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	foreignWriter := model.Actor{Kind: "session", ID: "legion-daemon:" + foreignProject, Project: &foreignProject, Proven: true}
	if _, err := workflowstore.PutAttestation(ctx, tx, workflowstore.AttestationWrite{
		Issue: issue, Project: apitest.BrokerTestProject, Generation: 1, Task: "a", Attester: "c", Place: 1,
		Step: uuid.NewString(), Entry: 1, Attempt: 1, SourceHead: apitest.HexOf("a"), ReadHead: apitest.HexOf("c"), Verdict: "pass",
	}, foreignWriter, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rig.MakePrivate(t)
	own, foreign := "legion-daemon:"+apitest.BrokerTestProject, "legion-daemon:"+apitest.PrivateTestProject
	for token, want := range map[string][]string{
		apitest.NamingToken: {own, foreign},
		apitest.ScopedToken: {own, contracts.DispatchHiddenWorkflowActorID},
	} {
		response := rig.Send(t, token, http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil)
		apitest.RequireTaken(t, token+" reads the attestations", response, http.StatusOK)
		var writers []string
		for _, attestation := range apitest.DecodeBody[model.IssueAttestations](t, response).Attestations {
			writers = append(writers, attestation.Writer.ID)
		}
		if !slices.Equal(writers, want) {
			t.Errorf("%s reads the writers %v of the attestations, want %v", token, writers, want)
		}
	}
}

func TestAnAttestationRetryCannotReplayAWriterThatBecamePrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Work with a revoked pass", nil)
	const ownToken = "source-attestation-daemon"
	rig.Broker.Says(ownToken, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))

	prefix := "/api/v2/issues/" + issue + "/pull-request-attestations/1/a/check/1/example-org/source/"
	storeHistoricalForeignAttestation(t, rig, issue, "check", "read", &workflowstore.StepPullRequest{Repo: "example-org/source", Number: 2})
	own := apitest.AttestationBody(apitest.DaemonSessionOf(apitest.BrokerTestProject), uuid.NewString(), "pass")
	send := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodPut, prefix+"1", ownToken, own)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}

	key := uuid.NewString()
	before := apitest.WantStatus(t, "record the pass while the other writer is visible", send(key), http.StatusOK)
	original := apitest.DecodeBody[model.AttestationRecord](t, before)
	writer := "legion-daemon:" + apitest.PrivateTestProject
	if original.Writer.ID != writer || original.Verdict != "read" {
		t.Fatalf("the initial named reply did not show the foreign revocation: %+v", original)
	}
	replay := apitest.WantStatus(t, "replay the visible committed reply", send(key), http.StatusOK)
	if replay.Body.String() != before.Body.String() || replay.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatal("the exact reply was not replayed while its writer was visible")
	}

	rig.MakePrivate(t)
	replay = send(key)
	if replay.Code != http.StatusConflict {
		t.Errorf("the cached reply after writer privacy changed returned %d, want 409 KEY_COMMITTED", replay.Code)
	} else {
		apitest.WantCode(t, replay, "KEY_COMMITTED")
		if replay.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Error("the refusal did not acknowledge the original committed key")
		}
	}
	masked := apitest.DecodeBody[model.AttestationRecord](t,
		apitest.WantStatus(t, "reply to a new keyed write with the writer masked", send(uuid.NewString()), http.StatusOK))
	if masked.Writer.ID != contracts.DispatchHiddenWorkflowActorID || masked.Verdict != "read" {
		t.Errorf("the named PUT lost the revocation or revealed the private writer: %+v", masked)
	}
}

func storeHistoricalForeignAttestation(t *testing.T, rig *testserver.PrivateProjectRig, issue, attester, verdict string, pull *workflowstore.StepPullRequest) {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	project := apitest.PrivateTestProject
	actor := model.Actor{Kind: "session", ID: "legion-daemon:" + project, Project: &project, Proven: true}
	if _, err := workflowstore.PutAttestation(ctx, tx, workflowstore.AttestationWrite{
		Issue: issue, Project: apitest.BrokerTestProject, Generation: 1, Task: "a", Attester: attester, Place: 1,
		Step: uuid.NewString(), Entry: 1, Attempt: 1, SourceHead: apitest.HexOf("a"), ReadHead: apitest.HexOf("c"),
		Verdict: verdict, PullRequest: pull,
	}, actor, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAttestationReadFollowsTheRegisteredPlanTaskIncarnations(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, daemon := rig.Handler, rig.DaemonOf(t, "LEG")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A reused task slug")
	actor := apitest.DaemonSessionOf("LEG")
	planID, artifactID := uuid.NewString(), uuid.NewString()
	a, firstC, secondC := uuid.NewString(), uuid.NewString(), uuid.NewString()
	publishPlan := func(version int, c string) {
		t.Helper()
		tasks := []map[string]any{{"id": "a", "block_id": a, "steps": []string{"implementer"}}}
		if c != "" {
			tasks = append(tasks, map[string]any{"id": "c", "block_id": c, "steps": []string{"tester"}, "needs": []string{"a"}})
		}
		body := map[string]any{"actor": actor, "generation": 1, "source": "owner", "artifact_id": artifactID, "version": version, "tasks": tasks}
		got := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+planID, body)
		if got.Code != http.StatusOK {
			t.Fatalf("write plan version %d: %d %s", version, got.Code, got.Body)
		}
	}
	write := func(c, verdict, step string, attempt int) model.AttestationRecord {
		t.Helper()
		body := apitest.AttestationBody(actor, step, verdict)
		body["task_block_id"], body["attester_block_id"], body["attempt"] = a, c, attempt
		got := putAttestationAt(rig, daemon, "/api/v2", issue, "1/a/c/1", body)
		if got.Code != http.StatusOK {
			t.Fatalf("write attestation at attempt %d: %d %s", attempt, got.Code, got.Body)
		}
		return apitest.DecodeBody[model.AttestationRecord](t, got)
	}
	visible := func(wantStep string) {
		t.Helper()
		got := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, "alice")
		if got.Code != http.StatusOK {
			t.Fatalf("read attestations: %d %s", got.Code, got.Body)
		}
		rows := apitest.DecodeBody[model.IssueAttestations](t, got).Attestations
		if wantStep == "" {
			if len(rows) != 0 {
				t.Errorf("removed or recreated task still reads the old verdict: %s", got.Body)
			}
		} else if len(rows) != 1 || rows[0].Step != wantStep {
			t.Errorf("read attestations: %s, want only step %s", got.Body, wantStep)
		}
	}
	oldStep, newStep := uuid.NewString(), uuid.NewString()
	publishPlan(1, firstC)
	write(firstC, "pass", oldStep, 3)
	publishPlan(2, firstC)
	visible(oldStep)
	publishPlan(3, "")
	visible("")
	publishPlan(4, secondC)
	visible("")
	if got := write(secondC, "fail", newStep, 0); got.Step != newStep || got.Attempt != 0 || got.Verdict != "fail" {
		t.Errorf("new incarnation's first write kept the old attempt: %+v", got)
	}
	write(firstC, "pass", oldStep, 4)
	visible(newStep)

	namedStep := uuid.NewString()
	body := apitest.AttestationBody(actor, namedStep, "pass")
	body["task_block_id"], body["attester_block_id"] = a, secondC
	named := apitest.RequireAttestationResponse(t, rig.Serve(daemon(http.MethodPut, apitest.NamedAttestationPath("/api/v2", issue, "AcMe/WidGets/12"), body)))
	if named.TaskBlockID != a || named.AttesterBlockID != secondC || named.Repo == nil || *named.Repo != "acme/widgets" ||
		named.PullRequest == nil || *named.PullRequest != 12 || named.Step != namedStep || named.Verdict != "pass" {
		t.Fatalf("named write did not retain both identities: %s", apitest.AsJSON(t, named))
	}
	stale := apitest.AttestationBody(actor, uuid.NewString(), "fail")
	stale["task_block_id"], stale["attester_block_id"], stale["attempt"] = a, firstC, 9
	apitest.RequireAttestationResponse(t, rig.Serve(daemon(http.MethodPut, apitest.NamedAttestationPath("/api/v2", issue, "acme/widgets/13"), stale)))
	rows := apitest.ListedAttestations(t, handler, issue)
	if len(rows) != 2 || rows[0].Step != newStep || rows[0].PullRequest != nil || rows[1].Step != namedStep || rows[1].Verdict != "pass" {
		t.Fatalf("a stale block's fail changed the visible records: %s", apitest.AsJSON(t, rows))
	}
}

func TestSelectedPlanBlockIDSurvivesAnEditButNotRecreation(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Versioned task identity")
	text := func(body string) string { return ":::plan_task{#test steps=\"tester\"}\n" + body + "\n:::\n" }
	plan := testserver.UploadIssueDocument(t, handler, issue, "plan.md", text("Read the first diff."))
	testserver.UploadIssueDocument(t, handler, issue, "plan.md", text("Read the next diff."))
	testserver.UploadIssueDocument(t, handler, issue, "plan.md", "There is no task here.\n")
	testserver.UploadIssueDocument(t, handler, issue, "plan.md", text("Read the first diff."))
	read := func(version string) string {
		t.Helper()
		got := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v1/artifacts/"+plan.ID+"/versions/"+version+"?blocks=true&task-identities=true", nil, "alice")
		if got.Code != http.StatusOK {
			t.Fatalf("read plan version %s: %d %s", version, got.Code, got.Body)
		}
		type answer struct {
			Blocks []struct {
				ID      string `json:"id"`
				BlockID string `json:"block_id"`
			} `json:"blocks"`
		}
		blocks := apitest.DecodeBody[answer](t, got).Blocks
		if len(blocks) != 1 || blocks[0].ID != "test" {
			t.Fatalf("read plan version %s: %s, want the task with slug test", version, got.Body)
		}
		return blocks[0].BlockID
	}
	first, edited, recreated := read("1"), read("2"), read("4")
	if first == "" || edited != first || recreated == "" || recreated == first {
		t.Fatalf("block IDs from versions 1, 2, 4: %q, %q, %q; want the edited block to keep the first ID and the recreated block to get another", first, edited, recreated)
	}
}

// Only the issue's daemon writes an attestation: a person, even the issue's assignee, and a
// credential that proves no session naming a session that is no daemon's are each 403 STEP_WRITER,
// and nothing is written.
func TestOnlyTheDaemonWritesAnAttestation(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Attested by its daemon alone")
	target := "/api/v2/issues/" + issue + "/attestations/1/a/c/1"
	for _, refused := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"the assignee", apitest.DispatchRequest(t, handler, http.MethodPut, target, apitest.AttestationBody(nil, uuid.NewString(), "pass"), "alice")},
		{"another session", apitest.SessionRequest(t, handler, http.MethodPut, target, apitest.AttestationBody(apitest.SessionActor(), uuid.NewString(), "pass"))},
	} {
		if code, _ := testserver.RefusalOf(t, refused.response); refused.response.Code != http.StatusForbidden || code != apicode.StepWriter.Name() {
			t.Errorf("%s: status=%d body=%s, want 403 STEP_WRITER", refused.name, refused.response.Code, refused.response.Body.String())
		}
	}
	read := apitest.DecodeBody[model.IssueAttestations](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, "alice"))
	if len(read.Attestations) != 0 {
		t.Fatalf("the refused writes left %s, want no attestation", apitest.AsJSON(t, read))
	}
}

func acceptanceBody() map[string]any {
	return map[string]any{
		"task": "default", "step": 4, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": apitest.StepEnd, "repo": "acme/widgets", "pull_request": 12,
	}
}

func madeByOf(t *testing.T, database *store.Store, issue, id string) model.Actor {
	t.Helper()
	steps, err := workflowstore.IssueSteps(context.Background(), database.Pool, issue)
	if err != nil {
		t.Fatalf("read the steps of %s: %v", issue, err)
	}
	index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the read of %s does not list run %s", issue, id)
	}
	return steps[index].MadeBy
}

// The issue's assignee records an acceptance of a pull request, on an issue Legion runs too: her
// step write makes the run, her commits write gives it the accepted head, and the read lists it
// with its pull request and that head; the store names her as its maker. Her agent, acting with a
// personal token she gave it, records another, whose maker is her with the session it acted
// through.
func TestTheAssigneeRecordsAnAcceptanceOfAPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Accepted by its assignee")
	if _, err := database.Pool.Exec(context.Background(), `update issues set labels = '{legion}' where key = $1`, issue); err != nil {
		t.Fatalf("label the issue legion: %v", err)
	}
	hers := uuid.NewString()

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		id := hers
		if prefix == "/api/v2" {
			id = uuid.NewString()
		}
		if written := apitest.DispatchRequest(t, handler, http.MethodPut, prefix+"/issues/"+issue+"/steps/"+id, acceptanceBody(), "alice"); written.Code != http.StatusOK {
			t.Fatalf("her acceptance at %s: status=%d body=%s, want 200", prefix, written.Code, written.Body.String())
		}
		commits := apitest.DispatchRequest(t, handler, http.MethodPut, prefix+"/issues/"+issue+"/steps/"+id+"/commit-set",
			map[string]any{"end_commit": apitest.HexOf("e")}, "alice")
		if commits.Code != http.StatusOK {
			t.Fatalf("her accepted head at %s: status=%d body=%s, want 200", prefix, commits.Code, commits.Body.String())
		}
		record := apitest.StepOf(t, handler, issue, id)
		if record.Role != "acceptance" || record.Repo == nil || *record.Repo != "acme/widgets" || record.PullRequest == nil ||
			*record.PullRequest != 12 || record.EndCommit == nil || *record.EndCommit != apitest.HexOf("e") || record.Result != "passed" {
			t.Fatalf("the read lists %s, want her acceptance of acme/widgets#12 at eeee…", apitest.AsJSON(t, record))
		}
		if maker := madeByOf(t, database, issue, id); maker.Kind != "user" || maker.ID != "alice" {
			t.Fatalf("the run at %s was made by %+v, want alice", prefix, maker)
		}
	}

	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "acceptor", "scopes": []string{"person"}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint alice's token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	agents := uuid.NewString()
	if written := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+agents+"?session=alice-agent", acceptanceBody(), token); written.Code != http.StatusOK {
		t.Fatalf("her agent's acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if maker := madeByOf(t, database, issue, agents); maker.Kind != "user" || maker.ID != "alice" || maker.Act == nil || maker.Act.Session != "alice-agent" {
		t.Fatalf("her agent's run was made by %s, want alice acting through alice-agent", apitest.AsJSON(t, maker))
	}
}

// A personal token proves no session of its own, so the agent acting with it names its session in
// the body's actor, as on every person-scope route that decodes one (actSessionFromBody): alice's
// agent's acceptance with the actor alice-agent and no ?session= records her as its maker acting
// through alice-agent.
func TestAnAcceptanceTakesTheSessionTheBodyNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Accepted by an agent its body names")
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "acceptor", "scopes": []string{"person"}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint alice's token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	id := uuid.NewString()
	body := apitest.WithFields(acceptanceBody(), map[string]any{"actor": map[string]any{"kind": "session", "id": "alice-agent"}})
	if written := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+id, body, token); written.Code != http.StatusOK {
		t.Fatalf("her agent's acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if maker := madeByOf(t, database, issue, id); maker.Kind != "user" || maker.ID != "alice" || maker.Act == nil || maker.Act.Session != "alice-agent" {
		t.Fatalf("her agent's run was made by %s, want alice acting through alice-agent, the session its body names", apitest.AsJSON(t, maker))
	}
}

// An acceptance is the assignee's alone, and hers only of a run she made: another person, a run of
// another role, a run the daemon made, the rating route and an issue with no assignee are each
// refused, and the daemon's own write of its acceptance still lands. Each refusal of the assignee
// rule says why in its own words, which the refusal of every person's write before that rule did
// not; the rating route, which stays the daemon's, keeps its words.
func TestAnAcceptanceWriteRefusesAllButTheAssignee(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Accepted by nobody else")
	daemons := uuid.NewString()
	daemonAcceptance := apitest.WithFields(acceptanceBody(), map[string]any{"actor": apitest.DaemonSessionOf("LEG")})
	if written := apitest.PutStep(t, handler, issue, daemons, daemonAcceptance); written.Code != http.StatusOK {
		t.Fatalf("the daemon's acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	under := "/api/v2/issues/" + issue + "/steps/"
	for _, tc := range []struct {
		name, login, target string
		body                map[string]any
		status              int
		code, said          string
	}{
		{"another person", "bob", under + uuid.NewString(), acceptanceBody(), http.StatusForbidden, apicode.StepWriter.Name(), "is not that person"},
		{"a run of another role", "alice", under + uuid.NewString(), apitest.WithFields(acceptanceBody(), map[string]any{"role": "reviewer"}), http.StatusForbidden, apicode.StepWriter.Name(), "records an acceptance alone"},
		{"the daemon's run", "alice", under + daemons + "/commit-set", map[string]any{"end_commit": apitest.HexOf("f")}, http.StatusForbidden, apicode.StepWriter.Name(), "writes only an acceptance it made itself"},
		{"the rating route", "alice", under + uuid.NewString() + "/rating", apitest.WithFields(acceptanceBody(), map[string]any{"rating": 3, "rating_reason": "A reason."}), http.StatusForbidden, apicode.StepWriter.Name(), ""},
	} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPut, tc.target, tc.body, tc.login)
		if code, text := testserver.RefusalOf(t, refused); refused.Code != tc.status || code != tc.code || !strings.Contains(text, tc.said) {
			t.Errorf("%s: status=%d body=%s, want %d %s saying %q", tc.name, refused.Code, refused.Body.String(), tc.status, tc.code, tc.said)
		}
	}
	if record := apitest.StepOf(t, handler, issue, daemons); record.EndCommit != nil {
		t.Fatalf("the daemon's run holds end_commit %s after her refused write, want none", *record.EndCommit)
	}

	if _, err := database.Pool.Exec(context.Background(), `update issues set assignee = null where key = $1`, issue); err != nil {
		t.Fatalf("leave the issue with no assignee: %v", err)
	}
	unassigned := apitest.DispatchRequest(t, handler, http.MethodPut, under+uuid.NewString(), acceptanceBody(), "alice")
	if code, text := testserver.RefusalOf(t, unassigned); unassigned.Code != http.StatusForbidden || code != apicode.StepWriter.Name() || !strings.Contains(text, "has no assignee") {
		t.Fatalf("an issue with no assignee: status=%d body=%s, want 403 STEP_WRITER saying it has no assignee", unassigned.Code, unassigned.Body.String())
	}
}

// An acceptance the issue's assignee records appends one step.recorded, as the daemon's write of
// a run does: a row no issue owns, by alice and waking nobody, carrying the record as the steps
// read lists it and the fields her write set. The same write again, at /api/v1 and at /api/v2,
// appends none, and so do the refused writes: bob's acceptance and her commits on the daemon's run.
func TestAnAssigneesAcceptanceAppendsItsStepRecorded(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Accepted with an event")
	daemons := uuid.NewString()
	if written := apitest.PutStep(t, handler, issue, daemons, apitest.WithFields(acceptanceBody(), map[string]any{"actor": apitest.DaemonSessionOf("LEG")})); written.Code != http.StatusOK {
		t.Fatalf("the daemon's acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	before := len(apitest.StepEventsOf(t, database, issue))

	id := workflowstore.AcceptanceStepID(issue, "acme/widgets", 12, apitest.HexOf("e"))
	body := apitest.WithFields(acceptanceBody(), map[string]any{"end_commit": apitest.HexOf("e")})
	if written := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id, body, "alice"); written.Code != http.StatusOK {
		t.Fatalf("her acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	recorded := apitest.StepEventsOf(t, database, issue)
	if len(recorded) != before+1 {
		t.Fatalf("her acceptance left %d step.recorded events beside the daemon's %d, want one", len(recorded)-before, before)
	}
	hers := recorded[before]
	if hers.Actor.Kind != "user" || hers.Actor.ID != "alice" || hers.Notify {
		t.Fatalf("her acceptance's event is by %+v, notify %t, want alice and no wake", hers.Actor, hers.Notify)
	}
	if read := apitest.StepRead(t, handler, issue, id); !reflect.DeepEqual(hers.Record.StepRecord, read) {
		t.Fatalf("her acceptance's event carries %+v, want the record the steps read lists, %+v", hers.Record.StepRecord, read)
	}
	if record := hers.Record.StepRecord; record.Role != "acceptance" || record.EndCommit == nil || *record.EndCommit != apitest.HexOf("e") {
		t.Fatalf("her acceptance's event carries %+v, want role acceptance at end commit %s", record, apitest.HexOf("e"))
	}
	stated := []string{"issue", "task", "kind", "step", "role", "generation", "ended_at", "result", "repo", "pull_request", "end_commit"}
	if changed := slices.Sorted(slices.Values(hers.Record.Changed)); !slices.Equal(changed, slices.Sorted(slices.Values(stated))) {
		t.Fatalf("her acceptance's event names %v changed, want the fields her write set, %v", hers.Record.Changed, stated)
	}

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		if written := apitest.DispatchRequest(t, handler, http.MethodPut, prefix+"/issues/"+issue+"/steps/"+id, body, "alice"); written.Code != http.StatusOK {
			t.Fatalf("her acceptance again at %s: status=%d body=%s, want 200", prefix, written.Code, written.Body.String())
		}
	}
	under := "/api/v1/issues/" + issue + "/steps/"
	if refused := apitest.DispatchRequest(t, handler, http.MethodPut, under+uuid.NewString(), acceptanceBody(), "bob"); refused.Code != http.StatusForbidden {
		t.Fatalf("bob's acceptance: status=%d body=%s, want 403", refused.Code, refused.Body.String())
	}
	if refused := apitest.DispatchRequest(t, handler, http.MethodPut, under+daemons+"/commit-set", map[string]any{"end_commit": apitest.HexOf("f")}, "alice"); refused.Code != http.StatusForbidden {
		t.Fatalf("her commits on the daemon's run: status=%d body=%s, want 403", refused.Code, refused.Body.String())
	}
	if after := apitest.StepEventsOf(t, database, issue); len(after) != before+1 {
		t.Fatalf("her acceptance again and the refused writes left %d step.recorded events beside the daemon's, want her one", len(after)-before)
	}
	apitest.OwnedByNoIssue(t, issue, apitest.StepEventsOf(t, database, issue))
}

// The assignee's acceptance client names the accepted head in the step write that makes the run,
// under its acceptance id (workflowstore.AcceptanceStepID of the issue, the pull request and the
// head): the write at /api/v1, its retry, and the same write at /api/v2 are one record, holding the
// pull request and the head. The acceptance id of another head than the one the body names is 400
// STEP_INPUT and makes nothing.
func TestAnAcceptanceUnderItsAcceptanceIDIsOneRecordAcrossRetries(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Accepted once, written thrice")
	id := workflowstore.AcceptanceStepID(issue, "acme/widgets", 12, apitest.HexOf("e"))
	body := apitest.WithFields(acceptanceBody(), map[string]any{"end_commit": apitest.HexOf("e")})
	for _, prefix := range []string{"/api/v1", "/api/v1", "/api/v2"} {
		if written := apitest.DispatchRequest(t, handler, http.MethodPut, prefix+"/issues/"+issue+"/steps/"+id, body, "alice"); written.Code != http.StatusOK {
			t.Fatalf("her acceptance at %s: status=%d body=%s, want 200", prefix, written.Code, written.Body.String())
		}
	}
	steps := apitest.StepsOf(t, handler, issue)
	if len(steps) != 1 || steps[0].ID != id || steps[0].EndCommit == nil || *steps[0].EndCommit != apitest.HexOf("e") ||
		steps[0].PullRequest == nil || *steps[0].PullRequest != 12 {
		t.Fatalf("the read lists %s, want the one acceptance of acme/widgets#12 at eeee… under %s", apitest.AsJSON(t, steps), id)
	}

	other := workflowstore.AcceptanceStepID(issue, "acme/widgets", 12, apitest.HexOf("f"))
	refused := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+other, body, "alice")
	if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.StepInput.V1Name() || !strings.Contains(text, "is not the acceptance id") {
		t.Fatalf("the acceptance id of another head: status=%d body=%s, want 400 STEP_INPUT saying it is not the acceptance id", refused.Code, refused.Body.String())
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 {
		t.Fatalf("the refused write left %d runs, want the one acceptance", len(steps))
	}
}

// The daemon's rating and experiment writes take no end_commit, as its step write takes none: a
// run's commits are the commits route's. A rating or an experiment body naming end_commit, at
// /api/v1 and /api/v2 alike, leaves the record with no end commit. The control is the commits
// route, which sets it.
func TestTheDaemonsRatingAndExperimentWritesSetNoEndCommit(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Commits through their own route")
	daemon := apitest.DaemonSessionOf("LEG")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		rated := uuid.NewString()
		ratedAt := apitest.SessionRequest(t, handler, http.MethodPut, prefix+"/issues/"+issue+"/steps/"+rated+"/rating",
			apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"rating": 4, "rating_reason": "It fit.", "end_commit": apitest.HexOf("a")}))
		if ratedAt.Code != http.StatusOK {
			t.Fatalf("the rating at %s: status=%d body=%s, want 200", prefix, ratedAt.Code, ratedAt.Body.String())
		}
		drawn := uuid.NewString()
		drawnAt := apitest.SessionRequest(t, handler, http.MethodPut, prefix+"/issues/"+issue+"/steps/"+drawn+"/experiment",
			apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{"experiment": "pace", "variant": "fast", "end_commit": apitest.HexOf("b")}))
		if drawnAt.Code != http.StatusOK {
			t.Fatalf("the experiment at %s: status=%d body=%s, want 200", prefix, drawnAt.Code, drawnAt.Body.String())
		}
		for _, id := range []string{rated, drawn} {
			if record := apitest.StepOf(t, handler, issue, id); record.EndCommit != nil {
				t.Errorf("run %s written at %s holds end_commit %s, want none: the daemon's commits are the commits route's", id, prefix, *record.EndCommit)
			}
		}
	}
	controlled := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, controlled, apitest.ImplementerStart(daemon))
	if record := apitest.PutCommitsOK(t, handler, "/api/v1", issue, controlled, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"end_commit": apitest.HexOf("c")})); record.EndCommit == nil || *record.EndCommit != apitest.HexOf("c") {
		t.Fatalf("the control, the commits route, answers %s, want end_commit %s", apitest.AsJSON(t, record), apitest.HexOf("c"))
	}
}

// A person's write never takes /api/v2's no-op rule, which answers a body the record already holds
// with the record: bob's write of alice's acceptance with her exact body, and alice's commits of the
// daemon's acceptance with the end commit it already holds, each change nothing the record holds,
// and each is refused 403 STEP_WRITER rather than answered with another writer's record.
func TestAPersonsWriteOfAnotherWritersRunIsRefusedThoughItChangesNothing(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Records no other person changes")
	hers := uuid.NewString()
	if written := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+hers, acceptanceBody(), "alice"); written.Code != http.StatusOK {
		t.Fatalf("her acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+hers, acceptanceBody(), "bob")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.StepWriter.V1Name() {
		t.Fatalf("bob's write of her acceptance with her body: status=%d body=%s, want 403 STEP_WRITER", refused.Code, refused.Body.String())
	}

	daemons := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, daemons, apitest.WithFields(acceptanceBody(), map[string]any{"actor": apitest.DaemonSessionOf("LEG")}))
	apitest.PutCommitsOK(t, handler, "/api/v2", issue, daemons, map[string]any{"actor": apitest.DaemonSessionOf("LEG"), "end_commit": apitest.HexOf("d")})
	held := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+daemons+"/commit-set", map[string]any{"end_commit": apitest.HexOf("d")}, "alice")
	if code, _ := testserver.RefusalOf(t, held); held.Code != http.StatusForbidden || code != apicode.StepWriter.V1Name() {
		t.Fatalf("her commits of the daemon's acceptance with the end commit it holds: status=%d body=%s, want 403 STEP_WRITER", held.Code, held.Body.String())
	}
}

// The plan write takes each task's attesters, [] included, and answers them; a task written without
// them answers null. A write at the plan's version that names attesters fills them in: the no-op
// rule reads the attesters as a change.
func TestThePlanRouteTakesEachTasksAttesters(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A plan with attesters")
	body := func(attesters bool) map[string]any {
		tasks := []map[string]any{
			{"id": "a", "steps": []string{"implementer", "reviewer"}},
			{"id": "c", "steps": []string{"tester"}, "needs": []string{"a"}},
		}
		if attesters {
			tasks[0]["attesters"] = []map[string]any{{"task": "a", "place": 2}, {"task": "c", "place": 1}}
			tasks[1]["attesters"] = []map[string]any{}
		}
		return map[string]any{"actor": apitest.DaemonSessionOf("LEG"), "generation": 1, "source": "default", "tasks": tasks}
	}
	id := uuid.NewString()
	without := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+id, body(false))
	if without.Code != http.StatusOK || !strings.Contains(without.Body.String(), `"attesters":null`) {
		t.Fatalf("a plan written without attesters: status=%d body=%s, want 200 with attesters null", without.Code, without.Body.String())
	}
	filled := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+id, body(true))
	plan := apitest.DecodeBody[model.PlanRecord](t, filled)
	if filled.Code != http.StatusOK || len(plan.Tasks) != 2 || plan.Tasks[0].Attesters == nil ||
		!slices.Equal(*plan.Tasks[0].Attesters, []model.PlanAttester{{Task: "a", Place: 2}, {Task: "c", Place: 1}}) ||
		plan.Tasks[1].Attesters == nil || len(*plan.Tasks[1].Attesters) != 0 {
		t.Fatalf("the write at the plan's version: status=%d body=%s, want its attesters filled in", filled.Code, filled.Body.String())
	}
	refused := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+uuid.NewString(), func() map[string]any {
		written := body(true)
		written["tasks"].([]map[string]any)[0]["attesters"] = []map[string]any{{"task": "z", "place": 1}}
		return written
	}())
	if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.PlanInput.Name() || !strings.Contains(text, "attesters") {
		t.Fatalf("an attester naming no task of the plan: status=%d body=%s, want 400 PLAN_INPUT naming the attesters", refused.Code, refused.Body.String())
	}
}
