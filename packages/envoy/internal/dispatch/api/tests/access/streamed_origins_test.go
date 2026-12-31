//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	streamedIssues    = "/api/v1/issues?project=" + apitest.BrokerTestProject
	streamedDocuments = "/api/v1/projects/" + apitest.BrokerTestProject + "/artifacts"
	lastDocument      = "tide-55"
)

var streamedAgents = []string{agentOfOpen, agentOnceInPrivate}

type sentBlocks struct {
	*httptest.ResponseRecorder
	reading func() bool
	ends    []int
	during  []bool
}

func (w *sentBlocks) FlushError() error {
	w.ends, w.during = append(w.ends, w.Body.Len()), append(w.during, w.reading())
	return nil
}

func (rig *originRig) fillStreamedLists(t *testing.T) {
	t.Helper()
	for index := range 56 {
		session := streamedAgents[index%len(streamedAgents)]
		apitest.RequireTaken(t, "write a document", rig.as(t, session, http.MethodPost, streamedDocuments,
			map[string]any{"name": fmt.Sprintf("tide-%02d.md", index), "content": "# The tide\n"}), http.StatusCreated)
		if index < 10 {
			apitest.CreatedIssue(t, "file an issue", rig.as(t, session, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.BrokerTestProject, "title": fmt.Sprintf("Read the tide %02d", index), "force": true}))
		}
	}
	(*api.ServerIssueStreamBlockSizeForTest(rig.Served)), (*api.ServerIssueStreamBlockCapForTest(rig.Served)) = 2, 2
	(*api.ServerIssueStreamRunForTest(rig.Served)) = 2
}

func (rig *originRig) sentToOutsider(t *testing.T, path string) *sentBlocks {
	t.Helper()
	sent := &sentBlocks{ResponseRecorder: httptest.NewRecorder(), reading: func() bool {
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

func TestAStreamedListHidesAgentsOriginsInEachBlockItSends(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	rig.fillStreamedLists(t)
	lists := []struct {
		path   string
		blocks int
		last   string
	}{{streamedIssues, 5, "Read the tide 09"}, {streamedDocuments, 2, lastDocument}}
	public := map[string]*sentBlocks{}
	for _, list := range lists {
		what := "while all is public, an outsider reads " + list.path
		public[list.path] = rig.sentToOutsider(t, list.path)
		requireSentInBlocks(t, what, public[list.path], list.blocks, list.last)
		requireOrigins(t, what, public[list.path].ResponseRecorder, streamedAgents, nil)
	}

	rig.MakePrivate(t)
	hidden := rig.readers()[0].hidden
	for _, list := range lists {
		what := "while a project is private, an outsider reads " + list.path
		sent := rig.sentToOutsider(t, list.path)
		requireSentInBlocks(t, what, sent, list.blocks, list.last)
		requireOrigins(t, what, sent.ResponseRecorder, streamedAgents, hidden)
		want := withoutOriginsOf(decodedAnswer(t, what, public[list.path].ResponseRecorder), hidden)
		if got := decodedAnswer(t, what, sent.ResponseRecorder); !reflect.DeepEqual(got, want) {
			t.Errorf("%s and gets %s, want the public answer without the origins of %v: %s", what, sent.Body, hidden, public[list.path].Body)
		}
	}

	now := url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, path := range []string{
		streamedIssues + "&limit=100", streamedIssues + "&as_of=" + now, streamedDocuments + "?as_of=" + now,
		"/api/v2/issues?project=" + apitest.BrokerTestProject, "/api/v2/projects/" + apitest.BrokerTestProject + "/artifacts",
	} {
		what := "an outsider reads " + path
		response := rig.readers()[0].send(t, path, "")
		apitest.RequireTaken(t, what, response, http.StatusOK)
		requireOrigins(t, what, response, streamedAgents, hidden)
	}
}

func TestAStreamedListHidesEveryOriginItCannotAskFor(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := newOriginRig(t, testserver.TestServerOptions{Logger: logger})
	rig.fillStreamedLists(t)
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "the mark of the filled pairs taken away", `alter table session_projects_filled rename to session_projects_filled_away`)
	everyone := slices.Sorted(maps.Keys(originTitles))
	for _, list := range []struct {
		path   string
		blocks int
		last   string
	}{{streamedIssues, 5, "Read the tide 09"}, {streamedDocuments, 2, lastDocument}} {
		what := "while the agents cannot be asked for, an outsider reads " + list.path
		mark := logged.Len()
		sent := rig.sentToOutsider(t, list.path)
		apitest.RequireTaken(t, what, sent.ResponseRecorder, http.StatusOK)
		requireSentInBlocks(t, what, sent, list.blocks, list.last)
		requireOrigins(t, what, sent.ResponseRecorder, streamedAgents, everyone)
		decodedAnswer(t, what, sent.ResponseRecorder)
		lines := strings.Count(logged.String()[mark:], "a block of a list leaves without the origins of agents")
		if lines < 1 || lines > len(everyone) || lines > len(sent.ends) {
			t.Errorf("%s: %d lines say that agents could not be asked for in %d blocks, want one for each block that names an agent of no block before it",
				what, lines, len(sent.ends)+1)
		}
	}
}

func TestTheTwoStreamedListsAloneHideOriginsByBlock(t *testing.T) {
	t.Parallel()
	var found []string
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		if route.Read.HidesOriginsByBlock {
			found = append(found, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(found)
	if want := []string{"GET /api/v1/issues", "GET /api/v1/projects/{key}/artifacts"}; !slices.Equal(found, want) {
		t.Errorf("the layer that hides agents' origins lets the answers of %v pass, want those of %v alone, since no other route hides them itself", found, want)
	}
}
