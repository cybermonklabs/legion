//go:build testhooks

package issuestate_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type claimChange struct {
	Key    string
	Parent *string
	Claim  *model.IssueClaim
	Advice map[string]any
}

func (w *issuePatchWorld) claiming(t *testing.T, person, issue string, body map[string]any) *http.Request {
	t.Helper()
	return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/issues/"+issue, body, "", ""), person)
}

// An agent session names itself beside the claim, and each answer says who owns the status of the issue.
func TestASessionClaimsAndReleasesAnIssueByAChangeOfIt(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	issue := w.issue(t, issuePatchCase{})
	apitest.WantStatus(t, "the start", w.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"state": "in_progress"}), http.StatusOK)
	change := func(claim any) claimChange {
		response := w.Send(t, apitest.NamingToken, http.MethodPatch, "/api/v2/issues/"+issue,
			map[string]any{"claim": claim, "actor": apitest.ClaimActorBody(apitest.BrokerTestSession, "Implementer")})
		answer := apitest.DecodeBody[claimChange](t, apitest.WantStatus(t, "the change", response, http.StatusOK))
		if managed, told := answer.Advice["legion_managed_status"]; !told || managed != false || answer.Advice["issue_status"] != "in_progress" {
			t.Errorf("the change advises %v, want issue_status in_progress and legion_managed_status false", answer.Advice)
		}
		return answer
	}
	if claimed := change(map[string]any{}); claimed.Key != issue || claimed.Claim == nil || claimed.Claim.Actor.ID != apitest.BrokerTestSession {
		t.Fatalf("the claim answers %+v, want %s held by %s", claimed, issue, apitest.BrokerTestSession)
	}
	if released := change(nil); released.Key != issue || released.Claim != nil {
		t.Errorf("the release answers %+v, want %s held by nobody", released, issue)
	}
}

func TestTwoClaimsByAChangeOfAnIssueAtOnceLeaveOneHolder(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	testserver.SeedMember(t, w.Database, w.Deps, apitest.UnlistedPerson, "full", "")
	w.CreateProject(t, "CLAIMS")
	issue := w.Issue(t, "CLAIMS", "An issue that two people claim", nil)
	testserver.AwaitBackgroundWrites(t, w.Served)
	answers := map[int]int{}
	for _, answer := range w.together(t, issue,
		w.claiming(t, apitest.BrokerTestPerson, issue, map[string]any{"claim": map[string]any{}}),
		w.claiming(t, apitest.UnlistedPerson, issue, map[string]any{"claim": map[string]any{}})) {
		answers[answer.Code]++
		if answer.Code != http.StatusOK {
			apitest.RequireRefused(t, answer, http.StatusConflict, "ISSUE_CLAIMED")
		}
	}
	if answers[http.StatusOK] != 1 || answers[http.StatusConflict] != 1 {
		t.Errorf("two claims at once answer %v, want one 200 and one 409", answers)
	}
	if claims := w.count(t, issue, "issue.claimed"); claims != 1 {
		t.Errorf("two claims at once wrote %d issue.claimed, want one", claims)
	}
}

func TestAClaimByAChangeOfAnIssueIsRefusedAsAtItsOldAddress(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	asPerson := func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return w.sent(t, w.request(t, method, path, body))
	}
	testserver.SeedMember(t, w.Database, w.Deps, apitest.UnlistedPerson, "full", "")
	asUnlisted := func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return w.sent(t, apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.UnlistedPerson))
	}
	presenting := func(token string) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return w.sent(t, w.Caller.Presenting(t, method, path, token, body))
		}
	}
	force := map[string]any{"force": true}
	for _, refused := range []struct {
		name            string
		claimed, closed bool
		send            func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder
		method          string
		old, claim      map[string]any
		status          int
		code            string
	}{
		{name: "a claim of an issue that a live session holds", claimed: true, send: asPerson,
			method: http.MethodPut, old: map[string]any{}, claim: map[string]any{}, status: http.StatusConflict, code: "ISSUE_CLAIMED"},
		{name: "a release of an issue that another live session holds", claimed: true, send: presenting(apitest.NamingToken),
			method: http.MethodDelete, old: map[string]any{}, status: http.StatusConflict, code: "ISSUE_CLAIMED"},
		{name: "a forced claim without the person scope", claimed: true, send: presenting(apitest.NamingToken),
			method: http.MethodPut, old: force, claim: force, status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED"},
		{name: "a claim of a closed issue", closed: true, send: asPerson,
			method: http.MethodPut, old: map[string]any{}, claim: map[string]any{}, status: http.StatusConflict, code: "ISSUE_CLOSED"},
		{name: "a claim of an issue that the caller does not see", send: asUnlisted,
			method: http.MethodPut, old: map[string]any{}, claim: map[string]any{}, status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		{name: "a claim with a credential that names another project", send: presenting(apitest.ScopedToken),
			method: http.MethodPut, old: map[string]any{}, claim: map[string]any{}, status: http.StatusForbidden, code: "PROJECT_SCOPE"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			issue := w.issue(t, issuePatchCase{claimed: refused.claimed})
			if refused.closed {
				apitest.WantStatus(t, "close the issue", asPerson(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "done"}), http.StatusOK)
			}
			before := w.stored(t, issue)
			said := func(response *httptest.ResponseRecorder) string {
				t.Helper()
				apitest.RequireRefused(t, response, refused.status, refused.code)
				answer := apitest.DecodeBody[struct {
					Error string
					Claim json.RawMessage
				}](t, response)
				return answer.Error + " " + string(answer.Claim)
			}
			old := said(refused.send(t, refused.method, "/api/v2/issues/"+issue+"/claim", refused.old))
			body := map[string]any{"claim": nil}
			if refused.claim != nil {
				body["claim"] = refused.claim
			}
			if changed := said(refused.send(t, http.MethodPatch, "/api/v2/issues/"+issue, body)); changed != old {
				t.Errorf("the change is refused with %s, and its old address with %s", changed, old)
			}
			if after := w.stored(t, issue); after != before {
				t.Errorf("the refusals left %s, want %s", after, before)
			}
		})
	}
}

// The repeat of a claim judges again whether its caller sees the issue above, and the issue itself.
func TestARepeatedClaimOfAnIssueNamesNoParentThatItsCallerLostSightOf(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	testserver.SeedMember(t, w.Database, w.Deps, apitest.UnlistedPerson, "full", "")
	w.CreateProject(t, "ABOVE")
	w.CreateProject(t, "BELOW")
	parent := w.Issue(t, "ABOVE", "A parent", nil)
	child := w.Issue(t, "BELOW", "Its child", map[string]any{"parent": parent})
	claim := func() *httptest.ResponseRecorder {
		request := w.claiming(t, apitest.UnlistedPerson, child, map[string]any{"claim": map[string]any{}})
		request.Header.Set(contracts.IdempotencyKeyHeader, "the-claim-of-"+child)
		return w.sent(t, request)
	}
	hide := func(project string) {
		apitest.SeedExec(t, w.Database, "hide "+project, `update projects set visibility = 'private' where key = $1`, project)
	}
	first := apitest.DecodeBody[claimChange](t, apitest.WantStatus(t, "the claim", claim(), http.StatusOK))
	if first.Key != child || first.Claim == nil || first.Parent == nil || *first.Parent != parent {
		t.Fatalf("the claim answers %+v, want %s claimed under %s", first, child, parent)
	}
	hide("ABOVE")
	response := claim()
	repeat := apitest.DecodeBody[claimChange](t, apitest.WantStatus(t, "its repeat", response, http.StatusOK))
	if !apitest.Replayed(response) || repeat.Key != child || repeat.Claim == nil || repeat.Parent != nil {
		t.Errorf("the repeat answers %s (replayed %v), want %s claimed and no parent", response.Body, apitest.Replayed(response), child)
	}
	hide("BELOW")
	apitest.RequireRefused(t, claim(), http.StatusNotFound, "ISSUE_NOT_FOUND")
}
