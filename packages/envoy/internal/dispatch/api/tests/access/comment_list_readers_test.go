//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type commentIDs []struct {
	ID string `json:"id"`
}

func (rows commentIDs) ids() []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.ID
	}
	return ids
}

type commentIDPage struct {
	Items commentIDs `json:"items"`
	Total int        `json:"total"`
}

type commentedIssue struct {
	key      string
	comments []string
}

func commentOnAnIssue(t *testing.T, rig *testserver.PrivateProjectRig, project, token string) commentedIssue {
	t.Helper()
	issue := commentedIssue{key: rig.Issue(t, project, "Paint the quay", nil)}
	path := "/api/v2/issues/" + issue.key + "/comments"
	first := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, path, map[string]any{"body": "Which colour?"}))
	issue.comments = []string{first, testserver.CreatedID(t, rig.Send(t, token, http.MethodPost, path, map[string]any{"body": "Green.", "reply_to": first}))}
	return issue
}

// TestTheCommentListAnswersEachCallerAsTheOlderAddress sends each kind of caller to an issue of a public project, to one of a private
// project and to one that does not exist, in each state of row security, and beside it to GET /api/v1/issues/{key}/comments. Both
// answer with the same status and the same comments, and a hidden issue is refused in the words for one that does not exist. The
// database role shows that the list ran as a request. At the end the comments are hidden from that role, and the list has none.
func TestTheCommentListAnswersEachCallerAsTheOlderAddress(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownDaemon, ownAgent        = "the private project's own daemon", "an outsider's agent that names the private project"
		nobodys                    = "a credential that names nobody"
		missing                    = apitest.PrivateTestProject + "-9999"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	public := commentOnAnIssue(t, rig, apitest.BrokerTestProject, apitest.ScopedToken)
	private := commentOnAnIssue(t, rig, apitest.PrivateTestProject, apitest.NamingToken)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	agent := apitest.LiveNamedToken(rig.Caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = outsider, outsider, []string{apitest.PrivateTestProject}
	rig.Broker.Says(ownDaemon, daemon)
	rig.Broker.Says(ownAgent, agent)
	rig.Broker.Says(nobodys, apitest.PersonlessAccountToken(rig.Caller.Jkt))
	testserver.AwaitBackgroundWrites(t, rig.Served)

	type caller struct {
		name            string
		get             func(path string) *httptest.ResponseRecorder
		public, private bool
	}
	person := func(name, login string, public, private bool) caller {
		return caller{name, func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}, public, private}
	}
	session := func(name, token string, public, private bool) caller {
		return caller{name, func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, path, nil)
		}, public, private}
	}
	full := []caller{
		person("a member of the private project", apitest.BrokerTestPerson, true, true),
		person("a full member who is not on its list", outsider, true, false),
		session("an agent for the public project", apitest.ScopedToken, true, false),
		session("an agent for the private project", apitest.NamingToken, true, true),
		session(ownDaemon, ownDaemon, true, true),
		session(ownAgent, ownAgent, true, false),
		session(nobodys, nobodys, true, false),
		{"the shared token", func(path string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, http.MethodGet, path, nil)
		}, true, false},
	}
	limited := []caller{
		person("a limited member of the private project", listed, false, true),
		person("a limited member of the public project", unlisted, true, false),
	}
	stranger := func(path string) *httptest.ResponseRecorder {
		return rig.Serve(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""))
	}
	list := func(issue string) string { return "/api/v2/comments?issue=" + issue }
	older := func(issue string) string { return "/api/v1/issues/" + issue + "/comments" }
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		answers := map[string]*httptest.ResponseRecorder{}
		issues := []string{missing, public.key, private.key}
		state.RequireRole(t, "the list", func() {
			for _, caller := range callers {
				for _, issue := range issues {
					answers[caller.name+issue] = caller.get(list(issue))
				}
			}
		})
		for _, caller := range callers {
			who := "while " + state.Name + ", " + caller.name
			gone := answers[caller.name+missing]
			apitest.RequireRefused(t, gone, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if before := caller.get(older(missing)); before.Code != gone.Code {
				t.Errorf("%s, at an issue that does not exist: %d, want %d as at the older address", who, gone.Code, before.Code)
			}
			for _, asked := range []struct {
				commentedIssue
				sees bool
			}{{public, caller.public}, {private, caller.private}} {
				answer, before := answers[caller.name+asked.key], caller.get(older(asked.key))
				if !asked.sees {
					if want := strings.ReplaceAll(gone.Body.String(), missing, asked.key); answer.Code != gone.Code || answer.Body.String() != want {
						t.Errorf("%s, at %s: %d %s, want %d %s", who, asked.key, answer.Code, answer.Body, gone.Code, want)
					}
					if before.Code != http.StatusNotFound {
						t.Errorf("%s, at %s: the older address answers %d %s, want 404", who, asked.key, before.Code, before.Body)
					}
					continue
				}
				if answer.Code != http.StatusOK || before.Code != http.StatusOK {
					t.Errorf("%s, at %s: %d %s, and the older address %d %s, want 200 of both", who, asked.key, answer.Code, answer.Body, before.Code, before.Body)
					continue
				}
				page, rows := apitest.DecodeBody[commentIDPage](t, answer), apitest.DecodeBody[commentIDs](t, before)
				if !slices.Equal(page.Items.ids(), asked.comments) || page.Total != len(asked.comments) || !slices.Equal(rows.ids(), asked.comments) {
					t.Errorf("%s, at %s: %v, %d in all, and the older address %v, want %v of both", who, asked.key, page.Items.ids(), page.Total, rows.ids(), asked.comments)
				}
			}
		}
		for _, issue := range issues {
			if answer, before := stranger(list(issue)), stranger(older(issue)); answer.Code != http.StatusUnauthorized || before.Code != answer.Code {
				t.Errorf("while %s, without a sign-in, at %s: %d %s, and the older address %d, want 401 of both", state.Name, issue, answer.Code, answer.Body, before.Code)
			}
		}
	})

	storetest.HideFromRequests(t, rig.Database, "comments", `issue_key = '`+public.key+`'`)
	page := apitest.DecodeBody[commentIDPage](t, full[0].get(list(public.key)))
	if len(page.Items) != 0 || page.Total != 0 {
		t.Errorf("with the comments hidden from the role of requests, the list has %v, %d in all, want none", page.Items.ids(), page.Total)
	}
}

// TestTheCommentListJudgesItsReaderWithTheRowsItReads makes the project private while a request reads what its reader sees: the list
// is refused, and gives neither the comments from before nor the one that came with the change.
func TestTheCommentListJudgesItsReaderWithTheRowsItReads(t *testing.T) {
	t.Parallel()
	const project = "VAULT"
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.CreateTestProject(t, writer, project)
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Release checklist"}, "alice")).Key
	write := func(body string) {
		t.Helper()
		testserver.CreatedID(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": body}, "alice"))
	}
	write("Written before.")
	address := "/api/v2/comments?issue=" + issue
	if before := apitest.DispatchRequest(t, writer, http.MethodGet, address, nil, "bob"); before.Code != http.StatusOK || !strings.Contains(before.Body.String(), "Written before.") {
		t.Fatalf("while the project is open: %d %s, want the comment", before.Code, before.Body)
	}
	commits.Arm(func() {
		write("Written after.")
		testserver.MakeMessageProjectPrivate(t, deps)
	})
	response := apitest.DispatchRequest(t, reader, http.MethodGet, address, nil, "bob")
	if !commits.Fired() {
		t.Fatal("the project did not change while the list read what its reader sees")
	}
	if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "Written") {
		t.Errorf("the list gives %d %s, want 404 and no comment", response.Code, response.Body)
	}
}
