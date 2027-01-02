package pmdoc

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestADisplayTreeDecodesToTheTreeItWasEncodedFrom(t *testing.T) {
	t.Parallel()
	for _, corpus := range corpusMarkdown(t) {
		t.Run(corpus.name, func(t *testing.T) {
			t.Parallel()
			requireDecodesToItsDisplayTree(t, recordedWithoutIDs(t, corpus.markdown))
		})
	}
}

func requireDecodesToItsDisplayTree(t *testing.T, tree *Node) {
	t.Helper()
	encoded, err := json.Marshal(tree.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display tree: %v", err)
	}
	decoded, err := DecodeDisplayTree(encoded)
	if err != nil {
		t.Fatalf("decode the display tree: %v", err)
	}
	again, err := json.Marshal(decoded.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the decoded tree: %v", err)
	}
	if !bytes.Equal(again, encoded) {
		t.Errorf("the decoded tree encodes to\n\t%s\nwant the bytes it was decoded from\n\t%s", again, encoded)
	}
}
