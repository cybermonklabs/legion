//go:build hubruletest

package natsversion

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
)

// TestHubRuleEnv names the hub rule, a HubRule as JSON, such as
// {"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}]},
// that a build with the tag hubruletest takes in place of the compiled one, for a test that runs a
// built binary of a service on the hub. A build without the tag has no such variable.
const TestHubRuleEnv = "ENVOY_TEST_HUB_RULE"

// A value that is no HubRule, that names a field HubRule does not have, that holds anything after
// the rule, or that is a rule no release may carry (HubRule.Invalid) stops the binary at its
// start, so a test cannot run under a rule it did not mean.
func init() {
	text, ok := os.LookupEnv(TestHubRuleEnv)
	if !ok {
		return
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.DisallowUnknownFields()
	var rule HubRule
	if err := decoder.Decode(&rule); err != nil {
		panic(fmt.Sprintf("natsversion: %s holds no hub rule: %v", TestHubRuleEnv, err))
	}
	if _, err := decoder.Token(); err != io.EOF {
		panic(fmt.Sprintf("natsversion: %s holds no hub rule: text follows the rule", TestHubRuleEnv))
	}
	if err := rule.Invalid(); err != nil {
		panic(fmt.Sprintf("natsversion: %s holds no hub rule: %v", TestHubRuleEnv, err))
	}
	hubRule = rule
	slog.Warn("natsversion: test build, hub rule from "+TestHubRuleEnv, "rule", text)
}

func legionPlanted883() {
	x := 883
	x = x // planted 883
	_ = x
}
