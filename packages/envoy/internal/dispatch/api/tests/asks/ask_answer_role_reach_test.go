//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// An ask's answer is sent to each agent and role its text names (named_targets), and a Legion role
// is among them only where the answerer may reach it, by the rule a message or a mention is held to
// (roleReach): the answerer sees the role's project, or the ask is in it. Carol, restricted and
// listed on TEST alone, answers an ask of TEST-1 with a text that names the reviewers of TEST-1 and
// of PRIV-1, a private project she does not see. The answer is taken, and records only the role of
// TEST, so the outbox sends her text to no role of PRIV. The role of TEST is the control.
func TestAnAnswerNamesNoRoleOfAProjectItsAnswererMayNotReach(t *testing.T) {
	t.Parallel()
	listener := apitest.NewQueueingListener(t, apitest.PrivateAndPublicHolders())
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	ask := apitest.CreateChangeableAsk(t, handler, "TEST-1")
	text := "Ship it. [@Reviewer](dispatch://role/legion-test-test-1-reviewer) and [@Private](dispatch://role/legion-priv-priv-1-reviewer) confirm."
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": text, "expected_answer_at": nil,
	}, apitest.RestrictedCarol)
	if answered.Code != http.StatusOK {
		t.Fatalf("carol's answer: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	recorded := apitest.AnsweredParties(t, database, ask.ID)
	want := []string{"role:legion-test-test-1-reviewer"}
	if len(recorded) != 1 || !slices.Equal(slices.Sorted(slices.Values(recorded[0].Targets)), want) {
		t.Fatalf("carol's answer records named_targets %+v, want %v: the role of TEST she sees, and none of PRIV", recorded, want)
	}
}
