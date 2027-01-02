package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type displayTreeVersionGolden struct {
	DisplayTreeVersion int    `json:"display_tree_version"`
	TreesSHA256        string `json:"trees_sha256"`
}

var displayBodyCorpus = []struct{ name, markdown string }{
	{"footer", legionFooterBody},
	{"comment-alone", "<!-- legion: {\"session\":\"s1\"} -->"},
	{"details-holding-a-comment", "<details>\n<summary>Logs</summary>\n<!-- hidden -->\n</details>\n\nAfter **that**."},
	{"inline", "**Bold** with an <!-- inline --> comment, and a <b>tag</b>."},
	{"closers", "<!--a--!>b"},
	{"abrupt-closers", "<!--->shown\n\n<!-->shown"},
	{"unclosed", "Before.\n\n<!-- a --><!-- b"},
	{"seam", "<details>\n<!<!---->--\n</details>\n\n<details>\n<!<!---->-->x\n</details>"},
	{"containers", "- one\n- <!-- c -->\n\n> <!-- c -->\n\n# Head <!-- c -->\n\n| a | b |\n| - | - |\n| <!-- c --> x | y |"},
	{"typed-block", ":::ask{#q1 urgency=\"low\" multiple=\"true\" state=\"open\"}\nWhich transport?\n\n* REST\n* gRPC\n\n<!-- legion: {\"session\":\"s1\"} -->\n:::"},
	{"trimmed", "<div>kept</div>   "},
	{"more-marks-open-than-the-bound", "a " + openAnchors(expectedMaxInlineNesting+1) + "b\n\n**after**"},
	{"more-marks-on-its-pieces-than-the-limit", crowdedPieces(99, 2*mostCrowdedUnits(99)) + "\n\n**after**"},
}

func corpusDisplayTreeHash(t *testing.T) string {
	t.Helper()
	sum := sha256.New()
	frame := func(name string, payload []byte) {
		t.Helper()
		if _, err := fmt.Fprintf(sum, "%s %d\n", name, len(payload)); err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		if _, err := sum.Write(payload); err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
	}
	for _, path := range displayCorpusDocuments(t) {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".md")
		for _, mode := range []struct {
			name string
			mode DisplayMode
		}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
			frame(name+" "+mode.name, displayReading(t, string(markdown), mode.mode))
		}
	}
	for _, body := range displayBodyCorpus {
		frame("body corpus "+body.name, displayReading(t, body.markdown, DisplayBody))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func TestDisplayTreeVersionGoldenHoldsTheCorpus(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "display-tree-version.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the display tree version golden: %v", err)
	}
	var golden displayTreeVersionGolden
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if golden.DisplayTreeVersion != DisplayTreeVersion {
		t.Fatalf("%s holds display tree version %d, want DisplayTreeVersion %d", path, golden.DisplayTreeVersion, DisplayTreeVersion)
	}
	trees := corpusDisplayTreeHash(t)
	if trees != golden.TreesSHA256 {
		t.Errorf("the display corpus reads to %s, and %s holds %s: raise DisplayTreeVersion past %d and write the new hash",
			trees, path, golden.TreesSHA256, DisplayTreeVersion)
	}
}
