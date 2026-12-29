package rolenotice_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/rolenotice"
)

func TestALettersBodyTellsAFormerHolderAndARecipientRefusal(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "ACME.reviewer", eventID: "event", key: "key"}
	for _, row := range []struct {
		name string
		drop rolenotice.Drop
		body string
	}{
		{"former holder in the body alone", rolenotice.Drop{Reason: rolenotice.Expired, Former: true}, "A session that held the role before may have received the message."},
		{"recipient refusal asks to name a repeat", rolenotice.Drop{Reason: rolenotice.RecipientRefused}, "Say in it that it may repeat an earlier one."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			letter := rolenotice.ServiceDeadLetter(in.notice(row.drop), "notice-event", "notice-key")
			if row.drop.Former {
				letter, _ = rolenotice.ListenerDeadLetter(in.notice(row.drop), 1, "")
			}
			if !strings.Contains(letter.Payload, row.body) {
				t.Fatalf("letter body omits %q: %s", row.body, letter.Payload)
			}
		})
	}
}
