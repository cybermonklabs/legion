package callers

import "fmt"

// LegionKeyPolicy is what the listener does with a write of the Legion agent registry by a caller
// without a broker token.
type LegionKeyPolicy string

const (
	// LegionKeyObserve lets such a write through.
	LegionKeyObserve LegionKeyPolicy = "observe"
	// LegionKeyEnforce refuses it.
	LegionKeyEnforce LegionKeyPolicy = "enforce"
)

const legionKeyPolicyEnv = "ENVOY_LEGION_KEY_POLICY"

// LegionKeyPolicyFrom reads ENVOY_LEGION_KEY_POLICY, and returns LegionKeyObserve where it is unset.
func LegionKeyPolicyFrom(getenv func(string) string) (LegionKeyPolicy, error) {
	switch value := getenv(legionKeyPolicyEnv); value {
	case "", string(LegionKeyObserve):
		return LegionKeyObserve, nil
	case string(LegionKeyEnforce):
		return LegionKeyEnforce, nil
	default:
		return "", fmt.Errorf("%s is %q; set observe or enforce, or leave it empty for observe", legionKeyPolicyEnv, value)
	}
}
