package pmdoc_test

// The seeds of LINUX-3830's input file for LINUX-3425's two-build writer witness (scratch, never
// committed): for each [name, markdown] pair of the JSON list WITNESS_TEXTS names, the tree this
// build's strict read (Parse) makes of the markdown, as Node.JSON spells it, with no block id but
// one on each typed block: `<name>-<n>`, n counting the text's typed blocks in document order.
// Both browser writers refuse a typed block with no id (proof-editor's block-schema.ts,
// markdownAttrs), and a room holds one for each. It writes one JSON line {name, seed} per text, in
// the list's order, to WITNESS_SEEDS, and writes nothing where any text fails, so no later step
// takes a partial set.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type witnessSeed struct {
	Name string          `json:"name"`
	Seed json.RawMessage `json:"seed"`
}

func witnessBlockIDs(node *pmdoc.Node, name string, typed *int) {
	if pmdoc.IsTypedBlock(node.Type) {
		*typed++
		node.SetID(fmt.Sprintf("%s-%d", name, *typed))
	} else {
		node.Attrs.BlockID = pmdoc.Attr[string]{}
	}
	for _, child := range node.Children {
		witnessBlockIDs(child, name, typed)
	}
}

func TestZZWitnessSeeds(t *testing.T) {
	textsPath, seedsPath := os.Getenv("WITNESS_TEXTS"), os.Getenv("WITNESS_SEEDS")
	if textsPath == "" || seedsPath == "" {
		t.Fatal("WITNESS_TEXTS must name the texts file and WITNESS_SEEDS the seeds file to write")
	}
	raw, err := os.ReadFile(textsPath)
	if err != nil {
		t.Fatal(err)
	}
	var texts [][]string
	if err := json.Unmarshal(raw, &texts); err != nil {
		t.Fatalf("%s is not a JSON list of [name, markdown] pairs: %v", textsPath, err)
	}
	if len(texts) == 0 {
		t.Fatalf("%s holds no text", textsPath)
	}
	var failures []string
	seeds := make([]witnessSeed, 0, len(texts))
	for i, text := range texts {
		if len(text) != 2 {
			failures = append(failures, fmt.Sprintf("entry %d holds %d strings, want [name, markdown]", i, len(text)))
			continue
		}
		name, markdown := text[0], text[1]
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: Parse refuses %q: %v", name, markdown, err))
			continue
		}
		typed := 0
		witnessBlockIDs(tree, name, &typed)
		seed, err := tree.JSON()
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: the tree Parse read from %q does not write as JSON: %v", name, markdown, err))
			continue
		}
		// A malformed block id is kept among Attrs' carried values, outside Attrs.BlockID, where
		// the clear above does not reach it.
		if ids := bytes.Count(seed, []byte(`"`+pmdoc.BlockIDAttr+`"`)); ids != typed {
			failures = append(failures, fmt.Sprintf("%s: the seed names %d block ids for %d typed blocks: %s", name, ids, typed, seed))
			continue
		}
		seeds = append(seeds, witnessSeed{Name: name, Seed: seed})
	}
	if len(failures) > 0 {
		t.Fatalf("%d of %d texts give no seed, so %s is not written:\n%s", len(failures), len(texts), seedsPath, strings.Join(failures, "\n"))
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	for _, seed := range seeds {
		if err := enc.Encode(seed); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(seedsPath, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d seeds to %s", len(seeds), seedsPath)
}
