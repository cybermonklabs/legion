package rolenotice_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/rolenotice"
)

func TestAListenerLetterKeepsTheFirst1024KeyBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, key, want string }{
		{"long ASCII", strings.Repeat("k", 100000), strings.Repeat("k", 1024)},
		{"at the cap", strings.Repeat("k", 1024), strings.Repeat("k", 1024)},
		{"over the cap", strings.Repeat("k", 1025), strings.Repeat("k", 1024)},
		{"whole rune", strings.Repeat("k", 1022) + "€more", strings.Repeat("k", 1022)},
		{"rune at the cap", strings.Repeat("k", 1021) + "€more", strings.Repeat("k", 1021) + "€"},
		{"escaped size", strings.Repeat("k", 1018) + "<more", strings.Repeat("k", 1018) + "<"},
		{"escaped size past cap", strings.Repeat("k", 1019) + "<more", strings.Repeat("k", 1019)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := inputs{sender: "ses_sender", role: "ACME.reviewer", eventID: "event", key: row.key}
			letter, _ := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), 1, "")
			if !strings.Contains(letter.Payload, "The key of the message is "+row.want+". ") || !utf8.ValidString(letter.Payload) {
				t.Fatalf("letter does not show the rune-whole 1024-byte prefix %q: %s", row.want, letter.Payload)
			}
			body, err := json.Marshal(letter)
			if err != nil || len(body) >= 16<<10 {
				t.Fatalf("letter is %d bytes (%v), want under 16 KiB", len(body), err)
			}
		})
	}
}
