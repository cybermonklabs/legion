//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type activityRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func activityQuery(project string, from, to time.Time, more ...string) string {
	query := url.Values{"project": {project}, "by": {"issue"}, "state": {"open"},
		"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	for index := 0; index+1 < len(more); index += 2 {
		if more[index+1] == "" {
			query.Del(more[index])
			continue
		}
		query.Set(more[index], more[index+1])
	}
	return "/api/v2/activity?" + query.Encode()
}

func TestTheOpenIssuesPageAnswersItsPageToAReaderOfTheProject(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.CreateListedIssues(t, handler, "SEEN", 2)
	apitest.CreateListedIssues(t, handler, "VAULT", 1)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	to := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	from := to.Add(-activity.MaxWindow)

	path := activityQuery("SEEN", from, to, "limit", "5", "offset", "1")
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
		t.Fatalf("%s: decode the answer: %v", path, err)
	}
	for _, member := range []string{"items", "total", "total_unknown", "limit", "offset", "window", "telemetry", "open"} {
		if _, held := members[member]; !held {
			t.Errorf("%s answers no %s: %s", path, member, response.Body.String())
		}
	}
	if _, held := members["timeline"]; held {
		t.Errorf("%s answers the Timeline's part with state=open: %s", path, response.Body.String())
	}
	page := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response)
	if page.Items == nil || page.Limit != 5 || page.Offset != 1 || !page.Window.From.Equal(from) || !page.Window.To.Equal(to) {
		t.Errorf("%s answers items %v, limit %d, offset %d and window %v, want a list, limit 5, offset 1 and [%s, %s)",
			path, page.Items, page.Limit, page.Offset, page.Window, from, to)
	}
	if page.Open == nil || page.Open.Notes == nil || page.Open.NotStarted == nil || page.Open.AsOf.After(to) ||
		page.Open.Counts.Open != 2 || page.Total == nil || *page.Total != 2 {
		t.Errorf("%s answers the open part %+v and total %v, want both open issues of SEEN and a cut no later than %s",
			path, page.Open, page.Total, to)
	}
	for _, row := range page.Items {
		if !strings.HasPrefix(row.Key, "SEEN-") || row.Open == nil || row.Open.Words == "" || row.Timeline != nil {
			t.Errorf("%s answers the row %+v, want an issue of SEEN with its open part alone", path, row)
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, activityQuery("VAULT", from, to), nil, "alice"); response.Code != http.StatusOK {
		t.Errorf("the owner of VAULT reads its open issues: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func TestTheOpenIssuesPageRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.CreateListedIssues(t, handler, "SEEN", 1)
	apitest.CreateListedIssues(t, handler, "VAULT", 1)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-24 * time.Hour)
	hidden := apitest.DispatchRequest(t, handler, http.MethodGet, activityQuery("VAULT", from, to), nil, "bob")
	missing := apitest.DispatchRequest(t, handler, http.MethodGet, activityQuery("NOWHERE", from, to), nil, "bob")

	for _, row := range []struct {
		name, path   string
		login        string
		status       int
		code, member string
	}{
		{"a project the caller does not read", activityQuery("VAULT", from, to), "bob", http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"a window longer than " + activity.MaxWindowText, activityQuery("SEEN", to.Add(-activity.MaxWindow-time.Second), to), "bob",
			http.StatusBadRequest, "INVALID_INPUT", "to"},
		{"no from", activityQuery("SEEN", from, to, "from", ""), "bob", http.StatusBadRequest, "INVALID_INPUT", "from"},
		{"by=experiment, which waits for the store's access proof", activityQuery("SEEN", from, to, "by", "experiment"), "bob",
			http.StatusNotFound, "NOT_FOUND", ""},
		{"by=experiment on a project the caller does not read, which is refused before any read",
			activityQuery("VAULT", from, to, "by", "experiment"), "bob", http.StatusNotFound, "NOT_FOUND", ""},
		{"view=timeline, which no reader answers yet", activityQuery("SEEN", from, to, "state", "", "view", "timeline"), "bob",
			http.StatusNotFound, "NOT_FOUND", ""},
		{"state=stuck, which no reader answers", activityQuery("SEEN", from, to, "state", "stuck"), "bob",
			http.StatusNotFound, "NOT_FOUND", ""},
		{"by that is no grouping", activityQuery("SEEN", from, to, "by", "sessions"), "bob", http.StatusBadRequest, "INVALID_INPUT", "by"},
		{"both state and view", activityQuery("SEEN", from, to, "view", "timeline"), "bob", http.StatusBadRequest, "INVALID_INPUT", "view"},
		{"a root that is no issue", activityQuery("SEEN", from, to, "root", "SEEN-999"), "bob", http.StatusNotFound, "ISSUE_NOT_FOUND", ""},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, row.path, nil, row.login)
		if response.Code != row.status {
			t.Errorf("%s: status=%d body=%s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
			continue
		}
		body := apitest.DecodeBody[activityRefusal](t, response)
		if body.Code != row.code || (row.member != "" && !strings.HasPrefix(body.Error, row.member+" ")) {
			t.Errorf("%s: refusal %+v, want %s naming %q", row.name, body, row.code, row.member)
		}
	}
	if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("a project bob does not read answers %d %s, and one that does not exist %d %s: want the same answer",
			hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
}

// TestAPrivateBlockerIsNoBlockerForAReaderOnEitherPool reads one issue blocked by an issue of a
// private project, on the pool that row security holds and on the one it does not. The owner of
// the private project sees the issue blocked by it on both; a member who does not read the
// project gets the issue in the group it fits without the blocker, with no key or title of it,
// and the same rows on both pools.
func TestAPrivateBlockerIsNoBlockerForAReaderOnEitherPool(t *testing.T) {
	t.Parallel()
	const hiddenTitle = "A private blocker with a title to look for"
	type seen struct {
		group    string
		blockers []string
	}
	read := func(rowSecurity bool) map[string]seen {
		options := testserver.TestServerOptions{}
		if rowSecurity {
			options.Register = func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
				deps.Requests = storetest.Request(t, deps.Store)
				return api.RegisterForTest(mux, lifetime, deps)
			}
		}
		handler, database, deps := testserver.NewTestServer(t, options)
		testserver.SeedMember(t, database, deps, "bob", "full", "")
		apitest.CreateListedIssues(t, handler, "SEEN", 0)
		apitest.CreateListedIssues(t, handler, "VAULT", 0)
		create := func(project, title string, more map[string]any) string {
			body := map[string]any{"project": project, "title": title, "force": true}
			for name, value := range more {
				body[name] = value
			}
			return apitest.CreatedIssue(t, title, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")).Key
		}
		hidden := create("VAULT", hiddenTitle, nil)
		create("SEEN", "Blocked by the private issue", map[string]any{"blocked_by": []string{hidden}})
		testserver.MakeProjectPrivate(t, database, deps, "VAULT")
		to := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		target := activityQuery("SEEN", to.Add(-24*time.Hour), to)
		rows := map[string]seen{}
		for _, login := range []string{"alice", "bob"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("row security %t, %s reads %s: %d %s", rowSecurity, login, target, response.Code, response.Body.String())
			}
			if login == "bob" && (strings.Contains(response.Body.String(), hidden) || strings.Contains(response.Body.String(), hiddenTitle)) {
				t.Errorf("row security %t, bob reads the private blocker: %s", rowSecurity, response.Body.String())
			}
			page := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response)
			if len(page.Items) != 1 || page.Items[0].Open == nil {
				t.Fatalf("row security %t, %s reads the rows %s, want the one blocked issue", rowSecurity, login, response.Body.String())
			}
			row := seen{group: page.Items[0].Open.Group, blockers: []string{}}
			for _, blocker := range page.Items[0].Open.Blockers {
				row.blockers = append(row.blockers, blocker.Key)
			}
			rows[login] = row
		}
		if owner := rows["alice"]; owner.group != activity.GroupBlocked || !slices.Equal(owner.blockers, []string{hidden}) {
			t.Errorf("row security %t, the owner reads %+v, want the issue blocked by %s", rowSecurity, owner, hidden)
		}
		if member := rows["bob"]; member.group == activity.GroupBlocked || len(member.blockers) != 0 {
			t.Errorf("row security %t, bob reads %+v, want the issue in another group with no blocker", rowSecurity, member)
		}
		return rows
	}
	held, open := read(true), read(false)
	for _, login := range []string{"alice", "bob"} {
		if held[login].group != open[login].group || !slices.Equal(held[login].blockers, open[login].blockers) {
			t.Errorf("%s reads %+v under row security and %+v without it, want one answer", login, held[login], open[login])
		}
	}
}
