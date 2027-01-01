//go:build testhooks

package refs

import (
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func TestReferencedByEdgeKindsReadTheInstalledSchemasLinkKinds(t *testing.T) {
	if kinds, named := ReferencedByEdgeKinds([]string{"supports"}); len(kinds.held) != 0 || !named {
		t.Fatalf("supports before any installed type declares it: holding %v, named %t; want none, named", kinds.held, named)
	}
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(pmdoc.BlockAttributes{
		{Name: "supports", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList}},
	}))
	if kinds, _ := ReferencedByEdgeKinds([]string{"supports"}); !maps.Equal(kinds.held, map[string]bool{"supports": true}) {
		t.Errorf("supports once the installed claim declares it: holding %v; want supports", kinds.held)
	}
}
