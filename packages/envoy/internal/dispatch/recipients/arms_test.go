package recipients_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

// A payload id that an arm reads as a uuid is bound in its canonical form, whatever form the
// payload holds it in, and an id that is no uuid adds no arm. The id here is a reply's reply_to,
// which arm 4a reads.
func TestAPayloadIDBindsItsCanonicalFormAndANonUUIDAddsNoArm(t *testing.T) {
	t.Parallel()
	const canonical = "0f8fad5b-d9cb-469f-a165-70867728950e"
	for _, test := range []struct {
		replyTo string
		read    bool
	}{
		{canonical, true},
		{"{0F8FAD5B-D9CB-469F-A165-70867728950E}", true},
		{"not a uuid", false},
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
