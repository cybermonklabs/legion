package fanouttest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
)

// SenderNotice is the stored body of a role service's sender notice to session sender: the dead
// letter of an expired role message that sender sent, which rolenotice.DecodeSenderNotice takes.
// Fan-out copies a notice its decoder refuses nowhere, so a test whose case needs the notice's
// copies stores this body.
func SenderNotice(t testing.TB, sender string) []byte {
	t.Helper()
	letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: "INFRA/reviewer", Key: "notice-key",
		Copy: contracts.Envelope{
			EventID: "source-event", Source: "agent", SourceSession: sender, PayloadSummary: "a role message",
		},
		KeptAt: time.Unix(1, 0).UTC(), DroppedAt: time.Unix(2, 0).UTC(), Drop: rolenotice.Drop{Reason: rolenotice.Expired},
	}, "role-expired:source-event:notice")
	body, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("encode the sender notice: %v", err)
	}
	return body
}
