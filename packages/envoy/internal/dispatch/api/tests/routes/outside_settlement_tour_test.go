//go:build testhooks

package routes_test

import (
	"encoding/json"
	"mime"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestIndependentOutsideSettlementMountedJSON(t *testing.T) {
	const route = "POST /api/v2/issues/{key}/tasks/{task}/take-settlement"
	var mounted, refused int
	for _, step := range testserver.TourSteps() {
		if step.Route() != route { continue }
		mounted++
		tour := witnessedTour(t)
		tour, fixture := step.SetupMethod(t, tour)
		operation := tour.StepRoute(t, step)
		request := tour.Request(t, operation, fixture, "")
		if request.Method != http.MethodPost || !strings.HasSuffix(request.URL.EscapedPath(), "/take-settlement") ||
			!strings.HasPrefix(request.URL.EscapedPath(), "/api/v2/issues/") || request.URL.RawQuery != "" {
			t.Fatal("the tour did not use the mounted public route")
		}
		if media, _, err := mime.ParseMediaType(request.Header.Get("Content-Type")); err != nil || media != "application/json" {
			t.Fatal("the mounted caller did not send JSON")
		}
		if auth := request.Header.Get("Authorization"); !strings.HasPrefix(auth, "DPoP ") || request.Header.Get("DPoP") == "" {
			t.Fatal("the mounted caller did not carry signed authority")
		}
		raw, err := json.Marshal(fixture.Body)
		var submitted report.TaskTakeSettlementRequest
		if err != nil || json.Unmarshal(raw, &submitted) != nil || submitted.RequestID == "" {
			t.Fatal("the route fixture did not provide a real Take request")
		}
		response := tour.Serve(request)
		if response.Code != http.StatusOK { t.Fatalf("mounted signed request refused with HTTP %d", response.Code) }
		if media, _, err := mime.ParseMediaType(response.Header().Get("Content-Type")); err != nil || media != "application/json" {
			t.Fatal("the mounted route did not answer JSON")
		}
		var answer report.TaskTakeSettlement
		valid := func(got report.TaskTakeSettlement) bool {
			return got.RequestID == submitted.RequestID && got.Grant == nil && got.Refusal == "the task requires a different repository"
		}
		if json.Unmarshal(response.Body.Bytes(), &answer) != nil || !valid(answer) {
			t.Fatal("the route did not answer the original Take with a durable refusal")
		}
		broken := answer
		broken.Refusal = ""
		if valid(broken) { t.Fatal("the witness accepted a mounted answer with its refusal removed") }
		refused++
		project, _, ok := strings.Cut(submitted.TeamIssue, "-")
		sourceProject, _, sourceOK := strings.Cut(fixture.Path["key"], "-")
		if !ok || !sourceOK || project == sourceProject || submitted.CurrentArchitectSession == "" {
			t.Fatal("the route did not exercise executing-project sight")
		}
		var rows int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_take_requests
			where issue_key = $1 and request_id = $2::uuid and team_run = $3::uuid and team_project = $4
			and refusal->>'reason' = $5 and attempt is null`, fixture.Path["key"], submitted.RequestID,
			submitted.TeamRun, project, answer.Refusal).Scan(&rows); err != nil || rows != 1 {
			t.Fatal("the signed route did not leave one matching durable refusal")
		}
	}
	if mounted != 1 || refused != 1 { t.Fatalf("expected one mounted durable-refusal visit, got %d visits and %d refusals", mounted, refused) }
}
