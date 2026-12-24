package roleholder

import "testing"

func TestIsNoHolderReasonAcceptsTheListenersTwoRefusalsAlone(t *testing.T) {
	for reason, want := range map[string]bool{
		"unclaimed":       true,
		"holder_lapsed":   true,
		"no_holder":       false,
		"delivery_failed": false,
		"receipt_timeout": false,
		"live":            false,
		"":                false,
		"Unclaimed":       false,
	} {
		if got := IsNoHolderReason(reason); got != want {
			t.Errorf("IsNoHolderReason(%q) = %t, want %t", reason, got, want)
		}
	}
}
