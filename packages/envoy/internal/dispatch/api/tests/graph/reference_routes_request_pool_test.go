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
// outside the private project gets, and a limited member of the private project finds nothing of the public one. The rows of
// other people are hidden from the role of requests all the while, so no answer may rest on a request's own read of them.
// At the end one row of one table at a time is hidden from that role, and a request answers otherwise for exactly the tables in
// its without, which names the status it then has. So a statement that decides an answer by one of those rows runs in the role
// of requests; of a second statement that reads the same row for the same answer, this shows nothing. A direct post is cited
// last, and hidden from the one statement that keeps its link for a reader who does not see every row.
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
	citing := comment(open, "A document of the public project.\n\nSee "+rig.Public.Address()+".")
	comment(open, "A document of the private project.\n\nSee "+rig.Private.Address()+".")
	testserver.AwaitSettledDocuments(t, rig.Database)

	rows := apitest.ReferenceRowsQuery("dispatch://"+open, "details").Encode()
	const ok, missing = http.StatusOK, http.StatusNotFound
	routes := []struct {
		path            string
		public, private string
		without         map[string]int
	}{
		{"/api/v1/references/questions?kind=artifact&id=" + rig.Public.Document, apitest.HandbookQuestion, "", map[string]int{"artifacts": ok}},
		{"/api/v1/references/questions?kind=artifact&id=" + rig.Public.Document[:8], apitest.HandbookQuestion, "", map[string]int{"artifacts": missing}},
		{"/api/v2/reference-targets?ref=dispatch://" + open + "&ref=dispatch://" + hidden, "The documents of " + apitest.BrokerTestProject, "The documents of " + apitest.PrivateTestProject, map[string]int{"issues": ok}},
		{"/api/v2/nodes?person=" + member, publicMention, privateMention, map[string]int{"issues": ok, "comments": ok}},
		{"/api/v1/issues/" + open + "/references", rig.Public.Document, rig.Private.Document, map[string]int{"issues": missing, "artifacts": ok, "comments": ok}},
		{"/api/v1/issues/" + open + "/references?counts=only", "", "", map[string]int{"issues": missing, "artifacts": ok, "comments": ok}},
		{"/api/v1/issues/" + open + "/references?direction=in", from, unseen, map[string]int{"issues": missing, "comments": ok}},
		{"/api/v2/issues/" + open + "/references", rig.Public.Document, rig.Private.Document, map[string]int{"issues": missing, "artifacts": ok}},
		{"/api/v2/issues/" + open + "/references?relation=linked_from", from, unseen, map[string]int{"issues": missing, "comments": ok}},
		{"/api/v2/issues/" + open + "/reference-summary?mentions=true", "", "", map[string]int{"issues": missing, "artifacts": ok, "comments": ok}},
		{"/api/v2/reference-rows?" + rows, from, unseen, map[string]int{"issues": missing, "comments": ok}},
		{"/api/v2/reference-row-count?" + rows, "", "", map[string]int{"issues": missing, "comments": ok}},
		{apitest.ReferenceReadsOf("v2", "/api/v2/reference-targets?ref=dispatch://"+open+"&ref=dispatch://"+hidden), "The documents of " + apitest.BrokerTestProject, "The documents of " + apitest.PrivateTestProject, map[string]int{"issues": ok}},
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

	for _, hide := range []struct{ table, row string }{
		{"issues", `key = '` + open + `'`}, {"artifacts", `id = '` + rig.Public.Document + `'`}, {"comments", `id = '` + from + `'`},
	} {
		show := storetest.HideFromRequests(t, rig.Database, hide.table, hide.row)
		for _, route := range routes {
			answer, before := read(route.path, member), first[member][route.path]
			same := answer.Code == ok && answer.Body.String() == before
			if status, reads := route.without[hide.table]; reads && (same || answer.Code != status) {
				t.Errorf("with its row of %s hidden from the role of requests, %s answers %d %s, want %d and another answer than %s", hide.table, route.path, answer.Code, answer.Body, status, before)
			} else if !reads && !same {
				t.Errorf("%s reads no row of %s, but with one hidden from the role of requests it answers %d %s, want %s", route.path, hide.table, answer.Code, answer.Body, before)
			}
		}
		show()
	}

	apitest.SeedSession(t, rig.Database, apitest.DirectSession, apitest.BrokerTestProject)
	post := apitest.SeedDirectPost(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "a mention of the direct post", `insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('comment', $1, 'mentions', 'comment', $2)`, citing, post)
	references := "/api/v1/issues/" + open + "/references"
	if answer := read(references, member); answer.Code != ok || !strings.Contains(answer.Body.String(), post) {
		t.Fatalf("the writer of the direct post %s reads %s: %d %s, want a link to it", post, references, answer.Code, answer.Body)
	}
	storetest.HideFromRequests(t, rig.Database, "comments",
		`id = '`+post+`' and current_query() like '%select c.id::text from comments c%and c.issue_key is null and c.artifact_id is null'`)
	if answer := read(references, member); answer.Code != ok || strings.Contains(answer.Body.String(), post) {
		t.Errorf("with the direct post %s hidden from the statement that keeps links to direct posts, %s answers %d %s, want no link to it", post, references, answer.Code, answer.Body)
	}
}
