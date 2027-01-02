//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheListOfArtifactsAnswersTheSameInEachStateOfRowSecurity lists the documents of a public project and of
// a private one beside a request pool: with row security off, with it off and a member limited, and with it on.
// Each caller gets the same answers in all three, now and at a past time, and a hidden document answers as one
// that does not exist. At the end the rows that the handler reads are hidden from the role of requests, one
// table after the other, and each is gone from the answer, which keeps the text and what it tells of the text.
func TestTheListOfArtifactsAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		missingProject             = "NOSUCH"
		texts                      = "&include=text,blocks"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Files:    filestest.NewMemory(),
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	type document struct{ project, issue, id, words string }
	store := func(project, words string) document {
		issue := rig.Issue(t, project, "An issue with a document", nil)
		id := testserver.CreateIssueDocument(t, rig.Handler, issue, "notes.md", "# Notes\n\n"+words+"\n\n"+apitest.QuestionBlockText("gate", "Which gate?")).ID
		apitest.RequireTaken(t, "a comment on a block", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Is that so?", "anchor": map[string]any{"artifact": "notes-md", "quote": words}}, apitest.BrokerTestPerson), http.StatusCreated)
		return document{project, issue, id, words}
	}
	public, private := store(apitest.BrokerTestProject, "The gate opens at nine."), store(apitest.PrivateTestProject, "The gate closes at five.")
	testserver.AwaitSettledDocuments(t, rig.Database)
	for _, restored := range []document{public, private} {
		apitest.MarkDeleted(t, rig.Database, restored.id, 1)
		apitest.UnmarkDeleted(t, rig.Database, restored.id)
	}
	past := "&as_of=" + url.QueryEscape(databaseTime(t, rig.Database))
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")

	type caller struct {
		login           string
		public, private bool
	}
	full := []caller{{apitest.BrokerTestPerson, true, true}, {outsider, true, false}}
	limited := []caller{{listed, false, true}, {unlisted, true, false}}
	list := func(login, query string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts?"+query, nil, login)
	}
	missing := strings.NewReplacer(public.issue, missingProject+"-1", private.issue, missingProject+"-1", public.project, missingProject,
		private.project, missingProject, public.id, uuid.NewString(), private.id, uuid.NewString())

	first := map[string]string{}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	}, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = append(callers[:len(callers):len(callers)], limited...)
		}
		state.RequireRole(t, "the list of artifacts", func() {
			for _, caller := range callers {
				for _, held := range []struct {
					document
					sees bool
				}{{public, caller.public}, {private, caller.private}} {
					const asked = "&include=text,blocks,questions"
					for _, owner := range []string{"issue=" + held.issue, "project=" + held.project, "ids=" + held.id, "source=artifact:" + held.id} {
						queries := []string{owner + texts, owner + "&include=blocks" + past}
						if strings.HasPrefix(owner, "source=") {
							queries = []string{owner + asked}
						}
						for _, query := range queries {
							who := "while " + state.Name + ", " + caller.login + " at " + query
							answer := list(caller.login, query)
							body := answer.Body.String()
							if key := caller.login + " " + query; first[key] == "" {
								first[key] = body
							} else if body != first[key] {
								t.Errorf("%s: answered %d %s, want the answer of the first state: %s", who, answer.Code, body, first[key])
							}
							if !held.sees {
								gone := list(caller.login, missing.Replace(query))
								if got := missing.Replace(body); answer.Code != gone.Code || got != missing.Replace(gone.Body.String()) {
									t.Errorf("%s: answered %d %s, want what one that does not exist answers: %d %s", who, answer.Code, got, gone.Code, gone.Body)
								}
								continue
							}
							now := !strings.HasSuffix(query, past)
							whole := strings.Contains(body, held.words) && strings.Contains(body, `"comments":1`) && strings.Contains(body, `"delete_count":1`)
							if strings.HasSuffix(query, asked) {
								whole = whole && strings.Contains(body, `"question_block_id":"gate"`)
							}
							if answer.Code != http.StatusOK || !strings.Contains(body, held.id) || now && !whole {
								t.Errorf("%s: answered %d %s, want the document, and now its text and its counts too", who, answer.Code, body)
							}
						}
					}
				}
			}
		})
	})

	member := apitest.BrokerTestPerson
	query := "ids=" + public.id + texts
	if body := list(member, query).Body.String(); !strings.Contains(body, `"latest_version":1`) {
		t.Fatalf("with no row hidden: answered %s, want the newest version of the document", body)
	}
	questions := "include=questions&source=artifact:" + public.id
	if body := list(member, questions).Body.String(); !strings.Contains(body, `"question_block_id":"gate"`) {
		t.Fatalf("with no row hidden: answered %s, want the question of the text", body)
	}
	storetest.HideFromRequests(t, rig.Database, "asks", `issue_key = '`+public.issue+`'`)
	if body := list(member, questions).Body.String(); !strings.Contains(body, public.id) || !strings.Contains(body, `"questions":[]`) {
		t.Errorf("with the document's asks hidden from the role of requests: answered %s, want the document with no question", body)
	}
	for _, hidden := range []struct{ table, rows, gone string }{
		{"artifact_deletions", `artifact_id = '` + public.id + `'`, `"delete_count":1`},
		{"artifact_versions", `artifact_id = '` + public.id + `'`, `"latest_version":1`},
	} {
		storetest.HideFromRequests(t, rig.Database, hidden.table, hidden.rows)
		answer := list(member, query)
		if body := answer.Body.String(); answer.Code != http.StatusOK || strings.Contains(body, hidden.gone) || !strings.Contains(body, public.words) || !strings.Contains(body, `"version":1`) || !strings.Contains(body, `"comments":1`) {
			t.Errorf("with the document's rows of %s hidden from the role of requests: answered %d %s, want no %s, and still the text, "+
				"its version and the count of its comments, which the server reads as the tables' owner for all readers", hidden.table, answer.Code, body, hidden.gone)
		}
	}
	storetest.HideFromRequests(t, rig.Database, "artifacts", `id = '`+public.id+`'`)
	if listed := apitest.DecodeBody[artifactsListed](t, list(member, query)); listed.Total != 0 || len(listed.Items) != 0 {
		t.Errorf("with the document hidden from the role of requests: answered %+v, want the empty list", listed)
	}
	if body := list(member, questions).Body.String(); !strings.Contains(body, `"artifact":null,"code":"ARTIFACT_NOT_FOUND"`) {
		t.Errorf("with the document hidden from the role of requests: a text of it answered %s, want ARTIFACT_NOT_FOUND", body)
	}
	storetest.HideFromRequests(t, rig.Database, "issues", `key = '`+public.issue+`'`)
	apitest.RequireRefused(t, list(member, "issue="+public.issue), http.StatusNotFound, "ISSUE_NOT_FOUND")
	storetest.HideFromRequests(t, rig.Database, "projects", `key = '`+public.project+`'`)
	apitest.RequireRefused(t, list(member, "project="+public.project), http.StatusNotFound, "PROJECT_NOT_FOUND")
}
