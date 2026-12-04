package pmdoc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The production decoder reads the display encoding back into the tree it was written from: every
// document of both corpora, in both modes, encoded as a response carries it, decoded with no
// schema check of any kind (DecodeDisplayTree) and encoded again, is the same bytes. The decoder
// is held to the encoder and to nothing else, because a stored tree is served under whichever
// schema the reading process holds, and the attributes the encoding leaves out it fills at the
// defaults the encoding left them out by.
func TestADisplayTreeDecodesToTheTreeItWasEncodedFrom(t *testing.T) {
	t.Parallel()
	for _, path := range displayEncodingCorpus(t) {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".md")
		for _, mode := range []struct {
			name string
			mode DisplayMode
		}{{"latest", DisplayLatest}, {"version", DisplayVersion}} {
			t.Run(name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				encoded, err := json.Marshal(ReadForDisplay(string(markdown), mode.mode).toDisplayJSON())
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
			})
		}
	}
}
