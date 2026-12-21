package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// routeStatusSnapshotRef is the GitHub reference two children of routeStatusSnapshotFixture link,
// one as its issue and one as its pull request, so ref= names those two: a URL links one issue
// alone.
const routeStatusSnapshotRef = "example-org/example-repo#4244"

// routeStatusSnapshotFixture is project TEST on a database of its own: an unrouted root and its
// three open children, each routed to role:platform-po, which nobody holds, so each reads
// no_holder; the first two link routeStatusSnapshotRef. cursor is the newest event before the
// children were created, so a changed_after read from it reads the three of them.
type routeStatusSnapshotFixture struct {
	root     string
	children []string
	cursor   int64
}

// seedRouteStatusSnapshot writes routeStatusSnapshotFixture through handler and database.
func seedRouteStatusSnapshot(t *testing.T, handler http.Handler, database *store.Store) routeStatusSnapshotFixture {
	t.Helper()
	if project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	create := func(fields map[string]any) string {
		t.Helper()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create issue %v: status=%d body=%s", fields, created.Code, created.Body.String())
		}
		return decodeBody[routedIssue](t, created).Key
	}
	var f routeStatusSnapshotFixture
	f.root = create(map[string]any{"project": "TEST", "title": "The routed work's root", "force": true})
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&f.cursor); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	links := []struct{ url, kind string }{
		{"https://github.com/example-org/example-repo/issues/4244", "github_issue"},
		{"https://github.com/example-org/example-repo/pull/4244", "github_pr"},
	}
	for n := range 3 {
		child := create(map[string]any{"project": "TEST", "title": fmt.Sprintf("Routed work %d", n), "parent": f.root, "force": true})
		if routed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"route": "role:platform-po"}, "alice"); routed.Code != http.StatusOK {
			t.Fatalf("route %s to role:platform-po: status=%d body=%s", child, routed.Code, routed.Body.String())
		}
		if n < len(links) {
			if _, err := database.Pool.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind) values ($1, $2, $3)`,
				child, links[n].url, links[n].kind); err != nil {
				t.Fatalf("link %s to %s: %v", child, links[n].url, err)
			}
		}
		f.children = append(f.children, child)
	}
	return f
}

// routeStatusSnapshotPage is the part of a /api/v2 issue-list page the snapshot test reads.
type routeStatusSnapshotPage struct {
	Items []struct {
		Key         string  `json:"key"`
		Status      string  `json:"status"`
		Route       *string `json:"route"`
		RouteStatus *string `json:"route_status"`
		LastEventID *int64  `json:"last_event_id"`
	} `json:"items"`
	Total          *int   `json:"total"`
	ChangedThrough *int64 `json:"changed_through"`
}

func (p routeStatusSnapshotPage) keys() []string {
	keys := make([]string, len(p.Items))
	for index, item := range p.Items {
		keys[index] = item.Key
	}
	return keys
}

// nullText is value as a test message shows it, "null" for nil.
func nullText[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

// Each /api/v2 issue-list read filtered by route_status answers its page from one snapshot: the
// plain read, the reads of ancestor=, key= and ref=, and the changed_after read. Each reads first
// the key and the route of every issue its other filters keep (its candidates), then the summaries
// of its page's keys. Between the two, through another connection, a hook closes the page's first
// issue and moves the second's route to role:sre, which ses-sre holds, so it would read live; each
// write appends an event to its issue. The read must still answer the page of its snapshot, which
// is the answer of the same read just before the writes: no closed issue on a route_status page, no
// item whose route_status is not the one asked, a total that counts the issues of that snapshot,
// each item's last_event_id as that snapshot holds it, and for changed_after the same
// changed_through, which on a filled page is the last item's last_event_id. A read after the writes
// lists neither issue, so the writes landed.
func TestEachRouteStatusPageAnswersOneSnapshotOfItsIssues(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name string
		// total is the total of the read before the writes: the children the read names, all of
		// them no_holder, and null under changed_after.
		total  string
		target func(f routeStatusSnapshotFixture) string
	}{
		{"plain", "3", func(routeStatusSnapshotFixture) string {
			return "/api/v2/issues?project=TEST&route_status=no_holder&limit=2"
		}},
		{"ancestor", "3", func(f routeStatusSnapshotFixture) string {
			return "/api/v2/issues?ancestor=" + f.root + "&route_status=no_holder&limit=2"
		}},
		{"key", "3", func(f routeStatusSnapshotFixture) string {
			return "/api/v2/issues?key=" + strings.Join(f.children, "&key=") + "&route_status=no_holder&limit=2"
		}},
		{"ref", "2", func(routeStatusSnapshotFixture) string {
			return "/api/v2/issues?ref=" + url.QueryEscape(routeStatusSnapshotRef) + "&route_status=no_holder&limit=2"
		}},
		{"changed_after", "null", func(f routeStatusSnapshotFixture) string {
			return fmt.Sprintf("/api/v2/issues?changed_after=%d&route_status=no_holder&limit=2", f.cursor)
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			roster := &fakeRoster{}
			roster.set("ses-sre", "sre")
			handler, database, served := cachedRouteStatusServer(t, roster)
			target := shape.target(seedRouteStatusSnapshot(t, handler, database))
			changedAfter := strings.Contains(target, "changed_after=")
			read := func(what string) (routeStatusSnapshotPage, string) {
				t.Helper()
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("%s: GET %s: status=%d body=%s", what, target, response.Code, response.Body.String())
				}
				return decodeBody[routeStatusSnapshotPage](t, response), response.Body.String()
			}

			before, beforeBody := read("the read before the writes")
			if len(before.Items) != 2 || nullText(before.Total) != shape.total {
				t.Fatalf("GET %s before the writes answers %s, want a filled page of 2 no_holder children and total %s", target, beforeBody, shape.total)
			}
			closed, moved := before.Items[0].Key, before.Items[1].Key
			hooked := 0
			setRouteStatusBeforeSummaries(served, func() {
				hooked++
				for _, write := range []struct {
					key    string
					fields map[string]string
				}{{closed, map[string]string{"status": "done"}}, {moved, map[string]string{"route": "role:sre"}}} {
					if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+write.key, write.fields, "alice"); response.Code != http.StatusOK {
						t.Errorf("write %v to %s between the candidates and the summaries: status=%d body=%s", write.fields, write.key, response.Code, response.Body.String())
					}
				}
			})
			during, duringBody := read("the read whose page was written to between its candidates and its summaries")
			setRouteStatusBeforeSummaries(served, nil)
			if hooked != 1 {
				t.Fatalf("GET %s ran the hook between its candidates and its summaries %d times, want once", target, hooked)
			}

			if got, want := during.keys(), before.keys(); !slices.Equal(got, want) {
				t.Errorf("GET %s lists %v, want %v, the page of its snapshot", target, got, want)
			}
			for index, item := range during.Items {
				if item.Status == "done" {
					t.Errorf("GET %s lists %s closed (status done) on a route_status page, which lists the open issues of its snapshot alone", target, item.Key)
				}
				if item.RouteStatus == nil || *item.RouteStatus != model.RouteNoHolder {
					t.Errorf("GET %s lists %s with route_status %s (route %s), want no_holder, the route_status it asked for, as its snapshot holds it",
						target, item.Key, nullText(item.RouteStatus), nullText(item.Route))
				}
				if index < len(before.Items) && nullText(item.LastEventID) != nullText(before.Items[index].LastEventID) {
					t.Errorf("GET %s lists %s with last_event_id %s, want %s, its snapshot's",
						target, item.Key, nullText(item.LastEventID), nullText(before.Items[index].LastEventID))
				}
			}
			if nullText(during.Total) != nullText(before.Total) {
				t.Errorf("GET %s answers total %s, want %s, the count of the issues its snapshot holds in that state", target, nullText(during.Total), nullText(before.Total))
			}
			if changedAfter {
				if nullText(during.ChangedThrough) != nullText(before.ChangedThrough) {
					t.Errorf("GET %s answers changed_through %s, want %s, its snapshot's", target, nullText(during.ChangedThrough), nullText(before.ChangedThrough))
				}
				if last := len(during.Items) - 1; last >= 0 && nullText(during.Items[last].LastEventID) != nullText(during.ChangedThrough) {
					t.Errorf("GET %s fills its page with %s at last_event_id %s, want changed_through %s: a filled page's cursor is its last item's last_event_id",
						target, during.Items[last].Key, nullText(during.Items[last].LastEventID), nullText(during.ChangedThrough))
				}
			}
			if duringBody != beforeBody {
				t.Errorf("GET %s answers\n%s\nwant the answer of its snapshot, the read's just before the writes:\n%s", target, duringBody, beforeBody)
			}

			after, afterBody := read("the read after the writes")
			for _, key := range after.keys() {
				if key == closed || key == moved {
					t.Fatalf("GET %s after the writes still lists %s: %s, want neither %s, closed, nor %s, live", target, key, afterBody, closed, moved)
				}
			}
		})
	}
}
