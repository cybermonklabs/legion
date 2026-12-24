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

const TestHubRuleEnv = "ENVOY_TEST_HUB_RULE"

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
