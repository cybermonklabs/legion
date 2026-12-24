package natsversion

import (
	"encoding/json"
	"testing"
)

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
