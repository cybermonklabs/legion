//go:build testhooks

package delivery_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func intentShapes(t *testing.T, database *store.Store, posts ...string) []string {
	t.Helper()
	var shapes []string
	for _, intent := range testserver.IntentsOf(t, database, posts...) {
		shape := fmt.Sprintf("%s %s attempt %d %s", intent.PostKind, intent.Target, intent.Attempt, intent.State)
		if intent.LastError != nil {
			shape += ": " + *intent.LastError
		}
		shapes = append(shapes, shape)
	}
	return shapes
}
