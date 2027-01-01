//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func (w *CallerWorld) Set(t *testing.T, state sidebyside.State) {
	t.Helper()
	if w.Note != nil {
		w.Note(state)
	}
	testserver.WorldParts{Served: w.Served}.Set(t, state)
}
