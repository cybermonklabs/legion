//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func asAnOlderBuildsAttempt(t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration) {
	t.Helper()
	apitest.AnOlderBuildsAttempts(t, database, commentID, attempt, age)
}
