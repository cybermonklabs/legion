//go:build !hubruletest

package natsversion

import (
	"encoding/json"
	"testing"
)

// A build without the tag hubruletest keeps its compiled hub rule whatever ENVOY_TEST_HUB_RULE
// says, so no production binary can be given a rule by its environment.
func TestABuildWithoutTheTestTagKeepsItsCompiledHubRule(t *testing.T) {
	t.Parallel()
	output, ran, err := hubRuleOfAChild(t, `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}]}`)
	if !ran {
		return
	}
	compiled, _ := json.Marshal(CurrentHubRule())
	if err != nil || childRule(output) != string(compiled) {
		t.Errorf("a child with ENVOY_TEST_HUB_RULE set ran with the hub rule %q (%v), want the compiled %s: %s", childRule(output), err, compiled, output)
	}
}
