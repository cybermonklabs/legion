//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedCheckIn(t *testing.T, handler http.Handler, exec func(what, sql string, args ...any), key, session string) {
	t.Helper()
	thread := apitest.CreateThreadComment(t, handler, key, map[string]any{"body": "Report here."}, "alice")
	exec("a check-in on "+key, `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, 'alice', $3, 'Report here.', 2, 'active', now(), now(), now())`, key, thread.ID, session)
}

func TestTheIssueListsSendTheSameStatementsForEachCheckInFilterThatListsNothing(t *testing.T) {
	t.Parallel()
	const reader, session, otherSession, idleSession = "bob@example.com", "ses_reports", "ses_reports_elsewhere", "ses_reports_nowhere"
	database := storetest.Open(t)
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	traced, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, apitest.RequestTracer{})})
	vault, open := createRoutedIssues(t, writer, "VAULT", 2), createRoutedIssues(t, writer, "OPEN", 1)
	exec := func(what, sql string, args ...any) { apitest.SeedExec(t, database, what, sql, args...) }
	seedCheckIn(t, writer, exec, vault[0], session)
	seedCheckIn(t, writer, exec, vault[1], otherSession)
	seedCheckIn(t, writer, exec, open[0], session)
	testserver.SeedMember(t, database, deps, reader, "full", "")
	testserver.MakeMessageProjectPrivate(t, deps)

	read := func(t *testing.T, target string) (apitest.V2IssueListTestPage, []string) {
		t.Helper()
		trace := &apitest.RequestTrace{}
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader)
		response := httptest.NewRecorder()
		traced.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
		page := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, response, http.StatusOK))
		var sent []string
		for _, statement := range trace.Read() {
			sent = append(sent, statement.Sql)
		}
		return page, sent
	}
	for _, list := range []string{"/api/v2/issues", "/api/v2/projects/OPEN/issues"} {
		for _, form := range []string{"", "sort=created", "limit=0", "route_status=unknown", "include=steps", "continuation=true", "continuation=true&route_status=unknown"} {
			t.Run(apitest.WithQuery(list, form), func(t *testing.T) {
				target := func(filter string) string { return apitest.WithQuery(apitest.WithQuery(list, filter), form) }
				if form != "limit=0" {
					seen := target("key=" + open[0] + "&check_in=" + session)
					read(t, seen)
					if page, sent := read(t, seen); !slices.Equal(pageKeys(page), open) || len(sent) == 0 {
						t.Fatalf("GET %s lists %v in %d statements, want %v", seen, pageKeys(page), len(sent), open)
					}
				}
				for _, pair := range [][2]string{
					{"key=" + vault[0] + "&check_in=" + session, "key=" + vault[1] + "&check_in=" + session},
					{"check_in=" + otherSession, "check_in=" + idleSession},
				} {
					with, without := target(pair[0]), target(pair[1])
					read(t, with)
					withPage, withSent := read(t, with)
					withoutPage, withoutSent := read(t, without)
					if len(withPage.Items) != 0 || len(withoutPage.Items) != 0 {
						t.Fatalf("GET %s lists %v and GET %s lists %v, want no issue", with, pageKeys(withPage), without, pageKeys(withoutPage))
					}
					if len(withoutSent) == 0 || !slices.Equal(withSent, withoutSent) {
						t.Errorf("GET %s sends %d statements and GET %s %d, want the same ones\n%q\n%q", with, len(withSent), without, len(withoutSent), withSent, withoutSent)
					}
				}
			})
		}
	}
}

func TestAListOfChangesWithItsCheckInsKeepsItsReferenceAndItsBillingOwners(t *testing.T) {
	t.Parallel()
	const assignee = "assigned@example.test"
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := createRoutedIssues(t, handler, "LEG", 2)
	apitest.SeedPeople(t, database, assignee)
	exec := func(what, sql string, args ...any) { apitest.SeedExec(t, database, what, sql, args...) }
	for _, key := range keys {
		seedCheckIn(t, handler, exec, key, "ses_reports")
		apitest.WantStatus(t, "assign "+key, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key,
			map[string]any{"assignee": assignee}, "alice"), http.StatusOK)
	}
	type listed struct {
		Key     string          `json:"key"`
		CheckIn json.RawMessage `json:"check_in"`
		Owner   json.RawMessage `json:"billing_owner_email"`
	}
	read := func(target string) map[string]listed {
		t.Helper()
		found := map[string]listed{}
		page := apitest.DecodeBody[struct {
			Items []listed `json:"items"`
		}](t, apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
		for _, item := range page.Items {
			if len(item.CheckIn) == 0 || string(item.CheckIn) == "null" {
				t.Errorf("GET %s gives %s no check-in", target, item.Key)
			}
			found[item.Key] = item
		}
		return found
	}
	for _, form := range []string{"", "&route_status=unknown"} {
		target := "/api/v2/issues?changed_after=0&ref=" + keys[0] + "&include=check_in" + form
		if got := slices.Sorted(maps.Keys(read(target))); !slices.Equal(got, keys[:1]) {
			t.Errorf("GET %s lists %v, want %v", target, got, keys[:1])
		}
		target = "/api/v2/issues?changed_after=0&include=check_in,billing_owner_email" + form
		got := read(target)
		if listed := slices.Sorted(maps.Keys(got)); !slices.Equal(listed, slices.Sorted(slices.Values(keys))) {
			t.Errorf("GET %s lists %v, want %v", target, listed, keys)
		}
		for key, item := range got {
			if string(item.Owner) != `"`+assignee+`"` {
				t.Errorf("GET %s gives %s the billing owner %s, want %q", target, key, item.Owner, assignee)
			}
		}
	}
}
