package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestScratchWalkCounts(t *testing.T) {
	t.Parallel()
	api.ScratchWalkCounts(t, composed(t, apptest.WithoutTestHooks()), composed(t))
}
