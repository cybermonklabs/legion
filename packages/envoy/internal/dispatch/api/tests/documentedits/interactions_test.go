//go:build testhooks

package documentedits_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func awaitMarkProjection(t *testing.T, database *store.Store, artifactID, markID string) map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("mark %q's durable record in document %s", markID, artifactID), func() (map[string]any, bool) {
		return apitest.FindMarkProjection(t, database, artifactID, markID)
	})
}
