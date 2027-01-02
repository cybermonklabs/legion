//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestIssueReadsAnswerTheSameInEachStateOfRowSecurity reads the constraints, coverage, decisions, proposed nodes and summary of a
// public issue beside a request pool: with row security off, with it off and a member limited, and with it on. The issue has one
// child in its own project and one in a private project. A full member gets the same answers in all three states. A limited member
// of the public project gets, to the byte, what a full member outside the private project gets, but for the title of the session
// that decided: no project holds that session, so the policy hides its title from a limited member. A limited member of the
// private project gets what an issue that nobody holds answers. Then the private project's nodes and links are hidden from the
// role of requests, and nobody outside that project gets another answer: none rests on a row that its reader may not see. At the
// end the rows that the routes read are hidden from that role, table by table, and what each route answered from them is gone: none
// of it was read as the owner. The rows of people are hidden from it all the while, so no answer may rest on a request's own read
// of them.
func TestIssueReadsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		member, outsider = apitest.BrokerTestPerson, apitest.UnlistedPerson
		inPublic         = "dave@example.com"
		inPrivate        = "carol@example.com"
		unheld           = apitest.BrokerTestProject + "-999"
		issueTitle       = "An issue that decides"
		decided          = "One store for every answer"
		proposedWords    = "A reader names the store"
		sessionTitle     = "The agent that decided"
		standard         = "RFC 9110"
		asked            = `"open_questions":[{`
		oneCheck         = `"checks":1`
		twoChecks        = `"checks":2`
		requirement      = `"block_id":"r1"`
		personToken      = "a-token-scoped-to-its-person"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	rig.Broker.Says(personToken, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	open := rig.Issue(t, apitest.BrokerTestProject, issueTitle, map[string]any{
		"spec": "# Spec\n\n:::requirement{#r1}\nThe store keeps each answer.\n:::\n\n:::requirement{#r2}\n" + proposedWords + ".\n:::\n\n" +
			"::::ask{#q1 urgency=\"med\" multiple=\"false\"}\nIs one store enough?\n\n- Yes: It is.\n- No: It is not.\n::::\n",
	})
	child := rig.Issue(t, apitest.BrokerTestProject, "A child in the public project", map[string]any{"parent": open})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A child in the private project", map[string]any{"parent": open})
	for _, under := range []string{child, hidden} {
		testserver.CreateIssueDocument(t, rig.Handler, under, "verification.md",
			":::check{#c1 serves=\"dispatch://"+open+"/spec#b-r1\" surface=\"api\" run=\"go test ./x\"}\nThe read succeeds.\n:::\n")
	}
	apitest.RequireTaken(t, "decide on "+open, rig.Send(t, personToken, http.MethodPost, "/api/v1/issues/"+open+"/artifacts", map[string]any{
		"name":  "choices.md",
		"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession, "origin": map[string]any{"session_title": sessionTitle}},
		"content": "# Choices\n\n::::decision{#d1 shaped=\"dispatch://" + open + "/spec#b-r1\"}\n" + decided + "[^1].\n\n" +
			":::reading{#g1}\nThe agent reads it as one store.\n\nIt holds for each answer.\n:::\n::::\n\n[^1]: The simplest storage.\n",
	}), http.StatusCreated)
	post := func(path string, body map[string]any, want int) {
		t.Helper()
		apitest.RequireTaken(t, "post "+path, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+open+path, body), want)
	}
	post("/constraints", map[string]any{"standard": standard, "reference": "section 9.2.2"}, http.StatusCreated)
	post(apitest.NodePath("dispatch://"+open+"/spec#b-r2", "state"), map[string]any{"state": graphstore.StateProposed}, http.StatusOK)
	testserver.AwaitSettledDocuments(t, rig.Database)

	v1, v2 := "/api/v1/issues/"+open, "/api/v2/issues/"+open
	routes := []struct {
		path            string
		public, private string
	}{
		{v1 + "/constraints", standard, ""},
		{v2 + "/constraints", standard, ""},
		{v1 + "/coverage", oneCheck, twoChecks},
		{v2 + "/coverage", oneCheck, twoChecks},
		{v1 + "/decisions", decided, ""},
		{v1 + "/decisions?view=spec-marks", decided, ""},
		{v2 + "/decisions?include=entries,open_questions", decided, ""},
		{v2 + "/decisions?view=spec-marks", decided, ""},
		{v1 + "/proposed", proposedWords, ""},
		{v2 + "/nodes?state=proposed", proposedWords, ""},
		{v1 + "/summary", issueTitle, ""},
	}
	read := func(path, login string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
		request.Header.Set("Dispatch-Trees", "1")
		return rig.Serve(request)
	}
	first := map[string]map[string]string{member: {}, outsider: {}}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", apitest.BrokerTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", apitest.PrivateTestProject)
	}
	untitled := func(answer string) string { return strings.ReplaceAll(answer, `,"title":"`+sessionTitle+`"`, "") }
	storetest.HideFromRequests(t, rig.Database, "people", "true")
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, route := range routes {
			state.RequireRole(t, route.path, func() {
				for _, login := range []string{member, outsider} {
					answer := read(route.path, login)
					body := answer.Body.String()
					apitest.RequireTaken(t, login+" reads "+route.path+" while "+state.Name, answer, http.StatusOK)
					if before, known := first[login][route.path]; !known {
						first[login][route.path] = body
						if login == outsider && !strings.Contains(body, route.public) || route.private != "" && strings.Contains(body, route.private) != (login == member) {
							t.Errorf("%s reads %s: %s", login, route.path, body)
						}
					} else if body != before {
						t.Errorf("%s reads %s while %s: %s, want %s", login, route.path, state.Name, body, before)
					}
				}
				if !state.Policies {
					return
				}
				want := untitled(first[outsider][route.path])
				if answer := read(route.path, inPublic); answer.Code != http.StatusOK || answer.Body.String() != want {
					t.Errorf("a limited member of the public project reads %s while %s: %d %s, want what a full member outside the private one gets, without the title of the session, %s",
						route.path, state.Name, answer.Code, answer.Body, want)
				}
				missing := read(strings.Replace(route.path, open, unheld, 1), inPrivate)
				if missing.Code != http.StatusNotFound {
					t.Errorf("%s of an issue that nobody holds, while %s: %d %s, want 404", route.path, state.Name, missing.Code, missing.Body)
				}
				if answer := read(route.path, inPrivate); answer.Code != missing.Code || strings.ReplaceAll(answer.Body.String(), open, unheld) != missing.Body.String() {
					t.Errorf("a limited member of the private project reads %s while %s: %d %s, want what an issue that nobody holds answers, %d %s",
						route.path, state.Name, answer.Code, answer.Body, missing.Code, missing.Body)
				}
			})
		}
	})

	ofPrivate := ` like '` + apitest.PrivateTestProject + `-%'`
	for _, hiding := range []struct{ table, private, also, gone string }{
		{"graph_tuples", `(from_id` + ofPrivate + ` or to_id` + ofPrivate + `)`, "", ""},
		{"graph_nodes", `id` + ofPrivate, ` or kind = '` + graphstore.KindConstraint + `'`, "/constraints"},
	} {
		var held int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from `+hiding.table+` where `+hiding.private).Scan(&held); err != nil || held == 0 {
			t.Fatalf("%s holds %d rows of the private project: %v", hiding.table, held, err)
		}
		storetest.HideFromRequests(t, rig.Database, hiding.table, hiding.private+hiding.also)
		for _, route := range routes {
			for login, want := range map[string]string{outsider: first[outsider][route.path], inPublic: untitled(first[outsider][route.path])} {
				answer := read(route.path, login)
				body := answer.Body.String()
				if hiding.gone != "" && strings.HasSuffix(route.path, hiding.gone) {
					if strings.Contains(body, route.public) {
						t.Errorf("with the constraints hidden from the role of requests, %s still answers %q: %s", route.path, route.public, body)
					}
				} else if answer.Code != http.StatusOK || body != want {
					t.Errorf("with the private project's rows of %s hidden from the role of requests, %s reads %s: %d %s, want %s",
						hiding.table, login, route.path, answer.Code, body, want)
				}
			}
		}
	}

	for _, hiding := range []struct {
		table, rows string
		gone        map[string]string
	}{
		{"asks", `issue_key = '` + open + `'`, map[string]string{v1 + "/decisions": asked, v2 + "/decisions?include=entries,open_questions": asked}},
		{"session_titles", `session_id = '` + apitest.BrokerTestSession + `'`, map[string]string{
			v1 + "/decisions": sessionTitle, v1 + "/decisions?view=spec-marks": sessionTitle, v2 + "/decisions?include=entries,open_questions": sessionTitle,
		}},
		{"issues", `key in ('` + open + `', '` + child + `')`, map[string]string{v1 + "/coverage": twoChecks, v2 + "/coverage": twoChecks, v1 + "/summary": issueTitle}},
		{"artifacts", `issue_key = '` + open + `'`, map[string]string{
			v1 + "/coverage": requirement, v2 + "/coverage": requirement, v1 + "/decisions": decided, v1 + "/decisions?view=spec-marks": decided,
			v2 + "/decisions?include=entries,open_questions": decided, v2 + "/decisions?view=spec-marks": decided,
			v1 + "/proposed": proposedWords, v2 + "/nodes?state=proposed": proposedWords,
		}},
	} {
		storetest.HideFromRequests(t, rig.Database, hiding.table, hiding.rows)
		for path, words := range hiding.gone {
			if !strings.Contains(first[member][path], words) {
				t.Errorf("%s never answered %q: %s", path, words, first[member][path])
			}
			if answer := read(path, member); strings.Contains(answer.Body.String(), words) {
				t.Errorf("with the rows of %s hidden from the role of requests, %s still answers %q: %s", hiding.table, path, words, answer.Body)
			}
		}
	}
}
