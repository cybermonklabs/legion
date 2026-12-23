package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// unmark deletes the mark and the event_recipients rows of eventID, appended through the broker,
// which leaves it as a build before the static recipients wrote it: the batch routes it by its
// lookups, against the routing and the recipient reads as they stand when it publishes, and
// refuses it where one of those reads fails. A test calls it before it moves the routing or breaks
// a read the event's write already read.
func unmark(t *testing.T, database *store.Store, eventID int64) {
	t.Helper()
	forgetRecipients(t, database, []int64{eventID})
}
