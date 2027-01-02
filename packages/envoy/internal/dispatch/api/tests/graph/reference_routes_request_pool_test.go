//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestReferenceRoutesAnswerTheSameInEachStateOfRowSecurity reads the references of a public issue, which the public and the
// private project both mention, beside a request pool: with row security off, with it off and a member limited, and with it on.
// A full member gets the same answers in all three. A limited member of the public project gets, to the byte, what a full member
// outside the private project gets, and a limited member of the private project finds nothing of the public one. At the end the
// rows that the routes read are hidden from the role of requests, and each answer changes: none of them was read as the owner.
// The rows of other people are hidden from it all the while, so no answer may rest on a request's own read of them.
func TestReferenceRoutesAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		member, outsider = apitest.BrokerTestPerson, apitest.UnlistedPerson
		inPublic         = "dave@example.com"
		inPrivate        = "carol@example.com"
		publicMention    = "The public project mentions it"
		privateMention   = "The private project mentions it"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	open, hidden := rig.Public.Issue, rig.Private.Issue
	comment := func(issue, body string) string {
		t.Helper()
		posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body})
		apitest.RequireTaken(t, "comment on "+issue, posted, http.StatusCreated)
		return apitest.DecodeBody[model.Comment](t, posted).ID
	}
	from := comment(rig.Issue(t, apitest.BrokerTestProject, "An issue that mentions it", nil), publicMention+".\n\nSee dispatch://"+open+".")
	unseen := comment(hidden, privateMention+".\n\nSee dispatch://"+open+".")
	comment(open, "A document of the public project.\n\nSee "+rig.Public.Address()+".")
	comment(open, "A document of the private project.\n\nSee "+rig.Private.Address()+".")
	testserver.AwaitSettledDocuments(t, rig.Database)

	rows := apitest.ReferenceRowsQuery("dispatch://"+open, "details").Encode()
	routes := []struct {
		path            string
		public, private string
	}{
		{"/api/v1/references/questions?kind=artifact&id=" + rig.Public.Document, apitest.HandbookQuestion, ""},
		{"/api/v2/reference-targets?ref=dispatch://" + open + "&ref=dispatch://" + hidden, "The documents of " + apitest.BrokerTestProject, "The documents of " + apitest.PrivateTestProject},
		{"/api/v2/nodes?person=" + member, publicMention, privateMention},
		{"/api/v1/issues/" + open + "/references", rig.Public.Document, rig.Private.Document},
		{"/api/v2/issues/" + open + "/references", rig.Public.Document, rig.Private.Document},
		{"/api/v2/issues/" + open + "/reference-summary?mentions=true", "", ""},
		{"/api/v2/reference-rows?" + rows, from, unseen},
		{"/api/v2/reference-row-count?" + rows, "", ""},
		{apitest.ReferenceReadsOf("v2", "/api/v2/reference-targets?ref=dispatch://"+open+"&ref=dispatch://"+hidden), "The documents of " + apitest.BrokerTestProject, "The documents of " + apitest.PrivateTestProject},
	}
	read := func(path, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
	}
	first := map[string]map[string]string{member: {}, outsider: {}}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", apitest.BrokerTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", apitest.PrivateTestProject)
	}
	storetest.HideFromRequests(t, rig.Database, "people", "email is distinct from current_setting('dispatch.viewer_person', true)")
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, route := range routes {
			state.RequireRole(t, route.path, func() {
				for _, login := range []string{member, outsider} {
					answer := read(route.path, login)
					body := answer.Body.String()
					apitest.RequireTaken(t, login+" reads "+route.path+" while "+state.Name, answer, http.StatusOK)
					if before, known := first[login][route.path]; !known {
						first[login][route.path] = body
						if !strings.Contains(body, route.public) || route.private != "" && strings.Contains(body, route.private) != (login == member) {
							t.Errorf("%s reads %s: %s", login, route.path, body)
						}
					} else if body != before {
						t.Errorf("%s reads %s while %s: %s, want %s", login, route.path, state.Name, body, before)
					}
				}
				if !state.Policies {
					return
				}
				if answer := read(route.path, inPublic); answer.Code != http.StatusOK || answer.Body.String() != first[outsider][route.path] {
					t.Errorf("a limited member of the public project reads %s while %s: %d %s, want what a full member outside the private one gets, %s",
						route.path, state.Name, answer.Code, answer.Body, first[outsider][route.path])
				}
				if answer := read(route.path, inPrivate); route.public != "" && strings.Contains(answer.Body.String(), route.public) {
					t.Errorf("a limited member of the private project reads %s while %s: %d %s, which holds %q", route.path, state.Name, answer.Code, answer.Body, route.public)
				}
			})
		}
	})

	storetest.HideFromRequests(t, rig.Database, "issues", `key = '`+open+`'`)
	storetest.HideFromRequests(t, rig.Database, "artifacts", `id = '`+rig.Public.Document+`'`)
	storetest.HideFromRequests(t, rig.Database, "comments", `id = '`+from+`'`)
	for _, route := range routes {
		if answer := read(route.path, member); answer.Body.String() == first[member][route.path] {
			t.Errorf("with its rows hidden from the role of requests, %s still answers %s", route.path, answer.Body)
		}
	}
}
