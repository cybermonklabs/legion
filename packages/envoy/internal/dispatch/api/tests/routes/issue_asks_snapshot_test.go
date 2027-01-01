//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const noSuchIssue = "-999999"

func TestAnIssuesAskListReadsAccessAndRowsInOneSnapshot(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name    string
		limited bool
	}{{"a reader of some projects", true}, {"a reader of every project", false}} {
		for _, query := range []string{"", "?include=thread", "?include=mark", "?state=open&limit=1"} {
			t.Run(reader.name+" "+query, func(t *testing.T) {
				t.Parallel()
				hook := &afterStatement{}
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
				apitest.SeedSnapshotReader(t, rig.Database)
				if reader.limited {
					apitest.RequireTaken(t, "create a project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEALED", "name": "SEALED"}), http.StatusCreated)
					apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "SEALED")
				}
				issue := rig.Issue(t, apitest.PrivateTestProject, "Asked beside the change", nil)
				ask := rig.OpenAsk(t, issue)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				send := func(key, tag string) *httptest.ResponseRecorder {
					request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/asks"+query, nil, "", ""), apitest.SnapshotReader)
					if tag != "" {
						request.Header.Set("If-None-Match", tag)
					}
					return rig.Serve(request)
				}
				listed := send(issue, "")
				tag := listed.Header().Get("ETag")
				if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), ask) || tag == "" {
					t.Fatalf("control: %d %q %s, want 200 with the ask and a tag", listed.Code, tag, listed.Body)
				}
				alone := false
				hook.arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL")
				}, func(context.Context) { alone = true })
				if again := send(issue, ""); again.Code != http.StatusOK || again.Body.String() != listed.Body.String() {
					t.Errorf("the list once more: %d %s, want %s", again.Code, again.Body, listed.Body)
				}
				if same := send(issue, tag); same.Code != http.StatusNotModified {
					t.Errorf("the list by its tag: %d %s, want 304", same.Code, same.Body)
				}
				if alone {
					t.Error("the list read its caller's projects in a round trip of their own")
				}
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
				for _, sent := range []string{"", tag} {
					requireRefusedAsMissing(t, "the list after the change, by the tag "+sent, http.StatusNotFound,
						send(issue, sent), send(apitest.PrivateTestProject+noSuchIssue, sent), issue, apitest.PrivateTestProject+noSuchIssue)
				}
			})
		}
	}
}

func TestAnIssuesAskListRefusesAnUnseenIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	issue := rig.Issue(t, apitest.PrivateTestProject, "Asked behind the door", nil)
	rig.OpenAsk(t, issue)
	rig.MakePrivate(t)
	person := func(path string) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	}
	token := func(path string) *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	}
	for _, tc := range []struct {
		name, query string
		send        func(string) *httptest.ResponseRecorder
		status      int
	}{
		{"a person", "", person, http.StatusNotFound},
		{"a person with marks", "?include=mark", person, http.StatusNotFound},
		{"a person with threads", "?include=thread", person, http.StatusNotFound},
		{"a person with a wrong limit", "?limit=0", person, http.StatusBadRequest},
		{"a token of another project", "", token, http.StatusNotFound},
		{"a token of another project with threads", "?include=thread", token, http.StatusNotFound},
		{"a token of another project with a wrong limit", "?limit=0", token, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hidden, missing := tc.send("/api/v2/issues/"+issue+"/asks"+tc.query), tc.send("/api/v2/issues/"+apitest.PrivateTestProject+noSuchIssue+"/asks"+tc.query)
			requireRefusedAsMissing(t, "an unseen issue", tc.status, hidden, missing, issue, apitest.PrivateTestProject+noSuchIssue)
		})
	}
	own := rig.Issue(t, apitest.BrokerTestProject, "Asked in the token's project", nil)
	ask := rig.OpenAsk(t, own)
	for _, query := range []string{"", "?include=thread"} {
		if listed := token("/api/v2/issues/" + own + "/asks" + query); listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), ask) {
			t.Errorf("a token that lists one project, in that project%s: %d %s, want the ask", query, listed.Code, listed.Body)
		}
	}
	marks := "?include=mark"
	hidden, missing := token("/api/v2/issues/"+issue+"/asks"+marks), token("/api/v2/issues/"+apitest.PrivateTestProject+noSuchIssue+"/asks"+marks)
	requireRefusedAsMissing(t, "an unseen issue to a token that asks for marks", http.StatusForbidden, hidden, missing, issue, apitest.PrivateTestProject+noSuchIssue)
}
