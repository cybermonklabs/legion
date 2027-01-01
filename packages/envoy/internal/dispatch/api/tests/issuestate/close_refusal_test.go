//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type branchReadHook struct {
	sha   string
	armed atomic.Bool
	fired atomic.Bool
	then  func()
}

type branchReadHookKey struct{}

func (h *branchReadHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) == 3 && data.Args[2] == h.sha && strings.Contains(data.SQL, "select on_branch, checked_at from branch_commits") &&
		h.armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, branchReadHookKey{}, true)
	}
	return ctx
}

func (h *branchReadHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(branchReadHookKey{}) != nil {
		h.then()
		h.fired.Store(true)
	}
}

func TestARefusalWhoseBranchRowTurnsAfterTheLiveReadIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				head   = "7f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
				merge  = "7f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
				passed = "7f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f"
			)
			hook := &branchReadHook{sha: passed}
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind())
			options.Store, options.Tracer = storetest.Open(t), hook
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
			database := options.Store
			hook.then = func() { apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, true) }
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A refused close whose branch row turns after its live read").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, head, issue, "main", merge)
			closeHolds(t, database, apitest.CloseCheckRepo, passed, merge, true)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, false)
			testserver.CloseCheckResult(t, handler, issue, "k9", "pass", passed)
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsNo {
				t.Fatalf("before the close k9 stands %+v, want no", stands)
			}

			hook.armed.Store(true)
			apitest.RequireTaken(t, "the close", closeRequestClose(t, handler, issue, path), http.StatusOK)
			if !hook.fired.Load() {
				t.Error("the close's live read never looked up whether main holds the pass")
			}
			apitest.CloseCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestARefusalWhoseReasonChangesBeforeItsConfirmationIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				merge      = "7e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
				descendant = "7e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
				both       = "7e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
			)
			handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					switch {
					case base == descendant && head == merge:
						return http.StatusBadGateway, "Bad Gateway"
					case base == "main" && (head == merge || head == descendant):
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A refusal whose reason changes before its confirmation").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
			unplaced := testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", both, false)
			closeHolds(t, database, apitest.CloseCheckRepo, both, merge, true)
			testserver.CloseCheckResult(t, handler, issue, "k9", "pass", both)
			testserver.CloseCheckResult(t, handler, issue, "k9", "fail", both)
			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k9")
			if reason := issuekit.CloseCheckReasonForTest(check); check.PassStands.Answer != model.PassStandsUnknown || reason != model.PassStandsReasonReadFailed ||
				len(check.PassStands.Results) != 1 || check.PassStands.Results[0] != unplaced {
				t.Fatalf("before the close k9 stands %+v (close reason %q), want unknown for read_failed on %s", check.PassStands, reason, unplaced)
			}

			var turned atomic.Bool
			(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
				if turned.CompareAndSwap(false, true) {
					apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", both, true)
				}
				return nil
			}
			answer := closeRequestClose(t, handler, issue, path)
			apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k9 (unknown, pass_and_fail)")
			if !turned.Load() {
				t.Error("the close confirmed no read: the branch row never turned")
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestAStatusChangeThatIsRefusedAnswersItsRefusalWhileItsInputsKeepChanging(t *testing.T) {
	t.Parallel()
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A refused close whose older results are retracted one by one").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	for range issuekit.CloseCheckAttempts + 3 {
		testserver.CloseCheckResult(t, handler, issue, "k1", "fail", head)
	}
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
		confirmations.Add(1)
		apitest.SeedExec(t, database, "another request retracts one of the older results", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
			from check_results
			where issue_key = $1 and id not in (select result_id from check_result_retractions)
				and id <> (select id from check_results where issue_key = $1 order by created_at desc, id desc limit 1)
			order by created_at, id
			limit 1
		`, issue)
		return nil
	}

	answer := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(issue), map[string]any{"status": "done"}, "alice")
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
	if got := confirmations.Load(); got < issuekit.CloseCheckAttempts+1 {
		t.Errorf("the status change confirmed its refusal %d times, want at least %d", got, issuekit.CloseCheckAttempts+1)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}
