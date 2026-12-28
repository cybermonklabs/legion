//go:build natslive

package publish

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

// Each error answer of the stream keeps its reason, and says whether asking again can clear it.
func TestEachErrorAnswerOfTheStreamHasItsReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code        jetstream.ErrorCode
		description string
		reason      Reason
		refused     bool
	}{
		{10054, "message size exceeds maximum allowed", ReasonTooLarge, true},
		{10097, "header size exceeds maximum allowed of 64k", ReasonTooLarge, true},
		{10060, "expected stream does not match", ReasonUncaptured, true},
		{10077, "message too large", ReasonTooLarge, true},
		{10077, "maximum messages exceeded", ReasonStreamFull, false},
		{10077, "maximum bytes exceeded", ReasonStreamFull, false},
		{10077, "maximum messages per subject exceeded", ReasonStreamFull, false},
		{10077, "store is closed", ReasonStreamError, false},
		{10158, "message with the same id is in process", ReasonInProcess, false},
		{10023, "insufficient resources", ReasonStreamError, false},
	} {
		answer := errors.New(tc.description)
		err := streamAnswer("subject", tc.code, tc.description, answer)
		refused, outage := (*Refused)(nil), (*Outage)(nil)
		var reason Reason
		switch {
		case errors.As(err, &refused):
			reason = refused.Reason
		case errors.As(err, &outage):
			reason = outage.Reason
		}
		if reason != tc.reason || (refused != nil) != tc.refused || !errors.Is(err, answer) {
			t.Errorf("answer %d %q is %v, want reason %s, refused %t", tc.code, tc.description, err, tc.reason, tc.refused)
		}
	}
}

func legionPlanted892() {
	x := 892
	x = x // planted 892
	_ = x
}
