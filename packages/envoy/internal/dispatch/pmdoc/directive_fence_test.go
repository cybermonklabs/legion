package pmdoc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestTypedFencesReadTheSameInTheEngineAndHere(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "typed-fence-lines.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name         string          `json:"name"`
		Tree         json.RawMessage `json:"tree"`
		Markdown     string          `json:"markdown"`
		EngineCloses bool            `json:"engine_closes"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			doc, err := FromJSON(test.Tree)
			if err != nil {
				t.Fatal(err)
			}
			if markdown, err := Render(doc); err != nil || markdown != test.Markdown {
				t.Fatalf("the case's markdown is not what this renderer writes for its tree: %q (%v)", markdown, err)
			}
			if test.EngineCloses {
				t.Fatalf("the engine ends a typed block early in %q", test.Markdown)
			}
			back, err := Parse(test.Markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", test.Markdown, err)
			}
			if reason := active.Load().readDifference(doc, back, shapeOnly); reason != "" || codeText(back) != codeText(doc) {
				t.Fatalf("Parse(%q): %s, code %q, want the tree's blocks holding %q", test.Markdown, reason, codeText(back), codeText(doc))
			}
		})
	}
}

func codeText(doc *Node) string {
	text := ""
	Walk(doc, func(node *Node) bool {
		if node.Type == "code_block" && text == "" {
			text = node.Children[0].Text
		}
		return true
	})
	return text
}
