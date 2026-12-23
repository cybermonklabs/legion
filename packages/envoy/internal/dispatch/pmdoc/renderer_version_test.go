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

type rendererVersionGolden struct {
	RendererVersion  int    `json:"renderer_version"`
	RenderingsSHA256 string `json:"renderings_sha256"`
	TokensSHA256     string `json:"tokens_sha256"`
}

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
