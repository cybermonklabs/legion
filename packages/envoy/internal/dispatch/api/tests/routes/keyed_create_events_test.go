//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiconversations "github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type createProofEventBuilder func(*testing.T, *httptest.ResponseRecorder, []createProofRow) []createProofExpectedEvent

type createProofExpectedEvent struct {
	Type    string
	Owner   string
	Payload func(json.RawMessage) []string
}

func createProofCompareEvents(expected []createProofExpectedEvent, committed []createProofEvent, consumed []model.Event) ([]string, int) {
	var problems []string
	lost := 0
	seen := make(map[int64][]createProofEvent, len(consumed))
	last := make(map[string]int)
	for _, event := range consumed {
		got, err := createProofConsumedEvent(event)
		if err != nil {
			problems = append(problems, fmt.Sprintf("consumer event %d: %v", event.ID, err))
			lost++
			continue
		}
		if len(seen[got.ID]) != 0 {
			problems = append(problems, fmt.Sprintf("consumer received event %d more than once", got.ID))
		}
		if got.Sequence > 0 {
			if got.Sequence <= last[got.Owner] {
				problems = append(problems, fmt.Sprintf("consumer reordered owner %s at event %d: sequence %d after %d", got.Owner, got.ID, got.Sequence, last[got.Owner]))
			}
			last[got.Owner] = got.Sequence
		}
		seen[got.ID] = append(seen[got.ID], got)
	}
	for index, want := range expected {
		if index >= len(committed) {
			problems = append(problems, fmt.Sprintf("missing event %d: %s on %s", index+1, want.Type, want.Owner))
			lost++
			continue
		}
		got := committed[index]
		before := len(problems)
		if got.Type != want.Type {
			problems = append(problems, fmt.Sprintf("event %d at position %d has type %s, want %s (wrong type or order)", got.ID, index+1, got.Type, want.Type))
		}
		if got.Owner != want.Owner {
			problems = append(problems, fmt.Sprintf("event %d %s at position %d has owner %s, want %s (wrong owner or order)", got.ID, got.Type, index+1, got.Owner, want.Owner))
		}
		if want.Payload == nil {
			problems = append(problems, fmt.Sprintf("event %d at position %d has no independent payload check", got.ID, index+1))
		} else {
			for _, problem := range want.Payload(got.Payload) {
				problems = append(problems, fmt.Sprintf("event %d %s at position %d payload/identity/order: %s", got.ID, want.Type, index+1, problem))
			}
		}
		if len(seen[got.ID]) == 0 {
			problems = append(problems, fmt.Sprintf("event %d %s on %s was not received by the subscribed consumer", got.ID, got.Type, got.Owner))
		}
		for _, delivered := range seen[got.ID] {
			if delivered.Type != want.Type || delivered.Owner != want.Owner {
				problems = append(problems, fmt.Sprintf("consumer event %d has type %s on %s, want %s on %s", delivered.ID, delivered.Type, delivered.Owner, want.Type, want.Owner))
			}
			if delivered.Sequence != got.Sequence {
				problems = append(problems, fmt.Sprintf("consumer event %d has sequence %d, stored sequence is %d", delivered.ID, delivered.Sequence, got.Sequence))
			}
			if want.Payload != nil {
				for _, problem := range want.Payload(delivered.Payload) {
					problems = append(problems, fmt.Sprintf("consumer event %d %s payload/identity: %s", delivered.ID, want.Type, problem))
				}
			}
		}
		delete(seen, got.ID)
		if len(problems) != before {
			lost++
		}
	}
	for index := len(expected); index < len(committed); index++ {
		got := committed[index]
		problems = append(problems, fmt.Sprintf("extra event %d at position %d: %s on %s", got.ID, index+1, got.Type, got.Owner))
		if len(seen[got.ID]) == 0 {
			problems = append(problems, fmt.Sprintf("event %d %s on %s was not received by the subscribed consumer", got.ID, got.Type, got.Owner))
			lost++
		}
		delete(seen, got.ID)
	}
	for id := range seen {
		problems = append(problems, fmt.Sprintf("consumer received event %d without a committed row in this scenario", id))
		lost++
	}
	return problems, lost
}

func createProofConsumedEvent(event model.Event) (createProofEvent, error) {
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		return createProofEvent{}, err
	}
	got := createProofEvent{ID: event.ID, Type: event.Type, Sequence: event.Seq, Payload: raw}
	owners := 0
	for _, owner := range []struct {
		kind string
		id   *string
	}{{"issue", event.IssueKey}, {"artifact", event.ArtifactID}, {"project", event.ProjectKey}} {
		if owner.id != nil {
			owners++
			got.Owner = owner.kind + ":" + *owner.id
		}
	}
	if owners > 1 {
		return got, fmt.Errorf("event names %d owners", owners)
	}
	if owners == 1 {
		return got, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return got, err
	}
	kind, field := "", ""
	switch event.Type {
	case "priority.updated":
		kind, field = "priority", "id"
	case "access_group.changed":
		kind, field = "access_group", "name"
	case "references.published":
		kind, field = "references", "artifact_id"
	case model.StepRecordedEventType, model.PlanRecordedEventType:
		kind, field = "record", "issue"
	default:
		if target, ok := payload["target"].(string); ok && strings.HasPrefix(target, "session:") {
			got.Owner = "agent:" + strings.TrimPrefix(target, "session:")
			return got, nil
		}
		kind, field = "agent", "session_id"
	}
	id, _ := payload[field].(string)
	if id == "" {
		return got, fmt.Errorf("event %s has no %s owner identity", event.Type, field)
	}
	got.Owner = kind + ":" + id
	return got, nil
}

func createProofEventFields(kind, owner string, fields map[string]any) createProofExpectedEvent {
	return createProofExpectedEvent{Type: kind, Owner: owner, Payload: func(raw json.RawMessage) []string {
		var object any
		if err := json.Unmarshal(raw, &object); err != nil {
			return []string{err.Error()}
		}
		var problems []string
		for path, want := range fields {
			got, present := createProofJSONPath(object, path)
			encoded, err := json.Marshal(want)
			if err != nil {
				problems = append(problems, path+": "+err.Error())
				continue
			}
			var normalized any
			if err := json.Unmarshal(encoded, &normalized); err != nil {
				problems = append(problems, path+": "+err.Error())
				continue
			}
			if !present || !reflect.DeepEqual(got, normalized) {
				problems = append(problems, fmt.Sprintf("%s=%v (present=%v), want %v", path, got, present, normalized))
			}
		}
		slices.Sort(problems)
		return problems
	}}
}

func createProofJSONPath(value any, path string) (any, bool) {
	for _, part := range strings.Split(path, ".") {
		switch held := value.(type) {
		case map[string]any:
			var present bool
			value, present = held[part]
			if !present {
				return nil, false
			}
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(held) {
				return nil, false
			}
			value = held[index]
		default:
			return nil, false
		}
	}
	return value, true
}

func createProofObject(t *testing.T, value any) map[string]any {
	t.Helper()
	if value == nil {
		return map[string]any{}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func createProofAnswer(t *testing.T, first *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body any
	if err := json.Unmarshal(first.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if answer, ok := body.(map[string]any); ok {
		return answer
	}
	return map[string]any{"items": body}
}

func createProofAnswerID(t *testing.T, answer map[string]any, path string) string {
	t.Helper()
	value, present := createProofJSONPath(answer, path)
	id, valid := value.(string)
	if !present || !valid || id == "" {
		t.Fatalf("successful answer has no %s identity: %+v", path, answer)
	}
	return id
}

func createProofEventServer(t *testing.T, tour *testserver.RouteTour) *api.ServerForTest {
	t.Helper()
	if tour.Served != nil {
		return tour.Served
	}
	servers := testserver.QuietServersOn(tour.Database.Pool.Config().ConnConfig.Database)
	if len(servers) == 0 {
		t.Fatal("no registered server for committed-event consumer")
	}
	return servers[len(servers)-1].Served
}

func createProofEventContract(fixture *createProofFixture) {
	if fixture.ExpectEvents != nil || fixture.EventAbsence != "" {
		return
	}
	name := strings.Replace(strings.Replace(fixture.Route, "/api/v1", "", 1), "/api/v2", "", 1)
	switch name {
	case "POST /agents/{session_id}/artifacts":
		fixture.EventAbsence = "agent_artifacts.go: artifactTarget.ownsEvents returns false for a session; artifacts.go: storeArtifact skips QueueStampedEvent"
	case "POST /me/agent-tokens":
		fixture.EventAbsence = "agent_tokens.go: createAgentTokenFrom inserts agent_tokens or agent_read_tokens and commits without appending an event"
	case "POST /me/push-subscriptions":
		fixture.EventAbsence = "push_subscriptions.go: postPushSubscription calls pushstore.Put; push/pushstore/subscriptions.go: Put writes subscription and baseline waits, not events"
	case "POST /search-records/{id}/opened-hits":
		fixture.EventAbsence = "search_opened_hits.go: storeSearchOpenedHit inserts search_opened_hits and commits without appending an event"
	case "POST /going-requests":
		fixture.EventAbsence = "going_routes.go: createGoingRequestFrom/recordGoingRequest and no-Answerer startGoingRun write going_requests/going_events, not Dispatch events"
	case "POST /going-runs":
		fixture.EventAbsence = "going_run_stream.go: createGoingRun calls goingrun.Create and NotifyRunChanged; no worker executes the queued fixture run"
	case "PUT /going-runs/{id}/plan-review":
		fixture.EventAbsence = "going_plan_review.go: keepGoingReview calls UpdateReview, RecordPlanReview and PlanFrame/ResumePlan/FinishPlanReview; these write Going rows and frames, not Dispatch events; CommandTourRun starts no executor"
	case "POST /definitions":
		fixture.EventAbsence = "definitions.go: define/recordDefineUse and definition_run.go: runDefinition/finishDefinition write definition/model-call rows; sendSystemFrame is a listener frame, not an events append"
	case "PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}", "PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}":
		fixture.EventAbsence = "attestations.go: recordIssueAttestation calls workflowstore.PutAttestation, which appends no event, and commits without commitRecordWrite"
	case "POST /projects/{key}/results", "POST /projects/{key}/spec-check-results":
		fixture.EventAbsence = "spec_results.go: recordSpecCheckResult calls specresults.Insert, which inserts spec_check_results without a Dispatch event"
	case "POST /deploys":
		fixture.EventAbsence = "results_deploys.go: recordDeploy calls delivery.RecordDeploy; delivery/deploys.go: appendDeployWritten appends only on associated projects, and events.AppendOnProjects returns no events for the pre-request empty project set; deploy.recorded belongs to the separate RunDeployFanOut worker, which this tour does not run"
		fixture.Before = createProofBeforeDeploy
	case "PUT /projects/{key}/legion/fence", "PUT /api/internal/projects/{key}/fence":
		fixture.EventAbsence = "legion/fence.go: RaiseFence writes legion_fences and commits without appending an event"
	case "POST /issues/{key}/node-operations":
		fixture.ExpectEvents = createProofNodeEvents
	case "POST /issues/{key}/lenses":
		fixture.EventAbsence = "reasoning_routes.go: invokeLensFrom (v2_lenses.go: invokeLensV2) calls WriteReasoningNodes with graphstore.NoEvent and commits without an append"
	case "POST /issues/{key}/nodes/{id}/findings":
		fixture.EventAbsence = "reasoning_routes.go: addLensFinding calls WriteReasoningNodes with graphstore.NoEvent and commits without an append"
	case "POST /issues/{key}/nodes/{id}/pointers":
		fixture.EventAbsence = "pointer_routes.go: writePointer writes its tuples with graphstore.NoEvent and commits without an append"
	case "POST /issues/{key}/risks":
		fixture.EventAbsence = "reasoning_routes.go: writeRisk calls WriteReasoningNodes with graphstore.NoEvent and commits without an append"
	case "POST /issues/{key}/constraints":
		fixture.EventAbsence = "constraint_routes.go: writeConstraint calls WriteReasoningNodes with graphstore.NoEvent and commits without an append"
	case "PUT /results/{id}/supersession":
		fixture.Before = func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
			body := createProofObject(t, request.Body)
			return func(t *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow, _ []createProofEvent) {
				if !containsCreateProofRow(rows, "check_result_supersessions", "later_result_id", request.Path["id"]) ||
					!containsCreateProofRow(rows, "check_result_supersessions", "earlier_result_id", body["supersedes"]) {
					t.Fatalf("supersession row does not contain the requested result pair: %v", rows)
				}
			}
		}
		fixture.ExpectEvents = func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			body := createProofObject(t, request.Body)
			var issue, block string
			if err := tour.Database.Pool.QueryRow(t.Context(), `select check_issue_key, check_block_id from check_results where id = $1::uuid`, request.Path["id"]).Scan(&issue, &block); err != nil {
				t.Fatal(err)
			}
			return func(*testing.T, *httptest.ResponseRecorder, []createProofRow) []createProofExpectedEvent {
				return []createProofExpectedEvent{createProofEventFields("result.superseded", "issue:"+issue, map[string]any{
					"result_id": request.Path["id"], "supersedes": body["supersedes"], "check_block_id": block,
				})}
			}
		}
	case "POST /issues/{key}/role-failures":
		fixture.ExpectEvents = func(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			fields := createProofObject(t, request.Body)
			delete(fields, "actor")
			fields["key"] = request.Path["key"]
			return func(*testing.T, *httptest.ResponseRecorder, []createProofRow) []createProofExpectedEvent {
				return []createProofExpectedEvent{createProofEventFields("issue.role_failed", "issue:"+request.Path["key"], fields)}
			}
		}
	case "DELETE /issues/{key}/subscribers/{session_id}", "DELETE /artifacts/{id}/subscribers/{session_id}":
		fixture.ExpectEvents = func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			tour.Listener.Mu.Lock()
			topics := slices.Clone(tour.Listener.Interests[request.Path["session_id"]])
			tour.Listener.Mu.Unlock()
			owner := "issue:" + request.Path["key"]
			if request.Path["id"] != "" {
				owner = "artifact:" + request.Path["id"]
			}
			return func(*testing.T, *httptest.ResponseRecorder, []createProofRow) []createProofExpectedEvent {
				return []createProofExpectedEvent{createProofEventFields("subscription.remove_requested", owner, map[string]any{
					"session_id": request.Path["session_id"], "by.kind": "user", "by.id": "alice", "topics": topics,
				})}
			}
		}
	case "POST /artifacts/{id}/rebuild", "POST /artifacts/{id}/rebuilds":
		if fixture.Variant == "create" {
			fixture.EventAbsence = "docs/rebuild.go: RebuildDocument returns Wrote=false without replacement markdown; artifact_rebuild.go: rebuildDocument appends only when Wrote"
		} else {
			fixture.ExpectEvents = createProofDocumentEvents(*fixture)
		}
	case "POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts", "POST /artifacts/{id}/edits", "POST /artifacts/{id}/versions",
		"POST /issues/{key}/artifacts/{slug}/edits", "POST /projects/{key}/artifacts/{slug}/edits", "POST /issues/{key}/artifacts/{slug}/versions", "POST /projects/{key}/artifacts/{slug}/versions":
		fixture.ExpectEvents = createProofDocumentEvents(*fixture)
	case "POST /issues/{key}/asks", "POST /artifacts/{id}/asks", "POST /artifacts/{id}/approval-requests", "PATCH /asks/{id}", "POST /asks/{id}/rewrites", "POST /asks/{id}/instructed-rewrites", "POST /asks/{id}/answer", "PUT /asks/{id}/state":
		fixture.ExpectEvents = createProofAskEvents(*fixture)
	case "POST /artifacts/{id}/reviews", "POST /artifacts/{id}/versions/{number}/reviews", "POST /artifacts/{id}/plan-reviews", "POST /issues/{key}/parent-approvals":
		fixture.ExpectEvents = createProofReviewEvents(*fixture)
	case "POST /issues", "POST /projects/{key}/legion-outages":
		fixture.ExpectEvents = createProofIssueEvents(*fixture)
	case "PATCH /issues/{key}", "POST /issues/{key}/status-change", "POST /issues/{key}/status-writes", "PUT /issues/{key}/state":
		fixture.ExpectEvents = createProofStatusEvents(*fixture)
	case "POST /issues/{key}/comments", "POST /artifacts/{id}/comments", "POST /comments/{id}/reply", "POST /comments/{id}/replies", "POST /comments/{id}/deliveries", "PATCH /comments/{id}", "PUT /comments/{id}/body", "DELETE /comments/{id}", "POST /comments/{id}/accept", "PUT /comments/{id}/state", "PUT /going-runs/{id}/reversal":
		fixture.ExpectEvents = createProofCommentEvents(*fixture)
	case "POST /agents/{session_id}/messages", "POST /issues/{key}/messages", "POST /messages/{id}/reply", "POST /messages/{id}/replies", "POST /messages/{id}/deliveries", "PATCH /messages/{id}", "DELETE /messages/{id}", "POST /broadcasts":
		fixture.ExpectEvents = createProofMessageEvents(*fixture)
	case "POST /issues/{key}/handoffs", "POST /issues/{key}/handoffs/{phase}", "POST /issues/{key}/results", "POST /issues/{key}/result-carries", "POST /results/{id}/retract", "PUT /results/{id}/state", "POST /priorities", "POST /projects", "PUT /issues/{key}/steps/{id}", "PUT /issues/{key}/steps/{id}/experiment", "PUT /issues/{key}/steps/{id}/rating", "PUT /issues/{key}/steps/{id}/commit-set", "PUT /issues/{key}/plans/{id}", "PUT /projects/{key}/architecture-sources/{owner}/{repo}", "PUT /projects/{key}/spec-sources/{owner}/{repo}", "POST /projects/{key}/architecture-source/sync", "POST /projects/{key}/architecture-sources/sync", "POST /projects/{key}/architecture-sources/{owner}/{repo}/sync", "POST /projects/{key}/architecture-syncs", "POST /issues/{key}/artifacts/{slug}/premortem-convert":
		fixture.ExpectEvents = createProofRecordEvents(*fixture)
	}
}

type createProofDocumentState struct {
	Artifact model.Artifact
	Version  int
	Owner    string
}

func createProofCaptureDocument(t *testing.T, tour *testserver.RouteTour, id, exceptAsk, exceptComment string) createProofDocumentState {
	t.Helper()
	artifact, err := core.ArtifactMetadataForTest(t.Context(), tour.Database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	state := createProofDocumentState{Artifact: artifact, Version: apitest.LatestVersion(t, tour.Database, id).Number, Owner: "artifact:" + id}
	if artifact.IssueKey != nil {
		state.Owner = "issue:" + *artifact.IssueKey
	}
	var effects int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select (select count(*) from artifact_reviews where artifact_id::text = $1 and state <> 'approved')
		 + (select count(*) from asks where id::text <> $2 and
		     ((approval is not null and approval::text like '%' || $1 || '%')
		       or anchor->>'artifact_id' = $1))
		 + (select count(*) from comments where id::text <> $3 and anchor->>'artifact_id' = $1)`,
		id, exceptAsk, exceptComment).Scan(&effects); err != nil {
		t.Fatal(err)
	}
	if effects != 0 {
		t.Fatalf("document %s has %d unrelated review/approval/anchor effects before the request", id, effects)
	}
	return state
}

func createProofVersionEvent(state createProofDocumentState, named bool, summary any) createProofExpectedEvent {
	fields := map[string]any{"artifact_id": state.Artifact.ID, "name": state.Artifact.Name, "version.number": state.Version + 1, "version.named": named}
	if summary != nil {
		fields["version.summary"] = summary
	}
	return createProofEventFields("artifact.version", state.Owner, fields)
}

const createProofPutBackVariant = "an answered question block put back"

func createProofDocumentEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		creating := strings.HasSuffix(fixture.Route, "/artifacts")
		if creating {
			name := ""
			if upload, ok := request.Body.(apitest.TourUpload); ok {
				name = upload.Fields["name"]
			} else {
				name, _ = createProofObject(t, request.Body)["name"].(string)
			}
			var held int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from artifacts where (issue_key = $1 or (issue_key is null and project_key = $1)) and (name = $2 or slug = $3)`, request.Path["key"], name, model.ArtifactSlug(name)).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 0 {
				t.Fatalf("artifact create target %s/%s already exists", request.Path["key"], name)
			}
			return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
				answer := createProofAnswer(t, first)
				id := createProofAnswerID(t, answer, "artifact.id")
				owner := "issue:" + request.Path["key"]
				fields := map[string]any{"artifact.id": id, "artifact.name": name, "artifact.slug": model.ArtifactSlug(name), "artifact.versions.0.number": 1}
				if strings.Contains(fixture.Route, "/projects/") {
					owner = "artifact:" + id
					fields["artifact.issue_key"] = nil
					fields["artifact.project"] = request.Path["key"]
				} else {
					fields["artifact.issue_key"] = request.Path["key"]
				}
				return []createProofExpectedEvent{createProofEventFields("artifact.created", owner, fields)}
			}
		}
		id := request.Path["id"]
		if id == "" {
			if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where slug = $1 and (issue_key = $2 or (issue_key is null and project_key = $2))`, request.Path["slug"], request.Path["key"]).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
		state := createProofCaptureDocument(t, tour, id, "", "")
		var priorAsk *asks.Ask
		if fixture.Variant == "a question block reworded" {
			var askID string
			if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from asks where block_artifact_id = $1::uuid and block_id = 'tour-way'`, id).Scan(&askID); err != nil {
				t.Fatal(err)
			}
			ask, _, _ := createProofAskState(t, tour, askID)
			priorAsk = &ask
		}
		body := createProofObject(t, request.Body)
		named := strings.HasSuffix(fixture.Route, "/versions")
		legacyAsk := request.Path["slug"] != "" && strings.HasSuffix(fixture.Route, "/edits")
		block, question := "", ""
		if legacyAsk {
			call := postCalls[fixture.Route]
			block = call.askBlock
			ops := body["ops"].([]any)
			markdown := ops[0].(map[string]any)["markdown"].(string)
			question = strings.Split(markdown, "\n")[1]
			var existing int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select (select count(*) from asks where block_artifact_id::text = $1 and block_id = $2) + (select count(*) from document_blocks where artifact_id::text = $1 and block_id = $2)`, id, block).Scan(&existing); err != nil {
				t.Fatal(err)
			}
			if existing != 0 {
				t.Fatalf("legacy edit block %s already has an ask", block)
			}
			live, err := processes.Live(t.Context(), tour.Database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			threshold := pmdoc.SchemaVersion()
			if versions, declared := (pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "decision"}).Versions(); declared {
				threshold = versions.Since
			}
			for _, process := range live {
				if process.SchemaVersion < threshold {
					t.Fatalf("legacy edit requires no older live build, found %s", process.Build())
				}
			}
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			path := "version.number"
			if named {
				path = "number"
			} else if strings.Contains(fixture.Route, "/rebuild") {
				path = "source_version"
			}
			if number, present := createProofJSONPath(answer, path); !present || number != float64(state.Version+1) {
				t.Errorf("document ACK %s=%v, want next captured version %d", path, number, state.Version+1)
			}
			result := []createProofExpectedEvent{createProofVersionEvent(state, named, body["summary"])}
			if fixture.Variant == "a question block written" {
				var askID string
				if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from asks where block_artifact_id = $1::uuid and block_id = 'tour-way'`, id).Scan(&askID); err != nil {
					t.Fatal(err)
				}
				result = append(result, createProofEventFields("ask.opened", state.Owner, map[string]any{
					"id": askID, "block_artifact.id": id, "block_id": "tour-way", "question": "Which way does the block go?",
					"options":           []map[string]string{{"label": "Left", "description": "West."}, {"label": "Right", "description": "East."}},
					"scope_artifact_id": id,
				}))
			}
			if fixture.Variant == createProofPutBackVariant {
				settled := state
				settled.Version++
				result = append(result, createProofVersionEvent(settled, false, nil), createProofEventFields("block.repaired", state.Owner, map[string]any{
					"block_id": "tour-way", "version": settled.Version + 1, "disturbed_by.kind": "user", "disturbed_by.id": "alice",
				}))
			}
			if priorAsk != nil {
				result = append(result, createProofEventFields("ask.edited", state.Owner, map[string]any{
					"id": priorAsk.ID, "question": "Which way does the block go now?", "options": priorAsk.Options,
					"multiple": priorAsk.Multiple, "urgency": priorAsk.Urgency, "previous": priorAsk.Previous(),
					"block_artifact.id": id, "block_id": "tour-way", "scope_artifact_id": id,
				}))
			}
			if legacyAsk {
				var askID string
				var count int
				var indexed bool
				if err := tour.Database.Pool.QueryRow(t.Context(), `
					select a.id::text, count(*) over (),
					 exists (select 1 from document_blocks b
					   where b.artifact_id = a.block_artifact_id and b.block_id = a.block_id and b.type = 'ask')
					from asks a where a.block_artifact_id::text = $1 and a.block_id = $2
					  and a.question = $3 and a.urgency = 'high' and not a.multiple
					  and coalesce('issue:' || a.issue_key, 'artifact:' || a.artifact_id::text) = $4`,
					id, block, question, state.Owner).Scan(&askID, &count, &indexed); err != nil {
					t.Fatal(err)
				}
				if count != 1 || !indexed {
					t.Fatalf("legacy edit created %d matching asks with indexed block=%v, want exactly one indexed ask", count, indexed)
				}
				var newAsks []createProofRow
				for _, row := range created {
					if row.Table == "asks" {
						newAsks = append(newAsks, row)
					}
				}
				if len(newAsks) != 1 || createProofText(newAsks[0].Body["id"]) != askID {
					t.Fatalf("legacy edit did not create exactly the independently stored ask %s: %v", askID, newAsks)
				}
				opened := createProofEventFields("ask.opened", state.Owner, map[string]any{
					"id": askID, "block_artifact.id": id, "block_id": block, "question": question,
					"urgency": "high", "multiple": false, "scope_artifact_id": id,
				})
				check := opened.Payload
				opened.Payload = func(raw json.RawMessage) []string {
					problems := check(raw)
					var ask model.AskEventPayload
					if err := json.Unmarshal(raw, &ask); err != nil {
						problems = append(problems, "decode the typed ask payload: "+err.Error())
					}
					return problems
				}
				result = append(result, opened)
			}
			return result
		}
	}
}

func createProofAskEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		body := createProofObject(t, request.Body)
		if strings.Contains(fixture.Route, "/asks/{id}") {
			ask, ownerKey, scope := createProofAskState(t, tour, request.Path["id"])
			var document createProofDocumentState
			if strings.HasPrefix(fixture.Route, "PATCH ") {
				if ask.BlockArtifactID == nil {
					t.Fatal("block-backed reword has no captured document")
				}
				document = createProofCaptureDocument(t, tour, *ask.BlockArtifactID, ask.ID, "")
			}
			var covered []model.AskApprovalDocument
			if strings.HasSuffix(fixture.Route, "/answer") || strings.HasSuffix(fixture.Route, "/state") {
				if ask.Kind != "approval" || ask.Approval == nil || len(ask.Approval.Documents) == 0 {
					t.Fatal("approval answer has no captured covered documents")
				}
				covered = slices.Clone(ask.Approval.Documents)
			}
			return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
				t.Helper()
				answer := createProofAnswer(t, first)
				if len(covered) > 0 {
					if createProofAnswerID(t, answer, "id") != ask.ID {
						t.Error("approval ACK identifies another ask")
					}
					result := []createProofExpectedEvent{createProofEventFields("ask.answered", ownerKey, map[string]any{
						"id": ask.ID, "kind": "approval", "state": "answered", "answer.selected": body["selected"], "answer.text": body["text"], "scope_artifact_id": scope,
					})}
					kind := "artifact.approved"
					if strings.Contains(fixture.Variant, "changes-requested") {
						kind = "artifact.changes_requested"
					}
					for _, target := range covered {
						result = append(result, createProofEventFields(kind, ownerKey, map[string]any{
							"artifact_id": target.ArtifactID, "version": target.Version, "kind": "person", "ask_id": ask.ID,
							"carries_version": nil, "reason": body["text"], "name": target.Name,
						}))
					}
					return result
				}
				previous := ask.Previous()
				if strings.HasPrefix(fixture.Route, "PATCH ") {
					fields := map[string]any{"id": ask.ID, "question": body["question"], "previous": previous, "scope_artifact_id": scope,
						"options": ask.Options, "multiple": ask.Multiple, "urgency": ask.Urgency, "block_artifact.id": document.Artifact.ID, "block_id": ask.BlockID}
					return []createProofExpectedEvent{
						createProofEventFields("ask.edited", ownerKey, fields),
						createProofVersionEvent(document, false, nil),
					}
				}
				instructions, _ := body["instructions"].(string)
				original := asks.WordingOf(ask)
				result := []createProofExpectedEvent{createProofEventFields("ask.rewriting", ownerKey, map[string]any{
					"id": ask.ID, "scope_artifact_id": scope, "rewrite.state": model.RewriteRewriting,
					"rewrite.by": model.RewriteByPerson, "rewrite.original": original,
				})}
				if instructions != "" {
					start := result[0].Payload
					instructionCheck := createProofEventFields("ask.rewriting", ownerKey, map[string]any{"rewrite.instructions": instructions}).Payload
					result[0].Payload = func(raw json.RawMessage) []string { return append(start(raw), instructionCheck(raw)...) }
					result = append(result, createProofEventFields("ask.rewrite_failed", ownerKey, map[string]any{
						"id": ask.ID, "scope_artifact_id": scope, "rewrite.state": model.RewriteFailed,
						"rewrite.original": original, "rewrite.instructions": instructions, "rewrite.reason": "the model gave no rewrite: malformed",
					}))
				} else {
					result = append(result, createProofEventFields("ask.edited", ownerKey, map[string]any{
						"id": ask.ID, "question": "Which way does the tour go?", "options": []any{}, "multiple": false,
						"previous": previous, "scope_artifact_id": scope, "quiet": true,
						"rewrite.by": model.RewriteByPerson, "rewrite.reason": "", "rewrite.asked_by.id": "alice",
					}))
				}
				return result
			}
		}
		id, scope, owner := request.Path["id"], "", "issue:"+request.Path["key"]
		var target createProofDocumentState
		if id != "" {
			target = createProofCaptureDocument(t, tour, id, "", "")
			owner, scope = target.Owner, id
		} else if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, request.Path["key"]).Scan(&scope); err != nil {
			t.Fatal(err)
		}
		if anchor, anchored := body["anchor"].(map[string]any); anchored && anchor["artifact"] != "spec" {
			scope = createProofText(anchor["artifact"])
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			path := "id"
			fields := map[string]any{"question": body["question"], "kind": "question", "state": "open", "multiple": false, "scope_artifact_id": scope, "options": []any{}}
			if strings.HasSuffix(fixture.Route, "/approval-requests") {
				path = "ask.id"
				documents := []model.AskApprovalDocument{{ArtifactID: id, Name: target.Artifact.Name, Version: target.Version, RequestedVersion: target.Version}}
				fields["question"] = asks.ApprovalQuestion(documents, createProofText(body["summary"]))
				fields["kind"], fields["options"] = "approval", asking.ApprovalOptions
				fields["approval.documents"] = documents
			} else if options, present := body["options"]; present {
				fields["options"] = options
			}
			fields["id"] = createProofAnswerID(t, answer, path)
			if request.Path["key"] != "" {
				fields["issue_key"], fields["artifact_id"] = request.Path["key"], nil
			} else if target.Artifact.IssueKey != nil {
				fields["issue_key"], fields["artifact_id"] = *target.Artifact.IssueKey, nil
			} else {
				fields["issue_key"], fields["artifact_id"] = nil, id
			}
			return []createProofExpectedEvent{createProofEventFields("ask.opened", owner, fields)}
		}
	}
}

func createProofReviewEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		body := createProofObject(t, request.Body)
		id, parent := request.Path["id"], ""
		if strings.HasSuffix(fixture.Route, "/parent-approvals") {
			if err := tour.Database.Pool.QueryRow(t.Context(), `select a.id::text, i.parent_key from issues i join artifacts a on a.issue_key = i.key and a.is_primary where i.key = $1`, request.Path["key"]).Scan(&id, &parent); err != nil {
				t.Fatal(err)
			}
		}
		var openAsk *string
		if fixture.Variant == "the answer of an open request" {
			var askID string
			if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from asks where state = 'open' and kind = 'approval' and approval::text like '%' || $1 || '%'`, id).Scan(&askID); err != nil {
				t.Fatal(err)
			}
			openAsk = &askID
		}
		target := createProofCaptureDocument(t, tour, id, core.DerefForTest(openAsk), "")
		version, kind, eventType := target.Version, "person", "artifact.approved"
		if strings.HasSuffix(fixture.Route, "/plan-reviews") {
			kind = "plan_review"
			version = int(body["version"].(float64))
		}
		if parent != "" {
			kind, version = "parent_owner", int(body["spec_version"].(float64))
		}
		if request.Path["number"] != "" {
			number, err := strconv.Atoi(request.Path["number"])
			if err != nil || number != target.Version {
				t.Fatalf("exact review version differs from captured latest: %s vs %d", request.Path["number"], target.Version)
			}
			version = number
		}
		if body["state"] == "changes_requested" {
			eventType = "artifact.changes_requested"
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			if parent != "" {
				value, present := createProofJSONPath(answer, "reviews.0")
				if !present {
					t.Fatalf("parent approval ACK has no review: %+v", answer)
				}
				answer = value.(map[string]any)
			}
			if answer["artifact_id"] != id || answer["version"] != float64(version) {
				t.Errorf("review ACK identifies another document/version: %+v", answer)
			}
			fields := map[string]any{"artifact_id": id, "name": target.Artifact.Name, "version": version, "kind": kind, "ask_id": openAsk, "carries_version": nil, "actor": answer["actor"], "reason": body["reason"]}
			if parent != "" {
				fields["parent_issue_key"] = parent
				fields["reason"] = "Approved by the architect of dispatch://" + parent + "."
			}
			review := createProofEventFields(eventType, target.Owner, fields)
			if openAsk == nil {
				return []createProofExpectedEvent{review}
			}
			return []createProofExpectedEvent{createProofEventFields("ask.answered", target.Owner, map[string]any{
				"id": *openAsk, "kind": "approval", "state": "answered", "answer.selected": []string{"Approve"}, "scope_artifact_id": id,
			}), review}
		}
	}
}

func createProofNewCommentEvent(t *testing.T, created []createProofRow, issue, body string, author model.Actor) createProofExpectedEvent {
	t.Helper()
	var matches []createProofRow
	for _, row := range created {
		if row.Table != "comments" || row.Body["issue_key"] != issue || row.Body["body"] != body {
			continue
		}
		stored := createProofObject(t, row.Body["author"])
		if stored["kind"] == author.Kind && stored["id"] == author.ID {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("expected one new comment on %s with author %s:%s and body %q, found %d", issue, author.Kind, author.ID, body, len(matches))
	}
	return createProofEventFields("comment.created", "issue:"+issue, map[string]any{
		"id": matches[0].Body["id"], "issue_key": issue, "body": body, "author.kind": author.Kind, "author.id": author.ID,
	})
}

// createProofNodeEvents expects the one node.changed of a write that names one requirement or check. A
// person's own node is settled from the start, so its creation is an accepted node.
func createProofNodeEvents(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
	t.Helper()
	operations, _ := createProofObject(t, request.Body)["ops"].([]any)
	if len(operations) != 1 {
		t.Fatalf("the case writes %d operations, want one", len(operations))
	}
	operation := createProofObject(t, operations[0])
	return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
		t.Helper()
		want := map[string]any{
			"by_person": true, "nodes.0.address": createProofAnswerID(t, createProofAnswer(t, first), "nodes.0.address"),
			"nodes.0.author.kind": "user", "nodes.0.author.id": "alice",
			"nodes.0.state_before": nil, "nodes.0.state_after": "settled", "nodes.0.act": model.NodeActAccepted,
		}
		if operation["op"] == "set" {
			want["nodes.0.state_before"], want["nodes.0.act"] = "settled", model.NodeActEdited
		}
		for _, field := range []string{"kind", "text", "under", "fields"} {
			if named, present := operation[field]; present {
				want["nodes.0."+field] = named
			}
		}
		if serves, present := operation["serves"].([]any); present {
			slices.SortFunc(serves, func(a, b any) int { return strings.Compare(createProofText(a), createProofText(b)) })
			want["nodes.0.serves"] = serves
		}
		return []createProofExpectedEvent{createProofEventFields(model.NodeChangedEventType, "issue:"+request.Path["key"], want)}
	}
}

func createProofIssueEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		body := createProofObject(t, request.Body)
		outage := strings.HasSuffix(fixture.Route, "/legion-outages")
		project, _ := body["project"].(string)
		title, _ := body["title"].(string)
		if outage {
			project = request.Path["key"]
			title = fmt.Sprintf("Legion outage %s", createProofText(body["item"]))
		}
		var next int
		var assignee string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select next_number, default_assignee from projects where key = $1`, project).Scan(&next, &assignee); err != nil {
			t.Fatal(err)
		}
		if !outage {
			assignee = "alice"
		}
		key := fmt.Sprintf("%s-%d", project, next)
		opening := true
		if outage {
			var existing *string
			if err := tour.Database.Pool.QueryRow(t.Context(), `select (select dispatch_issue from core_outage_items where project = $1 and item::text = $2 and not ended)`, project, createProofText(body["item"])).Scan(&existing); err != nil {
				t.Fatal(err)
			}
			opening = existing == nil
			if existing != nil {
				key = *existing
			}
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			ackPath := "key"
			if outage {
				ackPath = "issue"
			}
			if createProofAnswerID(t, answer, ackPath) != key {
				t.Errorf("issue ACK names another issue, want %s: %+v", key, answer)
			}
			var result []createProofExpectedEvent
			if opening {
				fields := map[string]any{"key": key, "project": project, "title": title, "status": "triage", "parent": nil, "assignee": assignee, "last_seq": 1}
				var primary []string
				if err := tour.Database.Pool.QueryRow(t.Context(), `select array(select id::text from artifacts where issue_key = $1 and is_primary)`, key).Scan(&primary); err != nil {
					t.Fatal(err)
				}
				if len(primary) != 1 || !outage && createProofAnswerID(t, answer, "primary_artifact_id") != primary[0] {
					t.Fatalf("issue %s stores the primary documents %v, want the one its answer names: %+v", key, primary, answer)
				}
				fields["primary_artifact_id"] = primary[0]
				if external, ok := body["external"].(string); ok && external != "" {
					repo, number, found := strings.Cut(external, "#")
					if !found {
						t.Fatalf("external fixture has no repository/number: %q", external)
					}
					fields["external_links"] = []map[string]any{{"url": "https://github.com/" + repo + "/issues/" + number, "kind": "github_issue"}}
				}
				result = append(result, createProofEventFields("issue.created", "issue:"+key, fields))
			}
			if outage {
				words := fmt.Sprintf("Obligation %s of %s, episode %s, is in the outage.\n\nLast start error: %s", body["kind"], body["subject"], createProofText(body["episode"]), body["last_error"])
				result = append(result, createProofNewCommentEvent(t, created, key, words, model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + project}))
			}
			return result
		}
	}
}

func createProofStatusEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		served := createProofEventServer(t, tour)
		named, err := api.ServerLoadIssueForTest(served, t.Context(), tour.Database.Pool, request.Path["key"])
		if err != nil {
			t.Fatal(err)
		}
		parent, child := named, model.Issue{}
		if fixture.Variant == "reopen-closed-parent-comment" {
			child = named
			if child.Parent == nil {
				t.Fatal("reopen fixture has no captured parent")
			}
			parent, err = api.ServerLoadIssueForTest(served, t.Context(), tour.Database.Pool, *child.Parent)
		} else {
			var key string
			err = tour.Database.Pool.QueryRow(t.Context(), `select key from issues where parent_key = $1`, parent.Key).Scan(&key)
			if err == nil {
				child, err = api.ServerLoadIssueForTest(served, t.Context(), tour.Database.Pool, key)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		var related int
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select (select count(*) from issues where parent_key = $2)
			 + (select count(*) from asks where issue_key = any($1))`, []string{parent.Key, child.Key}, child.Key).Scan(&related); err != nil {
			t.Fatal(err)
		}
		if related != 0 || parent.Parent != nil || parent.Claim != nil || child.Claim != nil {
			t.Fatalf("status fixture has unmodeled descendants, asks, claims or ancestors: %d parent=%v", related, parent.Parent)
		}
		body := createProofObject(t, request.Body)
		state := func(issue model.Issue, status string, parentKey *string, seq int, changed []string) createProofExpectedEvent {
			kind := "issue.updated"
			fields := map[string]any{"key": issue.Key, "project": issue.Project, "title": issue.Title, "status": status, "parent": parentKey, "last_seq": seq, "changed": changed}
			if status == "done" {
				kind = "issue.closed"
				fields["closed_by_person"] = true
			} else {
				fields["closed_at"] = nil
			}
			if issue.Key == request.Path["key"] && body["write_id"] != nil {
				fields["write_id"] = body["write_id"]
			}
			expected := createProofEventFields(kind, "issue:"+issue.Key, fields)
			if status == "done" {
				check := expected.Payload
				expected.Payload = func(raw json.RawMessage) []string {
					problems := check(raw)
					var payload model.IssueEventPayload
					if err := json.Unmarshal(raw, &payload); err != nil || payload.ClosedAt == nil {
						problems = append(problems, "closed issue has no close timestamp")
					}
					return problems
				}
			}
			return expected
		}
		revision := createProofRankRevision(t, tour, named.Project)
		order := func(keys ...string) createProofExpectedEvent {
			return createProofRankOrderEvent(named.Project, revision, keys)
		}
		childStatus := func(from, to string) createProofExpectedEvent {
			return createProofEventFields("child.status", "issue:"+parent.Key, map[string]any{"child_key": child.Key, "from": from, "to": to})
		}
		build := func(t *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
			t.Helper()
			const rule = "Dispatch keeps a parent's status in line with its children's: a closed issue has no open issue below it."
			author := model.Actor{Kind: "system", ID: "parent-status-rule"}
			moveBody := func(from, to string) string {
				return "Dispatch moved this issue from `" + from + "` to `" + to + "` with " + parent.Key + ", because alice's status change of " + parent.Key + " passed `include_children`. " + rule
			}
			summary := func(from, to string) string {
				return "Dispatch changed the issues below, because alice's status change of " + parent.Key + " passed `include_children`. " + rule + "\n\n- " + child.Key + " moved from `" + from + "` to `" + to + "` (`include_children`)"
			}
			waiting := createProofWaitingIssues(t, tour, named.Project)
			switch fixture.Variant {
			case "reopen-closed-parent-comment":
				words := "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + child.Key + " below it. " + rule
				return []createProofExpectedEvent{
					state(child, "todo", &parent.Key, child.LastSeq+1, []string{"status", "closed_at"}),
					childStatus("done", "todo"),
					state(parent, "in_progress", nil, parent.LastSeq+2, []string{"status", "closed_at"}),
					createProofNewCommentEvent(t, created, parent.Key, words, author),
					order(waiting...),
				}
			case "cascade-into-work-comments-and-summary":
				return []createProofExpectedEvent{
					state(parent, "todo", nil, parent.LastSeq+1, []string{"status"}),
					order(parent.Key),
					state(child, "todo", &parent.Key, child.LastSeq+1, []string{"status"}),
					childStatus("backlog", "todo"),
					createProofNewCommentEvent(t, created, child.Key, moveBody("backlog", "todo"), author),
					order(waiting...),
					createProofNewCommentEvent(t, created, parent.Key, summary("backlog", "todo"), author),
				}
			case "cascade-close-comments-and-summary":
				return []createProofExpectedEvent{
					state(child, "done", &parent.Key, child.LastSeq+1, []string{"status", "closed_at"}),
					childStatus("todo", "done"),
					createProofNewCommentEvent(t, created, child.Key, moveBody("todo", "done"), author),
					order(parent.Key),
					state(parent, "done", nil, parent.LastSeq+2, []string{"status", "closed_at"}),
					order(),
					createProofNewCommentEvent(t, created, parent.Key, summary("todo", "done"), author),
				}
			case "unlink-child-comment-and-summary":
				words := "Dispatch removed this issue from " + parent.Key + ", because alice's status change of " + parent.Key + " passed `unlink_children`. " + rule
				unlinkSummary := "Dispatch changed the issues below, because alice's status change of " + parent.Key + " passed `unlink_children`. " + rule + "\n\n- " + child.Key + " removed from " + parent.Key + " (`unlink_children`)"
				return []createProofExpectedEvent{
					state(child, "todo", nil, child.LastSeq+1, []string{"parent"}),
					createProofEventFields("child.removed", "issue:"+parent.Key, map[string]any{"child_key": child.Key}),
					createProofNewCommentEvent(t, created, child.Key, words, author),
					state(parent, "done", nil, parent.LastSeq+2, []string{"status", "closed_at"}),
					order(child.Key),
					createProofNewCommentEvent(t, created, parent.Key, unlinkSummary, author),
				}
			default:
				t.Fatalf("no status event list for %s", fixture.Variant)
				return nil
			}
		}
		if fixture.Route != createProofStateRoute {
			return build
		}
		// This route writes every issue in one transaction and gives the project's new order once, after them.
		return func(t *testing.T, answer *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
			t.Helper()
			expected := slices.DeleteFunc(build(t, answer, created), func(event createProofExpectedEvent) bool { return event.Type == "project.updated" })
			return append(expected, order(createProofWaitingIssues(t, tour, named.Project)...))
		}
	}
}

func createProofWaitingIssues(t *testing.T, tour *testserver.RouteTour, project string) []string {
	t.Helper()
	var keys []string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(key order by rank collate "C", created_at, key collate "C"), '{}') from issues
		where project_key = $1 and status not in ('done', 'triage', 'icebox', 'backlog')`, project).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

func createProofRankRevision(t *testing.T, tour *testserver.RouteTour, project string) int64 {
	t.Helper()
	var revision int64
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce((select revision from delivery_rank_project_revisions where project_key = $1), 0)`, project).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

func createProofRankOrderEvent(project string, before int64, keys []string) createProofExpectedEvent {
	if keys == nil {
		keys = []string{}
	}
	expected := createProofEventFields("project.updated", "project:"+project, map[string]any{
		"key": project, "changed": []string{model.ProjectRankOrderField}, "rank_order.keys": keys,
	})
	check := expected.Payload
	expected.Payload = func(raw json.RawMessage) []string {
		problems := check(raw)
		var payload struct {
			RankRevision int64                  `json:"rank_revision"`
			RankOrder    model.ProjectRankOrder `json:"rank_order"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return append(problems, err.Error())
		}
		if payload.RankOrder.Revision <= before || payload.RankRevision != payload.RankOrder.Revision {
			problems = append(problems, fmt.Sprintf("rank order revision %d and rank_revision %d, want one revision after %d", payload.RankOrder.Revision, payload.RankRevision, before))
		}
		return problems
	}
	return expected
}

func createProofReceipt(kind, owner, id, target, delivery, session string, attempt int) createProofExpectedEvent {
	field := "message_id"
	if kind == "comment.delivery" {
		field = "comment_id"
	}
	fields := map[string]any{field: id, "target": target, "attempt": attempt, "delivery": delivery, "session_id": session, "state": "sent"}
	if kind == "message.delivery" {
		fields["title"] = "tour recipient"
	} else {
		fields["reply_id"] = nil
	}
	expected := createProofEventFields(kind, owner, fields)
	check := expected.Payload
	expected.Payload = func(raw json.RawMessage) []string {
		problems := check(raw)
		var receipt struct {
			Duplicate bool   `json:"duplicate"`
			Error     string `json:"error"`
		}
		if err := json.Unmarshal(raw, &receipt); err != nil || receipt.Duplicate || receipt.Error != "" {
			problems = append(problems, "successful fixture receipt has an error or duplicate flag")
		}
		return problems
	}
	return expected
}

func createProofCommentEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		body := createProofObject(t, request.Body)
		id := request.Path["id"]
		if !strings.Contains(fixture.Route, "/comments/{id}") && !strings.HasSuffix(fixture.Route, "/reversal") {
			id = ""
		}
		served := createProofEventServer(t, tour)
		if strings.HasSuffix(fixture.Route, "/reversal") {
			var effect goingplan.Effect
			if err := tour.Database.Pool.QueryRow(t.Context(), `select effect from going_plan_landings where run_id = $1::uuid`, id).Scan(&effect); err != nil {
				t.Fatal(err)
			}
			id = effect.Comment
		}
		var comment model.Comment
		var document createProofDocumentState
		owner := "issue:" + request.Path["key"]
		if id != "" {
			var err error
			comment, err = api.ServerLoadCommentForTest(served, t.Context(), tour.Database.Pool, id)
			if err != nil {
				t.Fatal(err)
			}
			owner = "artifact:" + core.DerefForTest(comment.ArtifactID)
			if comment.IssueKey != nil {
				owner = "issue:" + *comment.IssueKey
			}
			if comment.Anchor != nil && !strings.HasSuffix(fixture.Route, "/reversal") {
				document = createProofCaptureDocument(t, tour, comment.Anchor.ArtifactID, "", comment.ID)
			}
		} else if strings.Contains(fixture.Route, "/artifacts/") {
			owner = "artifact:" + request.Path["id"]
		}
		var attempt int
		if strings.HasSuffix(fixture.Route, "/deliveries") {
			var pending int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select coalesce(max(attempt), 0) + 1, count(*) filter (where state = 'pending') from comment_deliveries where comment_id::text = $1 and target = $2`, id, "session:"+apitest.TourRecipient).Scan(&attempt, &pending); err != nil {
				t.Fatal(err)
			}
			if attempt != 2 || pending != 0 {
				t.Fatalf("comment retry requires one terminal earlier attempt: next=%d pending=%d", attempt, pending)
			}
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			if strings.HasSuffix(fixture.Route, "/deliveries") {
				return []createProofExpectedEvent{createProofReceipt("comment.delivery", owner, id, "session:"+apitest.TourRecipient, "btw", apitest.TourRecipient, attempt)}
			}
			if strings.HasSuffix(fixture.Route, "/reversal") {
				return []createProofExpectedEvent{createProofEventFields("suggestion.rejected", owner, map[string]any{
					"id": id, "resolved": true, "anchor.artifact_id": comment.Anchor.ArtifactID, "anchor.mark_id": comment.Anchor.MarkID, "suggestion.accepted": false,
				})}
			}
			if strings.HasSuffix(fixture.Route, "/accept") || strings.HasSuffix(fixture.Route, "/state") {
				summary := apiconversations.AcceptedVersionNameForTest(comment.Body, comment.Anchor.Quote, comment.Suggestion.ReplaceWith)
				version := createProofVersionEvent(document, true, summary)
				return []createProofExpectedEvent{version, createProofEventFields("suggestion.accepted", owner, map[string]any{
					"id": id, "resolved": true, "anchor.artifact_id": comment.Anchor.ArtifactID, "anchor.mark_id": comment.Anchor.MarkID,
					"suggestion.accepted": true, "suggestion.replace_with": comment.Suggestion.ReplaceWith,
				})}
			}
			if strings.HasPrefix(fixture.Route, "DELETE ") {
				fields := map[string]any{"id": id, "body": "", "suggestion": nil, "deleted_by.kind": "user", "deleted_by.id": "alice"}
				deleted := createProofEventFields("comment.deleted", owner, fields)
				if comment.Anchor == nil {
					return []createProofExpectedEvent{deleted}
				}
				fields = map[string]any{"id": id, "anchor.artifact_id": comment.Anchor.ArtifactID, "anchor.mark_id": comment.Anchor.MarkID, "anchor.quote": "", "anchor.orphaned": true, "body": "", "deleted_by.id": "alice"}
				return []createProofExpectedEvent{createProofEventFields("comment.anchor_refreshed", owner, fields), deleted, createProofVersionEvent(document, false, nil)}
			}
			if strings.HasPrefix(fixture.Route, "PATCH ") || strings.HasSuffix(fixture.Route, "/body") {
				result := []createProofExpectedEvent{createProofEventFields("comment.edited", owner, map[string]any{"id": id, "body": body["body"]})}
				check := result[0].Payload
				result[0].Payload = func(raw json.RawMessage) []string {
					problems := check(raw)
					var edited model.CommentEventPayload
					if err := json.Unmarshal(raw, &edited); err != nil || edited.EditedAt == nil {
						problems = append(problems, "edited comment has no edit timestamp")
					}
					return problems
				}
				if fixture.Variant == "edit-adds-delivery-target" {
					result = append(result, createProofReceipt("comment.delivery", owner, id, "session:"+apitest.TourRecipient, "steer", apitest.TourRecipient, 1))
				}
				return result
			}
			newID := createProofAnswerID(t, answer, "id")
			fields := map[string]any{"id": newID, "body": body["body"]}
			kind := "comment.created"
			if id != "" {
				kind = "comment.answered"
				fields["issue_key"], fields["reply_to"], fields["answers"], fields["thread_root_id"] = core.DerefForTest(comment.IssueKey), id, id, id
				fields["author.kind"], fields["author.id"] = "session", apitest.TourRecipient
			} else {
				fields["author.kind"], fields["author.id"] = "user", "alice"
				fields["issue_key"], fields["artifact_id"] = nil, request.Path["id"]
				if request.Path["key"] != "" {
					fields["issue_key"], fields["artifact_id"] = request.Path["key"], nil
				}
			}
			return []createProofExpectedEvent{createProofEventFields(kind, owner, fields)}
		}
	}
}

func createProofMessageEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		body := createProofObject(t, request.Body)
		id, target := request.Path["id"], "session:"+apitest.TourRecipient
		owner, issue := "agent:"+apitest.TourRecipient, any(nil)
		if request.Path["key"] != "" {
			owner, issue = "issue:"+request.Path["key"], request.Path["key"]
		}
		if request.Path["session_id"] != "" {
			target, owner = "session:"+request.Path["session_id"], "agent:"+request.Path["session_id"]
		}
		var message model.Message
		var attempt int
		parent, preview := id, ""
		if id != "" {
			var err error
			message, err = api.ServerLoadMessageForTest(createProofEventServer(t, tour), t.Context(), tour.Database.Pool, "", id)
			if err != nil {
				t.Fatal(err)
			}
			target = core.DerefForTest(message.Target)
			if message.IssueKey != nil {
				owner, issue = "issue:"+*message.IssueKey, *message.IssueKey
			} else {
				owner = "agent:" + strings.TrimPrefix(target, "session:")
			}
			preview = message.Body
			if fixture.Variant == "a follow-up" {
				if err := tour.Database.Pool.QueryRow(t.Context(), `select d.reply_id::text, m.body from message_deliveries d join messages m on m.id = d.reply_id where d.message_id::text = $1 and d.attempt = 1`, id).Scan(&parent, &preview); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasSuffix(fixture.Route, "/deliveries") {
				var pending int
				if err := tour.Database.Pool.QueryRow(t.Context(), `select coalesce(max(attempt), 0) + 1, count(*) filter (where state = 'pending') from message_deliveries where message_id::text = $1`, id).Scan(&attempt, &pending); err != nil {
					t.Fatal(err)
				}
				if attempt != 2 || pending != 0 {
					t.Fatalf("message retry requires one terminal earlier attempt: next=%d pending=%d", attempt, pending)
				}
			}
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			if strings.HasSuffix(fixture.Route, "/deliveries") {
				return []createProofExpectedEvent{createProofReceipt("message.delivery", owner, id, target, "btw", apitest.TourRecipient, attempt)}
			}
			if strings.HasPrefix(fixture.Route, "PATCH ") || strings.HasPrefix(fixture.Route, "DELETE ") {
				kind, words := "message.edited", body["body"]
				fields := map[string]any{"id": id, "issue_key": issue, "target": target}
				if strings.HasPrefix(fixture.Route, "DELETE ") {
					kind, words = "message.deleted", ""
					fields["deleted_by.kind"], fields["deleted_by.id"] = "user", "alice"
				}
				fields["body"] = words
				event := createProofEventFields(kind, owner, fields)
				check := event.Payload
				event.Payload = func(raw json.RawMessage) []string {
					problems := check(raw)
					var payload model.MessageEventPayload
					if err := json.Unmarshal(raw, &payload); err != nil || kind == "message.edited" && payload.EditedAt == nil || kind == "message.deleted" && payload.DeletedAt == nil {
						problems = append(problems, "corrected message has no correction timestamp")
					}
					return problems
				}
				return []createProofExpectedEvent{event}
			}
			if strings.HasSuffix(fixture.Route, "/broadcasts") {
				recipients := body["session_ids"].([]any)
				if len(recipients) != 1 || recipients[0] != apitest.TourRecipient {
					t.Fatalf("broadcast fixture does not have its one captured recipient: %v", recipients)
				}
				messageID := createProofAnswerID(t, answer, "recipients.0.message.id")
				broadcastID := createProofAnswerID(t, answer, "id")
				return []createProofExpectedEvent{
					createProofEventFields("message.created", owner, map[string]any{"id": messageID, "broadcast_id": broadcastID, "issue_key": nil, "target": target, "body": body["body"]}),
					createProofReceipt("message.delivery", owner, messageID, target, "btw", apitest.TourRecipient, 1),
				}
			}
			newID := createProofAnswerID(t, answer, "id")
			fields := map[string]any{"id": newID, "issue_key": issue, "target": target, "body": body["body"], "broadcast_id": nil}
			if id != "" {
				fields["in_reply_to"], fields["thread_target"], fields["reply_body"] = parent, target, preview
				fields["author.kind"], fields["author.id"] = "session", apitest.TourRecipient
				return []createProofExpectedEvent{createProofEventFields("message.answered", owner, fields)}
			}
			fields["in_reply_to"], fields["author.kind"], fields["author.id"] = nil, "user", "alice"
			return []createProofExpectedEvent{
				createProofEventFields("message.created", owner, fields),
				createProofReceipt("message.delivery", owner, newID, target, "btw", apitest.TourRecipient, 1),
			}
		}
	}
}

func createProofBeforeDeploy(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
	t.Helper()
	body := createProofObject(t, request.Body)
	tx, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	projects, err := events.RepositoryProjects(t.Context(), tx, createProofText(body["repo"]))
	rollback := tx.Rollback(t.Context())
	if err != nil || rollback != nil {
		t.Fatalf("capture deploy projects: read=%v rollback=%v", err, rollback)
	}
	if len(projects) != 0 {
		t.Fatalf("deploy fixture requires no associated projects before its request, found %v", projects)
	}
	return nil
}

func createProofRecordEvents(fixture createProofFixture) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		t.Helper()
		body := createProofObject(t, request.Body)
		route := strings.Replace(strings.Replace(fixture.Route, "/api/v1", "", 1), "/api/v2", "", 1)
		architectureSync := route == "POST /projects/{key}/architecture-source/sync" ||
			route == "POST /projects/{key}/architecture-sources/sync" ||
			route == "POST /projects/{key}/architecture-sources/{owner}/{repo}/sync" ||
			route == "POST /projects/{key}/architecture-syncs"
		key, id := request.Path["key"], request.Path["id"]
		owner := "issue:" + key
		phase, version := "plan", 0
		var check apiissues.ResolvedCheckForTest
		var retracted struct {
			Issue, CheckIssue, Block, Commit string
		}
		var document createProofDocumentState
		var sources []model.ArchitectureSource
		switch {
		case strings.Contains(fixture.Route, "/handoffs"):
			if request.Path["phase"] != "" {
				phase = request.Path["phase"]
			} else if named, ok := body["phase"].(string); ok {
				phase = named
			}
			if err := tour.Database.Pool.QueryRow(t.Context(), `select coalesce(max(version), 0) + 1 from handoffs where issue_key = $1 and phase = $2`, key, phase).Scan(&version); err != nil {
				t.Fatal(err)
			}
		case strings.Contains(fixture.Route, "/issues/{key}/results") || strings.Contains(fixture.Route, "/result-carries"):
			var err error
			issues := &apiissues.Server{Server: createProofEventServer(t, tour).Server}
			check, err = apiissues.ServerResolveCheckForTest(issues, t.Context(), tour.Database.Pool, key, core.ProjectTie{}, createProofText(body["check"]))
			if err != nil {
				t.Fatal(err)
			}
			owner = "issue:" + check.IssueKey
		case strings.Contains(fixture.Route, "/results/{id}"):
			if err := tour.Database.Pool.QueryRow(t.Context(), `select issue_key, check_issue_key, check_block_id, commit_sha from check_results where id::text = $1`, id).Scan(&retracted.Issue, &retracted.CheckIssue, &retracted.Block, &retracted.Commit); err != nil {
				t.Fatal(err)
			}
			owner = "issue:" + retracted.CheckIssue
		case strings.Contains(fixture.Route, "/premortem-convert"):
			if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and slug = $2`, key, request.Path["slug"]).Scan(&id); err != nil {
				t.Fatal(err)
			}
			document = createProofCaptureDocument(t, tour, id, "", "")
		case architectureSync:
			rows, err := tour.Database.Pool.Query(t.Context(), `select repo, branch, last_commit from architecture_sources where project_key = $1 order by repo`, key)
			if err != nil {
				t.Fatal(err)
			}
			sources, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.ArchitectureSource, error) {
				var source model.ArchitectureSource
				scanErr := row.Scan(&source.Repo, &source.Branch, &source.LastCommit)
				return source, scanErr
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(sources) != 1 || sources[0].Repo != "legion/arch" || sources[0].Branch != "main" || sources[0].LastCommit != nil {
				t.Fatalf("architecture import requires one unimported source: %+v", sources)
			}
		}
		return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
			t.Helper()
			answer := createProofAnswer(t, first)
			switch {
			case strings.Contains(fixture.Route, "/handoffs"):
				return []createProofExpectedEvent{createProofEventFields("handoff.recorded", owner, map[string]any{
					"handoff_id": createProofAnswerID(t, answer, "id"), "phase": phase, "version": version,
				})}
			case strings.Contains(fixture.Route, "/issues/{key}/results") || strings.Contains(fixture.Route, "/result-carries"):
				resultID := createProofAnswerID(t, answer, "result.id")
				return []createProofExpectedEvent{createProofEventFields("result.recorded", owner, map[string]any{
					"result_id": resultID, "issue": key, "check_issue": check.IssueKey, "check_artifact_id": check.ArtifactID,
					"check_block_id": check.BlockID, "check_version": check.Version, "when": check.Attributes.When,
					"verdict": "pass", "role": "", "commit_sha": body["commit"],
				})}
			case strings.Contains(fixture.Route, "/results/{id}"):
				return []createProofExpectedEvent{createProofEventFields("result.retracted", owner, map[string]any{
					"result_id": id, "issue": retracted.Issue, "check_issue": retracted.CheckIssue,
					"check_block_id": retracted.Block, "commit_sha": retracted.Commit, "reason": body["reason"],
				})}
			case strings.HasSuffix(fixture.Route, "/priorities"):
				expectedID := apiissues.PriorityIDFromTitleForTest(createProofText(body["title"]))
				if createProofAnswerID(t, answer, "id") != expectedID {
					t.Errorf("priority ACK names another priority, want %s", expectedID)
				}
				event := createProofEventFields("priority.updated", "priority:"+expectedID, map[string]any{"id": expectedID, "change": model.PriorityCreated})
				payloadCheck := event.Payload
				event.Payload = func(raw json.RawMessage) []string {
					problems := payloadCheck(raw)
					var payload map[string]any
					if err := json.Unmarshal(raw, &payload); err != nil || len(payload) != 2 {
						problems = append(problems, "priority create payload must contain exactly id and change")
					}
					return problems
				}
				return []createProofExpectedEvent{event}
			case strings.HasSuffix(fixture.Route, "/projects"):
				projectKey := createProofText(body["key"])
				if createProofAnswerID(t, answer, "key") != projectKey {
					t.Error("project ACK names another project")
				}
				return []createProofExpectedEvent{createProofEventFields("project.created", "project:"+projectKey, map[string]any{
					"key": projectKey, "name": body["name"], "visibility": "public", "created_at": answer["created_at"],
				})}
			case strings.Contains(fixture.Route, "/steps/") || strings.Contains(fixture.Route, "/plans/"):
				kind := model.StepRecordedEventType
				if strings.Contains(fixture.Route, "/plans/") {
					kind = model.PlanRecordedEventType
				}
				if answer["id"] != id || answer["issue"] != key {
					t.Errorf("workflow ACK names another run or issue: %+v", answer)
				}
				fields := map[string]any{"id": id, "issue": key, "generation": body["generation"]}
				for field, value := range body {
					if field != "actor" && field != "tasks" {
						fields[field] = value
					}
				}
				if strings.Contains(fixture.Route, "/plans/") {
					fields["tasks.0.id"] = "default"
					fields["tasks.0.steps"] = []string{"planner", "implementer", "tester", "reviewer"}
				}
				return []createProofExpectedEvent{createProofEventFields(kind, "record:"+key, fields)}
			case strings.Contains(fixture.Route, "/premortem-convert"):
				var report apidocuments.PremortemReport
				if err := json.Unmarshal(first.Body.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				if report.Document.ID != id || report.Document.Version != document.Version || report.Lens.Address == nil {
					t.Fatalf("conversion ACK differs from captured source: %+v", report)
				}
				return []createProofExpectedEvent{createProofEventFields(model.DocumentRetiredEventType, owner, map[string]any{
					"artifact_id": id, "ref_key": graphstore.ArtifactRefKey(key, "", "", request.Path["slug"]),
					"name": document.Artifact.Name, "reason": "converted into the pre-mortem lens " + *report.Lens.Address, "versions_through": document.Version,
				})}
			case strings.HasPrefix(fixture.Route, "PUT ") && (strings.Contains(fixture.Route, "/architecture-sources/") || strings.Contains(fixture.Route, "/spec-sources/")):
				updated := "settings.architecture_source.updated"
				if strings.Contains(fixture.Route, "/spec-sources/") {
					updated = "settings.spec_source.updated"
				}
				return []createProofExpectedEvent{createProofEventFields(updated, "project:"+key, map[string]any{
					"deleted": false, "source.project": key, "source.repo": request.Path["owner"] + "/" + request.Path["repo"], "source.branch": body["branch"],
					"source.enabled": true, "source.created_at": answer["created_at"], "source.created_by": answer["created_by"],
				})}
			case architectureSync:
				var result []createProofExpectedEvent
				for _, source := range sources {
					synced := answer
					items, _ := answer["items"].([]any)
					if items == nil {
						items, _ = answer["value"].([]any)
					}
					if items != nil {
						if len(items) != len(sources) {
							t.Fatalf("sync ACK names %d sources, captured %d", len(items), len(sources))
						}
						synced = items[0].(map[string]any)
					}
					if synced["repo"] != source.Repo || synced["last_commit"] != apitest.ShaOne {
						t.Errorf("sync ACK differs from captured repository and fixed commit: %+v", synced)
					}
					result = append(result, createProofEventFields("architecture.synced", "project:"+key, map[string]any{
						"repo": source.Repo, "branch": source.Branch, "commit": apitest.ShaOne, "components": 2,
					}))
				}
				return result
			default:
				t.Fatalf("no record event list for %s/%s", fixture.Route, fixture.Variant)
				return nil
			}
		}
	}
}
