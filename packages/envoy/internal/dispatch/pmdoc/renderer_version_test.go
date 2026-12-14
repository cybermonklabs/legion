package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"testing"
)

// rendererVersionGolden is testdata/renderer-version.json: the renderer version this build must
// stand at, the hash of what Render writes of every corpus document, and the hash of every corpus
// document's token. A change to what pmdoc's writer or parser does that moves either hash can
// change what a stored rendering or a stored token holds, so the version a reader compares with
// (RendererVersion) must move with it.
type rendererVersionGolden struct {
	RendererVersion  int    `json:"renderer_version"`
	RenderingsSHA256 string `json:"renderings_sha256"`
	TokensSHA256     string `json:"tokens_sha256"`
}

// corpusRenderingAndTokenHashes is the hash of the corpus's renderings and the hash of its
// document tokens, each over every document in the order filepath.Glob lists them, each entry
// framed by its name and its length so no two corpora hash alike.
//
// A typed block a document does not name an id for is given one as it is parsed, and a minted id
// is a random UUID that reaches both the rendering and the token, so the hashes stand only while
// the ids do: the walk mints them in order instead (SetBlockIDGenerator, which is there for
// this), and puts the random mint back when it is done. What is left of the hash is what the
// renderer writes, which is what RendererVersion numbers.
//
// The counter is reset for each document, so a document's share of the hash is its own: with one
// counter running across the corpus, a document inserted anywhere shifted every later document's
// ids, and a build that wrote the same bytes as the build before it still moved both hashes. A
// corpus addition moves the total through the added document alone. That cannot tell a renderer
// change from a corpus change: a change to the writer or the parser that alters only documents
// the same change adds moves the total the same way. So the remedy below follows what the change
// edits, not what the hashes or a diff of the corpus show.
func corpusRenderingAndTokenHashes(t *testing.T) (renderings, tokens string) {
	t.Helper()
	minted := 0
	SetBlockIDGenerator(func() string {
		minted++
		return fmt.Sprintf("00000000-0000-4000-8000-%012d", minted)
	})
	defer SetBlockIDGenerator(nil)
	renderingSum, tokenSum := sha256.New(), sha256.New()
	frame := func(sum hash.Hash, name string, payload []byte) {
		t.Helper()
		if _, err := fmt.Fprintf(sum, "%s %d\n", name, len(payload)); err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		if _, err := sum.Write(payload); err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
	}
	for _, document := range corpusMarkdown(t) {
		minted = 0
		tree, err := Parse(document.markdown)
		if err != nil {
			t.Fatalf("parse %s: %v", document.name, err)
		}
		rendered, err := Render(tree)
		if err != nil {
			t.Fatalf("render %s: %v", document.name, err)
		}
		frame(renderingSum, document.name, []byte(rendered))
		token, err := tree.TokenJSON()
		if err != nil {
			t.Fatalf("token of %s: %v", document.name, err)
		}
		frame(tokenSum, document.name, token)
	}
	return hex.EncodeToString(renderingSum.Sum(nil)), hex.EncodeToString(tokenSum.Sum(nil))
}

// A build whose writer or parser renders the corpus, or writes its document tokens, otherwise than
// the golden records stands at a renderer version of its own: a reader serves a stored rendering,
// and the token stored with it, only while the version that stored them was written at
// RendererVersion, so such a change that left the number alone would serve text this build no
// longer writes.
func TestRendererVersionGoldenHoldsTheCorpus(t *testing.T) {
	path := filepath.Join("testdata", "renderer-version.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the renderer version golden: %v", err)
	}
	var golden rendererVersionGolden
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if golden.RendererVersion != RendererVersion {
		t.Fatalf("%s holds renderer version %d, want RendererVersion %d", path, golden.RendererVersion, RendererVersion)
	}
	renderings, tokens := corpusRenderingAndTokenHashes(t)
	// Two reds live here, and each message names the one rule for both. A change that edits what
	// pmdoc's writer or parser does takes a new RendererVersion, even where the same change adds or
	// removes corpus documents: such a change can alter what this build writes of a stored
	// document (a parser change does through inlineWithEscapes, which keeps a run's spelling only
	// where the run reads back as written), and neither hash tells whether it did. What the writer
	// and the parser do also depends on code outside pmdoc: goldmark, golang.org/x/text and the
	// packages pmdoc's BUILD.bazel lists. So only a change that changes no code the writer or the
	// parser runs, in pmdoc or in a package or module pmdoc builds with, and that in pmdoc edits
	// only testdata/corpus and the testdata files written from it, takes the new hash with the
	// version left where it stands. The hashes are written by hand from the numbers below.
	const remedy = "if the change edits what pmdoc's writer or parser does, raise RendererVersion above %d to a number " +
		"no build has stamped (the comment above RendererVersion names the stamped ones) and write the new hash, " +
		"even where it also adds or removes corpus documents; if it changes no code that pmdoc's writer or parser runs, " +
		"in pmdoc or in a package or module pmdoc builds with, and in pmdoc edits only testdata/corpus and the testdata " +
		"files written from it, write the new hash and leave RendererVersion at %d"
	if renderings != golden.RenderingsSHA256 {
		t.Errorf("the corpus renders to %s, and %s holds %s: "+remedy,
			renderings, path, golden.RenderingsSHA256, RendererVersion, RendererVersion)
	}
	if tokens != golden.TokensSHA256 {
		t.Errorf("the corpus's document tokens hash to %s, and %s holds %s: "+remedy,
			tokens, path, golden.TokensSHA256, RendererVersion, RendererVersion)
	}
}

// This release reserves MathRendererVersion for its math-grammar renderings, including those of
// existing formulas on the read-only build. A build that makes both math nodes creatable must
// use a newer RendererVersion, so it renders this release's 100-stamped versions again. The guard
// uses the embedded manifest, not staged test hooks: an actual creating build stands above 100,
// and a read-only build below it.
func TestRendererVersionPassesMathRendererVersionExactlyWhereTheBuildCreatesMath(t *testing.T) {
	t.Parallel()
	built := BuiltSchemaVersion()
	stamped := RendererVersion >= MathRendererVersion
	creates := true
	for _, name := range []string{"math_inline", "math_block"} {
		versions, declared := embedded.versions[Element{Kind: NodeElement, Name: name}]
		if !declared {
			t.Fatalf("the embedded manifest declares no %s", name)
		}
		if built >= versions.CreatableSince {
			continue
		}
		creates = false
		if stamped {
			t.Errorf("RendererVersion is %d, at or above MathRendererVersion %d, on a build whose block schema version %d is below %s's creatable_since %d: "+
				"a build of this release reads this build's text dollars as formulas; keep RendererVersion below %d until the build creates both math nodes",
				RendererVersion, MathRendererVersion, built, name, versions.CreatableSince, MathRendererVersion)
		}
	}
	if creates && RendererVersion <= MathRendererVersion {
		t.Errorf("RendererVersion is %d, at or below MathRendererVersion %d, on a build whose block schema version %d reaches both math nodes' creatable_since: "+
			"raise RendererVersion above %d in the change that makes them creatable, so this release's math-grammar stamp is not served as this build's own",
			RendererVersion, MathRendererVersion, built, MathRendererVersion)
	}
}
