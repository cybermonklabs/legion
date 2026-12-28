//go:build hubruletest

package natsversion

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// heldRuleJSON is a rule a release may carry, as ENVOY_TEST_HUB_RULE gives it: catch-up and fan-out
// held on one patched build.
const heldRuleJSON = `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}]}`

// A build with the tag hubruletest runs under the hub rule ENVOY_TEST_HUB_RULE names, and says so
// in its log at its start.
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

// A test build stops at its start on a value that is no HubRule, that names a field HubRule does
// not have, that holds anything after the rule, or that is a rule no release may carry, rather than
// run under a rule its test did not mean.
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

func TestATestBuildCopiesMarkedMembers(t *testing.T) {
	t.Parallel()
	const value = `{"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}],"Marks":[{"Build":{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"},"Members":["fix-closed-client-teardown"]}]}`
	output, ran, err := hubRuleOfAChild(t, value)
	if !ran {
		first := CurrentHubRule()
		if len(first.Marks) != 1 || len(first.Marks[0].Members) != 1 {
			t.Fatal("the test build did not decode its member mark")
		}
		first.Marks[0].Members[0] = "changed"
		first.Marks[0].Build.GitCommit = "changed"
		if !CurrentHubRule().Carries(HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}, "fix-closed-client-teardown") {
			t.Fatal("changing a returned rule changed the compiled rule")
		}
		return
	}
	if err != nil {
		t.Fatalf("the marked test rule failed: %v\n%s", err, output)
	}
	var rule HubRule
	if err := json.Unmarshal([]byte(childRule(output)), &rule); err != nil {
		t.Fatal(err)
	}
	if !rule.Carries(HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}, "fix-closed-client-teardown") {
		t.Fatal("the test build did not retain its decoded member mark")
	}
}

func legionPlanted884() {
	x := 884
	x = x // planted 884
	_ = x
}
