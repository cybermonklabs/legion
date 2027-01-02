//go:build testhooks && editorengine

package docs

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	spelledByGo     = `**1\. Every** case`
	spelledByEditor = "**1. Every** case"
)

var sharedEngine = sync.OnceValues(func() (*editorengine.Engine, error) {
	return editorengine.New(editorengine.Config{Instances: 2})
})

func editorsCopy(t *testing.T) doctext.Codec {
	t.Helper()
	engine, err := sharedEngine()
	if err != nil {
		t.Fatal(err)
	}
	return editorcode.New(engine, pmdoc.ServedSchema)
}
