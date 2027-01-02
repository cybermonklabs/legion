package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func unmark(t *testing.T, database *store.Store, eventID int64) {
	t.Helper()
	storetest.ForgetRecipients(t, database, eventID)
}
