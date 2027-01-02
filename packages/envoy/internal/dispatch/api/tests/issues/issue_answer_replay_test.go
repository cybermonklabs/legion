//go:build testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestCommittedIssueReplyOmitsUnverifiedRelationships(t *testing.T) {
	t.Parallel()
	lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: lost})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Parent with priority", map[string]any{"priority": 1})
	patched := rig.Issue(t, apitest.BrokerTestProject, "Child to rename", map[string]any{"parent": parent})
	moved := rig.Issue(t, apitest.BrokerTestProject, "Child to start", map[string]any{"parent": parent})
	rig.MakePrivate(t)
	for _, tc := range []struct {
		name, issue, method, path string
		body                      map[string]any
		wantTitle, wantStatus     string
	}{
		{"patch", patched, http.MethodPatch, "/api/v1/issues/" + patched,
			map[string]any{"title": "Renamed child"}, "Renamed child", "triage"},
		{"status change", moved, http.MethodPost, "/api/v1/issues/" + moved + "/status-change",
			map[string]any{"status": "in_progress"}, "Child to start", "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := lost.Failed.Load()
			answer := rig.Send(t, apitest.ScopedToken, tc.method, tc.path, tc.body)
			if lost.Failed.Load() == before {
				t.Fatal("the relationship visibility query did not encounter the injected failure")
			}
			stored := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+tc.issue, nil)
			apitest.RequireTaken(t, "read the committed change", stored, http.StatusOK)
			if got := apitest.DecodeBody[model.Issue](t, stored); got.Title != tc.wantTitle || got.Status != tc.wantStatus {
				t.Fatalf("the write did not commit before the query failure: %s", stored.Body)
			}
			apitest.RequireTaken(t, "answer the committed write", answer, http.StatusOK)
			if strings.Contains(answer.Body.String(), parent) {
				t.Errorf("the reply disclosed an unverified relationship: %s", answer.Body)
			}
			issue := apitest.DecodeBody[model.Issue](t, answer)
			if tc.method == http.MethodPost {
				change := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, answer)
				issue = change.Issue
				if keys := testserver.ChangedKeys(change.Changed); !slices.Equal(keys, []string{tc.issue}) {
					t.Errorf("the reply says that %v changed, want the issue that the caller named", keys)
				}
			}
			if issue.Key != tc.issue || issue.Title != tc.wantTitle || issue.Status != tc.wantStatus ||
				issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.Parent != nil || issue.PriorityFrom != nil {
				t.Errorf("the reply did not keep the committed issue and inherited priority: %s", answer.Body)
			}
		})
	}
}

func TestKeptIssueWriteAnswersMaskWhatWasMadePrivate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, version string
		body          map[string]any
	}{
		{"patch", "v1", map[string]any{"title": "Renamed visible child"}},
		{"status dry run", "v2", map[string]any{"status": "in_progress", "dry_run": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			parent := rig.Issue(t, apitest.PrivateTestProject, "Parent with priority", map[string]any{"priority": 1})
			blocker := rig.Issue(t, apitest.PrivateTestProject, "Open blocker", nil)
			child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent, "blocked_by": []string{blocker}})
			path := "/api/" + tc.version + "/issues/" + child
			insideKey, outsideKey := uuid.NewString(), uuid.NewString()
			inside := func() *httptest.ResponseRecorder {
				body, err := json.Marshal(tc.body)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(string(body)))
				request.Header = apitest.AsUser(apitest.BrokerTestPerson)
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, insideKey)
				return rig.Serve(request)
			}
			outside := func() *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPatch, path, apitest.ScopedToken, tc.body)
				request.Header.Set(contracts.IdempotencyKeyHeader, outsideKey)
				return rig.Serve(request)
			}
			full, public := inside(), outside()
			apitest.RequireTaken(t, "keep the authorized answer", full, http.StatusOK)
			apitest.RequireTaken(t, "keep the answer while the parent is public", public, http.StatusOK)
			if !strings.Contains(public.Body.String(), parent) {
				t.Fatalf("the first scoped answer did not carry the public parent: %s", public.Body)
			}
			unmet := func(response *httptest.ResponseRecorder) []string {
				if tc.version == "v2" {
					return apitest.DecodeBody[core.StatusChangeAnswerForTest](t, response).Issue.UnmetBlockers
				}
				return apitest.DecodeBody[model.Issue](t, response).UnmetBlockers
			}
			var named, masked []string
			if tc.version == "v2" {
				named, masked = []string{blocker}, []string{}
			}
			if got := unmet(public); !reflect.DeepEqual(got, named) {
				t.Fatalf("the first scoped answer names the unmet blockers %#v, want %#v", got, named)
			}

			rig.MakePrivate(t)
			apitest.RequireTaken(t, "the parent is now inaccessible",
				rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
			replayedFull, replayedScoped := inside(), outside()
			for _, response := range []*httptest.ResponseRecorder{replayedFull, replayedScoped} {
				apitest.RequireTaken(t, "replay the kept write answer", response, http.StatusOK)
				if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the request did not replay its kept answer: %s", response.Body)
				}
			}
			if replayedFull.Body.String() != full.Body.String() {
				t.Errorf("the authorized replay changed: %s", replayedFull.Body)
			}
			if strings.Contains(replayedScoped.Body.String(), parent) {
				t.Errorf("the kept answer names the now-private parent: %s", replayedScoped.Body)
			}
			if got := unmet(replayedScoped); !reflect.DeepEqual(got, masked) {
				t.Errorf("the scoped replay names the unmet blockers %#v, want %#v", got, masked)
			}
			issue := apitest.DecodeBody[model.Issue](t, replayedScoped)
			if tc.version == "v2" {
				answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, replayedScoped)
				issue = answer.Issue
				if len(answer.Changed) != 1 || answer.Changed[0].Key != child || answer.Changed[0].Parent != nil {
					t.Errorf("the scoped replay lost or failed to project the visible plan entry: %s", replayedScoped.Body)
				}
			}
			if issue.Key != child || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 ||
				issue.Parent != nil || issue.PriorityFrom != nil {
				t.Errorf("the scoped replay changed the visible issue or exposed its priority source: %s", replayedScoped.Body)
			}
		})
	}
}

func TestARepeatReadsEachMemberOfAnIssuesAnswerThatNamesAnIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	same := rig.Issue(t, apitest.BrokerTestProject, "An issue of the same project", nil)
	other := rig.Issue(t, apitest.PrivateTestProject, "An issue of the other project", nil)
	members := []struct {
		path       []string
		kept, want any
	}{
		{[]string{"parent"}, other, nil},
		{[]string{"priority_from"}, other, nil},
		{[]string{"components", "inherited_from"}, other, nil},
		{[]string{"blocked_by"}, []any{other, same}, []any{same}},
		{[]string{"needs"}, []any{other, same}, []any{same}},
		{[]string{"unmet_blockers"}, []any{other, same}, []any{same}},
		{[]string{"needs_change", "added"}, []any{other, same}, []any{same}},
		{[]string{"needs_change", "removed"}, []any{same, other}, []any{same}},
	}
	type object = map[string]any
	answered := func(answer object) map[string]object { return map[string]object{"the answer": answer} }
	planned := func(answer object) map[string]object {
		issue, _ := answer["issue"].(object)
		changed, _ := answer["changed"].([]any)
		if issue == nil || len(changed) != 1 {
			t.Fatalf("a dry run answers %v, want the issue and one change", answer)
		}
		entry, _ := changed[0].(object)
		inEntry, _ := entry["issue"].(object)
		return map[string]object{"issue": issue, "changed[0].issue": inEntry}
	}
	created := object{"project": apitest.BrokerTestProject, "title": "A new issue", "force": true}
	writes := []struct {
		method, path string
		body         object
		status       int
		issues       func(answer object) map[string]object
	}{
		{http.MethodPost, "/api/v1/issues", created, http.StatusCreated, answered},
		{http.MethodPost, "/api/v2/issues", created, http.StatusCreated, answered},
		{http.MethodPatch, "/api/v1/issues/{key}", object{"title": "Renamed"}, http.StatusOK, answered},
		{http.MethodPatch, "/api/v2/issues/{key}", object{"title": "Renamed"}, http.StatusOK, answered},
		{http.MethodPost, "/api/v1/issues/{key}/claim", object{}, http.StatusOK, answered},
		{http.MethodPut, "/api/v2/issues/{key}/claim", object{}, http.StatusOK, answered},
		{http.MethodPost, "/api/v1/issues/{key}/status-change", object{"status": "in_progress", "dry_run": true}, http.StatusOK, planned},
		{http.MethodPatch, "/api/v2/issues/{key}", object{"status": "in_progress", "dry_run": true}, http.StatusOK, planned},
		{http.MethodPut, "/api/v2/issues/{key}/state", object{"state": "in_progress", "dry_run": true}, http.StatusOK, planned},
	}
	repeats := make([]keyedByTwo, len(writes))
	for index, write := range writes {
		what, path := write.method+" "+write.path, write.path
		if strings.Contains(path, "{key}") {
			path = strings.Replace(path, "{key}", rig.Issue(t, apitest.BrokerTestProject, "For "+what, nil), 1)
		}
		repeats[index] = keyedByTwo{rig, write.method, path, write.body, uuid.NewString()}
		first := repeats[index].asPerson(t)
		apitest.RequireTaken(t, what, first, write.status)
		answer := apitest.DecodeBody[object](t, first)
		if changed, listed := answer["changed"].([]any); listed {
			for _, entry := range changed {
				entry.(object)["issue"] = object{}
			}
		}
		for _, issue := range write.issues(answer) {
			for _, member := range members {
				setMemberAt(issue, member.path, member.kept)
			}
		}
		kept, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, rig.Database, "the kept answer names both issues in each member",
			`update request_keys set response = $2 where idempotency_key = $1`, repeats[index].key, kept)
	}
	rig.MakePrivate(t)
	for index, write := range writes {
		for caller, repeat := range map[string]*httptest.ResponseRecorder{
			"who sees both issues":    repeats[index].asPerson(t),
			"who sees one issue only": repeats[index].withToken(t),
		} {
			what := fmt.Sprintf("the repeat of %s %s by a caller %s", write.method, write.path, caller)
			apitest.RequireTaken(t, what, repeat, write.status)
			if !apitest.Replayed(repeat) {
				t.Fatalf("%s ran again: %s", what, repeat.Body)
			}
			for place, issue := range write.issues(apitest.DecodeBody[object](t, repeat)) {
				for _, member := range members {
					want := member.want
					if caller == "who sees both issues" {
						want = member.kept
					}
					if member.path[0] == "unmet_blockers" && strings.HasPrefix(write.path, "/api/v1/") {
						want = noSuchMember
					}
					if got := memberAt(issue, member.path); !reflect.DeepEqual(got, want) {
						t.Errorf("%s: %s of %s is %v, want %v", what, strings.Join(member.path, "."), place, got, want)
					}
				}
			}
		}
	}
}

func TestARepeatReadsTheNeedsThatAnIssueWriteMovedAsItReadsTheNeeds(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			file := func(project, title string) string { return rig.Issue(t, project, title, nil) }
			added := file(apitest.BrokerTestProject, "A new need of the same project")
			addedOther := file(apitest.PrivateTestProject, "A new need of the other project")
			removed := file(apitest.BrokerTestProject, "An old need of the same project")
			removedOther := file(apitest.PrivateTestProject, "An old need of the other project")
			issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with needs", map[string]any{"blocked_by": []string{removed, removedOther}})
			write := keyedByTwo{rig, http.MethodPatch, "/api/" + version + "/issues/" + issue, map[string]any{
				"needs_add": []string{added, addedOther}, "needs_remove": []string{removed, removedOther},
			}, uuid.NewString()}
			require := func(what string, answer *httptest.ResponseRecorder, added, removed []string) {
				t.Helper()
				apitest.RequireTaken(t, what, answer, http.StatusOK)
				got := apitest.DecodeBody[core.IssuePatchAnswer](t, answer)
				if got.NeedsChange == nil || !sameKeys(got.NeedsChange.Added, added) || !sameKeys(got.NeedsChange.Removed, removed) || !sameKeys(got.BlockedBy, added) {
					t.Errorf("%s: needs_change %+v and blocked_by %v, want %v added, %v removed, blocked by %v", what, got.NeedsChange, got.BlockedBy, added, removed, added)
				}
			}
			first := write.asPerson(t)
			require("the write", first, []string{added, addedOther}, []string{removed, removedOther})
			rig.MakePrivate(t)
			repeat := write.withToken(t)
			require("the repeat by a caller who sees two of the four", repeat, []string{added}, []string{removed})
			whole := write.asPerson(t)
			require("the repeat by a caller who sees all four", whole, []string{added, addedOther}, []string{removed, removedOther})
			if !apitest.Replayed(repeat) || !apitest.Replayed(whole) {
				t.Error("a repeat ran again")
			}
		})
	}
}

func sameKeys(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

type keyedByTwo struct {
	rig          *testserver.PrivateProjectRig
	method, path string
	body         map[string]any
	key          string
}

func (write keyedByTwo) asPerson(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, write.rig.Handler, write.method, write.path, write.body, apitest.BrokerTestPerson, write.key)
}

func (write keyedByTwo) withToken(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	request := write.rig.Caller.Presenting(t, write.method, write.path, apitest.ScopedToken, write.body)
	request.Header.Set(contracts.IdempotencyKeyHeader, write.key)
	return write.rig.Serve(request)
}

const noSuchMember = "no such member"

func setMemberAt(object map[string]any, path []string, value any) {
	for _, name := range path[:len(path)-1] {
		within, held := object[name].(map[string]any)
		if !held {
			within = map[string]any{}
			object[name] = within
		}
		object = within
	}
	object[path[len(path)-1]] = value
}

func memberAt(object map[string]any, path []string) any {
	for _, name := range path[:len(path)-1] {
		object, _ = object[name].(map[string]any)
	}
	value, held := object[path[len(path)-1]]
	if !held {
		return noSuchMember
	}
	return value
}

func TestARepeatedStatusWriteLeavesOutWhatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	patch := func(key string) string { return "/api/v2/issues/" + key }
	change := func(key string) string { return "/api/v1/issues/" + key + "/status-change" }
	const privateChild, closedIssues = "the private child", "a closed public issue below the closed private child"
	for _, route := range []struct {
		name, method string
		path         func(string) string
		body         map[string]any
		lost         bool
		below        string
	}{
		{"PUT state", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true, "reason": "Both are finished."}, false, ""},
		{"PUT state, its answer lost", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true, "reason": "Both are finished."}, true, ""},
		{"PUT state, dry run", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "unlink_children": true, "dry_run": true}, false, ""},
		{"PUT state, below the private child", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true}, false, privateChild},
		{"PUT state, its answer lost, below the private child", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true}, true, privateChild},
		{"PUT state, below closed issues", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true}, false, closedIssues},
		{"PATCH", http.MethodPatch, patch, map[string]any{"status": "done", "include_children": true}, false, ""},
		{"PATCH, dry run", http.MethodPatch, patch, map[string]any{"status": "done", "include_children": true, "dry_run": true}, false, ""},
		{"status-change", http.MethodPost, change, map[string]any{"status": "done", "include_children": true}, false, ""},
		{"status-change, dry run, below the private child", http.MethodPost, change, map[string]any{"status": "done", "include_children": true, "dry_run": true}, false, privateChild},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
			const title = "Private child of a public parent"
			hidden := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"parent": parent})
			above := parent
			switch route.below {
			case privateChild:
				above = hidden
			case closedIssues:
				above = rig.Issue(t, apitest.BrokerTestProject, "Closed public issue", map[string]any{"parent": hidden})
			}
			child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": above})
			if route.below == closedIssues {
				apitest.SetIssueStatus(t, rig.Handler, above, "done")
				apitest.SetIssueStatus(t, rig.Handler, hidden, "done")
			}
			rig.MakePrivate(t)
			key := uuid.NewString()
			whole := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, route.method, route.path(parent), route.body, apitest.BrokerTestPerson, key)
			}
			first := whole()
			apitest.RequireTaken(t, "the person's own write", first, http.StatusOK)
			want := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, first)
			named := map[string]int{"": 3, privateChild: 3, closedIssues: 2}[route.below]
			if len(want.Changed) != named || !slices.Contains(testserver.ChangedKeys(want.Changed), child) {
				t.Fatalf("the person's own answer names %v, want %d issues with %s among them", testserver.ChangedKeys(want.Changed), named, child)
			}
			want.Changed = slices.DeleteFunc(slices.Clone(want.Changed), func(entry core.StatusChangeEntryForTest) bool {
				return entry.Key == hidden || entry.Key == child && route.below != ""
			})
			if route.lost {
				apitest.LoseAnswer(t, rig.Database, key)
				testserver.LapseRequestKeyLease(t, &testserver.KeyedRig{Database: rig.Database}, key)
			}

			request := rig.Caller.Presenting(t, route.method, route.path(parent), apitest.ScopedToken, route.body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			scoped := rig.Serve(request)
			apitest.RequireTaken(t, "the repeat with a token for the public project", scoped, http.StatusOK)
			if scoped.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the request did not replay its kept answer: %s", scoped.Body)
			}
			if text := scoped.Body.String(); strings.Contains(text, hidden) || strings.Contains(text, title) {
				t.Errorf("the repeat names the private child: %s", text)
			}
			if got := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, scoped); !reflect.DeepEqual(got, want) {
				t.Errorf("the repeat = %+v, want the first answer without the private child, %+v", got, want)
			}
			if again := whole(); !route.lost && (again.Code != first.Code || again.Body.String() != first.Body.String()) {
				t.Errorf("the person's own repeat = %d %s, want the first answer whole", again.Code, again.Body)
			}
		})
	}
}

func TestARepeatedRefusalNamesNoIssueThatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, method, path string
		status             int
		code               string
		below              bool
	}{
		{"checks of the child, PUT state", http.MethodPut, "/api/v2/issues/%s/state", http.StatusConflict, apitest.CloseCheckNotPassing, false},
		{"checks of a public issue below the child, PUT state", http.MethodPut, "/api/v2/issues/%s/state", http.StatusConflict, apitest.CloseCheckNotPassing, true},
		{"authority over the child, PUT state", http.MethodPut, "/api/v2/issues/%s/state", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", false},
		{"authority over the child, PATCH", http.MethodPatch, "/api/v2/issues/%s", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", false},
		{"authority over the child, status-change", http.MethodPost, "/api/v1/issues/%s/status-change", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.PrivateTestProject}})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
			child := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": parent, "labels": []string{"legion"}})
			apitest.SetIssueStatus(t, rig.Handler, child, "in_progress")
			named := child
			if row.below {
				named = rig.Issue(t, apitest.BrokerTestProject, "Public issue below it", map[string]any{"parent": child})
			}
			token := apitest.NamingToken
			if row.code == apitest.CloseCheckNotPassing {
				token = ""
				apitest.CloseCheckDocument(t, rig.Handler, named, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				apitest.CloseCheckStoredMerge(t, rig.Database, named)
			}
			rig.MakePrivate(t)
			body := map[string]any{"status": "done", "include_children": true}
			if row.method == http.MethodPut {
				body = map[string]any{"state": "done", "include_children": true}
			}
			path, key := fmt.Sprintf(row.path, parent), uuid.NewString()
			send := func(token string) *httptest.ResponseRecorder {
				if token == "" {
					return apitest.KeyedRequest(t, rig.Handler, row.method, path, body, apitest.BrokerTestPerson, key)
				}
				request := rig.Caller.Presenting(t, row.method, path, token, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first := send(token)
			apitest.RequireTaken(t, "the first refusal", first, row.status)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, first); refusal.Code != row.code || !strings.Contains(refusal.Error, named) {
				t.Fatalf("the first refusal = %s, want %s naming %s", first.Body, row.code, named)
			}

			scoped := send(apitest.ScopedToken)
			apitest.RequireTaken(t, "the repeat with a token for the public project", scoped, row.status)
			if scoped.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the request did not replay its kept refusal: %s", scoped.Body)
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, scoped); refusal.Code != row.code || refusal.Error != core.KeptRefusalTextForTest {
				t.Errorf("the repeat = %s, want %s and no word of %s", scoped.Body, row.code, named)
			}
			if strings.Contains(scoped.Body.String(), named) {
				t.Errorf("the repeat names %s: %s", named, scoped.Body)
			}
			if again := send(token); again.Code != first.Code || again.Body.String() != first.Body.String() {
				t.Errorf("the first caller's own repeat = %d %s, want the refusal whole", again.Code, again.Body)
			}
		})
	}
}

func TestAKeptRefusalShowsOnlyWhatItsCallerMaySee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	visible := rig.Issue(t, apitest.BrokerTestProject, "Public issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	rig.MakePrivate(t)
	const whole = ""
	const noReason = `{"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + core.KeptRefusalTextForTest + `"}`
	for _, row := range []struct {
		name       string
		answer     any
		anyPrivate bool
		kept, want string
	}{
		{"a text that names a hidden issue", model.Issue{}, true,
			`{"changed":[],"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + hidden + ` stays todo.","steps":[{"key":"note"}]}`,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + core.KeptRefusalTextForTest + `","changed":[],"steps":[{"key":"note"}]}`},
		{"a text that names a visible issue", model.Issue{}, true,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + visible + ` stays todo."}`, whole},
		{"a text that names a hidden issue between underscores", model.Issue{}, true,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"regression_` + hidden + `_case stays todo."}`, noReason},
		{"a text that names a hidden issue between hyphens", model.Issue{}, true,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"regression-` + hidden + `-case stays todo."}`, noReason},
		{"a text that joins a visible and a hidden issue by an underscore", model.Issue{}, true,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + visible + `_` + hidden + ` stays todo."}`, noReason},
		{"a text that names a visible issue between underscores", model.Issue{}, true,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"regression_` + visible + `_case stays todo."}`, whole},
		{"a hidden issue, while no project is private", model.Issue{}, false,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + hidden + ` stays todo."}`, whole},
		{"a hidden candidate of a refused create", model.Issue{}, true,
			`{"candidates":[{"key":"` + visible + `"},{"key":"` + hidden + `","title":"A private plan"}],"code":"POSSIBLE_DUPLICATE","error":"possible duplicate of ` + visible + `"}`,
			whole},
		{"a hidden parent that was not found", model.Issue{}, true,
			`{"code":"PARENT_INPUT","error":"parent issue ` + hidden + ` not found"}`, whole},
		{"a hidden fold target that was not found", model.Issue{}, true,
			`{"code":"INVALID_ISSUE","error":"fold target ` + hidden + ` not found"}`, whole},
		{"a hidden issue that was gone when its priorities were written", model.Issue{}, true,
			`{"code":"ADVANCES_INPUT","error":"advances issue ` + hidden + ` not found"}`, whole},
		{"a holder whose title names a hidden issue", core.ClaimAnswerForTest{}, true,
			`{"code":"ISSUE_CLAIMED","error":"session s (Tester,\n` + hidden + `) claimed this issue."}`,
			`{"code":"ISSUE_CLAIMED","error":"` + core.KeptRefusalTextForTest + `"}`},
		{"a holder whose title names no issue", core.ClaimAnswerForTest{}, true,
			`{"code":"ISSUE_CLAIMED","error":"session s (Tester) claimed this issue."}`, whole},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := cmp.Or(row.want, row.kept)
			route := core.NewMountForTest(core.MountFieldsForTest{Route: core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Shape: core.RouteShapeForTest{Status: http.StatusOK, Response: row.answer}}})})
			ctx := core.WithHeldViewerForTest(context.WithValue(t.Context(), core.MountKeyForTest{}, route),
				model.Viewer{Sees: []string{apitest.BrokerTestProject}, Open: true, AnyPrivate: row.anyPrivate})
			got, err := core.ProjectKeptIssueKeysForTest(ctx, rig.Database.Pool, "", http.StatusConflict, []byte(row.kept), apirefusal.V2)
			if err != nil || string(got) != want {
				t.Errorf("the repeat = %s (%v), want %s", got, err, want)
			}
		})
	}
}

func TestAKeptProblemShowsItsStepsAndNoIssueThatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	rig.MakePrivate(t)
	route := core.NewMountForTest(core.MountFieldsForTest{Route: core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Shape: core.RouteShapeForTest{Status: http.StatusOK, Response: model.Issue{}}}})})
	ctx := core.WithHeldViewerForTest(context.WithValue(t.Context(), core.MountKeyForTest{}, route),
		model.Viewer{Sees: []string{apitest.BrokerTestProject}, Open: true, AnyPrivate: true})
	const noReason = `{"code":"STATUS_WRITE_NOT_PERMITTED","error":"` + core.KeptRefusalTextForTest + `","invocation_steps":[{"key":"note"}]}`
	const wrote = `{"code":"STATUS_WRITE_NOT_PERMITTED","error":"It stays todo.","invocation_steps":[{"key":"%s"}]}`
	whole := func(refusal string) string {
		problem, err := apirefusal.ProblemOf("STATUS_WRITE_NOT_PERMITTED", "Not permitted", http.StatusConflict, []byte(refusal))
		if err != nil {
			t.Fatal(err)
		}
		return string(problem)
	}
	const named = `{"code":"STATUS_WRITE_NOT_PERMITTED","error":"%s stays todo.","invocation_steps":[{"key":"note"}]}`
	withoutStatus := func(problem string) string {
		return strings.TrimSpace(strings.Replace(problem, `"status":409,`, "", 1))
	}
	for _, row := range []struct{ name, kept, want string }{
		{"its text names a hidden issue", fmt.Sprintf(named, hidden), noReason},
		{"its text names a hidden issue, stored as a whole problem", whole(fmt.Sprintf(named, hidden)), whole(noReason)},
		{"its text names a hidden issue, stored as a problem with no status", withoutStatus(whole(fmt.Sprintf(named, hidden))), withoutStatus(whole(noReason))},
		{"the steps of the refused write name a hidden issue", `{"code":"STATUS_WRITE_NOT_PERMITTED","error":"It stays todo.","steps":[{"detail":"` + hidden + ` stays todo."}],"invocation_steps":[{"key":"note"}]}`, noReason},
		{"the key of a step of its invocation names a hidden issue", fmt.Sprintf(wrote, hidden), fmt.Sprintf(wrote, hidden)},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := core.ProjectKeptIssueKeysForTest(ctx, rig.Database.Pool, "", http.StatusConflict, []byte(row.kept), apirefusal.V2Problem)
			if err != nil || string(got) != row.want {
				t.Errorf("the repeat = %s (%v), want %s", got, err, row.want)
			}
		})
	}
}

func TestARepeatedRefusalNamesItsStepsAsTheFormOfItsAnswerDoes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.PrivateTestProject}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": parent, "labels": []string{"legion"}})
	apitest.SetIssueStatus(t, rig.Handler, child, "in_progress")
	rig.MakePrivate(t)

	send := func(token, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, method, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set(contracts.DispatchInvocationIDHeader, "forms")
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		return rig.Serve(request)
	}
	if noted := send(apitest.ScopedToken, http.MethodPost, "/api/v2/issues/"+parent+"/comments", "note", map[string]any{"body": "An earlier step."}); noted.Code != http.StatusCreated {
		t.Fatalf("the earlier step: %d %s", noted.Code, noted.Body)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)

	for _, row := range []struct {
		key               string
		plain, keepsSteps bool
	}{
		{"kept-problem-with-steps", false, true},
		{"kept-problem-without-steps", false, false},
		{"kept-plain-with-steps", true, true},
		{"kept-plain-without-steps", true, false},
	} {
		t.Run(row.key, func(t *testing.T) {
			patch := func(token string) *httptest.ResponseRecorder {
				return send(token, http.MethodPatch, "/api/v2/issues/"+parent, row.key, map[string]any{"status": "done", "include_children": true})
			}
			first := patch(apitest.NamingToken)
			if !row.keepsSteps {
				apitest.SeedExec(t, rig.Database, "take the steps out of the kept refusal", `
					update request_keys k set response = convert_to((convert_from(k.response, 'UTF8')::jsonb - 'invocation_steps')::text, 'UTF8')
					from request_invocation_steps s where s.login = k.login and s.physical_key = k.idempotency_key and s.step_key = $1`, row.key)
			}
			if row.plain {
				apitest.SeedExec(t, rig.Database, "keep the refusal in the plain form, as an earlier build did", `
					update request_keys k set
						response = convert_to(replace(convert_from(k.response, 'UTF8'), '"invocation_steps":', '"steps":'), 'UTF8'),
						headers = (k.headers - $2::text[]) || '{"Content-Type":["application/json"]}'::jsonb
					from request_invocation_steps s where s.login = k.login and s.physical_key = k.idempotency_key and s.step_key = $1`,
					row.key, []string{requestkit.StoredProblemRepresentationForTest, core.StoredOwnRefusalForTest})
			}
			for _, answer := range []struct {
				name               string
				response           *httptest.ResponseRecorder
				replays, seesChild bool
			}{
				{"the first answer", first, false, true},
				{"the first caller's repeat", patch(apitest.NamingToken), true, true},
				{"the repeat of a caller who may not see the child", patch(apitest.ScopedToken), true, false},
			} {
				if answer.response.Code != http.StatusForbidden || answer.response.Header().Get("Content-Type") != apirefusal.ProblemContentType || apitest.Replayed(answer.response) != answer.replays {
					t.Errorf("%s: %d %s, replayed %t, want a 403 problem", answer.name, answer.response.Code, answer.response.Header().Get("Content-Type"), apitest.Replayed(answer.response))
				}
				members := apitest.DecodeBody[map[string]json.RawMessage](t, answer.response)
				if got := string(members["invocation_steps"]); got != `[{"key":"note","state":"answered","status":201}]` {
					t.Errorf("%s: invocation_steps = %s, want the earlier step: %s", answer.name, got, answer.response.Body)
				}
				if member, held := members["steps"]; held {
					t.Errorf("%s holds steps too: %s", answer.name, member)
				}
				if tells := strings.Contains(answer.response.Body.String(), child); tells != answer.seesChild {
					t.Errorf("%s names %s: %t, want %t: %s", answer.name, child, tells, answer.seesChild, answer.response.Body)
				}
			}
		})
	}
	if named := send(apitest.ScopedToken, http.MethodPost, "/api/v2/issues/"+parent+"/comments", child, map[string]any{"body": "A step whose key reads as a hidden issue."}); named.Code != http.StatusCreated {
		t.Fatalf("the step with the key %s: %d %s", child, named.Code, named.Body)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	refuse := func(token string) *httptest.ResponseRecorder {
		return send(token, http.MethodPatch, "/api/v2/issues/"+parent, "unknown-status", map[string]any{"status": "unknown"})
	}
	first, repeat := refuse(apitest.NamingToken), refuse(apitest.ScopedToken)
	if first.Code != http.StatusBadRequest || !strings.Contains(first.Body.String(), `{"key":"`+child+`"`) || strings.Contains(first.Body.String(), core.KeptRefusalTextForTest) {
		t.Fatalf("the first answer: %d %s, want a 400 with its reason and the step %s", first.Code, first.Body, child)
	}
	if !apitest.Replayed(repeat) || repeat.Code != first.Code || repeat.Body.String() != first.Body.String() {
		t.Errorf("the repeat of a caller who may not see %s: %d %s, replayed %t, want the first answer: %s", child, repeat.Code, repeat.Body, apitest.Replayed(repeat), first.Body)
	}
}

func TestARepeatedRefusalOfAParentKeepsItsReason(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	child := rig.Issue(t, apitest.BrokerTestProject, "Public child", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	rig.MakePrivate(t)
	for _, write := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create", http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "title": "Child to file"}},
		{"patch", http.MethodPatch, "/api/v2/issues/" + child, map[string]any{}},
	} {
		for name, parent := range map[string]string{"hidden": hidden, "absent": apitest.PrivateTestProject + "-9999"} {
			t.Run(write.name+", a parent that is "+name, func(t *testing.T) {
				body := maps.Clone(write.body)
				body["parent"] = parent
				key := uuid.NewString()
				send := func() *httptest.ResponseRecorder {
					request := rig.Caller.Presenting(t, write.method, write.path, apitest.ScopedToken, body)
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					return rig.Serve(request)
				}
				first, repeat := send(), send()
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, first); refusal.Code != "PARENT_INPUT" ||
					refusal.Error != "parent issue "+parent+" not found" {
					t.Fatalf("the first refusal = %d %s, want PARENT_INPUT for %s", first.Code, first.Body, parent)
				}
				if repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the request did not replay its kept refusal: %d %s", repeat.Code, repeat.Body)
				}
				if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() {
					t.Errorf("the repeat = %d %s, want the first refusal, %d %s", repeat.Code, repeat.Body, first.Code, first.Body)
				}
			})
		}
	}
}

func TestARepeatedRefusalOfAnAssigneeIsTheSameForEachNameOfAProjectThatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Public issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	rig.MakePrivate(t)
	repeats := map[string]string{}
	for _, row := range []struct {
		name, key string
		kept      bool
	}{
		{"an issue of the private project", hidden, false},
		{"no issue of the private project", apitest.PrivateTestProject + "-999999", false},
		{"no project", "ZZZ-999999", false},
		{"no issue of the public project", apitest.BrokerTestProject + "-999999", true},
		{"no key", "nobody", true},
	} {
		t.Run("a name that spells "+row.name, func(t *testing.T) {
			login, key := row.key+"@example.com", uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, apitest.ScopedToken, map[string]any{"assignee": login})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first, repeat := send(), send()
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, first); refusal.Code != "ASSIGNEE_NOT_ALLOWED" || !strings.Contains(refusal.Error, login) {
				t.Fatalf("the first refusal = %d %s, want ASSIGNEE_NOT_ALLOWED for %s", first.Code, first.Body, login)
			}
			if !apitest.Replayed(repeat) || repeat.Code != first.Code {
				t.Fatalf("the repeat = %d %s, want the kept refusal", repeat.Code, repeat.Body)
			}
			if row.kept {
				if repeat.Body.String() != first.Body.String() {
					t.Errorf("the repeat = %s, want the first refusal, %s", repeat.Body, first.Body)
				}
				return
			}
			repeats[row.key] = repeat.Body.String()
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, repeat); refusal.Error != core.KeptRefusalTextForTest {
				t.Errorf("the repeat = %s, want it without its reason", repeat.Body)
			}
		})
	}
	for key, repeat := range repeats {
		if repeat != repeats[hidden] {
			t.Errorf("the repeat for %s = %s, want what the one for an issue of the private project gives, %s", key, repeat, repeats[hidden])
		}
	}
}

func TestARepeatedRefusalOfOneOfSeveralBlockersDoesNotTellThatAnotherExists(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Public issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private blocker", nil)
	rig.MakePrivate(t)
	const public = "PUB"
	apitest.RequireTaken(t, "create a public project whose issues sort after the private ones",
		rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": public, "name": public}), http.StatusCreated)
	path := "/api/v2/issues/" + issue
	for _, row := range []struct{ name, member, code, absent string }{
		{"in the private project", "blocked_by", "BLOCKED_BY_INPUT", apitest.PrivateTestProject + "-9999"},
		{"in a public project", "blocked_by", "BLOCKED_BY_INPUT", public + "-9999"},
		{"in no project", "blocked_by", "BLOCKED_BY_INPUT", "ZZZ-9999"},
		{"in a public project", "needs", "NEEDS_INPUT", public + "-9999"},
	} {
		t.Run("the absent issue of "+row.member+" is "+row.name, func(t *testing.T) {
			body := map[string]any{row.member: []string{hidden, row.absent}}
			notFound := func(key string) string { return row.member + " issue " + key + " not found" }
			key := uuid.NewString()
			whole := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPatch, path, body, apitest.BrokerTestPerson, key)
			}
			scoped := func(key string) *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPatch, path, apitest.ScopedToken, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first := whole()
			for _, step := range []struct {
				name, want string
				response   *httptest.ResponseRecorder
			}{
				{"the person, who sees the private blocker", notFound(row.absent), first},
				{"the repeat with a token for the public project", core.KeptRefusalTextForTest, scoped(key)},
				{"a new request with that token", notFound(hidden), scoped(uuid.NewString())},
				{"the person's own repeat", notFound(row.absent), whole()},
			} {
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, step.response); refusal.Code != row.code || refusal.Error != step.want {
					t.Errorf("%s = %d %s, want %s with %q", step.name, step.response.Code, step.response.Body, row.code, step.want)
				}
			}
		})
	}
}

func TestKeptIssueReplyOmitsUnverifiedRelationships(t *testing.T) {
	t.Parallel()
	lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: lost})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Public parent at the original write", map[string]any{"priority": 1})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent})
	path := "/api/v1/issues/" + child
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPatch, path, apitest.ScopedToken, map[string]string{"title": "Renamed child"})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	initial := send()
	apitest.RequireTaken(t, "keep the original issue answer", initial, http.StatusOK)
	if !strings.Contains(initial.Body.String(), parent) {
		t.Fatalf("the original answer did not hold the public parent: %s", initial.Body)
	}
	rig.MakePrivate(t)
	before := lost.Failed.Load()
	replayed := send()
	if lost.Failed.Load() != before+1 {
		t.Fatalf("injected visibility lookup failures during replay: %d, want 1", lost.Failed.Load()-before)
	}
	if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the request did not replay its kept answer: %s", replayed.Body)
	}
	apitest.RequireTaken(t, "replay the committed issue answer", replayed, http.StatusOK)
	issue := apitest.DecodeBody[model.Issue](t, replayed)
	if issue.Key != child || issue.Title != "Renamed child" || issue.ResolvedPriority == nil ||
		*issue.ResolvedPriority != 1 || issue.Parent != nil || issue.PriorityFrom != nil {
		t.Errorf("the kept reply lost the committed issue or named its unverified priority source or parent: %s", replayed.Body)
	}
}

func TestKeptConflictOmitsUnverifiedBlockers(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
				Tracer: lost, ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject},
			})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Parent to close", nil)
			const title = "Open child whose access must be checked"
			child := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"parent": parent})
			apitest.SetIssueStatus(t, rig.Handler, child, "in_progress")
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPatch, "/api/"+version+"/issues/"+parent, apitest.ScopedToken, map[string]string{"status": "done"})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			initial := send()
			apitest.RequireParentStatusConflict(t, "keep the original conflict", initial, child)
			if !strings.Contains(initial.Body.String(), "in_progress") {
				t.Fatalf("the original conflict did not carry the child's status: %s", initial.Body)
			}
			rig.MakePrivate(t)
			before := lost.Failed.Load()
			replayed := send()
			if lost.Failed.Load() != before+1 {
				t.Fatalf("injected visibility lookup failures during replay: %d, want 1", lost.Failed.Load()-before)
			}
			if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the request did not replay its kept refusal: %s", replayed.Body)
			}
			apitest.RequireTaken(t, "replay the kept conflict without unverified blockers", replayed, http.StatusConflict)
			got := apitest.DecodeBody[core.ParentStatusConflictBodyForTest](t, replayed)
			if got.Code != "PARENT_STATUS_CONFLICT" || len(got.Issues) != 0 {
				t.Errorf("the kept refusal lost its code or kept unverified blockers: %s", replayed.Body)
			}
			requireNoneOf(t, replayed, child, title, "in_progress")
			if version == "v2" {
				requireConflictProblem(t, "the original conflict", initial)
				requireConflictProblem(t, "the replayed conflict", replayed)
			}
		})
	}
}

func TestKeptParentStatusConflictDoesNotNameAPrivateChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, suffix, body, code string
	}{
		{"patch", http.MethodPatch, "", `{"status":"done"}`, "PARENT_STATUS_CONFLICT"},
		{"status change", http.MethodPost, "/status-change", `{"status":"done","dry_run":true}`, "PARENT_STATUS_CONFLICT"},
		{"foreign child", http.MethodPatch, "", `{"status":"done","refuse_open_foreign_children":true}`, "FOREIGN_CHILD_OPEN"},
	} {
		for _, kept := range []struct {
			name             string
			v2, earlierBuild bool
		}{
			{name: "v1"},
			{name: "v2", v2: true},
			{name: "v2 full problem", v2: true},
			{name: "v2 kept by an earlier build", v2: true, earlierBuild: true},
		} {
			t.Run(tc.name+" over "+kept.name, func(t *testing.T) {
				opts := testserver.TestServerOptions{}
				if tc.code == "PARENT_STATUS_CONFLICT" {
					opts.ParentStatusRuleProjects = []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
				}
				rig := testserver.NewPrivateProjectRig(t, opts)
				visibleProject := apitest.BrokerTestProject
				if tc.code == "FOREIGN_CHILD_OPEN" {
					visibleProject = "OPEN"
					apitest.RequireTaken(t, "create the other public project",
						rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": visibleProject, "name": visibleProject}), http.StatusCreated)
				}
				parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
				visible := rig.Issue(t, visibleProject, "Visible open child", map[string]any{"parent": parent})
				const hiddenTitle = "Open child whose project closes"
				hidden := rig.Issue(t, apitest.PrivateTestProject, hiddenTitle, map[string]any{"parent": parent})
				apitest.SetIssueStatus(t, rig.Handler, hidden, "in_progress")
				method, path := tc.method, "/api/v1/issues/"+parent+tc.suffix
				if kept.v2 {
					method, path = http.MethodPatch, "/api/v2/issues/"+parent
				}
				insideKey, outsideKey := uuid.NewString(), uuid.NewString()
				inside := func() *httptest.ResponseRecorder {
					request := httptest.NewRequest(method, path, strings.NewReader(tc.body))
					request.Header = apitest.AsUser(apitest.BrokerTestPerson)
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set(contracts.IdempotencyKeyHeader, insideKey)
					return rig.Serve(request)
				}
				outside := func() *httptest.ResponseRecorder {
					request := rig.Caller.Presenting(t, method, path, apitest.ScopedToken, json.RawMessage(tc.body))
					request.Header.Set(contracts.IdempotencyKeyHeader, outsideKey)
					return rig.Serve(request)
				}
				checkConflict := func(response *httptest.ResponseRecorder, keys ...string) {
					t.Helper()
					requireConflict(t, "the conflict", response, tc.code, keys...)
					if kept.v2 {
						requireConflictProblem(t, "the conflict", response)
					}
				}
				authorized, public := inside(), outside()
				checkConflict(authorized, hidden, visible)
				checkConflict(public, hidden, visible)
				if answer := apitest.DecodeBody[core.ParentStatusConflictBodyForTest](t, public); !strings.Contains(answer.Error, "in_progress") {
					t.Fatalf("the first scoped conflict did not carry the private-to-be detail: %s", public.Body)
				}
				if kept.earlierBuild {
					rig.UnmarkKeptRefusals(t, insideKey, outsideKey)
				} else if kept.name == "v2 full problem" {
					rig.KeepFullProblemRefusals(t, map[string][]byte{
						insideKey: authorized.Body.Bytes(), outsideKey: public.Body.Bytes(),
					})
				}
				rig.MakePrivate(t)
				apitest.RequireTaken(t, "read the hidden child after revocation",
					rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+hidden, nil), http.StatusNotFound)
				fullReplay, scopedReplay := inside(), outside()
				for _, response := range []*httptest.ResponseRecorder{fullReplay, scopedReplay} {
					if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Fatalf("the request did not replay its kept conflict: %s", response.Body)
					}
				}
				if fullReplay.Body.String() != authorized.Body.String() ||
					fullReplay.Header().Get("Content-Type") != authorized.Header().Get("Content-Type") {
					t.Errorf("the authorized conflict changed on replay: %s %s", fullReplay.Header().Get("Content-Type"), fullReplay.Body)
				}
				checkConflict(scopedReplay, visible)
				requireNoneOf(t, scopedReplay, hidden, hiddenTitle, "in_progress")
			})
		}
	}
}

func TestARepeatedOutageRefusalNamesNoIssueThatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}})
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(rig.Caller.Jkt))
	path := "/api/v2/projects/" + apitest.BrokerTestProject + "/legion-outages"
	send := func(key string, body map[string]any) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, path, "daemon", body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	end := func(key string) *httptest.ResponseRecorder {
		return send(key, map[string]any{"action": "end", "item": 1, "effect": 2})
	}
	checkConflict := func(what string, response *httptest.ResponseRecorder, keys ...string) {
		t.Helper()
		requireConflict(t, what, response, "PARENT_STATUS_CONFLICT", keys...)
		requireConflictProblem(t, what, response)
	}

	opened := send("join", apitest.OutageJoin(1, 1, "dispatch", "start failed"))
	apitest.RequireTaken(t, "open the outage", opened, http.StatusOK)
	outage := apitest.DecodeBody[core.LegionOutageRecordForTest](t, opened).Issue
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible open child", map[string]any{"parent": outage})
	const hiddenTitle = "Open child whose project closes"
	hidden := rig.Issue(t, apitest.PrivateTestProject, hiddenTitle, map[string]any{"parent": outage})
	closed := rig.Issue(t, apitest.PrivateTestProject, "Closed child whose project closes", map[string]any{"parent": outage})
	below := rig.Issue(t, apitest.BrokerTestProject, "Visible issue below the closed child", map[string]any{"parent": closed})
	apitest.SetIssueStatus(t, rig.Handler, closed, "done")
	checkConflict("the refused end", end("end"), visible, hidden, below)

	rig.MakePrivate(t)
	checkConflict("a new end", end("new-end"), visible, below)
	repeat := end("end")
	if repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the end did not replay its kept refusal: %s", repeat.Body)
	}
	checkConflict("the repeat", repeat, visible, below)
	requireNoneOf(t, repeat, hidden, hiddenTitle, closed)
}

func TestEachKeptRefusalThatNamesIssuesHidesWhatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	rig.MakePrivate(t)
	kept := map[string]string{
		"issues":  `{"code":"PARENT_STATUS_CONFLICT","error":"` + hidden + ` is open.","issues":[{"key":"` + hidden + `","title":"Private issue","status":"todo","relation":"child"}]}`,
		"changed": `{"code":"ISSUE_CHANGED","error":"The issue changed.","changed":[{"key":"` + hidden + `","status":"todo","parent":null,"previous_last_seq":1}]}`,
	}
	namesIssuesIn := func(body any, member string) bool {
		declared := reflect.TypeOf(body)
		if declared == nil || declared.Kind() != reflect.Struct {
			return false
		}
		return slices.ContainsFunc(reflect.VisibleFields(declared), func(field reflect.StructField) bool {
			return field.Tag.Get("json") == member
		})
	}
	namesIssues := func(route core.ApiRouteForTest) bool {
		return usecases.KeyedMethodForTest(route) && slices.ContainsFunc(slices.Concat(route.Shape.Refusals, route.Shape.Also), func(refusal core.RouteAnswerForTest) bool {
			return refusal.Status >= http.StatusBadRequest &&
				slices.ContainsFunc(slices.Collect(maps.Keys(kept)), func(member string) bool { return namesIssuesIn(refusal.Body, member) })
		})
	}
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(rig.Served).TestHooks.Enabled, namesIssues)
	checked := map[string]int{}
	for _, route := range core.RoutesAndEntries(testserver.ServedRoutes(rig.Served)) {
		if !namesIssues(route) {
			continue
		}
		mounted := core.NewMountForTest(core.MountFieldsForTest{Route: &route})
		ctx := core.WithHeldViewerForTest(context.WithValue(t.Context(), core.MountKeyForTest{}, mounted),
			model.Viewer{Sees: []string{apitest.BrokerTestProject}, Open: true, AnyPrivate: true})
		for _, refusal := range slices.Concat(route.Shape.Refusals, route.Shape.Also) {
			for member, body := range kept {
				if refusal.Status < http.StatusBadRequest || !namesIssuesIn(refusal.Body, member) {
					continue
				}
				checked[member]++
				got, err := core.ProjectKeptIssueKeysForTest(ctx, rig.Database.Pool, "", refusal.Status, []byte(body), apirefusal.V2)
				if err != nil || strings.Contains(string(got), hidden) {
					t.Errorf("%s %s repeats its kept %d %T as %s (%v), want no word of %s", route.Method, route.Pattern, refusal.Status, refusal.Body, got, err, hidden)
				}
			}
		}
		visits.Add(route)
	}
	if len(checked) != len(kept) {
		t.Fatalf("the refusals that name issues, by member: %v, want some for each of %d members", checked, len(kept))
	}
}

func requireConflict(t *testing.T, what string, response *httptest.ResponseRecorder, code string, keys ...string) {
	t.Helper()
	apitest.RequireTaken(t, what, response, http.StatusConflict)
	answer := apitest.DecodeBody[core.ParentStatusConflictBodyForTest](t, response)
	named := make([]string, 0, len(answer.Issues))
	for _, issue := range answer.Issues {
		named = append(named, issue.Key)
		if !strings.Contains(answer.Error, issue.Key) {
			t.Errorf("%s does not name %s in its text: %s", what, issue.Key, response.Body)
		}
	}
	slices.Sort(named)
	slices.Sort(keys)
	if answer.Code != code || !slices.Equal(named, keys) {
		t.Errorf("%s = %s over %q, want %s over %q", what, answer.Code, named, code, keys)
	}
}

func requireConflictProblem(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if got := response.Header().Get("Content-Type"); got != apirefusal.ProblemContentType {
		t.Errorf("%s is answered under %q, want %s: %s", what, got, apirefusal.ProblemContentType, response.Body)
	}
	if problem := apitest.DecodeBody[dispatchwire.Problem](t, response); problem.Detail != problem.Error {
		t.Errorf("%s has the detail %q, want its error %q: %s", what, problem.Detail, problem.Error, response.Body)
	}
}

func requireNoneOf(t *testing.T, response *httptest.ResponseRecorder, hidden ...string) {
	t.Helper()
	for _, text := range hidden {
		if strings.Contains(response.Body.String(), text) {
			t.Errorf("the replay discloses %q of the hidden child: %s", text, response.Body)
		}
	}
}

func TestKeptConflictMasksAnIssueNamedOnlyInItsReason(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible blocker", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private change subject", nil)
	rig.MakePrivate(t)
	conflict := core.ParentStatusConflictBodyForTest2((core.NewParentStatusConflictForTest(core.ParentStatusConflictFieldsForTest{Issues: []core.ParentStatusConflictIssueForTest{*core.NewParentStatusConflictIssueForTest(core.ParentStatusConflictIssueFieldsForTest{
		Key: visible, Title: "Visible blocker", Status: "done", Relation: core.RelationParentForTest, Of: hidden, Reason: "is done",
	})}})), "PARENT_STATUS_CONFLICT")
	original, err := json.Marshal(conflict)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conflict.Error, hidden) || conflict.Issues[0].Key == hidden {
		t.Fatal("the generated fixture must carry the hidden address only in its reason")
	}
	route := core.NewMountForTest(core.MountFieldsForTest{Route: core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Shape: core.RouteShapeForTest{
		Refusals: []core.RouteAnswerForTest{{Status: http.StatusConflict, Body: core.ParentStatusConflictBodyForTest{}}},
	}}})})
	ctx := context.WithValue(t.Context(), core.MountKeyForTest{}, route)
	for _, authorized := range []bool{true, false} {
		sees := []string{apitest.BrokerTestProject}
		if authorized {
			sees = append(sees, apitest.PrivateTestProject)
		}
		ctx := core.WithHeldViewerForTest(ctx, model.Viewer{Sees: sees, Open: true, AnyPrivate: true})
		got, err := core.ProjectKeptIssueKeysForTest(ctx, rig.Database.Pool, "", http.StatusConflict, original, apirefusal.V2)
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			if string(got) != string(original) {
				t.Errorf("authorized replay changed: %s", got)
			}
		} else if strings.Contains(string(got), hidden) || !strings.Contains(string(got), visible) {
			t.Errorf("replay kept a hidden address in the reason or lost the visible blocker: %s", got)
		}
	}
}

func TestARepeatedDuplicateRefusalMatchesANewRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		hidden            int
		titleNamesPrivate bool
	}{
		{"the first candidate is hidden", 0, false},
		{"a candidate after the first is hidden", 1, false},
		{"the visible candidate's title names a private issue", 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.NearCopyVerdictOptions(t))
			testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
			private := rig.Issue(t, apitest.PrivateTestProject, "Private observation", nil)
			rig.MakePrivate(t)
			title := "Astrolabe calibration drifts after a reseat"
			if row.titleNamesPrivate {
				title += " " + private
			}
			for range 2 {
				rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"spec": apitest.DuplicateSpecAstrolabe})
			}
			send := func(key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": apitest.BrokerTestProject, "title": title, "spec": apitest.DuplicateSpecAstrolabe},
					"bob", key)
			}
			key := uuid.NewString()
			first := apitest.RequireDuplicateRefusal(t, send(key))
			if len(first.Candidates) != 2 {
				t.Fatalf("the first refusal names %+v, want two candidates", first.Candidates)
			}
			hidden := first.Candidates[row.hidden].Key
			apitest.ReserveForItsAuthor(t, rig.Database, graphstore.KindIssue, hidden)
			replay, fresh := send(key), send(uuid.NewString())
			repeated, current := apitest.RequireDuplicateRefusal(t, replay), apitest.RequireDuplicateRefusal(t, fresh)
			if !apitest.Replayed(replay) || apitest.Replayed(fresh) {
				t.Fatalf("replayed headers: repeat=%t fresh=%t", apitest.Replayed(replay), apitest.Replayed(fresh))
			}
			if len(current.Candidates) != 1 || current.Candidates[0].Key == hidden {
				t.Fatalf("the new request names %+v, want only the visible candidate", current.Candidates)
			}
			if repeated.Code != current.Code || repeated.Error != current.Error ||
				!reflect.DeepEqual(repeated.Candidates, current.Candidates) {
				t.Errorf("the repeated refusal = %s, want the new request's refusal %s", replay.Body, fresh.Body)
			}
		})
	}
}

func TestARepeatedRefusalThatNamesEarlierStepsIsReadWholeOnceACandidateIsHidden(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.NearCopyVerdictOptions(t))
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	const title = "Astrolabe calibration drifts after a reseat"
	var host string
	for range 2 {
		host = rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"spec": apitest.DuplicateSpecAstrolabe})
	}
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	testcleanup.Add(t, client.CloseIdleConnections)
	invocation, digest := uuid.NewString(), strings.Repeat("a", 64)
	send := func(path, key string, body map[string]any) (*http.Response, []byte) {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		apitest.WithPerson(request, "bob").Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
		request.Header.Set(contracts.DispatchInvocationDigestHeader, digest)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read the answer of %s under Content-Length %d after %d bytes: %v", path, response.ContentLength, len(answer), err)
		}
		return response, answer
	}
	if noted, answer := send("/api/v2/issues/"+host+"/comments", "note", map[string]any{"body": "An earlier step."}); noted.StatusCode != http.StatusCreated {
		t.Fatalf("the earlier step: %d %s", noted.StatusCode, answer)
	}
	type refusal struct {
		apitest.DuplicateRefusal
		Steps []struct{ Key string } `json:"invocation_steps"`
	}
	refused := func(what string, candidates int) (*http.Response, refusal) {
		t.Helper()
		response, answer := send("/api/v2/issues", "create", map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "spec": apitest.DuplicateSpecAstrolabe,
		})
		var read refusal
		if err := json.Unmarshal(answer, &read); err != nil {
			t.Fatalf("%s: %v: %s", what, err, answer)
		}
		if response.StatusCode != http.StatusConflict || read.Code != "POSSIBLE_DUPLICATE" ||
			len(read.Candidates) != candidates || len(read.Steps) != 1 || read.Steps[0].Key != "note" {
			t.Fatalf("%s: %d %s, want POSSIBLE_DUPLICATE with %d candidates and the earlier step", what, response.StatusCode, answer, candidates)
		}
		return response, read
	}
	_, first := refused("the first refusal", 2)
	hidden := first.Candidates[0].Key
	apitest.ReserveForItsAuthor(t, rig.Database, graphstore.KindIssue, hidden)
	repeat, second := refused("the repeat", 1)
	if repeat.Header.Get(contracts.IdempotencyReplayedHeader) != "?1" || second.Candidates[0].Key == hidden {
		t.Fatalf("the repeat (replayed %q) names %+v, want the stored refusal without %s",
			repeat.Header.Get(contracts.IdempotencyReplayedHeader), second.Candidates, hidden)
	}
}
