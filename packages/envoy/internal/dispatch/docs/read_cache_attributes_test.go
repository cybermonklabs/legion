package docs

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestDocumentReadCacheCountsRetainedBlockAttributes(t *testing.T) {
	t.Parallel()
	spare := make([]blockwire.BlockAttributeValue, 1, 128)
	spare[0] = blockwire.BlockAttributeValue{Name: "run", Value: "echo ok", Kind: "string"}
	encoded := []blockwire.BlockAttributeValue{{Name: "run", Value: strings.Repeat("x", 8192), Kind: "string"}}
	for _, tc := range []struct {
		name       string
		attributes []blockwire.BlockAttributeValue
		heldBytes  int64
	}{
		{
			name:       "spare attribute capacity",
			attributes: spare,
			heldBytes:  int64(cap(spare)) * int64(unsafe.Sizeof(blockwire.BlockAttributeValue{})),
		},
		{
			name:       "encoded attribute value",
			attributes: encoded,
			heldBytes:  int64(len(encoded[0].Value)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := &documentRead{
				artifactID: "large",
				schema:     pmdoc.ServedSchema(),
				blocks:     []model.ArtifactBlock{{Attributes: tc.attributes}},
			}
			read.weight = read.measure()
			cache := newDocumentReads(8 * tc.heldBytes)
			cache.put(read)
			if cache.get(read.artifactID, read.stamp, read.schema) != nil {
				t.Fatalf("cached an entry whose attributes alone hold its %d-byte share", tc.heldBytes)
			}

			small := &documentRead{artifactID: "small", schema: pmdoc.ServedSchema()}
			small.weight = small.measure()
			cache.put(small)
			if cache.get(small.artifactID, small.stamp, small.schema) != small {
				t.Fatal("the same budget refused a small document read")
			}
		})
	}
}
