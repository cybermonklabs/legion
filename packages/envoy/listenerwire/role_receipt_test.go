package listenerwire

import (
	"strings"
	"testing"
)

func TestRoleReceiptKeysPreserveTheForwardAndItsDeadline(t *testing.T) {
	const (
		role    = "legion-example-EXAMPLE-1-implementer"
		forward = "publish.legion-outbox:45:notifications.agent.ses_holder"
		prefix  = "envoy.receipt." + role + "."
	)
	for _, tc := range []struct {
		deadline int64
		key      string
	}{
		{0, prefix + forward},
		{1_800_000_005_000, prefix + "bounded:1800000005000:" + forward},
	} {
		key := RoleReceiptKey(role, forward, tc.deadline)
		if key != tc.key {
			t.Fatalf("receipt key = %q, want %q", key, tc.key)
		}
		got, deadline, ok := ParseRoleReceiptSuffix(strings.TrimPrefix(key, prefix))
		if !ok || got != forward || deadline != tc.deadline {
			t.Errorf("receipt %q parsed as %q, %d, %t; want %q at %d", key, got, deadline, ok, forward, tc.deadline)
		}
	}
	for _, suffix := range []string{"bounded:bad:" + forward, "bounded:0:" + forward, "bounded:-1:" + forward, "bounded:1800000005000:", "bounded:1800000005000"} {
		if _, _, ok := ParseRoleReceiptSuffix(suffix); ok {
			t.Errorf("accepted malformed bounded receipt suffix %q", suffix)
		}
	}
}
