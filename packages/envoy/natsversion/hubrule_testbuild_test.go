//go:build hubruletest

package natsversion

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const heldRuleJSON = `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}]}`

func TestATestBuildTakesTheHubRuleItsEnvironmentNames(t *testing.T) {
	t.Parallel()
	output, ran, err := hubRuleOfAChild(t, heldRuleJSON)
	if !ran {
		return
	}
	want := HubRule{Hold: []Service{ServiceCatchUp, ServiceFanOut}, Patched: []HubBuild{{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}}}
	var rule HubRule
	if err != nil || json.Unmarshal([]byte(childRule(output)), &rule) != nil || !reflect.DeepEqual(rule, want) {
		t.Errorf("a child with ENVOY_TEST_HUB_RULE=%s ran with the hub rule %q (%v), want %+v: %s", heldRuleJSON, childRule(output), err, want, output)
	}
	if !strings.Contains(output, "natsversion: test build, hub rule from ENVOY_TEST_HUB_RULE") {
		t.Errorf("the child did not log that it took its hub rule from ENVOY_TEST_HUB_RULE: %s", output)
	}
}

func TestATestBuildStopsOnAHubRuleItCannotRead(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		`{"Hold":["catch-up","fan-out"}`,
		`{"Holds":["catch-up","fan-out"]}`,
		`{}{"General":true,"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}]}`,
		`{"Hold":["catch-up","fan-out"]}`,
		`{"Hold":["fan-out"],"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}]}`,
	} {
		output, ran, err := hubRuleOfAChild(t, value)
		if !ran {
			return
		}
		if err == nil || !strings.Contains(output, "ENVOY_TEST_HUB_RULE holds no hub rule") {
			t.Errorf("a child with ENVOY_TEST_HUB_RULE=%s ran (%v), want it stopped at its start: %s", value, err, output)
		}
	}
}
