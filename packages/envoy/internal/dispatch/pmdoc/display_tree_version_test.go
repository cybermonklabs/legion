package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// A build whose display trees of the corpus differ from the golden's stands at a display-tree
// version of its own: a stored tree is served in place of reading its text again only while the
// version that stored it stands at DisplayTreeVersion, so a change to a tree that left the
// number alone would serve readers a tree this build no longer makes.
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

// DisplayTreeBuilds counts the reads a response paid for: one for a text no cache holds, none
// for the same text read again, and none for a snippet, whose tree is cut per query and stored
// by nobody.
func TestDisplayTreeBuildsCountsTheReadsAndNotTheSnippets(t *testing.T) {
	markdown := fmt.Sprintf("A line counted by the display tree build counter and read nowhere else, run %d.\n",
		displayTreeBuildsRuns.Add(1))
	before := DisplayTreeBuilds()
	DisplayJSON(markdown, DisplayLatest)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a text no cache held was built %d times, want 1", built)
	}
	DisplayJSON(markdown, DisplayLatest)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a second read of one text left the count at %d builds, want 1", built)
	}
	DisplaySnippetJSON("A snippet of the same kind of line", "\uE000", "\uE001", DisplayLatest)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a snippet left the count at %d builds, want the 1 the text cost", built)
	}
}

var displayTreeBuildsRuns atomic.Int64
