package store

import "testing"

// The newest-copy read skips a subject under the session mailbox prefix only where exactly a
// session id and recount.fence follow the prefix, another service's recount fence, and reads every
// other subject there as a possible copy, a session context's mailbox among them.
func TestTheNewestCopyReadSkipsOnlyARecountFenceSubject(t *testing.T) {
	const prefix = "notifications.envoy.mailbox.session."
	for _, row := range []struct {
		subject string
		skipped bool
	}{
		{prefix + "ses_a.recount.fence", true},
		{prefix + "ses_a.0000000000000000000000000000000000000000000000000000000000000001", false},
		{prefix + "ses_a.recount", false},
		{prefix + "ses_a.recount.fence.x", false},
		{prefix + "ses_a.x.recount.fence", false},
	} {
		if got := recountFence(row.subject); got != row.skipped {
			t.Errorf("recountFence(%q) = %t, want %t", row.subject, got, row.skipped)
		}
	}
}
