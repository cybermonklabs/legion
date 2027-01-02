//go:build testhooks

package requests_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func readShapeOf(t *testing.T, line string) (string, bool) {
	t.Helper()
	for _, member := range accesslogtest.Members(line) {
		if member[0] == "read_shape" {
			return member[1], true
		}
	}
	return "", false
}

func lastAccessLine(t *testing.T, logged *apitest.LogBuffer, route string) string {
	t.Helper()
	lines := apitest.AccessLines(t, logged)
	if len(lines) == 0 {
		t.Fatalf("no access-log line was written for a request of %s", route)
	}
	line := lines[len(lines)-1]
	if accesslogtest.Field(line, "route") != route {
		t.Fatalf("the newest access-log line is no line of %s: %s", route, line)
	}
	return line
}

// The issue read names on its access line the members of exclude= and include= it was read with,
// sorted, as the route parsed them: the boot read, exclude=artifacts alone, is told apart from the
// daemon's children read and from every other read of the path, and two spellings of one read name
// one shape. A read with no query names none. A /api/v2 list names whether issue=, reference= and
// slug= were given and never their values, beside its include= members and its page size, and with
// no query its page size alone. The /api/v1 issue read names none with no query, and
// referenced_by_count=none alone when it is read without the issue's own backlink count.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheIssueReadV2NotesItsShape(t *testing.T) {
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "SHAPE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "SHAPE")
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "shape-notes.md", "# Shape notes\n\nThe read's form.\n").Artifact
	logged := apitest.CaptureLog(t)

	issueRead := "/api/v2/issues/" + issue.Key
	projectList := "/api/v2/projects/SHAPE/artifacts"
	for _, row := range []struct {
		name, target, route string
		shape               string
	}{
		{name: "the boot read", target: issueRead + "?exclude=artifacts", route: "/api/v2/issues/{key}", shape: "exclude=artifacts"},
		{name: "the children read", target: issueRead + "?exclude=artifacts&include=children", route: "/api/v2/issues/{key}",
			shape: "exclude=artifacts;include=children"},
		{name: "no query", target: issueRead, route: "/api/v2/issues/{key}"},
		{name: "progress before children", target: issueRead + "?include=progress,children", route: "/api/v2/issues/{key}",
			shape: "include=children,progress"},
		{name: "children before progress", target: issueRead + "?include=children,progress", route: "/api/v2/issues/{key}",
			shape: "include=children,progress"},
		{name: "the snapshot parts", route: "/api/v2/issues/{key}",
			target: issueRead + "?include=verification,pull_requests,coverage,collaborators,close&close_verification=all",
			shape:  "close_verification=set;include=close,collaborators,coverage,pull_requests,verification"},
		{name: "a project list naming an issue, a slug and text",
			target: projectList + "?" + url.Values{"issue": {issue.Key}, "slug": {document.Slug}, "include": {"text"}}.Encode(),
			route:  "/api/v2/projects/{key}/artifacts", shape: "include=text;issue=set;limit=20;slug=set"},
		{name: "a project reference list including deleted documents",
			target: projectList + "?" + url.Values{"issue": {"none"}, "reference": {document.Name}, "include_deleted": {"true"}}.Encode(),
			route:  "/api/v2/projects/{key}/artifacts", shape: "include_deleted=true;issue=set;limit=50;reference=set"},
		{name: "the project list with no query", target: projectList, route: "/api/v2/projects/{key}/artifacts", shape: "limit=50"},
		{name: "the v1 issue read", target: "/api/v1/issues/" + issue.Key, route: "/api/v1/issues/{key}"},
		{name: "the v1 issue read with no count", target: "/api/v1/issues/" + issue.Key + "?referenced_by_count=none",
			route: "/api/v1/issues/{key}", shape: "referenced_by_count=none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", row.target, response.Code, response.Body.String())
			}
			line := lastAccessLine(t, logged, row.route)
			shape, noted := readShapeOf(t, line)
			switch {
			case row.shape == "" && noted:
				t.Errorf("GET %s wrote read_shape %q, want none: %s", row.target, shape, line)
			case row.shape != "" && shape != row.shape:
				t.Errorf("GET %s wrote read_shape %q (named %t), want %q: %s", row.target, shape, noted, row.shape, line)
			}
			for _, value := range []string{issue.Key, document.Slug, document.Name} {
				if strings.Contains(shape, value) {
					t.Errorf("GET %s wrote read_shape %q, which holds the value %q its query gave", row.target, shape, value)
				}
			}
			if strings.HasPrefix(row.route, "/api/v2/projects/") && strings.Contains(line, issue.Key) {
				t.Errorf("GET %s wrote a line that holds the issue key %s its query gave: %s", row.target, issue.Key, line)
			}
		})
	}
}

// The one Inbox read names its counts form on its access line as read_shape=shape=counts, and its
// list, the route's default form, names no read_shape; neither line carries an attribute of its
// own for the form (dispatch://INFRA-1152, the read's production readings compare by read_shape).
// If this test fails because it is brittle, delete it.
func TestTheInboxReadNotesItsShape(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, _ := testserver.NewTestHandlerWithStore(t)
	logged := apitest.CaptureLog(t)
	for _, row := range []struct{ target, shape string }{
		{target: "/api/v2/me/inbox"},
		{target: "/api/v2/me/inbox?shape=counts", shape: "shape=counts"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", row.target, response.Code, response.Body.String())
		}
		line := lastAccessLine(t, logged, "/api/v2/me/inbox")
		if shape, noted := readShapeOf(t, line); shape != row.shape || noted != (row.shape != "") {
			t.Errorf("GET %s wrote read_shape %q (named %t), want %q: %s", row.target, shape, noted, row.shape, line)
		}
		if len(apitest.MembersNamed(line, "shape")) != 0 {
			t.Errorf("GET %s wrote a shape attribute beside read_shape: %s", row.target, line)
		}
	}
}

// The issue backlinks reads name on their access line the form each parsed its query into, with
// the values a replay sends to make the same read: /api/v1 names counts=only, or direction with
// the page's limit and offset, each beside versions=latest, and nothing for a whole read of every
// version; /api/v2 names its relation and its page's limit and offset, defaults included, and its
// summary names itself. A read of an issue that does not exist still names its form for a reader
// who sees every row, and a query the route refuses names none. Any other reader is answered 404
// before the handler runs.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheIssueReferencesReadsNoteTheirShape(t *testing.T) {
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "BACKSHAPE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "BACKSHAPE")
	const missing = "BACKSHAPE-404"
	logged := apitest.CaptureLog(t)

	const v1, v2 = "/api/v1/issues/{key}/references", "/api/v2/issues/{key}/references"
	const summary = "/api/v2/issues/{key}/reference-summary"
	for _, row := range []struct {
		name, route, key, query string
		status                  int
		shape                   string
	}{
		{name: "the v1 whole read", route: v1, key: issue.Key, status: http.StatusOK},
		{name: "the v1 whole read of every version", route: v1, key: issue.Key, query: "versions=all", status: http.StatusOK},
		{name: "the v1 whole read of the latest versions", route: v1, key: issue.Key, query: "versions=latest",
			status: http.StatusOK, shape: "versions=latest"},
		{name: "the v1 counts", route: v1, key: issue.Key, query: "counts=only", status: http.StatusOK, shape: "counts=only"},
		{name: "the v1 counts of the latest versions", route: v1, key: issue.Key, query: "versions=latest&counts=only",
			status: http.StatusOK, shape: "counts=only;versions=latest"},
		{name: "a v1 page in at its defaults", route: v1, key: issue.Key, query: "direction=in",
			status: http.StatusOK, shape: "direction=in;limit=50;offset=0"},
		{name: "a v1 page out", route: v1, key: issue.Key, query: "direction=out&limit=7&offset=3",
			status: http.StatusOK, shape: "direction=out;limit=7;offset=3"},
		{name: "a v1 page of an issue that does not exist", route: v1, key: missing, query: "direction=out&limit=2",
			status: http.StatusNotFound, shape: "direction=out;limit=2;offset=0"},
		{name: "a v1 whole read of an issue that does not exist", route: v1, key: missing, query: "versions=latest",
			status: http.StatusNotFound, shape: "versions=latest"},
		{name: "a v1 direction the route refuses", route: v1, key: issue.Key, query: "direction=sideways",
			status: http.StatusBadRequest},
		{name: "a v2 page at its defaults", route: v2, key: issue.Key, status: http.StatusOK,
			shape: "limit=50;offset=0;relation=members"},
		{name: "a v2 page of linked_from", route: v2, key: issue.Key, query: "relation=linked_from&limit=5&offset=2",
			status: http.StatusOK, shape: "limit=5;offset=2;relation=linked_from"},
		{name: "a v2 page of links", route: v2, key: issue.Key, query: "relation=links&limit=3",
			status: http.StatusOK, shape: "limit=3;offset=0;relation=links"},
		{name: "a v2 page of two lists", route: v2, key: issue.Key, query: "relation=linked_from,members&limit=3",
			status: http.StatusOK, shape: "limit=3;offset=0;relation=members,linked_from"},
		{name: "a v2 page of the newest mentions in", route: v2, key: issue.Key, query: "relation=mentions_in&limit=200&offset=50",
			status: http.StatusOK, shape: "limit=200;offset=50;relation=mentions_in"},
		{name: "a v2 page of the newest mentions out", route: v2, key: issue.Key, query: "relation=mentions_out",
			status: http.StatusOK, shape: "limit=50;offset=0;relation=mentions_out"},
		{name: "a summary", route: summary, key: issue.Key, status: http.StatusOK, shape: "relation=summary"},
		{name: "a summary that says it wants the mentions", route: summary, key: issue.Key, query: "mentions=true", status: http.StatusOK, shape: "relation=summary"},
		{name: "a summary without the mentions", route: summary, key: issue.Key, query: "mentions=false", status: http.StatusOK, shape: "mentions=false;relation=summary"},
		{name: "a summary without the mentions, of an issue that does not exist", route: summary, key: missing, query: "mentions=false",
			status: http.StatusNotFound, shape: "mentions=false;relation=summary"},
		{name: "a summary whose mentions are neither true nor false", route: summary, key: issue.Key, query: "mentions=none", status: http.StatusBadRequest},
		{name: "a summary of an issue that does not exist", route: summary, key: missing, status: http.StatusNotFound, shape: "relation=summary"},
		{name: "a v2 page of an issue that does not exist", route: v2, key: missing,
			status: http.StatusNotFound, shape: "limit=50;offset=0;relation=members"},
		{name: "a v2 limit the route refuses", route: v2, key: issue.Key, query: "limit=0", status: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := strings.Replace(row.route, "{key}", row.key, 1)
			if row.query != "" {
				target += "?" + row.query
			}
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != row.status {
				t.Fatalf("GET %s: status=%d body=%s, want %d", target, response.Code, response.Body.String(), row.status)
			}
			line := lastAccessLine(t, logged, row.route)
			if shape, noted := readShapeOf(t, line); shape != row.shape || noted != (row.shape != "") {
				t.Errorf("GET %s wrote read_shape %q (named %t), want %q: %s", target, shape, noted, row.shape, line)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheAgentsListNotesWhatItWasAskedForAndNoID(t *testing.T) {
	listenerURL, _ := testserver.NewFakeListener(t, nil, []map[string]any{apitest.StatesSession("ses-shape-a", apitest.StatesSeen, "role-shape")})
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	logged := apitest.CaptureLog(t)
	for query, want := range map[string]string{
		"ids=ses-shape-a":                  "ids=set",
		"ids=ses-shape-a,ses-shape-b":      "ids=set",
		"role=role-shape":                  "role=set",
		"include=asks":                     "include=asks",
		"include=pod&ids=ses-shape-a":      "ids=set;include=pod",
		"include=pod,asks&ids=ses-shape-a": "ids=set;include=asks,pod",
		"include=asks&include=pod&ids=ses-shape-a&role=role-shape": "ids=set;include=asks,pod;role=set",
	} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?"+query, nil, "alice"); response.Code != http.StatusOK {
			t.Errorf("GET /api/v2/agents?%s: status=%d body=%s", query, response.Code, response.Body.String())
			continue
		}
		line := lastAccessLine(t, logged, "/api/v2/agents")
		if shape, _ := readShapeOf(t, line); shape != want {
			t.Errorf("GET /api/v2/agents?%s notes the shape %q, want %q", query, shape, want)
		}
		if strings.Contains(line, "ses-shape") || strings.Contains(line, "role-shape") {
			t.Errorf("GET /api/v2/agents?%s writes a name that it was asked for: %s", query, line)
		}
	}
	apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=7", nil, "alice")
	if shape, noted := readShapeOf(t, lastAccessLine(t, logged, "/api/v2/agents")); noted {
		t.Errorf("a plain read notes the shape %q, want none", shape)
	}
}
