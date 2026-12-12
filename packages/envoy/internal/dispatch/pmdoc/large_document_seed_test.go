package pmdoc

//ci:reads packages/dispatch/e2e/large-document-census.json TestLargeDocumentSeed reads and checks the cost row's census through pmdocSourceDir (../../../../dispatch/e2e)

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// go test -run '^TestLargeDocumentSeed$' ./internal/dispatch/pmdoc/ -args --write
var writeLargeDocumentSeed = flag.Bool("write", false, "update the large-document census seed figures")

type largeDocumentSeedFigures struct {
	TopLevelBlocks    int            `json:"topLevelBlocks"`
	BlocksByType      map[string]int `json:"blocksByType"`
	Bytes             int            `json:"bytes"`
	SHA256            string         `json:"sha256"`
	Elements          int            `json:"elements"`
	ElementsWithMarks int            `json:"elementsWithMarks"`
}

func TestLargeDocumentSeed(t *testing.T) {
	path := filepath.Join(pmdocSourceDir(t), "..", "..", "..", "..", "dispatch", "e2e", "large-document-census.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var census struct {
		Date     string `json:"date"`
		Document struct {
			Issue          string         `json:"issue"`
			Slug           string         `json:"slug"`
			Version        int            `json:"version"`
			TopLevelBlocks int            `json:"topLevelBlocks"`
			BlocksByType   map[string]int `json:"blocksByType"`
			Bytes          int            `json:"bytes"`
			Elements       int            `json:"elements"`
		} `json:"document"`
		Commands []string `json:"commands"`
		Limits   struct {
			Elements int `json:"maxDocumentElements"`
			Bytes    int `json:"maxDocumentBytes"`
		} `json:"limits"`
		Seed largeDocumentSeedFigures `json:"seed"`
	}
	if err := json.Unmarshal(raw, &census); err != nil {
		t.Fatal(err)
	}
	if census.Limits.Elements != MaxDocumentElements || census.Limits.Bytes != MaxDocumentBytes {
		t.Fatalf("census limits %+v, server limits %d elements and %d bytes", census.Limits, MaxDocumentElements, MaxDocumentBytes)
	}
	markdown, marked, counts := buildLargeDocumentSeed(t, census.Document.BlocksByType, census.Document.TopLevelBlocks)
	plainSize, markedSize := MeasureDocument(markdown), MeasureDocument(marked)
	if plainSize.TooHeavy() || markedSize.TooHeavy() || markedSize.TooLong() ||
		markedSize.Elements*100 < MaxDocumentElements*99 {
		t.Fatalf("seed %+v, with marks %+v; want at least 99%% of %d elements, at most %d elements and at most %d bytes", plainSize, markedSize, MaxDocumentElements, MaxDocumentElements, MaxDocumentBytes)
	}
	doc, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("server cannot parse seed for upload: %v", err)
	}
	actualCounts := make(map[string]int, len(counts))
	for _, block := range doc.Children {
		actualCounts[block.Type]++
		if block.Type == "ask" {
			if err := AskWrittenContentError(block); err != nil {
				t.Fatalf("server cannot upload seed ask: %v", err)
			}
		}
	}
	for kind, count := range counts {
		if actualCounts[kind] != count {
			t.Errorf("upload parses %d top-level %s blocks, want %d", actualCounts[kind], kind, count)
		}
	}
	actual := largeDocumentSeedFigures{
		TopLevelBlocks:    len(doc.Children),
		BlocksByType:      actualCounts,
		Bytes:             plainSize.Bytes,
		SHA256:            fmt.Sprintf("%x", sha256.Sum256([]byte(markdown))),
		Elements:          plainSize.Elements,
		ElementsWithMarks: markedSize.Elements,
	}
	t.Logf("seed: %+v; %d bytes with marks", actual, markedSize.Bytes)
	if *writeLargeDocumentSeed {
		census.Seed = actual
		updated, err := json.MarshalIndent(census, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(updated, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !reflect.DeepEqual(actual, census.Seed) {
		t.Errorf("census seed %+v, server measures %+v", census.Seed, actual)
	}
}

// Port of e2e/large-document-seed.ts. MeasureDocument checks the weights and the census hash
// checks that both generators write exactly the same Markdown.
func buildLargeDocumentSeed(t *testing.T, mix map[string]int, topLevel int) (string, string, map[string]int) {
	t.Helper()
	kinds := [...]string{"paragraph", "requirement", "heading", "blockquote", "ask"}
	weights := [...]int{5, 8, 5, 8, 25}
	const stretch = 100
	var plain, marked strings.Builder
	var credits [len(kinds)]int
	counts := make(map[string]int, len(kinds))
	elementsWithMarks, bytesWithMarks, marks, blocks := 0, 0, 0, 0
	mark := func(number int) string {
		return fmt.Sprintf(`<span data-proof="comment" data-id="00000000-0000-4000-8000-%012d" data-by="user:alice">`, number)
	}
	const closeMark = "</span>"
	markBytes := len(mark(0)) + len(closeMark)
	for i := range topLevel * 10 {
		which := 0
		for j, kind := range kinds {
			credits[j] += mix[kind]
			if credits[j] > credits[which] {
				which = j
			}
		}
		credits[which] -= topLevel
		kind := kinds[which]
		id := fmt.Sprintf("%05d", i+1)
		var block string
		switch kind {
		case "paragraph":
			block = "Ledger entry " + id + "."
		case "requirement":
			block = ":::requirement{#req-" + id + "}\nRequirement " + id + ".\n:::"
		case "heading":
			block = "## Section " + id
		case "blockquote":
			block = "> Note " + id + " on the ledger."
		case "ask":
			block = ":::ask{#ask-" + id + " urgency=\"med\"}\nHow should we file entry " + id + "?\n\n- File" + id + "\n- Review" + id + "\n:::"
		}
		elements, bytes := weights[which], len(block)+2
		if i == 0 {
			bytes--
		}
		if i%stretch == 0 {
			elements += 3
			bytes += markBytes
		}
		if elementsWithMarks+elements > MaxDocumentElements || bytesWithMarks+bytes > MaxDocumentBytes {
			break
		}
		elementsWithMarks += elements
		bytesWithMarks += bytes
		if i != 0 {
			plain.WriteByte('\n')
			marked.WriteByte('\n')
		}
		plain.WriteString(block)
		plain.WriteByte('\n')
		if kind == "paragraph" && marks == i/stretch {
			marks++
			marked.WriteString(mark(i + 1))
			marked.WriteString(block)
			marked.WriteString(closeMark)
		} else {
			marked.WriteString(block)
		}
		marked.WriteByte('\n')
		counts[kind]++
		blocks++
	}
	if marks != (blocks+stretch-1)/stretch {
		t.Fatalf("the seed has %d anchored paragraphs in %d blocks; it must have one in every %d-block stretch", marks, blocks, stretch)
	}
	if marked.Len() != bytesWithMarks {
		t.Fatalf("the marked seed is %d bytes, but its budget counted %d", marked.Len(), bytesWithMarks)
	}
	return plain.String(), marked.String(), counts
}
