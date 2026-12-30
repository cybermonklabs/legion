//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestOpenAsksAtACutLeaveOutAQuestionBeforeItsIssue: an issue without a state event at the cut does not exist there. A
// session's open questions at that cut neither list nor count its question on that issue, and keep the one on a document.
func TestOpenAsksAtACutLeaveOutAQuestionBeforeItsIssue(t *testing.T) {
	t.Parallel()
	const project = "ASOB"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	document := testserver.CreateProjectDocument(t, world.Handler, project, "Runbook", "# Runbook\n")
	ask := func(owner string) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, owner+"/asks", map[string]any{"question": "Which way?"})).ID
	}
	onDocument := ask("/api/v1/artifacts/" + document.ID)
	target := "/api/v1/asks/open?author_session=" + apitest.AsOfAgentSession + "&since=" + url.QueryEscape(takeCut().Time().Format(time.RFC3339Nano))
	onIssue := ask("/api/v1/issues/" + world.Issue)
	cut := takeCut()
	apitest.SeedExec(t, world.Served.Deps.System, "date the issue's states after the cut", `
		update events set created_at = clock_timestamp() where issue_key = $1 and type = any($2)`, world.Issue, asof.IssueStateTypes())

	for _, read := range []struct {
		when, target string
		want         []string
		openedSince  bool
	}{
		{"now", target, []string{onDocument, onIssue}, true},
		{"at the cut", testserver.WithAsOf(t, target, cut), []string{onDocument}, false},
	} {
		response := apitest.SessionRequest(t, world.Handler, http.MethodGet, read.target, nil)
		apitest.RequireTaken(t, "list the session's open questions "+read.when, response, http.StatusOK)
		open := apitest.DecodeBody[struct {
			Asks        []model.Ask `json:"asks"`
			Count       int         `json:"count"`
			OpenedSince bool        `json:"opened_since"`
		}](t, response)
		var listed []string
		for _, ask := range open.Asks {
			listed = append(listed, ask.ID)
		}
		slices.Sort(listed)
		slices.Sort(read.want)
		if !slices.Equal(listed, read.want) || open.Count != len(read.want) || open.OpenedSince != read.openedSince {
			t.Errorf("%s the session's open questions are %v, count %d, opened since the first %t; want %v and %t",
				read.when, listed, open.Count, open.OpenedSince, read.want, read.openedSince)
		}
	}
}

// TestPastReadsLeaveOutAQuestionBeforeItsDocument: a document created after the cut does not exist there. No list of open
// questions at that cut holds the question on it, and each keeps the question on a document from before the cut. The
// questions name their person and are listed by session: without its document a question has no project and no default person.
func TestPastReadsLeaveOutAQuestionBeforeItsDocument(t *testing.T) {
	t.Parallel()
	const project = "ASOD"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	ask := func(name string) (document, id string) {
		t.Helper()
		document = testserver.CreateProjectDocument(t, world.Handler, project, name, "# "+name+"\n").ID
		return document, apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{"question": "Which way?", "asked_of": "alice"})).ID
	}
	_, kept := ask("Runbook")
	later, early := ask("Handbook")
	cut := takeCut()
	apitest.SeedExec(t, world.Served.Deps.System, "date the document after the cut", `update artifacts set created_at = clock_timestamp() where id = $1`, later)

	requireLists := func(state string) {
		t.Helper()
		for _, target := range []string{"/api/v1/inbox", "/api/v2/me/inbox", "/api/v1/asks/open?author_session=" + apitest.AsOfAgentSession} {
			for _, read := range []struct {
				target string
				early  bool
			}{{target, true}, {testserver.WithAsOf(t, target, cut), false}} {
				response := apitest.DispatchRequest(t, world.Handler, http.MethodGet, read.target, nil, "alice")
				apitest.RequireTaken(t, "GET "+read.target, response, http.StatusOK)
				body := response.Body.String()
				if !strings.Contains(body, kept) || strings.Contains(body, early) != read.early {
					t.Errorf("%s, GET %s lists the question on the older document %t and the one before its document %t, want true and %t",
						state, read.target, strings.Contains(body, kept), strings.Contains(body, early), read.early)
				}
			}
		}
	}
	requireLists("as released")
	storetest.TurnRowSecurityOn(t, world.Served.Deps.System)
	requireLists("with row security on")
}
