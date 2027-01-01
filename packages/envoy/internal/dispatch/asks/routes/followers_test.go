package routes

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func TestANewFollowersSessionIDHasAtMost1024Bytes(t *testing.T) {
	t.Parallel()
	atBound := strings.Repeat("a", 1024)
	past := atBound + "a"
	for _, row := range []struct {
		name, sent string
		follows    bool
		want       string
	}{
		{"a follow of 1024 bytes", atBound, true, atBound},
		{"a follow of 1024 bytes between spaces", " " + atBound + " ", true, atBound},
		{"an unfollow of 1025 bytes", past, false, past},
	} {
		if session, err := FollowerSessionOf(row.sent, row.follows); err != nil || session != row.want {
			t.Errorf("%s: session of %d bytes, %v, want %d bytes", row.name, len(session), err, len(row.want))
		}
	}

	session, err := FollowerSessionOf(past, true)
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Code != apicode.FollowerInput {
		t.Fatalf("a follow of 1025 bytes: session of %d bytes, %v, want a refusal %s", len(session), err, apicode.FollowerInput.Name())
	}
	for _, word := range []string{"1025 bytes", "1024 bytes"} {
		if !strings.Contains(refusal.Message, word) {
			t.Errorf("a follow of 1025 bytes: %q, want it to say %q", refusal.Message, word)
		}
	}
}
