//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestAProjectsIssuesAreTheIssuesItsProjectFilterLists(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	first := tour.Issue(t)
	project := tour.ProjectOf(t, first)
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "A second issue of the project", "labels": []string{"second"},
		"spec": "# Spec\n\nThe second issue's passage.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a second issue: %d %s", created.Code, created.Body.String())
	}
	secondIssue := apitest.DecodeBody[apitest.TourIssue](t, created)
	testserver.AwaitSettled(t, tour.Database, secondIssue.Document)
	second := secondIssue.Key
	elsewhere := tour.Issue(t)

	for _, filters := range []url.Values{
		{},
		{"label": {"second"}},
		{"limit": {"1"}, "offset": {"1"}},
		{"route_status": {"unknown"}},
	} {
		t.Run("filtered by "+filters.Encode(), func(t *testing.T) {
			read := func(target string) []byte {
				t.Helper()
				response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
				}
				return response.Body.Bytes()
			}
			ofProject := read("/api/v2/projects/" + project + "/issues?" + filters.Encode())
			byFilter := read("/api/v2/issues?" + apitest.WithQueryValue(filters, "project", project).Encode())
			if string(ofProject) != string(byFilter) {
				t.Fatalf("the project's list answered %s, and the list filtered by project %s", ofProject, byFilter)
			}
			listed := map[string]bool{}
			for _, issue := range decodeAnswer[core.IssueListPageV2ForTest](t, ofProject).Items {
				if issue.LastEventID == nil {
					t.Errorf("the project's list item %s has null last_event_id, want its newest event id", issue.Key)
				}
				listed[issue.Key] = true
			}
			if listed[elsewhere.Key] {
				t.Errorf("the project's list holds %s, another project's issue", elsewhere.Key)
			}
			if len(filters) == 0 && (!listed[first.Key] || !listed[second]) {
				t.Errorf("the project's list holds %v, want both of its issues %s and %s", listed, first.Key, second)
			}
		})
	}
}

func TestIssueChangedNamesTheSequenceTheCallerReadUnderBothVersions(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	for _, target := range []string{"/api/v1/issues/" + issue.Key, "/api/v2/issues/" + issue.Key} {
		refused := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, target, map[string]any{
			"title": "A title the stale read would write", "expected_sequence": 0,
		}, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "ISSUE_CHANGED" {
			t.Errorf("PATCH %s with a stale expected_sequence: %d %s, want 409 ISSUE_CHANGED",
				target, refused.Code, refused.Body.String())
		}
	}
	if read := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")); read.Title != "A toured issue" {
		t.Fatalf("the refused patches left the title %q, want it as it was", read.Title)
	}
}

func TestAChecksTextAndARequirementsTextKeepALinksText(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": tour.Project(t), "title": "Links in the words",
		"spec": ":::requirement{#r1}\nThe server keeps [the link text](https://example.com) in the report, https://example.org/bare left out.\n:::\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	testserver.AwaitSettled(t, tour.Database, issue.Document)
	tour.IssueDocument(t, issue.Key, "verification.md",
		":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe check reads [the link text](https://example.com) back.\n:::\n")
	const check, requirement = "The check reads the link text back.", "The server keeps the link text in the report, left out."
	get := func(target string) []byte {
		t.Helper()
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "example.") {
			t.Errorf("GET %s answers a link's target: %s", target, response.Body.String())
		}
		return response.Body.Bytes()
	}
	type text struct {
		Text string `json:"text"`
	}
	if checks := decodeAnswer[core.PageForTest[text]](t, get("/api/v2/issues/"+issue.Key+"/checks")).Items; len(checks) != 1 || checks[0].Text != check {
		t.Errorf("the /api/v2 checks read answers %+v, want the one check reading %q", checks, check)
	}
	if checks := decodeAnswer[apitest.IssueResults](t, get("/api/v1/issues/"+issue.Key+"/results")).Checks; len(checks) != 1 || checks[0].Text != check {
		t.Errorf("the /api/v1 results read answers %+v, want the one check reading %q", checks, check)
	}
	for _, version := range []string{"v1", "v2"} {
		coverage := decodeAnswer[displaymodel.IssueCoverage](t, get("/api/"+version+"/issues/"+issue.Key+"/coverage"))
		if len(coverage.Requirements) != 1 || coverage.Requirements[0].Text != requirement {
			t.Errorf("the /api/%s coverage report answers %+v, want the one requirement reading %q", version, coverage.Requirements, requirement)
		}
	}
}

func TestAChecksTextAndARequirementsTextKeepADispatchAddress(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	named := tour.Issue(t).Key
	words := "reads [the link text](https://example.com) and [the spec](dispatch://" + named + "/spec) until dispatch://" +
		named + " replaces it, see <dispatch://" + named + "/spec#b-r1> too, dispatch://" + named +
		",https://example.net/x and https://example.org/bare as written. The scheme dispatch:// also appears as `dispatch://` in code."
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": tour.Project(t), "title": "Addresses in the words",
		"spec": ":::requirement{#r1}\nThe report " + words + "\n:::\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	testserver.AwaitSettled(t, tour.Database, issue.Document)
	tour.IssueDocument(t, issue.Key, "verification.md",
		":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe check "+words+"\n:::\n")
	kept := "reads the link text and the spec until dispatch://" + named + " replaces it, see dispatch://" + named + "/spec#b-r1 too, "
	const tail = "as written. The scheme dispatch:// also appears as dispatch:// in code."
	check := "The check " + kept + "dispatch://" + named + ",https://example.net/x and https://example.org/bare " + tail
	requirement := "The report " + kept + "and " + tail
	get := func(target string) []byte {
		t.Helper()
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "example.com") {
			t.Errorf("GET %s answers a link's target: %s", target, response.Body.String())
		}
		return response.Body.Bytes()
	}
	type text struct {
		Text string `json:"text"`
	}
	if checks := decodeAnswer[core.PageForTest[text]](t, get("/api/v2/issues/"+issue.Key+"/checks")).Items; len(checks) != 1 || checks[0].Text != check {
		t.Errorf("the /api/v2 checks read answers %+v, want the one check reading %q", checks, check)
	}
	if checks := decodeAnswer[apitest.IssueResults](t, get("/api/v1/issues/"+issue.Key+"/results")).Checks; len(checks) != 1 || checks[0].Text != check {
		t.Errorf("the /api/v1 results read answers %+v, want the one check reading %q", checks, check)
	}
	for _, version := range []string{"v1", "v2"} {
		coverage := decodeAnswer[displaymodel.IssueCoverage](t, get("/api/"+version+"/issues/"+issue.Key+"/coverage"))
		if len(coverage.Requirements) != 1 || coverage.Requirements[0].Text != requirement {
			t.Errorf("the /api/%s coverage report answers %+v, want the one requirement reading %q", version, coverage.Requirements, requirement)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAResultsDryRunAnswersOneLineUnderBothVersions(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": issue.Key + "'s guard held on every row."})
	events := apitest.IssueEventTypes(t, tour.Handler, issue.Key)
	want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded with no role of the issue. " + issue.Key + "'s guard held on every row."
	for _, version := range []string{"v1", "v2"} {
		dry := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/results/dry-run", body, "alice")
		if dry.Code != http.StatusOK {
			t.Fatalf("the /api/%s dry run: %d %s, want 200", version, dry.Code, dry.Body.String())
		}
		if line := apitest.DecodeBody[apitest.ResultDryRun](t, dry).Line; line != want {
			t.Errorf("the /api/%s dry run's line = %q, want %q", version, line, want)
		}
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, tour.Handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the dry runs recorded %+v, want nothing", results)
	}
	if after := apitest.IssueEventTypes(t, tour.Handler, issue.Key); !slices.Equal(after, events) {
		t.Fatalf("the dry runs moved the issue's events from %v to %v, want them unmoved", events, after)
	}
	recorded := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body, "alice")
	if recorded.Code != http.StatusCreated {
		t.Fatalf("the /api/v2 record: %d %s, want 201", recorded.Code, recorded.Body.String())
	}
	if line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line; line != want {
		t.Fatalf("the /api/v2 record's line = %q, want the dry runs' %q", line, want)
	}
}

func TestAnEqualKeepOrRetractionFromAnotherCallerIsAChange(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice, bob := testserver.TourPerson("alice"), testserver.TourPerson("bob")

	t.Run("a keep", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/issues/{key}/decisions/{block_id}/state")
		issue := tour.Issue(t)
		block, sum := tour.Decision(t, issue)
		keep := testserver.TourRequest{Path: map[string]string{"key": issue.Key, "block_id": block}, Body: map[string]any{"state": "kept", "text_sha256": sum}}
		keep.As = alice
		if kept := tour.Send(t, route, keep, ""); kept.Code != http.StatusOK {
			t.Fatalf("alice's keep: %d %s", kept.Code, kept.Body.String())
		}
		keep.As = bob
		moved := tour.Send(t, route, keep, "")
		if moved.Code != http.StatusOK || apitest.DecodeBody[model.DecisionKeep](t, moved).KeptBy != "bob" {
			t.Fatalf("bob's keep of the same text: %d %s, want 200 the keep moved to bob", moved.Code, moved.Body.String())
		}
		if kept := tour.EventCount(t, issue.Key, "decision.kept"); kept != 2 {
			t.Fatalf("the two keeps appended %d decision.kept events, want one each", kept)
		}
	})

	t.Run("a retraction", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/results/{id}/state")
		issue := tour.Issue(t)
		retract := testserver.TourRequest{
			Path: map[string]string{"id": tour.Result(t, issue)}, Body: map[string]any{"state": "retracted", "reason": "Recorded at the wrong commit."},
		}
		retract.As = alice
		if retracted := tour.Send(t, route, retract, ""); retracted.Code != http.StatusOK {
			t.Fatalf("alice's retraction: %d %s", retracted.Code, retracted.Body.String())
		}
		events := tour.EventCount(t, issue.Key, "")
		retract.As = bob
		again := tour.Send(t, route, retract, "")
		if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != "RESULT_RETRACTED" {
			t.Errorf("bob's retraction of the retracted result: %d %s, want 409 RESULT_RETRACTED", again.Code, again.Body.String())
		}
		retract.As, retract.Body = alice, map[string]any{"state": "retracted", "reason": "Another reason altogether."}
		again = tour.Send(t, route, retract, "")
		if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != "RESULT_RETRACTED" {
			t.Errorf("alice's retraction with another reason: %d %s, want 409 RESULT_RETRACTED", again.Code, again.Body.String())
		}
		if after := tour.EventCount(t, issue.Key, ""); after != events {
			t.Fatalf("the refused retractions appended %d events, want none", after-events)
		}
	})
}

func decodeAnswer[T any](t *testing.T, body []byte) T {
	t.Helper()
	var decoded T
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return decoded
}
