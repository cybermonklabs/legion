//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func requireNoIssueEligibility(t *testing.T, what string, issue map[string]json.RawMessage) {
	t.Helper()
	if issue["key"] == nil {
		t.Errorf("%s answers no issue: %s", what, issue)
	}
	for _, member := range []string{"eligible", "unmet_blockers"} {
		if value, held := issue[member]; held {
			t.Errorf("%s answers %s with %s %s, want no such member", what, issue["key"], member, value)
		}
	}
}

// TestEveryIssueReadAnswersTheUnmetBlockersItsReaderSees files an issue of SEEN blocked by an open
// issue of HIDDEN, an open issue of SEEN and a closed issue of SEEN, beside the fixture's issue of
// SEEN blocked by HIDDEN's alone. It reads both through the v2 project list, key= and
// changed_after=, the v2 issue read, a v2 status change's dry run, the replies of a v2 title patch
// and a v2 state write, and the v2 events. eligible is the rule admission reads (store.IssueUnmetBlockersOf) over every
// blocker, whoever reads it, so HIDDEN's open issue holds both issues for every reader.
// unmet_blockers names the unmet blockers its reader sees: a member who sees HIDDEN gets every
// one, and a member who does not gets none of HIDDEN's, in an answer or in an event's payload.
func TestEveryIssueReadAnswersTheUnmetBlockersItsReaderSees(t *testing.T) {
	t.Parallel()
	var waiting, openBlocker, closedBlocker string
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true}), func(f *testserver.SightFixture) {
		file := func(title string, body map[string]any) string {
			body["project"], body["title"] = apitest.SightSeen, title
			response := f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)
			key := apitest.CreatedIssue(t, "file "+title, response).Key
			requireNoIssueEligibility(t, "POST /api/v1/issues", apitest.DecodeBody[map[string]json.RawMessage](t, response))
			return key
		}
		move := func(key, status string) {
			apitest.WantStatus(t, "move "+key+" to "+status, f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key,
				map[string]any{"status": status}), http.StatusOK)
		}
		openBlocker = file("An open blocker", map[string]any{})
		closedBlocker = file("A closed blocker", map[string]any{})
		move(closedBlocker, "done")
		waiting = file("Waiting on three", map[string]any{
			"blocked_by": []string{f.Hidden.Issue, openBlocker, closedBlocker}, "force": true,
		})
		move(openBlocker, "done")
		move(openBlocker, "todo")
	})
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		target := "/api/v1/issues/" + openBlocker + "/claim"
		response := apitest.WantStatus(t, method+" "+target, f.Rig.AsPerson(t, method, target, map[string]any{}), http.StatusOK)
		requireNoIssueEligibility(t, method+" "+target, apitest.DecodeBody[map[string]json.RawMessage](t, response))
	}
	keys := []string{waiting, f.SeenWaiting}
	every := map[string][]string{}
	for _, key := range keys {
		var unmet []string
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), key).Scan(&unmet); err != nil {
			t.Fatalf("read the unmet blockers of %s: %v", key, err)
		}
		every[key] = unmet
	}
	if !slices.Contains(every[waiting], f.Hidden.Issue) || !slices.Contains(every[waiting], openBlocker) ||
		!slices.Equal(every[f.SeenWaiting], []string{f.Hidden.Issue}) {
		t.Fatalf("the unmet blockers are %v, want %s and %s among %s's and %s's alone, or no read could show the one or leak the other",
			every, f.Hidden.Issue, openBlocker, waiting, f.SeenWaiting)
	}
	planPayload, err := json.Marshal(map[string]any{
		"issue": waiting, "tasks": []map[string]any{
			{"id": "a", "child_issue": openBlocker},
			{"id": "b", "child_issue": f.Hidden.Issue},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, f.Rig.Database, "a recorded plan beside the issue events", `
		insert into events (seq, type, actor, payload, notify)
		values (0, $1, '{"kind":"user","id":"alice"}', $2::text::jsonb, false)
	`, model.PlanRecordedEventType, string(planPayload))
	for _, reader := range []struct {
		login string
		sees  bool
	}{{apitest.SightControl, true}, {apitest.SightOutsider, false}} {
		send := func(method, target string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, method, target, body, reader.login)
		}
		get := func(target string) *httptest.ResponseRecorder { return send(http.MethodGet, target, nil) }
		answered := func(method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.WantStatus(t, method+" "+target+" as "+reader.login, send(method, target, body), http.StatusOK)
		}
		check := func(what, key string, got model.IssueEligibility) {
			t.Helper()
			want := slices.DeleteFunc(slices.Clone(every[key]), func(blocker string) bool { return !reader.sees && blocker == f.Hidden.Issue })
			eligible := len(every[key]) == 0
			if got.Eligible == nil || *got.Eligible != eligible || !slices.Equal(got.UnmetBlockers, want) {
				t.Errorf("%s as %s answers %s eligible %v and unmet_blockers %v, want eligible %t and unmet_blockers %v",
					what, reader.login, key, got.Eligible, got.UnmetBlockers, eligible, want)
			}
		}
		project := "/api/v2/projects/" + apitest.SightSeen + "/issues"
		listed, _ := apitest.FetchAllV2IssuePages(t, get, project, 50)

		type v1Row = map[string]json.RawMessage
		whole := "/api/v1/issues?project=" + apitest.SightSeen
		paged := whole + "&limit=50"
		v1Lists := map[string][]v1Row{
			whole: apitest.DecodeBody[[]v1Row](t, answered(http.MethodGet, whole, nil)),
			paged: apitest.DecodeBody[struct {
				Issues []v1Row `json:"issues"`
			}](t, answered(http.MethodGet, paged, nil)).Issues,
		}
		for _, key := range keys {
			keyed := "/api/v2/issues?key=" + key
			reads := map[string][]apitest.V2IssueListTestItem{project: listed}
			reads[keyed], _ = apitest.FetchAllV2IssuePages(t, get, keyed, 50)
			reads[fromCursor(keyed, 0)], _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
				return decodeChangedAfterPage(t, get(target))
			}, keyed, 0)
			for target, items := range reads {
				at := slices.IndexFunc(items, func(item apitest.V2IssueListTestItem) bool { return item.Key == key })
				if at < 0 {
					t.Errorf("GET %s as %s lists no %s", target, reader.login, key)
					continue
				}
				check("GET "+target, key, items[at].IssueEligibility)
			}
			for target, rows := range v1Lists {
				at := slices.IndexFunc(rows, func(row v1Row) bool { return string(row["key"]) == strconv.Quote(key) })
				if at < 0 || string(rows[at]["blocked_by"]) == "[]" {
					t.Errorf("GET %s as %s lists no blocked %s", target, reader.login, key)
					continue
				}
				requireNoIssueEligibility(t, "GET "+target+" as "+reader.login, rows[at])
			}

			issue := "/api/v2/issues/" + key
			check("GET "+issue, key, apitest.DecodeBody[model.IssueEligibility](t, answered(http.MethodGet, issue, nil)))
			dryRun := map[string]any{"status": "todo", "dry_run": true}
			check("PATCH "+issue+" (dry run)", key, apitest.DecodeBody[struct {
				Issue model.IssueEligibility `json:"issue"`
			}](t, answered(http.MethodPatch, issue, dryRun)).Issue)
			retitle := map[string]any{"title": "Retitled by " + reader.login}
			check("PATCH "+issue, key, apitest.DecodeBody[model.IssueEligibility](t, answered(http.MethodPatch, issue, retitle)))
			state := map[string]any{"state": "todo", "reason": "Moved by " + reader.login}
			if !reader.sees {
				state["state"] = "triage"
			}
			check("PUT "+apitest.IssueStatePath(key), key, apitest.DecodeBody[struct {
				Issue model.IssueEligibility `json:"issue"`
			}](t, answered(http.MethodPut, apitest.IssueStatePath(key), state)).Issue)

			issueV1 := "/api/v1/issues/" + key
			requireNoIssueEligibility(t, "GET "+issueV1, apitest.DecodeBody[v1Row](t, answered(http.MethodGet, issueV1, nil)))
			requireNoIssueEligibility(t, "POST "+issueV1+"/status-change", apitest.DecodeBody[struct {
				Issue v1Row `json:"issue"`
			}](t, answered(http.MethodPost, issueV1+"/status-change", dryRun)).Issue)
			retitle["title"] = "Retitled again by " + reader.login
			requireNoIssueEligibility(t, "PATCH "+issueV1, apitest.DecodeBody[v1Row](t, answered(http.MethodPatch, issueV1, retitle)))

			events := issue + "/events"
			named := false
			for _, event := range apitest.DecodeBody[struct {
				Items []struct {
					Type    string                 `json:"type"`
					Payload model.IssueEligibility `json:"payload"`
				} `json:"items"`
			}](t, answered(http.MethodGet, events, nil)).Items {
				names := slices.Contains(event.Payload.UnmetBlockers, f.Hidden.Issue)
				named = named || names && event.Type != model.IssueEligibilityChangedEventType
				if names && !reader.sees {
					t.Errorf("GET %s as %s answers a %s event whose unmet_blockers %v name %s",
						events, reader.login, event.Type, event.Payload.UnmetBlockers, f.Hidden.Issue)
				}
			}
			if reader.sees && !named {
				t.Errorf("GET %s as %s answers no event of the issue whose unmet_blockers name %s, so no read of them could leak it",
					events, reader.login, f.Hidden.Issue)
			}
		}
		type v1Event struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		for _, target := range []string{"/api/v1/issues/" + waiting + "/events", "/api/v1/events/log"} {
			page := apitest.AwaitHorizonRead(t, f.Rig.Database, "GET "+target+" as "+reader.login+", with the recorded plan in the log", func() []v1Event {
				return apitest.DecodeBody[[]v1Event](t, answered(http.MethodGet, target, nil))
			}, func(page []v1Event) bool {
				return target != "/api/v1/events/log" || slices.ContainsFunc(page, func(event v1Event) bool { return event.Type == model.PlanRecordedEventType })
			}, func(page []v1Event) string { return fmt.Sprintf("%d events, no recorded plan", len(page)) })
			issues, notices, plans := 0, 0, 0
			for _, event := range page {
				switch event.Type {
				case "issue.created", "issue.updated", "issue.closed":
					issues++
					var payload v1Row
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatalf("decode a %s payload: %v", event.Type, err)
					}
					requireNoIssueEligibility(t, "GET "+target+" as "+reader.login+" in "+event.Type, payload)
				case model.IssueEligibilityChangedEventType:
					notices++
					var payload model.IssueEligibility
					if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.Eligible == nil || payload.UnmetBlockers == nil {
						t.Errorf("GET %s as %s answers the notice %s (%v), want its eligible and unmet_blockers", target, reader.login, event.Payload, err)
					}
				case model.PlanRecordedEventType:
					plans++
					var payload struct {
						Tasks []struct {
							ChildIssue string `json:"child_issue"`
						} `json:"tasks"`
					}
					hidden := ""
					if reader.sees {
						hidden = f.Hidden.Issue
					}
					if err := json.Unmarshal(event.Payload, &payload); err != nil || len(payload.Tasks) != 2 ||
						payload.Tasks[0].ChildIssue != openBlocker || payload.Tasks[1].ChildIssue != hidden {
						t.Errorf("GET %s as %s answers the plan %s (%v), want the children %q and %q", target, reader.login, event.Payload, err, openBlocker, hidden)
					}
				}
			}
			if issues == 0 || notices == 0 {
				t.Errorf("GET %s as %s answers %d events of an issue and %d eligibility notices, want some of each", target, reader.login, issues, notices)
			}
			if target == "/api/v1/events/log" && plans != 1 {
				t.Errorf("GET %s as %s answers %d recorded plans beside the issue events, want one", target, reader.login, plans)
			}
		}
	}
}

func TestAV1ReplayLeavesOutTheEligibilityAnEarlierBuildKept(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateListedIssues(t, handler, "KEPT", 1)[0]
	for _, write := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{"title": "Retitled under a key"}},
		{http.MethodPost, "/api/v1/issues/" + issue + "/status-change", map[string]any{"status": "in_progress", "include_children": true}},
	} {
		what, key := write.method+" "+write.path, uuid.NewString()
		answer := func(response *httptest.ResponseRecorder) map[string]any {
			t.Helper()
			members := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, what, response, http.StatusOK))
			delete(members, "write_recipients")
			return members
		}
		first := apitest.KeyedRequest(t, handler, write.method, write.path, write.body, "alice", key)
		want := answer(first)
		kept := strings.ReplaceAll(first.Body.String(), `"needs":[],`, `"needs":[],"eligible":true,"unmet_blockers":[],`)
		if kept == first.Body.String() {
			t.Fatalf("%s answers no issue to keep eligibility on: %s", what, kept)
		}
		apitest.SeedExec(t, database, "the answer an earlier build kept", `update request_keys set response = $2, recovery = null where idempotency_key = $1`, key, []byte(kept))
		replayed := apitest.KeyedRequest(t, handler, write.method, write.path, write.body, "alice", key)
		if got := answer(replayed); replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || !reflect.DeepEqual(got, want) {
			t.Errorf("%s replays (%q)\n%v\nwant the first answer\n%v", what, replayed.Header().Get(contracts.IdempotencyReplayedHeader), got, want)
		}
	}
}
