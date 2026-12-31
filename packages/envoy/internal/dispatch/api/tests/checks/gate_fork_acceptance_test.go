//go:build testhooks

package checks_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestTheGateRequiresDaemonAcceptanceOnAClaimedLegionForkBranch(t *testing.T) {
	t.Parallel()
	const number = 70
	var pulls gatePulls
	r := newGateRigServing(t, "# Verification\n", pulls.routes())
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	if _, err := pool.Exec(ctx, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`); err != nil {
		t.Fatal(err)
	}
	branch := "legion/" + r.issue
	pulls.Set(number, "feat: change the widget", branch, apitest.HeadCommit, "fork/widgets", "Dispatch: "+r.issue, time.Now().Add(-time.Hour))
	r.readClaim(t, number)

	var storedBranch, claim string
	var inRepo bool
	err := pool.QueryRow(ctx, `select h.head_ref, coalesce(merge_bot_claimed_issue(h), ''), pull_request_head_in_repo(h.repo, h.number)
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.state = 'open' and h.head_sha = $3`,
		r.repo, number, apitest.HeadCommit).Scan(&storedBranch, &claim, &inRepo)
	if err != nil || storedBranch != branch || claim != r.issue || inRepo {
		t.Fatalf("fork head: branch=%q claim=%q in_repo=%t error=%v; want %q, claim %s, and outside the target repository", storedBranch, claim, inRepo, err, branch, r.issue)
	}

	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	recordAssigneeGateAcceptanceOf(t, r, number, apitest.HeadCommit)
	results, readiness := r.readinessAt(t, apitest.HeadCommit, number)
	if !results.Read || !results.AcceptanceRequired || results.AcceptancePassed || readiness.Ready ||
		readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
		t.Errorf("with the assignee's acceptance alone: results=%+v readiness=%+v; want a fully read refusal for missing daemon acceptance", results, readiness)
	}

	passOwnerAcceptance(t, r, apitest.HeadCommit)
	results, readiness = r.readinessAt(t, apitest.HeadCommit, number)
	if !results.Read || !results.AcceptanceRequired || !results.AcceptancePassed || !readiness.Ready {
		t.Fatalf("with the daemon's acceptance: results=%+v readiness=%+v; want the pull request ready", results, readiness)
	}
}
