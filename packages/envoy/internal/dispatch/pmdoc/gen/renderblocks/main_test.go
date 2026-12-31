package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestRunRendersEachDocumentAndGivesARefusedOneItsError holds run to what gen/compare-writers.ts
// reads from it: one entry for each document, in order; the markdown pmdoc renders for a document it
// reads; and, for a document FromJSON refuses, the refusal as the entry's error, after which run
// goes on to the next document.
func TestRunRendersEachDocumentAndGivesARefusedOneItsError(t *testing.T) {
	t.Parallel()
	first := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Some "},{"type":"text","text":"bold","marks":[{"type":"strong"}]},{"type":"text","text":" 😀 end"}]}]}`
	refused := `"not a document"`
	last := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"after the refusal"}]}]}`
	_, refusal := pmdoc.FromJSON([]byte(refused))
	if refusal == nil {
		t.Fatalf("FromJSON(%s) read it; the test needs a document FromJSON refuses", refused)
	}
	lastDoc, err := pmdoc.FromJSON([]byte(last))
	if err != nil {
		t.Fatal(err)
	}
	lastMarkdown, err := pmdoc.Render(lastDoc)
	if err != nil {
		t.Fatal(err)
	}
	want := []renderedBlock{
		{Markdown: "Some **bold** 😀 end\n"},
		{Error: refusal.Error()},
		{Markdown: lastMarkdown},
	}

	dir := t.TempDir()
	in, out := filepath.Join(dir, "documents.json"), filepath.Join(dir, "renderings.json")
	if err := os.WriteFile(in, []byte("["+first+","+refused+","+last+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(in, out); err != nil {
		t.Fatalf("run: %v; want each document's rendering or refusal in %s", err, out)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []renderedBlock
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if len(got) != len(want) {
		t.Fatalf("run wrote %d entries, %s; want %d, one for each document", len(got), raw, len(want))
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("entry %d = %+v; want %+v", index, got[index], want[index])
		}
	}
}

// TestRunRefusesAnInputThatIsNoListOfDocuments holds run to naming its input when that input is no
// JSON array, and to writing no output for it.
func TestRunRefusesAnInputThatIsNoListOfDocuments(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "documents.json"), filepath.Join(dir, "renderings.json")
	if err := os.WriteFile(in, []byte(`{"type":"doc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(in, out)
	if err == nil || !strings.Contains(err.Error(), in) {
		t.Fatalf("run(%s) = %v; want an error that names the input, which holds no JSON array", in, err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Errorf("run wrote %s for an input it refused (stat: %v)", out, statErr)
	}
}
