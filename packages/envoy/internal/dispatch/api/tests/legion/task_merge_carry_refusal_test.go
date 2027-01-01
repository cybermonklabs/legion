//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// TestTheImplementerCannotCarryAPassToItsOwnMergeOfMain is the rule that an implementer does not
// authorize reuse for its own merge. The rig's join (the task that delivers the pull request)
// reported H from session-approval-joiner, and the tester passed H from session-approval-tester,
// with proof's pass recorded at H. The pull request's head then moves to F, a merge of main alone
// into H. The joiner's session carries proof's pass from H to F: Dispatch answers 409
// CARRY_BY_IMPLEMENTER, on the dry run too, and stores no result at F, since its accepted report
// delivered H to the pull request. Dispatch takes that from its stored attempt, report and launch,
// not from the call. The tester's session, whose report at H is a checker's and delivered nothing,
// then carries the same pass, and Dispatch records it at F.
//
// Negative controls: refusing no session (the refusal's early return taken for every caller)
// lets the joiner's carry through; matching every accepted report at H on the pull request, not
// only a report of a task that produces the work, refuses the tester too.
func TestTheImplementerCannotCarryAPassToItsOwnMergeOfMain(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	r.readHead(t, r.forward, "main")
	r.Settle(t)

	carry := map[string]any{
		"check": "proof", "commit": r.forward, "carried_from": r.reported,
		"reason": "The merge of main changed no file that proof exercises.",
	}
	joiner := sessionToken(t, f, "session-approval-joiner")
	for _, route := range []string{"/result-carries/dry-run", "/result-carries"} {
		refused := apitest.WantStatus(t, "the joiner carries proof's pass to its merge of main through "+route,
			f.Call(t, http.MethodPost, route, joiner, carry), http.StatusConflict)
		apitest.WantCode(t, refused, "CARRY_BY_IMPLEMENTER")
	}
	if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, r.forward); stored != 0 {
		t.Fatalf("Dispatch stored %d check results at the merge of main %s after it refused the joiner's carry", stored, r.forward)
	}

	tester := sessionToken(t, f, "session-approval-tester")
	carried := apitest.WantStatus(t, "the tester carries proof's pass to the merge of main",
		f.Call(t, http.MethodPost, "/result-carries", tester, carry), http.StatusCreated)
	recorded := apitest.DecodeBody[apitest.RecordedResult](t, carried).Result
	if recorded.CommitSHA != r.forward || recorded.Verdict != "pass" || recorded.Session != "session-approval-tester" {
		t.Fatalf("the tester's carry is %+v (%s); want a pass at %s by session-approval-tester", recorded, carried.Body, r.forward)
	}
}

// sessionToken is a second broker token of the rig's agent session: the rig keeps none of the
// callers it made for the joiner and the tester, and a token answers for one DPoP key alone.
func sessionToken(t *testing.T, f testserver.TaskSettlementFixture, session string) testserver.TourCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects, answer.Session = []string{core.LegionProjectOfForTest(f.Issue.Key)}, session
	token := session + "-carry"
	f.BrokerSays(token, answer)
	return testserver.TourCaller{Token: token, Broker: caller}
}
