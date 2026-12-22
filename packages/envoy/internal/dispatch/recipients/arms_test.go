package recipients_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

// A payload id that an arm reads as a uuid is read in every form the outbox's lookups read as one
// (uuid.Parse): hyphenated, in braces, with the urn:uuid: prefix, or 32 hex digits alone, in either
// case, and bound in its canonical form. An id in no such form adds no arm. The id here is a
// reply's reply_to, which arm 4a reads.
func TestAPayloadIDIsReadAsAUUIDInEachFormTheLookupsRead(t *testing.T) {
	t.Parallel()
	const canonical = "0f8fad5b-d9cb-469f-a165-70867728950e"
	for _, test := range []struct {
		replyTo string
		read    bool
	}{
		{canonical, true},
		{"0F8FAD5B-D9CB-469F-A165-70867728950E", true},
		{"{0f8fad5b-d9cb-469f-a165-70867728950e}", true},
		{"urn:uuid:0f8fad5b-d9cb-469f-a165-70867728950e", true},
		{"URN:UUID:0F8FAD5B-D9CB-469F-A165-70867728950E", true},
		{"0f8fad5bd9cb469fa16570867728950e", true},
		{"0F8FAD5BD9CB469FA16570867728950E", true},
		{"not a uuid", false},
		{"0f8fad5b-d9cb-469f-a165-70867728950", false},
		{"0f8fad5b-d9cb-469f-a165-70867728950g", false},
		{"0f8fad5bd-9cb-469f-a165-70867728950e", false},
		{"urn:uuix:0f8fad5b-d9cb-469f-a165-70867728950e", false},
		{"0f8fad5bd9cb469fa16570867728950g", false},
	} {
		var args []any
		bind := func(value any) string {
			args = append(args, value)
			return "$" + strconv.Itoa(len(args))
		}
		arms := recipients.Arms(recipients.Event{
			Type: "comment.created", Notify: true, ActorKind: "user", ActorID: "alice", IssueKey: new("PP-1"),
			Payload: recipients.Payload{ReplyTo: test.replyTo},
		}, recipients.Rules{}, bind)
		read := slices.ContainsFunc(arms, func(arm recipients.Arm) bool { return arm.Route == "4a" })
		if read != test.read {
			t.Errorf("a reply to %q admits arm 4a: %t, want %t", test.replyTo, read, test.read)
		}
		if read && !slices.Contains(args, any(canonical)) {
			t.Errorf("a reply to %q binds %v, want the reply_to as %s", test.replyTo, args, canonical)
		}
	}
}
