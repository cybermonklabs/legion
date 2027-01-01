package checknodes

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A check block moved to a check node with the same words digests as the node: its body and its
// fields but its id, its serves and its branches, with a when it leaves out read as before_merge.
// Other words, another field or another when digest otherwise.
func TestABlockWithTheNodesWordsDigestsAsTheNode(t *testing.T) {
	const words = "Production answers at the merged commit."
	node := Node{Text: words + "\n", Fields: map[string]string{"when": "after_merge", "branches": "main", "surface": ""}}
	for _, c := range []struct {
		name, block string
		same        bool
	}{
		{"the same words", ":::check{#k2 when=\"after_merge\"}\n" + words + "\n:::", true},
		{"the same words, serves and branches", ":::check{#k2 when=\"after_merge\" serves=\"#r1\" branches=\"dev\"}\n" + words + "\n:::\n", true},
		{"other words", ":::check{#k2 when=\"after_merge\"}\nProduction answers.\n:::", false},
		{"another when", ":::check{#k2 when=\"default_branch\"}\n" + words + "\n:::", false},
		{"no when", ":::check{#k2 negative_control=\"Break it.\"}\n" + words + "\n:::", false},
	} {
		digest, ok := BlockWordsDigest(c.block)
		if !ok || (digest == node.Digest()) != c.same {
			_, attributes, parsed := pmdoc.ParseTypedDirectiveOpen(":::check{#k2 when=\"after_merge\"}")
			t.Errorf("%s: digest %s (read %v), node %s, want same %v; the open line reads %v (%v)", c.name, digest, ok, node.Digest(), c.same, attributes, parsed)
		}
	}
	beforeMerge := Node{Text: words, Fields: map[string]string{"when": "before_merge", "negative_control": "Break it."}}
	if digest, _ := BlockWordsDigest(":::check{#k2 negative_control=\"Break it.\"}\n" + words + "\n:::"); digest != beforeMerge.Digest() {
		t.Errorf("a block that names no when digests %s, want the before_merge node's %s", digest, beforeMerge.Digest())
	}
}

// A check node's address is read in any case, as the node's id in its stored lower case; a pin, a
// requirement's address, a value that is no uuid and a block id are no address.
func TestAnAddressIsReadInAnyCase(t *testing.T) {
	const id = "3f0c8a6e-2b1d-4c5e-9f7a-0b1c2d3e4f50"
	for _, c := range []struct {
		value, id string
		ok        bool
	}{
		{"dispatch://check/" + id, id, true},
		{" DISPATCH://CHECK/3F0C8A6E-2B1D-4C5E-9F7A-0B1C2D3E4F50 ", id, true},
		{"dispatch://check/" + id + "@v1", "", false},
		{"dispatch://requirement/" + id, "", false},
		{"dispatch://check/not-a-uuid", "", false},
		{"k1", "", false},
	} {
		if got, ok := ParseAddress(c.value); got != c.id || ok != c.ok {
			t.Errorf("ParseAddress(%q) = %q, %v; want %q, %v", c.value, got, ok, c.id, c.ok)
		}
	}
	if !NamesNode("DISPATCH://CHECK/x") || NamesNode("k1") {
		t.Error("NamesNode reads a value written as a check node's address in any case, and a block id as none")
	}
}
