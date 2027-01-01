package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func unmark(t *testing.T, database *store.Store, eventID int64) {
	t.Helper()
	forgetRecipients(t, database, []int64{eventID})
}
