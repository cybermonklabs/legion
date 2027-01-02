//go:build editorengine

package scratch_test

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var v8 = sync.OnceValue(func() doctext.Codec {
	engine, err := editorengine.New(editorengine.Config{Instances: 3})
	if err != nil {
		panic(err)
	}
	return editorcode.New(engine, pmdoc.ServedSchema)
})
