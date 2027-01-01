//go:build testhooks

package issuelists_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiMoveIssues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func TestAStreamedListingOutlivesTheDefaultFromItsStart(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const issues = 30
	seedSmallStreamIssues(t, database, "RDL", issues)
	setIssueStreamBlockSize(served, 10)
	setIssueStreamBound(served, 10*time.Second)
	setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
		if fetch > 2 {
			return nil
		}
		pause := time.NewTimer(apitest.ApiReadBound + apitest.ApiReadBound/2)
		defer pause.Stop()
		select {
		case <-pause.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound, Whole: listingAnswerWhole}})
	answer := apitest.ReadThroughBoundary(t, server, http.MethodGet, "/api/v1/issues?project=RDL")
	var listed []displaymodel.IssueSummary
	if answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &listed) != nil || len(listed) != issues {
		t.Fatalf("a listing whose first fetches outlive the default answered %d with %d bytes after %s, want all %d issues", answer.Status, len(answer.Body), answer.Took, issues)
	}
	if answer.Took < 3*apitest.ApiReadBound {
		t.Fatalf("the paced listing took %s, under three defaults, so it does not show the declaration", answer.Took)
	}
}

func TestAStreamedListingTakesLongerThanTheDefaultForItsRosterAndAgainForItsFirstFetch(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-read-bounds", "read-bounds")
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: statements, EnvoyURL: testserver.RosterListenerURL(t, roster)})
	const issues, slow = 12, 25 * time.Second
	seedSmallStreamIssues(t, database, "RDL", issues)
	apitest.SeedExec(t, database, "route the issues", `update issues set route = 'role:read-bounds' where project_key = 'RDL'`)
	setIssueStreamBound(served, time.Minute)
	setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
		if fetch == 1 {
			statements.Clock.Advance(slow)
		}
		return nil
	})
	response := statements.Read(t, handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues?project=RDL&route_status=live", nil, "alice"),
		map[string]time.Duration{"left join route_roster r": slow})
	var listed []displaymodel.IssueSummary
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &listed) != nil || len(listed) != issues {
		t.Fatalf("a listing whose roster read and first fetch take %s each answered %d %s, want all %d issues", slow, response.Code, response.Body.String(), issues)
	}
}

func TestAStreamedArtifactListingOutlivesTheDefaultFromItsStart(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: statements})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RDA", "name": "Read bounds"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project: %d %s", created.Code, created.Body.String())
	}
	document := testserver.CreateProjectDocument(t, handler, "RDA", "Design notes", "# Design notes\n")
	const bound = time.Minute
	setIssueStreamBound(served, bound)
	response := statements.Read(t, handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/projects/RDA/artifacts", nil, "alice"),
		map[string]time.Duration{"declare project_artifact_stream": bound})
	if response.Code != http.StatusOK {
		t.Fatalf("an artifact listing whose first batch takes %s answered %d %s, want 200", bound, response.Code, response.Body.String())
	}
	if listed := apitest.DecodeBody[[]model.Artifact](t, response); len(listed) != 1 || listed[0].ID != document.ID {
		t.Fatalf("the slow artifact listing holds %+v, want the project's one document", listed)
	}
}

func TestThePersonLookupOfAPinnedListingTakesNoneOfTheStreamsBound(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: statements})
	const bound = time.Minute
	setIssueStreamBound(served, bound)
	setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
		if fetch == 1 {
			statements.Clock.Advance(bound)
		}
		return nil
	})
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues?pinned=true&session=pinned-reader", nil, "")
	request.Header.Set("Authorization", "Bearer "+testserver.PersonalTokenHolding(t, database, model.ScopePerson))
	response := statements.Read(t, handler, request, map[string]time.Duration{access.SessionOfAnotherPersonSQL("$1", "$2"): bound})
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "[]" {
		t.Fatalf("a pinned listing whose person lookup and first fetch take %s each answered %d %s, want 200 with no issue", bound, response.Code, response.Body.String())
	}
}

func TestAPageCutAfterItsNextLinkNamesNoNextPage(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	for _, created := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/projects", map[string]any{"key": "RDN", "name": "Read bounds"}},
		{"/api/v1/issues", map[string]any{"project": "RDN", "title": "The first changed issue", "force": true}},
		{"/api/v1/issues", map[string]any{"project": "RDN", "title": "The second changed issue", "force": true}},
	} {
		if answer := apitest.DispatchRequest(t, handler, http.MethodPost, created.path, created.body, "alice"); answer.Code != http.StatusCreated {
			t.Fatalf("POST %s answered %d %s, want 201", created.path, answer.Code, answer.Body.String())
		}
	}
	apitest.SeedExec(t, database, "give each issue a text that no earlier read of this process holds, whose display tree the page reads after its link", `
		insert into issue_components (issue_key, mode, reason) select key, 'none', 'no component of ' || key || ' ' || $1::text from issues where project_key = 'RDN'
		on conflict (issue_key) do update set mode = excluded.mode, reason = excluded.reason`, rand.Text())
	page := func(slow map[string]time.Duration) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues?project=RDN&changed_after=0&limit=1", nil, "alice")
		request.Header.Set(texttrees.Header, "1")
		return statements.Read(t, handler, request, slow)
	}
	if cut := page(map[string]time.Duration{texttrees.ReadStatement: time.Minute}); cut.Code != http.StatusServiceUnavailable || len(cut.Header().Values("Link")) != 0 {
		t.Errorf("a page cut after its link answered %d with Link %q, want 503 and no link to a next page", cut.Code, cut.Header().Values("Link"))
	}
	if whole := page(nil); whole.Code != http.StatusOK || !strings.Contains(whole.Header().Get("Link"), `rel="next"`) {
		t.Errorf("the same page in time answered %d with Link %q, want 200 and the next page", whole.Code, whole.Header().Values("Link"))
	}
}

func TestThePrioritiesStatementHasItsWholeBoundAfterTheListRead(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	takes := apitest.AlmostDeclaredFor(apiMoveIssues.PriorityReadStatementTimeoutForTest)
	for _, path := range []string{"/api/v1/priorities", "/api/v2/priorities"} {
		response := statements.Read(t, handler, apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice"),
			map[string]time.Duration{"from priority_nodes": takes, apiMoveIssues.PriorityReadQueryForTest: takes})
		if response.Code != http.StatusOK {
			t.Errorf("GET %s, whose two statements take %s each, answered %d %s, want 200", path, takes, response.Code, response.Body.String())
		}
	}
}
