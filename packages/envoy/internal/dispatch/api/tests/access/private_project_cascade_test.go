//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func newCascadeRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUB", "name": "PUB"}); created.Code != http.StatusCreated {
		t.Fatalf("create project PUB: status=%d body=%s", created.Code, created.Body.String())
	}
	return rig
}

func TestAScopedIncludeChildrenStopsAtAPrivateChild(t *testing.T) {
	t.Parallel()
	rig := newCascadeRig(t)
	scoped, scopedTitles := rig.CascadeBelow(t, "Picked up over a private child")
	named, _ := rig.CascadeBelow(t, "Picked up by the naming token")
	rig.MakePrivate(t)
	body := map[string]any{"status": "todo", "include_children": true}

	for _, call := range []struct {
		name    string
		members map[string]any
	}{{"the dry run", map[string]any{"dry_run": true}}, {"the call", nil}} {
		answer := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+scoped.Own+"/status-change", apitest.WithMembers(body, call.members))
		text := answer.Body.String()
		if answer.Code != http.StatusOK && answer.Code != http.StatusConflict {
			t.Fatalf("%s: status=%d body=%s", call.name, answer.Code, text)
		}
		for _, hidden := range []string{scoped.Secret, scoped.Far, scopedTitles.Secret, scopedTitles.Far} {
			if strings.Contains(text, hidden) {
				t.Errorf("%s names %q, an issue the cascade leaves out: %s", call.name, hidden, text)
			}
		}
	}
	for key, want := range map[string]string{scoped.Own: "todo", scoped.Secret: model.IssueStatusTriage, scoped.Far: model.IssueStatusTriage} {
		if got := rig.CascadeStatus(t, key); got != want {
			t.Errorf("after the scoped call %s is %s, want %s", key, got, want)
		}
	}

	moved := rig.Send(t, apitest.NamingToken, http.MethodPost, "/api/v1/issues/"+named.Own+"/status-change", body)
	apitest.RequireTaken(t, "the status change of the token that names the private project", moved, http.StatusOK)
	if keys := apitest.CascadeChanged(t, moved.Body.String()); !slices.Contains(keys, named.Secret) || !slices.Contains(keys, named.Far) {
		t.Errorf("the naming token's answer lists %v as changed, want %s and %s among them", keys, named.Secret, named.Far)
	}
	for _, key := range []string{named.Own, named.Secret, named.Far} {
		if got := rig.CascadeStatus(t, key); got != "todo" {
			t.Errorf("after the naming token's call %s is %s, want todo", key, got)
		}
	}
}

func TestAScopedIncludeChildrenStopsAtAPrivateChildThatIsNoStep(t *testing.T) {
	t.Parallel()
	rig := newCascadeRig(t)
	inWork := func(name string) (apitest.CascadeFamily, apitest.CascadeTitles) {
		family, titles := rig.CascadeBelow(t, name)
		for _, key := range []string{family.Own, family.Secret} {
			if moved := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}); moved.Code != http.StatusOK {
				t.Fatalf("move %s to in_progress: status=%d body=%s", key, moved.Code, moved.Body.String())
			}
		}
		return family, titles
	}
	scoped, scopedTitles := inWork("Picked up over a private child already in work")
	named, _ := inWork("Picked up by the naming token over a private child already in work")
	rig.MakePrivate(t)
	body := map[string]any{"status": "todo", "include_children": true}

	for _, call := range []struct {
		name    string
		members map[string]any
	}{{"the dry run", map[string]any{"dry_run": true}}, {"the call", nil}} {
		answer := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+scoped.Own+"/status-change", apitest.WithMembers(body, call.members))
		text := answer.Body.String()
		if answer.Code != http.StatusOK && answer.Code != http.StatusConflict {
			t.Fatalf("%s: status=%d body=%s", call.name, answer.Code, text)
		}
		for _, hidden := range []string{scoped.Secret, scoped.Far, scopedTitles.Secret, scopedTitles.Far} {
			if strings.Contains(text, hidden) {
				t.Errorf("%s names %q, an issue the cascade leaves out: %s", call.name, hidden, text)
			}
		}
	}
	for key, want := range map[string]string{scoped.Own: "todo", scoped.Secret: "in_progress", scoped.Far: model.IssueStatusTriage} {
		if got := rig.CascadeStatus(t, key); got != want {
			t.Errorf("after the scoped call %s is %s, want %s", key, got, want)
		}
	}

	moved := rig.Send(t, apitest.NamingToken, http.MethodPost, "/api/v1/issues/"+named.Own+"/status-change", body)
	apitest.RequireTaken(t, "the status change of the token that names the private project", moved, http.StatusOK)
	if keys := apitest.CascadeChanged(t, moved.Body.String()); !slices.Contains(keys, named.Far) {
		t.Errorf("the naming token's answer lists %v as changed, want %s among them", keys, named.Far)
	}
	for key, want := range map[string]string{named.Own: "todo", named.Secret: "in_progress", named.Far: "todo"} {
		if got := rig.CascadeStatus(t, key); got != want {
			t.Errorf("after the naming token's call %s is %s, want %s", key, got, want)
		}
	}
}

// (withinProjectScope) runs before planStatusChangeUnderLocks takes its locks, so the named
func TestAStatusChangeWhoseIssueTurnedPrivateAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	open := rig.Issue(t, apitest.PrivateTestProject, "Open issue whose project turned private", nil)
	fenced := rig.Issue(t, apitest.PrivateTestProject, "Fenced issue whose project turned private", nil)
	closed := rig.Issue(t, apitest.PrivateTestProject, "Closed issue whose project turned private", nil)
	if moved := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}); moved.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, moved.Code, moved.Body.String())
	}
	if rig.CascadeIssue(t, closed).ClosedAt == nil {
		t.Fatalf("%s has no closed_at after moving to done", closed)
	}
	staleSeq := rig.CascadeIssue(t, fenced).LastSeq + 100
	viewers := make(map[string]context.Context, 2)
	for _, token := range []string{apitest.ScopedToken, apitest.NamingToken} {
		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+open+"/status-change", token, nil)
		caller, _, err := api.ServerOptionalActorForTest(rig.Served, request)
		if err != nil {
			t.Fatal(err)
		}
		ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(rig.Served, t.Context()), caller)
		if _, err := api.ServerRequestViewerForTest(rig.Served, ctx); err != nil {
			t.Fatal(err)
		}
		viewers[token] = ctx
	}
	rig.MakePrivate(t)

	sendDirect := func(token, key string, body map[string]any) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/status-change", token, body)
		request = request.WithContext(viewers[token])
		request.SetPathValue("key", key)
		recorder := httptest.NewRecorder()
		api.ServerChangeIssueStatusForTest(rig.Served, recorder, testserver.WithAdmittedCaller(t, rig.Served, request), api.RecoveryHandleForTest[core.StatusChangeRecoveryForTest]{})
		return recorder
	}

	absent := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+apitest.MissingIssue+"/status-change", map[string]any{"status": "in_progress"})
	if code, _ := testserver.RefusalOf(t, absent); absent.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() {
		t.Fatalf("status change of %s: status=%d body=%s, want 403 %s", apitest.MissingIssue, absent.Code, absent.Body.String(), apicode.ProjectScope.V1Name())
	}
	if strings.Contains(absent.Body.String(), apitest.MissingIssue) {
		t.Fatalf("status change of %s names the missing key: %s", apitest.MissingIssue, absent.Body.String())
	}

	for _, tc := range []struct {
		name string
		key  string
		body map[string]any
	}{
		{"open issue", open, map[string]any{"status": "in_progress"}},
		{"stale expected_sequence", fenced, map[string]any{"status": "in_progress", "expected_sequence": staleSeq}},
		{"closed issue", closed, map[string]any{"status": "done"}},
	} {
		for _, call := range []struct {
			name    string
			members map[string]any
		}{{"call", nil}, {"dry run", map[string]any{"dry_run": true}}} {
			t.Run(tc.name+"/"+call.name, func(t *testing.T) {
				rig.RefusedAsMissing(t, []string{tc.key}, http.StatusForbidden, apicode.ProjectScope.V1Name(), tc.key, apitest.MissingIssue,
					func() *httptest.ResponseRecorder {
						return sendDirect(apitest.ScopedToken, tc.key, apitest.WithMembers(tc.body, call.members))
					},
					func() *httptest.ResponseRecorder { return absent })
			})
		}
	}

	allowed := sendDirect(apitest.NamingToken, open, map[string]any{"status": "in_progress", "dry_run": true})
	apitest.RequireTaken(t, "the naming token's dry run through the direct handler", allowed, http.StatusOK)
	if !strings.Contains(allowed.Body.String(), open) {
		t.Errorf("the naming token's dry run does not name %s: %s", open, allowed.Body.String())
	}
}
