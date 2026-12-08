//go:build testhooks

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

// displayTreeVersionGolden is testdata/display-tree-version.json: the display-tree version this
// build must stand at, and the hash of every display corpus document's tree in every read mode and
// of every body of displayBodyCorpus in the body mode. A change to that hash is a change to what a
// stored tree holds, so the version a reader compares with (DisplayTreeVersion) must move with it.
type displayTreeVersionGolden struct {
	DisplayTreeVersion int    `json:"display_tree_version"`
	TreesSHA256        string `json:"trees_sha256"`
}

// displayBodyCorpus is the bodies the hash reads in DisplayBody beside the display corpus. The
// display corpus holds no HTML comment a body reading would drop, so its body trees are its latest
// ones and a change to the body reading alone would leave the hash where it stood; these hold the
// comment in each place and shape that reading tells apart - a block, a footer, inside a block of
// other HTML, inline, closed by `-->`, `--!>` and its own opener, never closed, re-formed at a
// seam, alone in a container, and inside a typed block it would otherwise break. The list is the
// golden's own, fixed, and no test row: a row added to the body tests must not move the hash.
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

// corpusDisplayTreeHash is the hash of the display corpus's trees, over every document
// displayCorpusDocuments names and, within a document, DisplayLatest, DisplayVersion and then
// DisplayBody, and then over every body of displayBodyCorpus in DisplayBody, each entry framed by
// its name and its length so no two corpora hash alike. The trees are encoded as a response
// carries them (displayReading), since the encoding is as much of what a stored tree holds as the
// read is.
//
// No block id is minted to be held still here, as the renderer's hashes must do
// (corpusRenderingAndTokenHashes): the display read names a block only where the markdown does
// (ReadForDisplay), so nothing random reaches a tree and the hash stands on what the read and
// the encoding write, which is what DisplayTreeVersion numbers.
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

// The version a stored tree is keyed by is the constant until a test moves it, and the move is
// put back by the function the setter answers, so a test that raises the version leaves the ones
// after it reading at DisplayTreeVersion.
func TestSetDisplayTreeVersionForTestMovesTheVersionAndPutsItBack(t *testing.T) {
	if now := DisplayTreeVersionNow(); now != DisplayTreeVersion {
		t.Fatalf("DisplayTreeVersionNow() = %d before any test moved it, want DisplayTreeVersion %d", now, DisplayTreeVersion)
	}
	restore := SetDisplayTreeVersionForTest(DisplayTreeVersion + 7)
	if now := DisplayTreeVersionNow(); now != DisplayTreeVersion+7 {
		t.Errorf("DisplayTreeVersionNow() = %d while the test stands at %d", now, DisplayTreeVersion+7)
	}
	restore()
	if now := DisplayTreeVersionNow(); now != DisplayTreeVersion {
		t.Errorf("DisplayTreeVersionNow() = %d after the restore, want DisplayTreeVersion %d", now, DisplayTreeVersion)
	}
}

// DisplayTreeBuilds counts the reads a response paid for: one for a text no cache holds, none
// for the same text read again, and none for a snippet, whose tree is cut per query and stored
// by nobody.
func TestDisplayTreeBuildsCountsTheReadsAndNotTheSnippets(t *testing.T) {
	// The display cache is the process's and keeps what an earlier run of this test read, so each
	// run reads a text of its own: under -count=2 a fixed text was already held on the second run,
	// which counted 0 builds where it wanted 1.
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

// displayTreeBuildsRuns numbers TestDisplayTreeBuildsCountsTheReadsAndNotTheSnippets's runs in
// this process, so each reads a text no cache holds yet.
var displayTreeBuildsRuns atomic.Int64
