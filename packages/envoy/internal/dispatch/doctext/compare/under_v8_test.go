//go:build editorengine

package compare_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

func editorUnder(t *testing.T, _ *doctexttest.Peer) editorcode.Caller {
	t.Helper()
	engine, err := editorengine.New(editorengine.Config{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	return engine
}
