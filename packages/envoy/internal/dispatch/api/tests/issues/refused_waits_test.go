//go:build testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARefusedWaitGivesNoOtherAnswerAndWritesNoWarning(t *testing.T) {
	t.Parallel()
	const warnsOfEachCheckNotMade = "a related check"
	for name, build := range map[string]func(t *testing.T, logger *slog.Logger) (http.Handler, func(nth int) *http.Request){
		"a close that moves the issue": func(t *testing.T, logger *slog.Logger) (http.Handler, func(int) *http.Request) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
			keys := apitest.CreateListedIssues(t, handler, "CORE", 2)
			return handler, func(int) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+keys[0],
					map[string]any{"status": "done", "rank": map[string]string{"after": keys[1]}}, "alice")
			}
		},
		"a write that names a session new to the server": func(t *testing.T, logger *slog.Logger) (http.Handler, func(int) *http.Request) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
			keys := apitest.CreateListedIssues(t, handler, "CORE", 1)
			return handler, func(int) *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+keys[0],
					map[string]any{"title": "Renamed by a session", "actor": map[string]string{"kind": "session", "id": uuid.NewString()}}, "")
				request.Header.Set("Authorization", "Bearer agent-token")
				return request
			}
		},
		"a token of the secrets broker": func(t *testing.T, logger *slog.Logger) (http.Handler, func(int) *http.Request) {
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Logger: logger})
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
		warnsOfEachCheckNotMade: func(t *testing.T, logger *slog.Logger) (http.Handler, func(int) *http.Request) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}, Logger: logger})
			apitest.CreateListedIssues(t, handler, "CORE", 1)
			return handler, func(int) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/projects/CORE/related?title=listed", nil, "alice")
			}
		},
		"a GitHub snippet": func(t *testing.T, logger *slog.Logger) (http.Handler, func(int) *http.Request) {
			rig := testserver.SnippetRigOn(t, testserver.TestServerOptions{Logger: logger})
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
			records, unwanted := &logtest.Recorder{}, slog.LevelWarn
			if name == warnsOfEachCheckNotMade {
				unwanted = slog.LevelError
			}
			handler, request := build(t, slog.New(records))
			apitest.RequireEachWaitRefused(t, handler, http.StatusOK, request)
			for _, record := range records.Records() {
				if record.Level >= unwanted {
					t.Errorf("a refused wait wrote the %s line %q", record.Level, record.Message)
				}
			}
		})
	}
}

type closeOnChecks struct {
	*testserver.AfterMergeRig
	options       testserver.TestServerOptions
	issue, branch string
}

func newCloseOnChecks(t *testing.T, database *store.Store) *closeOnChecks {
	t.Helper()
	const branch, repo, number = "main", "acme/widgets", 31
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.Store = database
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	rig := &testserver.AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served}
	issue := rig.Issue(t, "A close on checks", ":::check{#k1 when=\"default_branch\"}\nThe trunk builds.\n:::\n")
	rig.Github.Carry(branch, apitest.MergeCommit)
	rig.Github.SetPull(number, apitest.AfterMergePull(issue, number, apitest.HeadCommit, "legion/work", branch, apitest.MergeCommit, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, number, apitest.HeadCommit, issue, branch, apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody("k1", "fail", apitest.MergeCommit, map[string]any{"failed": 1, "run_branch": branch}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": branch}))
	apitest.WantStatus(t, "say that the pass supersedes the fail",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The repaired environment passed."), "alice"), http.StatusOK)
	return &closeOnChecks{AfterMergeRig: rig, options: options, issue: issue, branch: branch}
}

func (rig *closeOnChecks) readAhead(t *testing.T) {
	t.Helper()
	if _, err := api.ServerReadCloseChecksForTest(rig.Served, t.Context(), rig.issue, nil, false); err != nil {
		t.Fatal(err)
	}
	testserver.SettledResultsCut(t, rig.Database, rig.Served)
}

func (rig *closeOnChecks) close(t *testing.T) *http.Request {
	t.Helper()
	return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close",
		map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, rig.issue)}, "alice")
}

func (rig *closeOnChecks) beforeExactBranch(before func()) {
	rig.Github.Mu.Lock()
	defer rig.Github.Mu.Unlock()
	rig.Github.BeforeExactBranch = before
}

func TestARefusedWaitGivesNoOtherAnswerToAResultOrAVerifiedClose(t *testing.T) {
	t.Parallel()
	rig := newCloseOnChecks(t, storetest.Open(t))
	apitest.RequireEachWaitRefused(t, rig.Handler, http.StatusOK, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results", nil, "alice")
	})
	apitest.RequireEachWaitRefused(t, rig.Handler, http.StatusCreated, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
			apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": rig.branch}), "carol")
	})

	rig.readAhead(t)
	apitest.RequireEachWaitRefused(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refused := connwait.RefusedWaitOf(r.Context())
		rig.beforeExactBranch(func() {
			if refused.Reached() {
				t.Errorf("the close asked GitHub for a branch after a wait for a connection was refused")
			}
		})
		rig.Handler.ServeHTTP(w, r)
	}), http.StatusOK, func(int) *http.Request { return rig.close(t) })
}

func TestACloseWhoseTransactionGetsNoConnectionCountsAsALaterRefusal(t *testing.T) {
	t.Parallel()
	const closeRepeats = 2 * time.Second
	longerThanACloseRepeats := connwait.Bounds{First: time.Hour, Later: time.Hour}
	rig := newCloseOnChecks(t, storetest.WithConnectionWaits(t, storetest.Open(t), longerThanACloseRepeats, 6))
	rig.readAhead(t)
	clock := clocktest.New(time.Now())
	options := rig.options
	options.Clock = clock
	closing, _, _ := testserver.NewTestServer(t, options)

	const lastAskedBeforeTheTransaction = 2
	var asked atomic.Int32
	held := make(chan func(), 1)
	rig.beforeExactBranch(func() {
		if asked.Add(1) == lastAskedBeforeTheTransaction {
			held <- storetest.HoldConnections(t, rig.Database.Pool, 0)
		}
	})
	registry := metrics.New()
	waiting := rig.close(t)
	waiting = waiting.WithContext(accesslog.WithObserver(waiting.Context(), accesslog.NewObserver(registry, []string{http.MethodPost})))
	response, answered := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(answered)
		closing.ServeHTTP(response, waiting)
	}()
	moves := 0
	release := testwait.Receive(t, "the connections that the close's transaction waits for", held)
	testwait.Until(t, "the close to answer once its time to repeat has ended", func() (struct{}, bool) {
		_, moved := clock.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			end := now.Add(closeRepeats)
			return end, slices.ContainsFunc(armed, end.Equal)
		})
		if moved {
			moves++
		}
		select {
		case <-answered:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	release()
	t.Logf("probe: the clock moved %d times", moves)
	apitest.RequireTryAgain(t, "the close whose transaction got no connection", response.Result(), apicode.DatabaseBusy)
	counted := accesslog.OverloadRefusalsMetric + `{method="POST",route="/api/v2/issues/{key}/close",code="5xx",error="DATABASE_BUSY",wait="later"} 1` + "\n"
	if refusals := string(registry.Text(accesslog.OverloadRefusalsMetric)); !strings.Contains(refusals, counted) {
		t.Errorf("the refusals read\n%s\nwant the line %s", refusals, counted)
	}
}

func TestAnApprovalRequestWhoseWaitIsRefusedOpensNoAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	document := apitest.CreateInteractionIssue(t, handler, "COVB", "Coverage behind a busy pool", apitest.TwoRequirements).PrimaryArtifactID
	apitest.RefuseEachWait(t, handler, func(int) *http.Request {
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/artifacts/"+document+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}, "")
		request.Header.Set("Authorization", "Bearer agent-token")
		return request
	}, func(what string, refused int, response *httptest.ResponseRecorder) {
		if refused == 0 {
			apitest.WantStatus(t, what, response, http.StatusCreated)
			return
		}
		apitest.RequireTryAgain(t, what, response.Result(), apitest.TryAgainCode(refused))
		if read := apitest.ReadApproval(t, handler, document); read.Approval != nil && read.Approval.State == "awaiting" {
			t.Errorf("%s left the approval of the spec %q, want no request", what, read.Approval.State)
		}
	})
}

func TestAMemberOfReferenceReadsSaysThatItsWaitWasRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	comment := apitest.CreateReferenceAPIComment(t, handler, apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key, "A comment to read.")
	target := apitest.ReferenceReadsOf("v2", "/api/v2/comments/"+comment.ID)
	members := 0
	apitest.RefuseEachWait(t, handler, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	}, func(what string, refused int, response *httptest.ResponseRecorder) {
		if response.Code != http.StatusOK {
			apitest.RequireTryAgain(t, what, response.Result(), apitest.TryAgainCode(refused))
			return
		}
		page := apitest.DecodeBody[core.Page[graph.ReferenceRead]](t, response)
		if len(page.Items) != 1 {
			t.Fatalf("%s: body=%s, want one member", what, response.Body.String())
		}
		member := page.Items[0]
		if refused == 0 {
			if member.Status != http.StatusOK {
				t.Errorf("%s: the member is %d %s, want 200", what, member.Status, member.Body)
			}
			return
		}
		members++
		apitest.RequireTryAgain(t, what, &http.Response{
			StatusCode: member.Status, Header: http.Header{"Retry-After": {member.RetryAfter}}, Body: io.NopCloser(bytes.NewReader(member.Body)),
		}, apitest.TryAgainCode(refused))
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
	apitest.WantStatus(t, "rename the child", rig.Serve(rename(0)), http.StatusOK)
	kept := apitest.WantStatus(t, "send the rename again", rig.Serve(rename(0)), http.StatusOK)
	if parentOf := apitest.DecodeBody[model.Issue](t, kept).Parent; parentOf == nil || *parentOf != parent {
		t.Fatalf("the kept answer names the parent %v, want %s", parentOf, parent)
	}
	apitest.RequireEachWaitRefused(t, rig.Handler, http.StatusOK, rename)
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
	apitest.RequireTryAgain(t, "the refused status change", response.Result(), apicode.Overloaded)
	if refused.Reached() {
		t.Error("the answer to a refused wait waited for a connection")
	}
	if changed := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, response).Changed; changed == nil || len(changed) != 0 {
		t.Errorf("the refusal lists the changes %v, want an empty list", changed)
	}
}

func TestACreateWhoseWaitIsRefusedLogsNoErrorAndGoesOnOnlyWithoutItsNearCopyCheck(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(records)})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	wentOn := 0
	apitest.RefuseEachWait(t, handler, func(int) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": "CORE", "title": uuid.NewString()}, "alice")
	}, func(what string, refused int, response *httptest.ResponseRecorder) {
		if refused != 0 && response.Code != http.StatusCreated {
			apitest.RequireTryAgain(t, what, response.Result(), apitest.TryAgainCode(refused))
			return
		}
		apitest.WantStatus(t, what, response, http.StatusCreated)
		_, skipped := apitest.DecodeBody[struct {
			Advice struct {
				Suggestions map[string]json.RawMessage `json:"suggestions"`
			} `json:"advice"`
		}](t, response).Advice.Suggestions["near_copy_check"]
		if skipped != (refused != 0) {
			t.Errorf("%s says that its near-copy check was not made: %t, want %t: %s", what, skipped, refused != 0, response.Body)
		}
		if skipped {
			wentOn++
		}
	})
	if wentOn == 0 {
		t.Error("no create went on without its near-copy check")
	}
	for _, record := range records.Records() {
		if record.Level >= slog.LevelError {
			t.Errorf("a refused wait wrote the error line %q", record.Message)
		}
	}
}

//nolint:paralleltest // apitest.CaptureDebugLog replaces the process's default logger.
func TestAKeyedWriteThatStoresNothingCanBeSentAgainAfterARefusedWait(t *testing.T) {
	for _, row := range []struct {
		name, api, issue, invocation string
		body                         map[string]any
		want                         int
	}{
		{name: "a value is refused", api: "v1", body: map[string]any{"status": "no-such-status"}, want: http.StatusBadRequest},
		{name: "a value is refused in an invocation", api: "v2", invocation: "a-refused-step", body: map[string]any{"status": "no-such-status"}, want: http.StatusBadRequest},
		{name: "no such issue", api: "v1", issue: "CORE-999", body: map[string]any{"title": "Renamed"}, want: http.StatusNotFound},
		{name: "nothing changes", api: "v1", body: map[string]any{"title": "Kept"}, want: http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := apitest.CaptureDebugLog(t)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateListedIssues(t, handler, "CORE", 1)[0]
			apitest.WantStatus(t, "give the issue its title",
				apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Kept"}, "alice"), http.StatusOK)
			var key string
			send := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/"+row.api+"/issues/"+cmp.Or(row.issue, issue), row.body, "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				if row.invocation != "" {
					request.Header.Set(contracts.DispatchInvocationIDHeader, row.invocation)
					request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
				}
				return request
			}
			apitest.RefuseEachWait(t, handler, func(int) *http.Request {
				key = uuid.NewString()
				return send()
			}, func(what string, refused int, response *httptest.ResponseRecorder) {
				if refused == 0 {
					apitest.WantStatus(t, what, response, row.want)
					return
				}
				apitest.RequireTryAgain(t, what, response.Result(), apitest.TryAgainCode(refused))
				apitest.AwaitFreedKeys(t, database, "the key of "+what+" to be free")
				again := httptest.NewRecorder()
				handler.ServeHTTP(again, send())
				apitest.WantStatus(t, what+", sent again under its key", again, row.want)
			})
			for _, line := range apitest.ErrorLines(logged) {
				t.Errorf("a refused wait wrote the error line %s", line)
			}
		})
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
