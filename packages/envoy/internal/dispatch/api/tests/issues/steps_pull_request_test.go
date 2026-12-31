//go:build testhooks

package issues_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

var stepRouteVersions = []string{"/api/v1", "/api/v2"}

func pullRequestOfRecord(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatalf("decode the record %s: %v", raw, err)
	}
	return string(members["repo"]) + " " + string(members["pull_request"])
}

func putStepAt(t *testing.T, handler http.Handler, version, issue, id string, body map[string]any) string {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPut, version+"/issues/"+issue+"/steps/"+id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write step %s of %s at %s: status=%d body=%s, want 200", id, issue, version, response.Code, response.Body.String())
	}
	return pullRequestOfRecord(t, response.Body.Bytes())
}

func pullRequestsRead(t *testing.T, handler http.Handler, issue string) map[string]map[string]string {
	t.Helper()
	reads := map[string]map[string]string{}
	v1 := apitest.WantStatus(t, "the /api/v1 read", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice"), http.StatusOK)
	var tasks struct {
		Tasks []struct {
			Steps []json.RawMessage `json:"steps"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(v1.Body.Bytes(), &tasks); err != nil {
		t.Fatalf("decode the /api/v1 read %s: %v", v1.Body.String(), err)
	}
	var v1Runs []json.RawMessage
	for _, task := range tasks.Tasks {
		v1Runs = append(v1Runs, task.Steps...)
	}
	v2 := apitest.WantStatus(t, "the /api/v2 read", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps?limit=200", nil, "alice"), http.StatusOK)
	var listed struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(v2.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode the /api/v2 read %s: %v", v2.Body.String(), err)
	}
	for name, runs := range map[string][]json.RawMessage{
		"GET /api/v1/issues/{key}/steps": v1Runs,
		"GET /api/v2/issues/{key}/steps": listed.Items,
	} {
		reads[name] = map[string]string{}
		for _, run := range runs {
			var id struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(run, &id); err != nil {
				t.Fatalf("decode the id of %s: %v", run, err)
			}
			reads[name][id.ID] = pullRequestOfRecord(t, run)
		}
	}
	return reads
}

func TestTheStepRouteWritesItsPullRequestOnce(t *testing.T) {
	t.Parallel()
	daemon := apitest.DaemonSessionOf("LEG")
	pull12 := map[string]any{"repo": "acme/widgets", "pull_request": 12}
	for _, version := range stepRouteVersions {
		t.Run(version, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps on a pull request at "+version)
			first, second, none := uuid.NewString(), uuid.NewString(), uuid.NewString()

			if got := putStepAt(t, handler, version, issue, first, apitest.WithFields(apitest.ImplementerStart(daemon), pull12)); got != `"acme/widgets" 12` {
				t.Fatalf("the start answers repo and pull_request %s, want \"acme/widgets\" 12", got)
			}
			if got := putStepAt(t, handler, version, issue, first, apitest.ImplementerEnd(daemon, "passed", apitest.StepEnd)); got != `"acme/widgets" 12` {
				t.Fatalf("the end, which names none, answers %s, want \"acme/widgets\" 12 kept", got)
			}
			for _, other := range []map[string]any{
				{"repo": "acme/widgets", "pull_request": 13},
				{"repo": "other/widgets", "pull_request": 12},
			} {
				if got := putStepAt(t, handler, version, issue, first, apitest.WithFields(apitest.StepIdentity(daemon), other)); got != `"acme/widgets" 12` {
					t.Fatalf("a write of %v answers %s, want the first, \"acme/widgets\" 12", other, got)
				}
			}
			putStepAt(t, handler, version, issue, second, apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{
				"started_at": apitest.StepEnd, "repo": "acme/widgets", "pull_request": 13,
			}))
			if got := putStepAt(t, handler, version, issue, none, apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{"started_at": apitest.StepEnd.Add(time.Minute)})); got != "null null" {
				t.Fatalf("a run written without a pull request answers %s, want null null", got)
			}

			want := map[string]string{first: `"acme/widgets" 12`, second: `"acme/widgets" 13`, none: "null null"}
			for name, got := range pullRequestsRead(t, handler, issue) {
				if !maps.Equal(got, want) {
					t.Errorf("%s lists repo and pull_request %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestAStepWriteWithoutAPullRequestIsTakenAsBefore(t *testing.T) {
	t.Parallel()
	daemon := apitest.DaemonSessionOf("LEG")
	for _, version := range stepRouteVersions {
		t.Run(version, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps of an older daemon at "+version)
			id := uuid.NewString()
			if got := putStepAt(t, handler, version, issue, id, apitest.ImplementerStart(daemon)); got != "null null" {
				t.Fatalf("the start of an older daemon answers %s, want null null", got)
			}
			end := apitest.WithFields(apitest.ImplementerEnd(daemon, "passed", apitest.StepEnd), map[string]any{
				"session": "ses_implementer", "set_model": "anthropic/claude-opus-5", "profile": "rebuilt",
				"answers": []map[string]any{{"model": "anthropic/claude-opus-5", "calls": 3}},
			})
			if got := putStepAt(t, handler, version, issue, id, end); got != "null null" {
				t.Fatalf("the end of an older daemon answers %s, want null null", got)
			}
			if got := putStepAt(t, handler, version, issue, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"repo": "", "pull_request": nil})); got != "null null" {
				t.Fatalf("repo \"\" and pull_request null answer %s, want null null: neither states anything", got)
			}
			if record := apitest.StepOf(t, handler, issue, id); record.Result != "passed" || apitest.PtrText(record.Profile) != "rebuilt" {
				t.Fatalf("the run reads back as %s, want the older daemon's end with its result and profile", apitest.AsJSON(t, record))
			}
		})
	}
}

func TestAV2StepWriteThatAddsAPullRequestIsAChange(t *testing.T) {
	t.Parallel()
	daemon := apitest.DaemonSessionOf("LEG")
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run that learns its pull request")
	id := uuid.NewString()
	putStepAt(t, handler, "/api/v2", issue, id, apitest.ImplementerStart(daemon))
	body := apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{"repo": "acme/widgets", "pull_request": 12})
	for _, write := range []string{"the write that adds it", "the same write again"} {
		if got := putStepAt(t, handler, "/api/v2", issue, id, body); got != `"acme/widgets" 12` {
			t.Fatalf("%s answers %s, want \"acme/widgets\" 12", write, got)
		}
	}
	if got := pullRequestsRead(t, handler, issue)["GET /api/v2/issues/{key}/steps"][id]; got != `"acme/widgets" 12` {
		t.Fatalf("the read lists %s, want \"acme/widgets\" 12", got)
	}
}

func TestAStepWriteRefusesAPullRequestOutsideItsForm(t *testing.T) {
	t.Parallel()
	daemon := apitest.DaemonSessionOf("LEG")
	for _, version := range stepRouteVersions {
		t.Run(version, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run refused its pull request at "+version)
			id := uuid.NewString()
			putStepAt(t, handler, version, issue, id, apitest.ImplementerStart(daemon))
			for _, row := range []struct {
				name string
				body map[string]any
			}{
				{"a repo without its pull_request", map[string]any{"repo": "acme/widgets"}},
				{"a pull_request without its repo", map[string]any{"pull_request": 12}},
				{"a pull_request of 0", map[string]any{"repo": "acme/widgets", "pull_request": 0}},
				{"a pull_request below 0", map[string]any{"repo": "acme/widgets", "pull_request": -4}},
				{"a repo that names no owner", map[string]any{"repo": "widgets", "pull_request": 12}},
				{"a repo of three parts", map[string]any{"repo": "acme/widgets/extra", "pull_request": 12}},
			} {
				t.Run(row.name, func(t *testing.T) {
					response := apitest.SessionRequest(t, handler, http.MethodPut, version+"/issues/"+issue+"/steps/"+id, apitest.WithFields(apitest.StepIdentity(daemon), row.body))
					apitest.ExpectRefusal(t, row.name, response, apicode.StepInput.Status(), apicode.StepInput.Name())
				})
			}
			if got := pullRequestsRead(t, handler, issue)["GET /api/v1/issues/{key}/steps"][id]; got != "null null" {
				t.Fatalf("the refused writes left repo and pull_request %s, want null null", got)
			}
			if got := putStepAt(t, handler, version, issue, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"repo": "acme/widgets", "pull_request": 12})); got != `"acme/widgets" 12` {
				t.Fatalf("the write in its forms answers %s, want \"acme/widgets\" 12", got)
			}
		})
	}
}
