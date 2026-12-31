//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const negativeControlChecks = ":::check{#nc-default surface=\"cli\" run=\"go test ./...\"}\n" +
	"A pass states the negative control that would have caught its failure.\n" +
	":::\n\n" +
	":::check{#nc-before when=\"before_merge\" surface=\"cli\" run=\"go test ./...\"}\n" +
	"A pre-merge check that says when it runs.\n" +
	":::\n\n" +
	":::check{#nc-after when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#nc-trunk when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

const statedNegativeControl = "Removed the refusal from recordCheckResult and the test read 201."

type negativeControlInput struct {
	name  string
	sent  bool
	value string
}

var emptyNegativeControls = []negativeControlInput{
	{name: "no negative_control", sent: false},
	{name: "an empty negative_control", sent: true, value: ""},
	{name: "a negative_control of whitespace alone", sent: true, value: " \t\n "},
}

var negativeControlCheckBlocks = []struct{ id, what string }{
	{id: "nc-default", what: "check nc-default, which names no when"},
	{id: "nc-before", what: "before_merge check nc-before"},
	{id: "nc-after", what: "after_merge check nc-after"},
	{id: "nc-trunk", what: "default_branch check nc-trunk"},
}

func negativeControlBody(check, verdict string, control negativeControlInput, fields map[string]any) map[string]any {
	body := apitest.ResultBody(check, verdict, apitest.HeadCommit, fields)
	delete(body, "negative_control")
	if control.sent {
		body["negative_control"] = control.value
	}
	return body
}

func checkResultRowsOf(t *testing.T, database *store.Store, blockID string) int {
	t.Helper()
	return int(apitest.CountRows(t, database, `select count(*) from check_results where check_block_id = $1`, blockID))
}

func storedCheckResultRow(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(),
		`select r.xmin::text || ' ' || row_to_json(r)::text from check_results r where r.id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read the stored result %s: %v", id, err)
	}
	return row
}

func TestEachResultWriterRefusesAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "RESNC", "Negative controls", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", negativeControlChecks)

	var version int
	var digest string
	if err := database.Pool.QueryRow(ctx, `
		select d.changed_version, d.text_sha256 from document_blocks d
		where d.artifact_id = $1::uuid and d.block_id = 'nc-default' and d.type = 'check'
	`, verification.Artifact.ID).Scan(&version, &digest); err != nil {
		t.Fatalf("read the indexed check nc-default: %v", err)
	}
	var storedID string
	if err := database.Pool.QueryRow(ctx, `
		insert into check_results (
			issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor
		)
		values ($1, $1, $2::uuid, 'nc-default', $3, $4, 'tester', $5, 'pass', '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue.Key, verification.Artifact.ID, version, digest, apitest.MergeCommit).Scan(&storedID); err != nil {
		t.Fatalf("store a pass with no negative control as the release before this rule stored one: %v", err)
	}
	before := storedCheckResultRow(t, database, storedID)

	for _, route := range negativeControlRoutes(handler, issue.Key) {
		requireTheRouteRefusesAPassWithNoNegativeControl(t, database, issue.Key, route)
	}

	var stored *displaymodel.CheckResult
	results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "nc-default").Results
	for index := range results {
		if results[index].ID == storedID {
			stored = &results[index]
		}
	}
	if stored == nil {
		t.Fatalf("nc-default's results = %+v, want the pass stored before the rule among them", results)
	}
	if stored.Verdict != "pass" || stored.CommitSHA != apitest.MergeCommit || stored.Role != "tester" || stored.NegativeControl != "" {
		t.Fatalf("the pass stored before the rule reads back as %+v, want a pass at %s by tester with no negative control",
			*stored, apitest.MergeCommit)
	}
	if after := storedCheckResultRow(t, database, storedID); after != before {
		t.Fatalf("the stored pass changed: before %s, after %s", before, after)
	}
}

func TestAFailWithNoNegativeControlIsStillRecorded(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESNF", "Fails with no negative control", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", negativeControlChecks)

	for _, route := range negativeControlRoutes(handler, issue.Key) {
		eventsBefore := resultEventsOn(t, database, issue.Key)
		stored := 0
		for _, check := range negativeControlCheckBlocks {
			for _, control := range emptyNegativeControls {
				rowsBefore := checkResultRowsOf(t, database, check.id)
				route.requireAccepted(t, route.send(t, negativeControlBody(check.id, "fail", control, map[string]any{"failed": 1})),
					route.prefix+"a fail of "+check.what+" with "+control.name, "fail", control)
				want := rowsBefore
				if route.stores {
					want++
					stored++
				}
				if rows := checkResultRowsOf(t, database, check.id); rows != want {
					t.Fatalf("%sa fail of %s with %s took its rows from %d to %d, want %d",
						route.prefix, check.what, control.name, rowsBefore, rows, want)
				}
			}
		}
		if events := resultEventsOn(t, database, issue.Key); events != eventsBefore+stored {
			t.Fatalf("%s%s holds %d result.recorded events after the fails, want %d",
				route.prefix, issue.Key, events, eventsBefore+stored)
		}
	}
}

func TestAClosedIssueRefusesABeforeMergeResultFirst(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESNX", "Closed negative controls", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", negativeControlChecks)
	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, owner, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closed.Code, closed.Body.String())
	}

	stated := negativeControlInput{name: "a stated negative_control", sent: true, value: statedNegativeControl}
	controls := append(append([]negativeControlInput{}, emptyNegativeControls...), stated)
	for _, route := range negativeControlRoutes(handler, issue.Key) {
		if !route.stores {
			continue
		}
		eventsBefore := resultEventsOn(t, database, issue.Key)
		for _, check := range negativeControlCheckBlocks[:2] {
			for _, control := range controls {
				refused := route.send(t, negativeControlBody(check.id, "pass", control, nil))
				want := route.codeName(apicode.IssueClosed)
				if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != want {
					t.Errorf("%sa pass of %s with %s on a closed issue: status=%d body=%s, want 409 %s first",
						route.prefix, check.what, control.name, refused.Code, refused.Body.String(), want)
				}
			}
			if rows := checkResultRowsOf(t, database, check.id); rows != 0 {
				t.Errorf("%sthe refused passes of %s on a closed issue stored %d rows, want none", route.prefix, check.what, rows)
			}
		}
		if events := resultEventsOn(t, database, issue.Key); events != eventsBefore {
			t.Errorf("%s%s holds %d result.recorded events after refusals alone, want %d",
				route.prefix, issue.Key, events, eventsBefore)
		}

		for _, check := range negativeControlCheckBlocks[2:] {
			rowsBefore := checkResultRowsOf(t, database, check.id)
			for _, control := range emptyNegativeControls {
				route.requireRefused(t, route.send(t, negativeControlBody(check.id, "pass", control, nil)),
					route.prefix+"a pass of "+check.what+" with "+control.name+" on a closed issue", check.id)
			}
			if rows := checkResultRowsOf(t, database, check.id); rows != rowsBefore {
				t.Errorf("%sthe refused passes of %s on a closed issue took its rows from %d to %d, want none stored",
					route.prefix, check.what, rowsBefore, rows)
			}
			route.requireAccepted(t, route.send(t, negativeControlBody(check.id, "pass", stated, nil)),
				route.prefix+"a pass of "+check.what+" stating its negative control on a closed issue", "pass", stated)
		}
	}
}

type negativeControlRoute struct {
	prefix   string
	status   int
	stores   bool
	codeName func(apicode.Code) string
	send     func(t *testing.T, body map[string]any) *httptest.ResponseRecorder
}

func negativeControlRoutes(handler http.Handler, issueKey string) []negativeControlRoute {
	post := func(target string) func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, target, body, "alice")
		}
	}
	return []negativeControlRoute{
		{prefix: "POST /api/v1/issues/{key}/results: ", status: http.StatusCreated, stores: true, codeName: apicode.Code.V1Name,
			send: func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
				testserver.HoldRole(t, handler, issueKey, "implementer", "ses-implementer")
				body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
				return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/results", body)
			}},
		{prefix: "POST /api/v1/issues/{key}/results/dry-run: ", status: http.StatusOK, stores: false, codeName: apicode.Code.V1Name,
			send: post("/api/v1/issues/" + issueKey + "/results/dry-run")},
		{prefix: "POST /api/v2/issues/{key}/results: ", status: http.StatusCreated, stores: true, codeName: apicode.Code.Name,
			send: post("/api/v2/issues/" + issueKey + "/results")},
		{prefix: "POST /api/v2/issues/{key}/results/dry-run: ", status: http.StatusOK, stores: false, codeName: apicode.Code.Name,
			send: post("/api/v2/issues/" + issueKey + "/results/dry-run")},
	}
}

func (route negativeControlRoute) requireAccepted(t *testing.T, response *httptest.ResponseRecorder, what, verdict string, control negativeControlInput) {
	t.Helper()
	if response.Code != route.status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), route.status)
	}
	if route.stores {
		if result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result; result.Verdict != verdict ||
			result.NegativeControl != control.value {
			t.Fatalf("%s was recorded as verdict %q, negative_control %q; want %q and %q",
				what, result.Verdict, result.NegativeControl, verdict, control.value)
		}
		return
	}
	want := verdict + " at " + apitest.HeadCommit
	if line := apitest.DecodeBody[apitest.ResultDryRun](t, response).Line; !strings.Contains(line, want) {
		t.Fatalf("%s answered line %q, want it to name %s", what, line, want)
	}
}

func (route negativeControlRoute) requireRefused(t *testing.T, response *httptest.ResponseRecorder, what, check string) {
	t.Helper()
	want := route.codeName(apicode.NegativeControlRequired)
	code, message := testserver.RefusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != want {
		t.Errorf("%s: status=%d body=%s, want 400 %s", what, response.Code, response.Body.String(), want)
		return
	}
	if !strings.Contains(message, "negative_control") || !strings.Contains(message, check) {
		t.Errorf("the refusal of %s says %q, want it to name the field negative_control and the check %s", what, message, check)
	}
}

func requireTheRouteRefusesAPassWithNoNegativeControl(t *testing.T, database *store.Store, issueKey string, route negativeControlRoute) {
	t.Helper()
	eventsBefore := resultEventsOn(t, database, issueKey)
	for _, control := range emptyNegativeControls {
		unknown := route.send(t, negativeControlBody("nc-missing", "pass", control, nil))
		want := route.codeName(apicode.UnknownCheck)
		if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusBadRequest || code != want {
			t.Errorf("%sa pass of nc-missing, a check the issue does not hold, with %s: status=%d body=%s, want 400 %s first",
				route.prefix, control.name, unknown.Code, unknown.Body.String(), want)
		}
	}
	stored := 0
	for _, check := range negativeControlCheckBlocks {
		rowsBefore := checkResultRowsOf(t, database, check.id)
		for _, control := range emptyNegativeControls {
			route.requireRefused(t, route.send(t, negativeControlBody(check.id, "pass", control, nil)),
				route.prefix+"a pass of "+check.what+" with "+control.name, check.id)
		}
		if rows := checkResultRowsOf(t, database, check.id); rows != rowsBefore {
			t.Errorf("%sthe refused passes of %s took its rows from %d to %d, want none stored",
				route.prefix, check.what, rowsBefore, rows)
		}
		control := negativeControlInput{sent: true, value: statedNegativeControl}
		route.requireAccepted(t, route.send(t, negativeControlBody(check.id, "pass", control, nil)),
			route.prefix+"a pass of "+check.what+" stating its negative control", "pass", control)
		want := rowsBefore
		if route.stores {
			want++
			stored++
		}
		if rows := checkResultRowsOf(t, database, check.id); rows != want {
			t.Errorf("%sthe pass of %s stating its negative control took its rows from %d to %d, want %d",
				route.prefix, check.what, rowsBefore, rows, want)
		}
	}
	if events := resultEventsOn(t, database, issueKey); events != eventsBefore+stored {
		t.Errorf("%s%s holds %d result.recorded events after the passes, want %d",
			route.prefix, issueKey, events, eventsBefore+stored)
	}
}
