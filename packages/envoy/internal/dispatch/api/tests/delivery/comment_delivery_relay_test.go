//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func listenerLookupPath(target string) string {
	if role, isRole := strings.CutPrefix(target, "role:"); isRole {
		return "/v1/roles/" + role
	}
	return "/v1/registry/" + strings.TrimPrefix(target, "session:")
}

func asAnOlderBuildsAttempt(t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration) {
	t.Helper()
	apitest.AnOlderBuildsAttempts(t, database, commentID, attempt, age)
}
