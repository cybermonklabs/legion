//go:build testhooks

package workflow_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	cidelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ciResultFailedLog = "https://github.com/acme/widgets/actions/runs/7/job/8"

func ciResultOf(f testserver.TaskSettlementFixture, verdict string) cidelivery.CIResult {
	result := cidelivery.CIResult{Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, Head: apitest.TaskWorkflowHead,
		Issue: f.Issue.Key, Verdict: verdict, Required: true}
	if verdict == cidelivery.CIRed {
		result.Failed, result.Running = []cidelivery.CICheck{{Name: "build", URL: ciResultFailedLog}}, []string{"lint"}
	}
	return result
}

func tellCIResult(t *testing.T, f testserver.TaskSettlementFixture, result cidelivery.CIResult) {
	t.Helper()
	if err := apidelivery.NewCIResultTeller(*api.ServerDepsForTest(f.Served)).TellCIResult(testwait.Context(t), result); err != nil &&
		!errors.Is(err, cidelivery.ErrNoCIResultRecipient) {
		t.Fatalf("tell the %s CI result: %v", result.Verdict, err)
	}
}

func ciResultMessages(t *testing.T, f testserver.TaskSettlementFixture, session string) []string {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `
		select c.body from comments c join comment_mentions m on m.comment_id = c.id
		where m.target = $1 and c.author->>'id' = $2 order by c.created_at, c.id`, "session:"+session, apidelivery.CIResultActor.ID)
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return bodies
}

func claimIssue(t *testing.T, f testserver.TaskSettlementFixture, session string) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "claim the issue for "+session, `
		update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`,
		f.Issue.Key, session)
}

func TestTheCIResultReachesTheLiveTaskSessionOnceForEachHeadAndVerdict(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "build", "role": "implementer"})
	attempt := f.Take(t, "build", f.Team)
	worker := f.Worker(t, "session-ci-build-"+f.Issue.Key)
	f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	architect := f.Worker(t, "session-ci-architect-"+f.Issue.Key)
	apitest.WantStatus(t, "record the issue's architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
	claimIssue(t, f, architect.Token)

	tellCIResult(t, f, ciResultOf(f, cidelivery.CIRed))
	tellCIResult(t, f, ciResultOf(f, cidelivery.CIRed))
	got := ciResultMessages(t, f, worker.Token)
	if len(got) != 1 || !strings.Contains(got[0], "CI is red") || !strings.Contains(got[0], "build: "+ciResultFailedLog) ||
		!strings.Contains(got[0], "Required checks that have not finished: lint.") {
		t.Fatalf("the task's session got %d CI messages %q after two red tells, want one red message with the failed check's log link and the running check", len(got), got)
	}
	tellCIResult(t, f, ciResultOf(f, cidelivery.CIGreen))
	tellCIResult(t, f, ciResultOf(f, cidelivery.CIRed))
	if got = ciResultMessages(t, f, worker.Token); len(got) != 2 || !strings.Contains(got[1], "CI is green") {
		t.Fatalf("the task's session got %q after red, green and red again, want one red message and one green message", got)
	}
	if told := ciResultMessages(t, f, architect.Token); len(told) != 0 {
		t.Fatalf("the architect that claims the issue got %q, want no CI message: the task's session works on the pull request", told)
	}
}

func TestTheCIResultReachesASessionThatClaimsTheIssueOutsideLegion(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	claimant := "ses-ci-claimant-" + f.Issue.Key
	claimIssue(t, f, claimant)
	tellCIResult(t, f, ciResultOf(f, cidelivery.CIRed))
	tellCIResult(t, f, ciResultOf(f, cidelivery.CIRed))
	if got := ciResultMessages(t, f, claimant); len(got) != 1 || !strings.Contains(got[0], "CI is red for "+apitest.SettlementRepo) {
		t.Fatalf("the session that claims the issue got %q after two red tells, want one red message", got)
	}

	daemon := cipheroauth.LegionDaemonSessionPrefix + f.Issue.Key
	claimIssue(t, f, daemon)
	tellCIResult(t, f, ciResultOf(f, cidelivery.CIGreen))
	if got := ciResultMessages(t, f, daemon); len(got) != 0 {
		t.Fatalf("the Legion daemon that claims the issue got %q, want no CI message", got)
	}
}
