package refs_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
)

func init() {
	refs.IndexBlocks = refsindex.IndexBlocks
	refs.WriteDocumentWindows = refsindex.WriteDocumentWindows
}
