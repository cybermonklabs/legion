package pending

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
)

// Every subject part is accepted at its byte limit and refused one byte over it. A refused
// copy names the offending part both in the parser and when the pending durable reads it.
func TestACopyIdOverItsCapIsRefused(t *testing.T) {
	t.Parallel()
	const token = "0123456789abcdef0123456789abcdef"
	attempt, copyID := strings.Repeat("a", 22), strings.Repeat("c", 22)
	gotToken, gotAttempt, gotCopy, err := parseSubject(Subject(token, attempt, copyID))
	if err != nil || gotToken != token || gotAttempt != attempt || gotCopy != copyID {
		t.Fatalf("parts at their limits = (%q, %q, %q, %v)", gotToken, gotAttempt, gotCopy, err)
	}
	for _, row := range []struct {
		name, token, attempt, copyID, part string
	}{
		{"copy one byte over", token, attempt, copyID + "c", "copy id"},
		{"copy with a dot at the cap", token, attempt, strings.Repeat("c", 10) + "." + strings.Repeat("c", 11), "copy id"},
		{"attempt one byte over", token, attempt + "a", copyID, "attempt id"},
		{"token one byte over", token + "0", attempt, copyID, "token"},
		{"non-hex token", strings.Repeat("g", 32), attempt, copyID, "token"},
		{"uppercase token", strings.ToUpper(token), attempt, copyID, "token"},
		{"short token", token[:31], attempt, copyID, "token"},
		{"long token", token + "00", attempt, copyID, "token"},
		{"Slack body token", "body" + strings.Repeat("a", 28), attempt, copyID, "token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			subject := Subject(row.token, row.attempt, row.copyID)
			_, _, _, err := parseSubject(subject)
			if err == nil || !strings.Contains(err.Error(), row.part) {
				t.Errorf("parseSubject error = %v, want a refusal naming %s", err, row.part)
			}
			_, _, err = readCopy(t.Context(), &nats.Msg{Subject: subject}, nil)
			if !errors.Is(err, errNotACopy) || !strings.Contains(err.Error(), row.part) {
				t.Errorf("readCopy error = %v, want not a pending copy naming %s", err, row.part)
			}
		})
	}
}
