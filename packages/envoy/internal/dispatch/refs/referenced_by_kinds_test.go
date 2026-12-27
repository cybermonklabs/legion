package refs

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func TestReferencedByKindsHoldEachReadKindOnce(t *testing.T) {
	t.Parallel()
	for _, parse := range []struct {
		name  string
		parse func([]string) (ReferencedByKinds, bool)
		kind  string
	}{
		{"edge kinds", ReferencedByEdgeKinds, "mentions"},
		{"node kinds", ReferencedByNodeKinds, "issue"},
	} {
		alone := map[string]bool{parse.kind: true}
		for _, read := range []struct {
			listed []string
			held   map[string]bool
			named  bool
		}{
			{append(strings.Split(strings.Repeat(parse.kind+",unknown_kind,", 4096), ","), " "+parse.kind+" "), alone, true},
			{[]string{"unknown_kind"}, map[string]bool{}, true},
			{[]string{parse.kind, "unknown_kind"}, alone, true},
			{[]string{"unknown_kind", "other_unknown", parse.kind, "unknown_kind"}, alone, true},
			{[]string{"", " ", "\t"}, map[string]bool{}, false},
			{nil, map[string]bool{}, false},
		} {
			kinds, named := parse.parse(read.listed)
			if !maps.Equal(kinds.held, read.held) || named != read.named {
				t.Errorf("%s of %d members: holding %v, named %t; want %v and %t", parse.name, len(read.listed), kinds.held, named, read.held, read.named)
			}
		}
	}
}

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
