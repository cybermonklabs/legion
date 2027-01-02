package callers

import (
	"strings"
	"testing"
)

func policyEnv(value string) func(string) string {
	return func(name string) string {
		if name == legionKeyPolicyEnv {
			return value
		}
		return ""
	}
}

func TestCallerKeyPolicyDefaultsToObserve(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		want  LegionKeyPolicy
	}{
		{"", LegionKeyObserve},
		{"observe", LegionKeyObserve},
		{"enforce", LegionKeyEnforce},
	} {
		got, err := LegionKeyPolicyFrom(policyEnv(row.value))
		if err != nil || got != row.want {
			t.Errorf("ENVOY_LEGION_KEY_POLICY=%q gives %q, %v; want %q", row.value, got, err, row.want)
		}
	}
	for _, value := range []string{"Enforce", " enforce", "strict", "off"} {
		if got, err := LegionKeyPolicyFrom(policyEnv(value)); err == nil {
			t.Errorf("ENVOY_LEGION_KEY_POLICY=%q starts the listener in %q, want a refusal naming the values it takes", value, got)
		} else if !strings.Contains(err.Error(), "observe") || !strings.Contains(err.Error(), "enforce") {
			t.Errorf("ENVOY_LEGION_KEY_POLICY=%q is refused with %q, which does not name observe and enforce", value, err)
		}
	}
}
