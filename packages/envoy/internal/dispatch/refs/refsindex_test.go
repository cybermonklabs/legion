package refs_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refsindex"
)

func init() {
	refs.IndexBlocks = refsindex.IndexBlocks
	refs.WriteDocumentWindows = refsindex.WriteDocumentWindows
}
