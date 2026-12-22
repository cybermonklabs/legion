package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The pull request of a run, as the Legion daemon writes it onto the run's record with the run's
// own writes, PUT /issues/{key}/steps/{id} at /api/v1 and at /api/v2: repo, the repository as
// owner/name, and pull_request, its number. A reader such as the merge bot tells by them which of
// an issue's pull requests a run worked on. The rows read the wire, the members as JSON spells
// them, since that is what every reader outside Dispatch reads.

// stepRouteVersions are the prefixes of the step route's two paths.
var stepRouteVersions = []string{"/api/v1", "/api/v2"}

// pullRequestOfRecord is a step record's repo and pull_request as its JSON spells them, joined by
// a space: `"acme/widgets" 12`, `null null` for a record that holds none, and a member the record
// does not carry is empty.
func pullRequestOfRecord(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	members := stepMembers(t, raw)
	return string(members["repo"]) + " " + string(members["pull_request"])
}

func stepMembers(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatalf("decode the record %s: %v", raw, err)
	}
	return members
}

// putStepAt writes body as the step record id of issue at the step route's path under version,
// over the credential the deployment configured for its daemon, and answers the record's pull
// request as pullRequestOfRecord spells it; a write that does not answer 200 fails the test.
func putStepAt(t *testing.T, handler http.Handler, version, issue, id string, body map[string]any) string {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPut, version+"/issues/"+issue+"/steps/"+id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write step %s of %s at %s: status=%d body=%s, want 200", id, issue, version, response.Code, response.Body.String())
	}
	return pullRequestOfRecord(t, response.Body.Bytes())
}

// pullRequestsRead returns the records from GET /api/v1/issues/{key}/steps and GET
// /api/v2/issues/{key}/steps by the read's name and then by the run's id.
func pullRequestsRead(t *testing.T, handler http.Handler, issue string) map[string]map[string]json.RawMessage {
	t.Helper()
	reads := map[string]map[string]json.RawMessage{}
	v1 := wantStatus(t, "the /api/v1 read", dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice"), http.StatusOK)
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
	v2 := wantStatus(t, "the /api/v2 read", dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps?limit=200", nil, "alice"), http.StatusOK)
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
		reads[name] = map[string]json.RawMessage{}
		for _, run := range runs {
			var id struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(run, &id); err != nil {
				t.Fatalf("decode the id of %s: %v", run, err)
			}
			reads[name][id.ID] = run
		}
	}
	return reads
}

// A run's record takes its primary pull request once, at either path of the step route: the start
// names acme/widgets#12 and the end, which names no primary pull request, keeps it; a later write naming
// #13 or another repository answers the first. A second run of the same step names #13 and keeps
// its own, and a third, written without one, serves both members as null. Other pull requests accumulate separately.
func TestTheStepRouteWritesItsPullRequestOnce(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	pull12 := map[string]any{"repo": "acme/widgets", "pull_request": 12}
	otherPulls := []map[string]any{
		{"repo": "Acme/Docs", "pull_request": 2},
		{"repo": "acme/helpers", "pull_request": 2},
	}
	for _, version := range stepRouteVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps on a pull request at "+version)
			first, second, none := uuid.NewString(), uuid.NewString(), uuid.NewString()

			start := withFields(implementerStart(daemon), pull12)
			start["pull_requests"] = otherPulls
			if got := putStepAt(t, handler, version, issue, first, start); got != `"acme/widgets" 12` {
				t.Fatalf("the start answers repo and pull_request %s, want \"acme/widgets\" 12", got)
			}
			const initial = `[{"repo":"Acme/Docs","pull_request":2},{"repo":"acme/helpers","pull_request":2}]`
			for name, records := range pullRequestsRead(t, handler, issue) {
				if got := string(stepMembers(t, records[first])["pull_requests"]); got != initial {
					t.Errorf("%s lists pull_requests %s, want %s", name, got, initial)
				}
			}
			end := withFields(implementerEnd(daemon, "passed", stepEnd), map[string]any{"pull_requests": []map[string]any{
				{"repo": "acme/docs", "pull_request": 2},
				{"repo": "acme/docs", "pull_request": 3},
				{"repo": "ACME/DOCS", "pull_request": 3},
			}})
			if got := putStepAt(t, handler, version, issue, first, end); got != `"acme/widgets" 12` {
				t.Fatalf("the end, which names no primary pull request, answers %s, want \"acme/widgets\" 12", got)
			}
			putStepAt(t, handler, version, issue, first, withFields(stepIdentity(daemon), map[string]any{"pull_requests": []any{}}))
			for _, other := range []map[string]any{
				{"repo": "acme/widgets", "pull_request": 13},
				{"repo": "other/widgets", "pull_request": 12},
			} {
				if got := putStepAt(t, handler, version, issue, first, withFields(stepIdentity(daemon), other)); got != `"acme/widgets" 12` {
					t.Fatalf("a write of %v answers %s, want the first, \"acme/widgets\" 12", other, got)
				}
			}
			putStepAt(t, handler, version, issue, second, withFields(implementerStart(daemon), map[string]any{
				"started_at": stepEnd, "repo": "acme/widgets", "pull_request": 13,
			}))
			if got := putStepAt(t, handler, version, issue, none, withFields(implementerStart(daemon), map[string]any{"started_at": stepEnd.Add(time.Minute)})); got != "null null" {
				t.Fatalf("a run written without a pull request answers %s, want null null", got)
			}

			want := map[string]string{first: `"acme/widgets" 12`, second: `"acme/widgets" 13`, none: "null null"}
			const expanded = `[{"repo":"Acme/Docs","pull_request":2},{"repo":"acme/helpers","pull_request":2},{"repo":"acme/docs","pull_request":3}]`
			for name, records := range pullRequestsRead(t, handler, issue) {
				got := make(map[string]string, len(records))
				for id, record := range records {
					got[id] = pullRequestOfRecord(t, record)
					list := string(stepMembers(t, record)["pull_requests"])
					if id == first && list != expanded || id != first && list != "" {
						t.Errorf("%s lists run %s with unexpected pull_requests %s", name, id, list)
					}
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s lists repo and pull_request %v, want %v", name, got, want)
				}
			}
		})
	}
}

// The writes a daemon of the release before sends, which carry neither member, are taken at either
// path as they were: the start and the end land and the record serves repo and pull_request as
// null. A body that sends repo "" and pull_request null states neither, as a text left out or sent
// "" or null states nothing.
func TestAStepWriteWithoutAPullRequestIsTakenAsBefore(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range stepRouteVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps of an older daemon at "+version)
			id := uuid.NewString()
			if got := putStepAt(t, handler, version, issue, id, implementerStart(daemon)); got != "null null" {
				t.Fatalf("the start of an older daemon answers %s, want null null", got)
			}
			end := withFields(implementerEnd(daemon, "passed", stepEnd), map[string]any{
				"session": "ses_implementer", "set_model": "anthropic/claude-opus-5", "profile": "rebuilt",
				"answers": []map[string]any{{"model": "anthropic/claude-opus-5", "calls": 3}},
			})
			if got := putStepAt(t, handler, version, issue, id, end); got != "null null" {
				t.Fatalf("the end of an older daemon answers %s, want null null", got)
			}
			if got := putStepAt(t, handler, version, issue, id, withFields(stepIdentity(daemon), map[string]any{"repo": "", "pull_request": nil})); got != "null null" {
				t.Fatalf("repo \"\" and pull_request null answer %s, want null null: neither states anything", got)
			}
			if record := stepOf(t, handler, issue, id); record.Result != "passed" || ptrText(record.Profile) != "rebuilt" {
				t.Fatalf("the run reads back as %s, want the older daemon's end with its result and profile", asJSON(t, record))
			}
		})
	}
}

// At /api/v2 a body every member of which the record holds as sent writes nothing (putIssueStepV2),
// so a body that adds a pull request to a record that holds every other member it sends is a
// change, and lands. The same body sent again answers the record as it stands.
func TestAV2StepWriteThatAddsAPullRequestIsAChange(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run that learns its pull request")
	id := uuid.NewString()
	putStepAt(t, handler, "/api/v2", issue, id, implementerStart(daemon))
	body := withFields(implementerStart(daemon), map[string]any{"repo": "acme/widgets", "pull_request": 12})
	for _, write := range []string{"the write that adds it", "the same write again"} {
		if got := putStepAt(t, handler, "/api/v2", issue, id, body); got != `"acme/widgets" 12` {
			t.Fatalf("%s answers %s, want \"acme/widgets\" 12", write, got)
		}
	}
	record := pullRequestsRead(t, handler, issue)["GET /api/v2/issues/{key}/steps"][id]
	if got := pullRequestOfRecord(t, record); got != `"acme/widgets" 12` {
		t.Fatalf("the read lists %s, want \"acme/widgets\" 12", got)
	}
	extra := withFields(body, map[string]any{"pull_requests": []map[string]any{{"repo": "acme/docs", "pull_request": 7}}})
	for _, write := range []string{"the write that adds the list", "the same write again"} {
		response := sessionRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+id, extra)
		wantStatus(t, write, response, http.StatusOK)
		if got := string(stepMembers(t, response.Body.Bytes())["pull_requests"]); got != `[{"repo":"acme/docs","pull_request":7}]` {
			t.Fatalf("%s answers pull_requests %s, want acme/docs#7", write, got)
		}
	}
}

// A pull request is stated whole, at either path: a repo without its pull_request, a pull_request
// without its repo, a pull_request below 1 and a repo that is no owner/name are each 400 STEP_INPUT
// naming the member, and write nothing. The same write with both in their forms lands, which is
// the control.
func TestAStepWriteRefusesAPullRequestOutsideItsForm(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range stepRouteVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run refused its pull request at "+version)
			id := uuid.NewString()
			putStepAt(t, handler, version, issue, id, implementerStart(daemon))
			for _, row := range []struct {
				name string
				body map[string]any
				says string
			}{
				{"a repo without its pull_request", map[string]any{"repo": "acme/widgets"}, "repo"},
				{"a pull_request without its repo", map[string]any{"pull_request": 12}, "pull_request"},
				{"a pull_request of 0", map[string]any{"repo": "acme/widgets", "pull_request": 0}, "pull_request"},
				{"a pull_request below 0", map[string]any{"repo": "acme/widgets", "pull_request": -4}, "pull_request"},
				{"a repo that names no owner", map[string]any{"repo": "widgets", "pull_request": 12}, "repo"},
				{"a repo of three parts", map[string]any{"repo": "acme/widgets/extra", "pull_request": 12}, "repo"},
				{"a list entry without its pull_request", map[string]any{"pull_requests": []map[string]any{{"repo": "acme/docs"}}}, "pull_requests"},
				{"a list entry without its repo", map[string]any{"pull_requests": []map[string]any{{"pull_request": 7}}}, "pull_requests"},
				{"a list entry of null", map[string]any{"pull_requests": []any{nil}}, "pull_requests"},
				{"a list entry with an invalid repo", map[string]any{"pull_requests": []map[string]any{{"repo": "docs", "pull_request": 7}}}, "pull_requests"},
				{"a list entry with an invalid number", map[string]any{"pull_requests": []map[string]any{{"repo": "acme/docs", "pull_request": -4}}}, "pull_requests"},
			} {
				t.Run(row.name, func(t *testing.T) {
					response := sessionRequest(t, handler, http.MethodPut, version+"/issues/"+issue+"/steps/"+id, withFields(stepIdentity(daemon), row.body))
					expectRefusal(t, row.name, response, apicode.StepInput.Status(), apicode.StepInput.Name(), row.says)
				})
			}
			record := pullRequestsRead(t, handler, issue)["GET /api/v1/issues/{key}/steps"][id]
			if got := pullRequestOfRecord(t, record); got != "null null" {
				t.Fatalf("the refused writes left repo and pull_request %s, want null null", got)
			}
			if got := string(stepMembers(t, record)["pull_requests"]); got != "" {
				t.Fatalf("the refused writes left pull_requests %s, want it omitted", got)
			}
			if got := putStepAt(t, handler, version, issue, id, withFields(stepIdentity(daemon), map[string]any{"repo": "acme/widgets", "pull_request": 12})); got != `"acme/widgets" 12` {
				t.Fatalf("the write in its forms answers %s, want \"acme/widgets\" 12", got)
			}
		})
	}
}
