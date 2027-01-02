//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestAResultCarriesItsRequestAttemptAndWhetherItRan(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RQA", "Requested attempts", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	record := func(verdict string, fields map[string]any) displaymodel.CheckResult {
		t.Helper()
		response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", verdict, apitest.HeadCommit, fields))
		if response.Code != http.StatusCreated {
			t.Fatalf("record a %s with %v: status=%d body=%s", verdict, fields, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, response).Result
	}
	notRan := record("fail", map[string]any{"request_id": "step/run-1", "ran": false})
	if notRan.RequestID != "step/run-1" || notRan.AttemptID != "step/run-1/"+issue.Key+"/k1/1" || notRan.Ran == nil || *notRan.Ran {
		t.Fatalf("the not-ran result = request %q, attempt %q, ran %v; want step/run-1, step/run-1/%s/k1/1, false",
			notRan.RequestID, notRan.AttemptID, notRan.Ran, issue.Key)
	}
	event := apitest.LastIssueEventPayload(t, database, issue.Key)
	if event["result_id"] != notRan.ID || event["request_id"] != "step/run-1" ||
		event["attempt_id"] != notRan.AttemptID || event["ran"] != false || event["verdict"] != "fail" {
		t.Fatalf("result.recorded of the not-ran result = %+v, want its request, attempt and ran false", event)
	}

	again := record("pass", map[string]any{"request_id": "step/run-1", "ran": true})
	if again.AttemptID != "step/run-1/"+issue.Key+"/k1/2" || again.Ran == nil || !*again.Ran {
		t.Fatalf("the second attempt of step/run-1 = attempt %q, ran %v; want step/run-1/%s/k1/2, true", again.AttemptID, again.Ran, issue.Key)
	}
	other := record("fail", map[string]any{"request_id": "delivery/outbox:42", "failed": 1})
	if other.AttemptID != "delivery/outbox:42/"+issue.Key+"/k1/1" || other.Ran != nil {
		t.Fatalf("the first attempt of delivery/outbox:42 = attempt %q, ran %v; want delivery/outbox:42/%s/k1/1, no ran", other.AttemptID, other.Ran, issue.Key)
	}

	older := record("fail", map[string]any{"failed": 1})
	if older.RequestID != "" || older.AttemptID != "" || older.Ran != nil {
		t.Fatalf("a result naming no request = request %q, attempt %q, ran %v; want none of them", older.RequestID, older.AttemptID, older.Ran)
	}
	event = apitest.LastIssueEventPayload(t, database, issue.Key)
	keys := make([]string, 0, len(event))
	for key := range event {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"check_artifact_id", "check_block_id", "check_issue", "check_version", "commit_sha", "issue", "result_id", "role", "verdict", "when"}; !slices.Equal(keys, want) {
		t.Fatalf("result.recorded of a result naming no request carries %v, want the keys of the release before, %v", keys, want)
	}

	results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results
	byID := map[string]displaymodel.CheckResult{}
	for _, result := range results {
		byID[result.ID] = result
	}
	for _, want := range []displaymodel.CheckResult{notRan, again, other, older} {
		read, ok := byID[want.ID]
		if !ok || read.RequestID != want.RequestID || read.AttemptID != want.AttemptID || (read.Ran == nil) != (want.Ran == nil) ||
			(read.Ran != nil && *read.Ran != *want.Ran) {
			t.Fatalf("the results read holds %+v for %s, want request %q, attempt %q, ran %v", read, want.ID, want.RequestID, want.AttemptID, want.Ran)
		}
	}
}

func TestAnAttemptsNumberCountsTheAttemptsRecordedOnTheSameIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	parent := apitest.CreateInteractionIssue(t, handler, "RQN", "Holds the checks", "A spec\n").Key
	child := apitest.CreatedIssue(t, "Runs the checks", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RQN", "title": "Runs the checks", "spec": "A spec\n", "parent": parent, "force": true}, "alice")).Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	body := apitest.ResultBody("dispatch://"+parent+"/artifact/verification-md#b-k1", "fail", apitest.HeadCommit, map[string]any{"request_id": "step/run-1", "failed": 1})
	attempt := func(number int) string { return fmt.Sprintf("step/run-1/%s/k1/%d", parent, number) }
	record := func(issue string, want int) displaymodel.CheckResult {
		t.Helper()
		response := testserver.RecordResult(t, handler, issue, body)
		if response.Code != http.StatusCreated {
			t.Fatalf("record an attempt on %s: status=%d body=%s", issue, response.Code, response.Body)
		}
		result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
		if result.AttemptID != attempt(want) || result.IssueKey != issue {
			t.Errorf("the attempt is %q on %s, want %q on %s", result.AttemptID, result.IssueKey, attempt(want), issue)
		}
		return result
	}
	renumber := func(result displaymodel.CheckResult, number int) {
		t.Helper()
		apitest.SeedExec(t, database, "give an attempt another number", `update check_results set attempt_id = $2 where id = $1::uuid`, result.ID, attempt(number))
	}

	onChild, onParent := record(child, 1), record(parent, 1)
	if onChild.ID == onParent.ID {
		t.Errorf("the attempts on two issues are one result, %s", onChild.ID)
	}
	renumber(onChild, 9)
	renumber(record(parent, 2), 3)
	record(parent, 4)
	record(child, 10)

	const writers = 6
	responses := make([]*httptest.ResponseRecorder, writers)
	var sent sync.WaitGroup
	for writer := range writers {
		sent.Go(func() { responses[writer] = testserver.RecordResult(t, handler, parent, maps.Clone(body)) })
	}
	sent.Wait()
	var got, want []string
	for writer, response := range responses {
		if response.Code != http.StatusCreated {
			t.Fatalf("record an attempt beside others: status=%d body=%s", response.Code, response.Body)
		}
		got, want = append(got, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.AttemptID), append(want, attempt(5+writer))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("attempts recorded at one time are %v, want %v", got, want)
	}
}

func TestAResultRefusesAMalformedRequestAndANotRanPass(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RQR", "Refused attempts", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	for _, refused := range []struct {
		name    string
		verdict string
		fields  map[string]any
		code    string
	}{
		{"a request of no kind", "fail", map[string]any{"request_id": "job/1"}, "RESULT_INPUT"},
		{"a request with no id", "fail", map[string]any{"request_id": "step/"}, "RESULT_INPUT"},
		{"a request id holding a space", "fail", map[string]any{"request_id": "step/run 1"}, "RESULT_INPUT"},
		{"a request id of 129 characters", "fail", map[string]any{"request_id": "step/" + strings.Repeat("a", 129)}, "RESULT_INPUT"},
		{"a pass that did not run", "pass", map[string]any{"request_id": "step/run-1", "ran": false}, "RESULT_CONTRADICTS"},
		{"a ran that is no boolean", "fail", map[string]any{"ran": "no"}, ""},
	} {
		response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", refused.verdict, apitest.HeadCommit, refused.fields))
		code, message := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || (refused.code != "" && code != refused.code) {
			t.Fatalf("%s: status=%d code=%s message=%s, want 400 %s", refused.name, response.Code, code, message, refused.code)
		}
	}
	var stored int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("the refused results stored %d rows, want none", stored)
	}
	longest := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"request_id": "step/" + strings.Repeat("a", 128)}))
	if longest.Code != http.StatusCreated {
		t.Fatalf("a request id of 128 characters: status=%d body=%s", longest.Code, longest.Body.String())
	}
}
