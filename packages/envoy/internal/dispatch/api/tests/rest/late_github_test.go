//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestGitHubWritesWhoseSignInEndsWhileGitHubIsHeldStoreNothing removes the shared
// pre-transaction credential check as its control: each refused write then stores its row. A personal
// token's answers name its expiry, so its rows also show that the refusal takes that name off again.
func TestGitHubWritesWhoseSignInEndsWhileGitHubIsHeldStoreNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		result  bool
		token   bool
		signOut bool
	}{
		{name: "a check result after sign-out", result: true, signOut: true},
		{name: "an issue imported from a pull request after sign-out", signOut: true},
		{name: "an issue imported after slow GitHub with a live sign-in"},
		{name: "an issue imported after its token's revoke", token: true, signOut: true},
		{name: "an issue imported after slow GitHub with a live token", token: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, pair := newGitHubWritePair(t)
			const repo = "acme/widgets"
			path := "/repos/" + repo + "/pulls/73"
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			method, target := http.MethodPost, "/api/v2/issues"
			body := map[string]any{
				"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "Import after the remote answer",
				"external": "https://github.com/acme/widgets/pull/73", "force": true,
			}
			written := `select count(*) from issues`
			if row.result {
				apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md", apitest.TwoChecks)
				path = "/repos/" + repo + "/commits/" + apitest.HeadCommit
				rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{"sha": apitest.HeadCommit})
				})
				target = "/api/v2/issues/" + rig.Issue.Key + "/results"
				body = apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": ""})
				written = `select count(*) from check_results`
			}
			caller, end, code := pair.Cookie, pair.A.SignOut, "NO_IDENTITY"
			renew := func() { caller = apitest.SeedCheckCookie(t, rig.Database) }
			if row.token {
				body["actor"] = map[string]string{"kind": "session", "id": "session-importing-late"}
				var id string
				mint := func(name string) {
					var secret string
					id, secret = pair.Mint(t, map[string]any{"name": name})
					caller = apitest.WithBearer(secret)
				}
				mint("importing late")
				end = func(t *testing.T) {
					t.Helper()
					if revoked := pair.A.Serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.Cookie); revoked.Code != http.StatusNoContent {
						t.Fatalf("revoke the token on A: %d %s", revoked.Code, revoked.Body)
					}
				}
				renew, code = func() { mint("importing again") }, "TOKEN_REVOKED"
			}
			asked, release := testserver.HoldPlanGitHubRead(t, rig, path)
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, method, target, body, "")
				request.Header = caller.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "held-github-write")
				return request
			}
			before, keys := apitest.CountRows(t, rig.Database, written), apitest.CountRows(t, rig.Database, `select count(*) from request_keys`)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "GitHub's held answer after the whole body", asked)
			if row.signOut {
				end(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			release()
			response := testwait.Receive(t, "the write after GitHub answers", answer)
			if !row.signOut {
				if response.Code != http.StatusCreated || apitest.CountRows(t, rig.Database, written) != before+1 {
					t.Fatalf("the live credential's write: %d %s, want 201 and one stored row", response.Code, response.Body)
				}
				named := response.Result().Header
				if named.Get("Dispatch-Caller") == "" || (named.Get(core.TokenExpiresHeaderForTest) != "") != row.token {
					t.Errorf("the live credential's answer has the headers %v, want its caller named, and an expiry for a token alone", named)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, code)
			if after := apitest.CountRows(t, rig.Database, written); after != before {
				t.Errorf("the ended credential's request stored %d rows, want none", after-before)
			}
			if row.result && apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'result.recorded'`) != 0 {
				t.Error("the refused result appended an event")
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the refused write left %d keys, want none", after-keys)
			}
			renew()
			if retry := apitest.ServedBy(pair.B.Handler, write()); retry.Code != http.StatusCreated || apitest.CountRows(t, rig.Database, written) != before+1 {
				t.Errorf("the same key with a new credential: %d %s, want 201 and one stored row", retry.Code, retry.Body)
			}
		})
	}
}

func newGitHubWritePair(t *testing.T) (testserver.TaskWorkflowRig, *testserver.CheckPair) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	pair := testserver.NewCheckPairOn(t, rig.Database, rig.Database, 0)
	api.ServerDepsForTest(pair.B.Served).ResultsGitHub = api.ServerDepsForTest(rig.Served).GitHub
	api.ServerDepsForTest(pair.B.Served).GitHub = api.ServerDepsForTest(rig.Served).GitHub
	return rig, pair
}

// TestAResultWhoseSignInEndsInItsSecondGitHubWaitStoresNothing rewords the check while GitHub's
// first answer is held, so the first transaction rolls back and GitHub is asked again. A check
// spent by that first transaction stores the result of the sign-in that ended in the second wait.
func TestAResultWhoseSignInEndsInItsSecondGitHubWaitStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		signOut bool
	}{
		{name: "a live sign-in"},
		{name: "signed out in the second wait", signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, pair := newGitHubWritePair(t)
			issue := "/api/v1/issues/" + rig.Issue.Key
			document := apitest.UploadDocument(t, rig.Handler, issue, "verification.md", apitest.TwoChecks).Artifact.ID
			commit := "/repos/acme/widgets/commits/" + apitest.HeadCommit
			rig.Github.Answer(http.MethodGet, commit, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]string{"sha": apitest.HeadCommit})
			})
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+rig.Issue.Key+"/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": ""}), "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "second-github-wait")
				return request
			}
			askedFirst, releaseFirst := testserver.HoldPlanGitHubRead(t, rig, commit)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "GitHub's first question", askedFirst)
			apitest.UploadDocument(t, rig.Handler, issue, "verification.md",
				strings.Replace(apitest.TwoChecks, "The server records a result", "The server records one result", 1))
			apitest.RequireIndexedAt(t, rig.Database, document, 2)
			askedAgain, releaseAgain := testserver.HoldPlanGitHubRead(t, rig, commit)
			releaseFirst()
			testwait.Receive(t, "GitHub's second question, after the first transaction found the check reworded", askedAgain)
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			releaseAgain()
			response := testwait.Receive(t, "the result's answer", answer)
			stored := apitest.CountRows(t, rig.Database, `select count(*) from check_results`)
			if !row.signOut {
				if response.Code != http.StatusCreated || stored != 1 {
					t.Errorf("the live sign-in's result: %d %s and %d stored rows, want 201 and one", response.Code, response.Body, stored)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if stored != 0 {
				t.Errorf("the signed-out request stored %d results, want none", stored)
			}
		})
	}
}

// TestTheLaterOfTwoImportsWhoseSignInEndsWhileGitHubIsAskedAgainStoresNothing imports one pull
// request two times at once. GitHub does not know the pull request when the other import asks, so
// that import's issue holds no ids of it. The held import then finds that issue, rolls back and
// asks GitHub again for the ids, which it stores on the issue.
//
// Controls: without the shared check before a storing transaction, and with a check that a
// transaction spends when it opens, the signed-out import stores the ids.
func TestTheLaterOfTwoImportsWhoseSignInEndsWhileGitHubIsAskedAgainStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		signOut bool
	}{
		{name: "a live sign-in"},
		{name: "signed out in the second wait", signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, pair := newGitHubWritePair(t)
			const repo, path, target = "acme/widgets", "/repos/acme/widgets/pulls/73", "/api/v2/issues"
			body := map[string]any{
				"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "One pull request, two imports",
				"external": "https://github.com/acme/widgets/pull/73", "force": true,
			}
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, target, body, "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "the-later-import")
				return request
			}
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`)
			askedFirst, releaseFirst := testserver.HoldPlanGitHubRead(t, rig, path)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "GitHub's first question", askedFirst)
			testserver.ServeOriginalPull(t, rig, http.StatusNotFound, repo)
			imported := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "the other import",
				apitest.DispatchRequest(t, rig.Handler, http.MethodPost, target, body, "alice"), http.StatusCreated))
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			askedAgain, releaseAgain := testserver.HoldPlanGitHubRead(t, rig, path)
			releaseFirst()
			testwait.Receive(t, "GitHub's second question, after the first transaction found the other import's issue", askedAgain)
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			releaseAgain()
			response := testwait.Receive(t, "the later import's answer", answer)
			stored := apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'issue.updated' and payload->'opening_github_reference' ? 'pull_id'`)
			if !row.signOut {
				if response.Code != http.StatusOK || apitest.DecodeBody[model.Issue](t, response).Key != imported.Key || stored != 1 {
					t.Errorf("the live sign-in's import: %d %s and %d stored ids, want 200 with %s and one", response.Code, response.Body, stored, imported.Key)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if stored != 0 {
				t.Errorf("the signed-out import stored the pull request's ids %d times, want none", stored)
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the refused import left %d keys, want none", after-keys)
			}
		})
	}
}

// TestACloseWhoseSignInEndsWhileItsChecksAreReadClosesNothing ends the sign-in after the close has
// read its checks and before it stores. The state route reads them only once its first transaction
// has rolled back. Where a result changes them meanwhile, the close's next transaction rolls back
// too and the close reads them again: the sign-in then ends in that second read.
//
// Controls: without the shared check before a storing transaction, each signed-out close is
// stored; a check that a transaction spends when it opens stores each of them but the issue patch
// that reads its checks one time.
func TestACloseWhoseSignInEndsWhileItsChecksAreReadClosesNothing(t *testing.T) {
	t.Parallel()
	patched := func(issue string) string { return "/api/v1/issues/" + issue }
	for _, row := range []struct {
		name, method, field string
		path                func(issue string) string
		changed, signOut    bool
	}{
		{name: "a state write with a live sign-in", method: http.MethodPut, field: "state", path: apitest.IssueStatePath},
		{name: "a state write after sign-out", method: http.MethodPut, field: "state", path: apitest.IssueStatePath, signOut: true},
		{name: "an issue patch after sign-out", method: http.MethodPatch, field: "status", path: patched, signOut: true},
		{name: "a state write whose checks change with a live sign-in", method: http.MethodPut, field: "state", path: apitest.IssueStatePath, changed: true},
		{name: "a state write whose checks change after sign-out", method: http.MethodPut, field: "state", path: apitest.IssueStatePath, changed: true, signOut: true},
		{name: "an issue patch whose checks change with a live sign-in", method: http.MethodPatch, field: "status", path: patched, changed: true},
		{name: "an issue patch whose checks change after sign-out", method: http.MethodPatch, field: "status", path: patched, changed: true, signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "LATE")
			rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "k1", "pass", apitest.HeadCommit)
			pair := testserver.NewCheckPairOn(t, rig.Database, rig.Database, 0)
			api.ServerDepsForTest(pair.B.Served).GitHub = api.ServerDepsForTest(rig.Served).GitHub
			reads, release := make(chan struct{}, 8), make(chan struct{}, 8)
			defer close(release)
			(*api.ServerResultsPrefetchedForTest(pair.B.Served)) = func() {
				reads <- struct{}{}
				<-release
			}
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, row.method, row.path(rig.Issue), map[string]any{row.field: "done"}, "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-late-close")
				return request
			}
			keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "the close's checks to be read", reads)
			if row.changed {
				rig.Record(t, "k1", "pass", apitest.HeadCommit)
				release <- struct{}{}
				testwait.Receive(t, "the changed checks to be read again", reads)
			}
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			release <- struct{}{}
			response := testwait.Receive(t, "the close after its checks were read", answer)
			if len(reads) != 0 {
				t.Errorf("the close read its checks %d more times, want none", len(reads))
			}
			status, closed := rig.Status(t), rig.Events(t, "issue.closed")
			if !row.signOut {
				if response.Code != http.StatusOK || status != "done" || closed != 1 {
					t.Errorf("the live sign-in's close: %d %s, status %s and %d issue.closed events, want 200, done and one", response.Code, response.Body, status, closed)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if status == "done" || closed != 0 {
				t.Errorf("the signed-out close left status %s and %d issue.closed events, want the issue open and none", status, closed)
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the refused close left %d keys, want none", after-keys)
			}
		})
	}
}

// TestAVerifiedCloseWhoseSignInEndsAfterItsNoticeKeepsNoAnswer: a verified close first tells the
// issue's architect of a check that failed after the merge, in a transaction of its own. The close
// itself then asks whether its sign-in still stands, however short the time since that notice. The
// close of a live sign-in is refused, since the notice moved the issue's revision, and that answer
// is kept.
//
// Control: with the request's steps left on the notice's transaction, the signed-out close keeps an
// answer too.
func TestAVerifiedCloseWhoseSignInEndsAfterItsNoticeKeepsNoAnswer(t *testing.T) {
	t.Parallel()
	const architect = "session-architect"
	for _, row := range []struct {
		name    string
		signOut bool
	}{
		{name: "a live sign-in"},
		{name: "signed out after the notice", signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "LATE")
			rig.ApproveVerification(t, ":::check{#late when=\"after_merge\"}\nThe merged build passes the end-to-end run.\n:::\n")
			rig.ProtectedMerge(t, 70)
			apitest.WantStatus(t, "register the task whose change merged", rig.PutPlan(t, uuid.NewString(),
				map[string]any{"tasks": []any{apitest.CloseTask("work", nil)}}), http.StatusOK)
			rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":70}`)
			rig.Record(t, "late", "fail", apitest.MergeCommit)
			issue := "/api/v2/issues/" + rig.Issue
			apitest.WantStatus(t, "register the issue's architect", rig.Serve(rig.Daemon.Broker.Presenting(t, http.MethodPut, issue+"/role-holder-session-set", rig.Daemon.Token,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect}}})), http.StatusOK)
			notices := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select count(*) from messages where issue_key = $1 and target = $2`, rig.Issue, "session:"+architect)
			}
			if told := notices(); told != 0 {
				t.Fatalf("the architect has %d notices before the close, want none", told)
			}
			pair := testserver.NewCheckPairOn(t, rig.Database, rig.Database, 0)
			api.ServerDepsForTest(pair.B.Served).GitHub = api.ServerDepsForTest(rig.Served).GitHub
			reached := make(chan struct{})
			released, release := apitest.HeldUntilReleased(t)
			var hold sync.Once
			(*api.ServerAfterIssueLoadForTest(pair.B.Served)) = func(context.Context, string) {
				hold.Do(func() {
					close(reached)
					<-released
				})
			}
			body := map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)}
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, issue+"/close", body, "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				return request
			}
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "the close to load its issue", reached)
			if told := notices(); told != 1 {
				t.Fatalf("the architect has %d notices once the close loaded its issue, want one", told)
			}
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			release()
			response := testwait.Receive(t, "the close to be answered", answer)
			if !row.signOut {
				testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale)
				if records := rig.CloseRecords(t); records != 1 {
					t.Errorf("the live sign-in's close kept %d answers, want its one", records)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if records := rig.CloseRecords(t); records != 0 {
				t.Errorf("the signed-out close kept %d answers, want none", records)
			}
		})
	}
}
