//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	streamedIssues    = "/api/v1/issues?project=" + apitest.BrokerTestProject
	streamedDocuments = "/api/v1/projects/" + apitest.BrokerTestProject + "/artifacts"
	documentUploads   = "/api/v2/projects/" + apitest.BrokerTestProject + "/artifacts"
	agentOfGauge      = "session-of-gauge-0001"
	gaugeTitle        = "gauge reading"
	unansweredBlock   = "a block of a list leaves without the origins of agents"
)

var (
	pagedAgents    = []string{agentOfOpen, agentOnceInPrivate}
	streamedAgents = []string{agentOfOpen, agentOnceInPrivate, agentOfBoth}
	streamedLists  = []struct {
		path   string
		blocks int
		last   string
	}{{streamedIssues, 5, "Read the tide 09"}, {streamedDocuments, 2, "tide-55"}}
)

type sentBlocks struct {
	*httptest.ResponseRecorder
	reading func() bool
	flushed func(string)
	ends    []int
	during  []bool
}

func (w *sentBlocks) FlushError() error {
	w.ends, w.during = append(w.ends, w.Body.Len()), append(w.during, w.reading())
	w.flushed(w.Body.String())
	return nil
}

func (rig *originRig) fillStreamedLists(t *testing.T) {
	t.Helper()
	apitest.RequireTaken(t, "write the log", rig.as(t, agentOfOpen, http.MethodPost, documentUploads,
		map[string]any{"name": "log.md", "content": "# The log\n"}), http.StatusCreated)
	apitest.SeedExec(t, rig.Database, "the private project of the gauge's agent",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, agentOfGauge, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "a history of the log that goes past its first page", `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select a.id, n, '# The log', case when n = 300 then jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text,
			'origin', jsonb_build_object('session_title', $3::text, 'cwd', '/srv/gauge'))) else jsonb_build_array(a.created_by) end, a.created_at
		from artifacts a cross join generate_series(2, 300) n where a.project_key = $1 and a.name = 'log.md'
	`, apitest.BrokerTestProject, agentOfGauge, gaugeTitle)
	for index := range 56 {
		session := pagedAgents[index%len(pagedAgents)]
		apitest.RequireTaken(t, "write a document", rig.as(t, session, http.MethodPost, documentUploads,
			map[string]any{"name": fmt.Sprintf("tide-%02d.md", index), "content": "# The tide\n"}), http.StatusCreated)
		if index >= 8 {
			session = agentOfBoth
		}
		if index < 10 {
			apitest.CreatedIssue(t, "file an issue", rig.as(t, session, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.BrokerTestProject, "title": fmt.Sprintf("Read the tide %02d", index), "force": true}))
		}
	}
	(*api.ServerIssueStreamBlockSizeForTest(rig.Served)), (*api.ServerIssueStreamBlockCapForTest(rig.Served)) = 2, 2
	(*api.ServerIssueStreamRunForTest(rig.Served)) = 2
}

func (rig *originRig) sentToOutsider(t *testing.T, path string, flushed func(string)) *sentBlocks {
	t.Helper()
	sent := &sentBlocks{ResponseRecorder: httptest.NewRecorder(), flushed: flushed, reading: func() bool {
		var open int
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select count(*) from pg_stat_activity where datname = current_database() and state = 'idle in transaction'`).Scan(&open); err != nil {
			t.Errorf("count the open snapshots: %v", err)
		}
		return open > 0
	}}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	request.Header.Set("X-Dispatch-User", apitest.UnlistedPerson)
	rig.Handler.ServeHTTP(sent, request)
	return sent
}

func requireSentInBlocks(t *testing.T, what string, sent *sentBlocks, blocks int, last string) {
	t.Helper()
	if len(sent.ends) < blocks-1 {
		t.Fatalf("%s: %d blocks left before the end, want at least %d", what, len(sent.ends), blocks-1)
	}
	first := sent.Body.String()[:sent.ends[0]]
	if !sent.during[0] || strings.Contains(first, last) || !strings.Contains(sent.Body.String(), last) {
		t.Errorf("%s: the first block left while the list was read: %t, and it holds %d of %d bytes, want it to leave before %q is read",
			what, sent.during[0], len(first), sent.Body.Len(), last)
	}
}

func withoutAuthor(value any, session string) any {
	switch value := value.(type) {
	case []any:
		for _, each := range value {
			withoutAuthor(each, session)
		}
	case map[string]any:
		for name, member := range value {
			if authors, listed := member.([]any); listed && name == "authors" {
				value[name] = slices.DeleteFunc(authors, func(author any) bool { return author.(map[string]any)["id"] == session })
				continue
			}
			withoutAuthor(member, session)
		}
	}
	return value
}

func requirePublicWithoutHidden(t *testing.T, what string, sent, public *sentBlocks, hidden []string) {
	t.Helper()
	want := withoutOriginsOf(decodedAnswer(t, what, public.ResponseRecorder), append(slices.Clone(hidden), agentOfGauge))
	want = withoutAuthor(want, agentNamingPrivate)
	if got := decodedAnswer(t, what, sent.ResponseRecorder); !reflect.DeepEqual(got, want) {
		t.Errorf("%s and gets %s, want the public answer without the origins of %v and %s, and without %s as an author: %s",
			what, sent.Body, hidden, agentOfGauge, agentNamingPrivate, public.Body)
	}
}

func TestAStreamedListHidesAgentsOriginsInEachBlockItSends(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	rig.fillStreamedLists(t)
	public := map[string]*sentBlocks{}
	for _, list := range streamedLists {
		what := "while all is public, an outsider reads " + list.path
		public[list.path] = rig.sentToOutsider(t, list.path, func(string) {})
		requireSentInBlocks(t, what, public[list.path], list.blocks, list.last)
		requireOrigins(t, what, public[list.path].ResponseRecorder, streamedAgents, nil)
	}
	if !strings.Contains(public[streamedDocuments].Body.String(), gaugeTitle) {
		t.Fatalf("while all is public, no version in the documents names %q: %s", gaugeTitle, public[streamedDocuments].Body)
	}

	rig.MakePrivate(t)
	hidden := rig.readers()[0].hidden
	for _, list := range streamedLists {
		what := "while a project is private, an outsider reads " + list.path
		sent := rig.sentToOutsider(t, list.path, func(string) {})
		requireSentInBlocks(t, what, sent, list.blocks, list.last)
		requireOrigins(t, what, sent.ResponseRecorder, streamedAgents, hidden)
		requirePublicWithoutHidden(t, what, sent, public[list.path], hidden)
	}

	now := url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, path := range []string{
		streamedIssues + "&limit=100", streamedIssues + "&as_of=" + now, streamedDocuments + "?as_of=" + now,
		"/api/v2/issues?project=" + apitest.BrokerTestProject, "/api/v2/projects/" + apitest.BrokerTestProject + "/artifacts",
	} {
		what := "an outsider reads " + path
		response := rig.readers()[0].send(t, path, "")
		apitest.RequireTaken(t, what, response, http.StatusOK)
		requireOrigins(t, what, response, pagedAgents, hidden)
	}
}

func TestAStreamedListHidesEveryOriginItCannotAskFor(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := newOriginRig(t, testserver.TestServerOptions{Logger: logger})
	rig.fillStreamedLists(t)
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "the mark of the filled pairs taken away", `alter table session_projects_filled rename to session_projects_filled_away`)
	for _, list := range streamedLists {
		what := "while the agents cannot be asked for, an outsider reads " + list.path
		mark, asked := logged.Len(), rig.failing.Asked.Load()
		sent := rig.sentToOutsider(t, list.path, func(string) {})
		requireOneUnanswered(t, what, sent, list.blocks, list.last, logged.String()[mark:], rig.failing.Asked.Load()-asked)
		requireOrigins(t, what, sent.ResponseRecorder, streamedAgents, streamedAgents)
	}
}

func TestAStreamedListKeepsWhatItKnowsOnceItCannotAsk(t *testing.T) {
	t.Parallel()
	for _, list := range streamedLists {
		t.Run(list.last, func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			rig := newOriginRig(t, testserver.TestServerOptions{Logger: logger})
			rig.fillStreamedLists(t)
			public := rig.sentToOutsider(t, list.path, func(string) {})
			rig.MakePrivate(t)
			what := "while no agent can be asked for after the first ones, an outsider reads " + list.path
			mark := logged.Len()
			sent := rig.sentToOutsider(t, list.path, func(body string) {
				if strings.Contains(body, agentOfOpen) {
					rig.failing.Passes = 0
				}
			})
			requireOneUnanswered(t, what, sent, list.blocks, list.last, logged.String()[mark:], rig.failing.Failed.Load())
			requirePublicWithoutHidden(t, what, sent, public, rig.readers()[0].hidden)
		})
	}
}

func requireOneUnanswered(t *testing.T, what string, sent *sentBlocks, blocks int, last, logged string, failed int32) {
	t.Helper()
	requireSentInBlocks(t, what, sent, blocks, last)
	decodedAnswer(t, what, sent.ResponseRecorder)
	if strings.Contains(sent.Body.String(), gaugeTitle) {
		t.Errorf("%s, and a version names %q", what, gaugeTitle)
	}
	if lines := strings.Count(logged, unansweredBlock); lines != 1 {
		t.Errorf("%s: %d lines say that agents could not be asked for, want one for the whole list: %s", what, lines, logged)
	}
	if failed != 1 {
		t.Errorf("%s: %d questions for the agents failed, want one for the whole list", what, failed)
	}
}
