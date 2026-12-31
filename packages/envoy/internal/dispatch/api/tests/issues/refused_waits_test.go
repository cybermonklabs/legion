//go:build testhooks

package issues_test

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireWaitRefused(t *testing.T, what string, response *http.Response) {
	t.Helper()
	code := apicode.DatabaseBusy
	if response.StatusCode == apicode.Overloaded.Status() {
		code = apicode.Overloaded
	}
	apitest.RequireTryAgain(t, what, response, code)
}

func refuseEachWait(t *testing.T, handler http.Handler, request func(nth int) *http.Request, answered func(what string, refused bool, response *httptest.ResponseRecorder)) {
	t.Helper()
	const mostWaits = 200
	for nth := 1; nth <= mostWaits; nth++ {
		sent := request(nth)
		ctx, refused := connwait.RefuseWait(sent.Context(), nth)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sent.WithContext(ctx))
		reached := refused.Reached()
		answered(fmt.Sprintf("the request that has its wait %d refused", nth), reached, response)
		if reached {
			continue
		}
		if nth == 1 {
			t.Fatal("the request waited for no connection")
		}
		return
	}
	t.Fatalf("the request still waits for a connection after %d waits", mostWaits)
}

func requireEachWaitRefused(t *testing.T, handler http.Handler, status int, request func(nth int) *http.Request) {
	t.Helper()
	refuseEachWait(t, handler, request, func(what string, refused bool, response *httptest.ResponseRecorder) {
		t.Helper()
		if refused {
			requireWaitRefused(t, what, response.Result())
			return
		}
		apitest.WantStatus(t, what, response, status)
	})
}

func TestARefusedWaitGivesNoOtherAnswer(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(t *testing.T) (http.Handler, func(nth int) *http.Request){
		"a close that moves the issue": func(t *testing.T) (http.Handler, func(int) *http.Request) {
			handler := testserver.NewTestHandler(t)
			keys := apitest.CreateListedIssues(t, handler, "CORE", 2)
			return handler, func(int) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+keys[0],
					map[string]any{"status": "done", "rank": map[string]string{"after": keys[1]}}, "alice")
			}
		},
		"a write that names a session new to the server": func(t *testing.T) (http.Handler, func(int) *http.Request) {
			handler := testserver.NewTestHandler(t)
			keys := apitest.CreateListedIssues(t, handler, "CORE", 1)
			return handler, func(int) *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+keys[0],
					map[string]any{"title": "Renamed by a session", "actor": map[string]string{"kind": "session", "id": uuid.NewString()}}, "")
				request.Header.Set("Authorization", "Bearer agent-token")
				return request
			}
		},
		"a token of the secrets broker": func(t *testing.T) (http.Handler, func(int) *http.Request) {
			rig := testserver.NewBrokerTokenRig(t)
			apitest.WantStatus(t, "create the token's project",
				rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}), http.StatusCreated)
			return rig.Handler, func(nth int) *http.Request {
				caller := testserver.NewBrokerCaller(t)
				token := fmt.Sprintf("a-token-of-session-%d", nth)
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Session = fmt.Sprintf("ses_%012x", nth)
				rig.Broker.Says(token, answer)
				return caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
			}
		},
		"a related check": func(t *testing.T) (http.Handler, func(int) *http.Request) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
			apitest.CreateListedIssues(t, handler, "CORE", 1)
			return handler, func(int) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/projects/CORE/related?title=listed", nil, "alice")
			}
		},
		"a GitHub snippet": func(t *testing.T) (http.Handler, func(int) *http.Request) {
			rig := testserver.SnippetRigOn(t, testserver.TestServerOptions{})
			apitest.CreateReferenceAPIProject(t, rig.Handler, "CORE")
			apitest.SeedExec(t, rig.Database, "the project's default repository",
				`update projects set default_repo = $1 where key = 'CORE'`, apitest.SnippetRepository)
			return rig.Handler, func(nth int) *http.Request {
				path := fmt.Sprintf("file%d.go", nth)
				rig.Github.Mu.Lock()
				rig.Github.Files[apitest.SnippetRepository+"@"+apitest.SnippetCommit+":"+path] = apitest.SnippetLines(30)
				rig.Github.Mu.Unlock()
				return apitest.NewDispatchRequest(t, http.MethodGet,
					apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, path, 10, 12), nil, "alice")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, request := build(t)
			requireEachWaitRefused(t, handler, http.StatusOK, request)
		})
	}
}

func TestARefusedWaitGivesNoOtherAnswerToAResultOrAVerifiedClose(t *testing.T) {
	t.Parallel()
	const branch, repo, number = "main", "acme/widgets", 31
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A close on checks", ":::check{#k1 when=\"default_branch\"}\nThe trunk builds.\n:::\n")
	rig.Github.Carry(branch, apitest.MergeCommit)
	rig.Github.SetPull(number, apitest.AfterMergePull(issue, number, apitest.HeadCommit, "legion/work", branch, apitest.MergeCommit, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, number, apitest.HeadCommit, issue, branch, apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody("k1", "fail", apitest.MergeCommit, map[string]any{"failed": 1, "run_branch": branch}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": branch}))
	apitest.WantStatus(t, "say that the pass supersedes the fail",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The repaired environment passed."), "alice"), http.StatusOK)

	requireEachWaitRefused(t, rig.Handler, http.StatusOK, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	})
	requireEachWaitRefused(t, rig.Handler, http.StatusCreated, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
			apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": branch}), "carol")
	})

	if _, err := api.ServerReadCloseChecksForTest(rig.Served, t.Context(), issue, nil, false); err != nil {
		t.Fatal(err)
	}
	testserver.SettledResultsCut(t, rig.Database, rig.Served)
	closes := func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, issue)}, "alice")
	}
	beforeExactBranch := func(before func()) {
		rig.Github.Mu.Lock()
		defer rig.Github.Mu.Unlock()
		rig.Github.BeforeExactBranch = before
	}
	const lastAskedBeforeTheTransaction = 2
	var asked atomic.Int32
	held := make(chan func(), 1)
	beforeExactBranch(func() {
		if asked.Add(1) == lastAskedBeforeTheTransaction {
			held <- storetest.HoldConnections(t, rig.Database.Pool, 0)
		}
	})
	waiting := closes(0)
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, waiting)
	testwait.Receive(t, "the connections that the close's transaction waited for", held)()
	apitest.RequireTryAgain(t, "the close whose transaction got no connection", response.Result(), apicode.DatabaseBusy)
	beforeExactBranch(nil)

	requireEachWaitRefused(t, rig.Handler, http.StatusOK, closes)
}

func TestAMemberOfReferenceReadsSaysThatItsWaitWasRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	comment := apitest.CreateReferenceAPIComment(t, handler, apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key, "A comment to read.")
	target := apitest.ReferenceReadsOf("v2", "/api/v2/comments/"+comment.ID)
	members := 0
	refuseEachWait(t, handler, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	}, func(what string, refused bool, response *httptest.ResponseRecorder) {
		if response.Code != http.StatusOK {
			requireWaitRefused(t, what, response.Result())
			return
		}
		page := apitest.DecodeBody[core.Page[graph.ReferenceRead]](t, response)
		if len(page.Items) != 1 {
			t.Fatalf("%s: body=%s, want one member", what, response.Body.String())
		}
		member := page.Items[0]
		if !refused {
			if member.Status != http.StatusOK {
				t.Errorf("%s: the member is %d %s, want 200", what, member.Status, member.Body)
			}
			return
		}
		members++
		requireWaitRefused(t, what, &http.Response{
			StatusCode: member.Status, Header: http.Header{"Retry-After": {member.RetryAfter}}, Body: io.NopCloser(bytes.NewReader(member.Body)),
		})
	})
	if members == 0 {
		t.Error("no refused wait was a member's own")
	}
}

func TestAKeptAnswerIsNotShortenedByARefusedWait(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent in sight", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Child to rename", map[string]any{"parent": parent})
	rig.MakePrivate(t)
	key := uuid.NewString()
	rename := func(int) *http.Request {
		request := rig.Caller.Presenting(t, http.MethodPatch, "/api/v1/issues/"+child, apitest.ScopedToken, map[string]any{"title": "Renamed child"})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return request
	}
	withoutRecipients := func(response *httptest.ResponseRecorder) map[string]any {
		answer := apitest.DecodeBody[map[string]any](t, response)
		delete(answer, "write_recipients")
		return answer
	}
	apitest.WantStatus(t, "rename the child", rig.Serve(rename(0)), http.StatusOK)
	kept := withoutRecipients(apitest.WantStatus(t, "send the rename again", rig.Serve(rename(0)), http.StatusOK))
	if kept["parent"] != parent {
		t.Fatalf("the kept answer names the parent %v, want %s", kept["parent"], parent)
	}
	refuseEachWait(t, rig.Handler, rename, func(what string, refused bool, response *httptest.ResponseRecorder) {
		if refused && response.Code != http.StatusOK {
			requireWaitRefused(t, what, response.Result())
			return
		}
		if answer := withoutRecipients(response); !apitest.Replayed(response) || !reflect.DeepEqual(answer, kept) {
			t.Errorf("%s: %d %v, want the kept answer %v", what, response.Code, answer, kept)
		}
	})
}

func TestARefusedStatusChangeWaitsForNoConnectionToAnswer(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	handler := accesslog.HandlerOn("/api/v2/issues/{key}/status-change", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServerWriteStatusChangeRefusalForTest(served, w, r, &connwait.RefusedError{}, []core.StatusChangeEntry{{Key: "CORE-1", Status: "todo"}})
	}), nil, slog.New(slog.DiscardHandler), nil)
	hidesRows := model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"CORE"}}
	ctx, refused := connwait.RefuseWait(core.WithHeldViewerForTest(t.Context(), hidesRows), 1)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v2/issues/CORE-1/status-change", nil).WithContext(ctx))
	requireWaitRefused(t, "the refused status change", response.Result())
	if refused.Reached() {
		t.Error("the answer to a refused wait waited for a connection")
	}
	if changed := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, response).Changed; changed == nil || len(changed) != 0 {
		t.Errorf("the refusal lists the changes %v, want an empty list", changed)
	}
}

func TestACreateWhoseWaitIsRefusedLogsNoError(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(records)})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	refuseEachWait(t, handler, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": "CORE", "title": uuid.NewString()}, "alice")
	}, func(what string, refused bool, response *httptest.ResponseRecorder) {
		if refused && response.Code != http.StatusCreated {
			requireWaitRefused(t, what, response.Result())
			return
		}
		apitest.WantStatus(t, what, response, http.StatusCreated)
	})
	for _, record := range records.Records() {
		if record.Level >= slog.LevelError {
			t.Errorf("a refused wait wrote the error line %q", record.Message)
		}
	}
}

func TestAListThatKeepsItsNextPagesBoundsAsManyWaitsAsOneThatKeepsNone(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateListedIssues(t, handler, "CORE", 2)
	bounded := func(list string) int {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, list, nil, "alice")
		ctx, waits := connwait.RefuseWait(request.Context(), 0)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(ctx))
		apitest.WantStatus(t, list, response, http.StatusOK)
		return waits.Waits()
	}
	for _, list := range []string{"/api/v2/issues?project=CORE&limit=1&include=billing_owner_email", "/api/v2/projects/CORE/issues?limit=1&include=billing_owner_email"} {
		keepsNone, keeps := bounded(list), bounded(list+"&continuation=true")
		t.Logf("%s: %d bounded waits, and %d with the next pages kept", list, keepsNone, keeps)
		if keeps < keepsNone {
			t.Errorf("%s has %d bounded waits, and %d where it keeps its next pages", list, keepsNone, keeps)
		}
	}
}
