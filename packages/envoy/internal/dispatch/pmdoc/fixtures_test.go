package pmdoc

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type fixture struct {
	Name               string          `json:"name"`
	Markdown           string          `json:"markdown"`
	PMJSON             json.RawMessage `json:"pm_json"`
	YjsUpdateV1B64     string          `json:"yjs_update_v1_b64"`
	RenderedByMilkdown string          `json:"rendered_by_milkdown"`
	YjsUpdateV1        []byte          `json:"-"`
}

type spliceFixture struct {
	Name        string          `json:"name"`
	Markdown    string          `json:"markdown"`
	From        string          `json:"from"`
	To          string          `json:"to"`
	At          string          `json:"at"`
	Point       string          `json:"point"`
	Replacement string          `json:"replacement"`
	PMJSON      json.RawMessage `json:"pm_json"`
}

type spliceFixtureFile struct {
	Schema string          `json:"schema"`
	Cases  []spliceFixture `json:"cases"`
}

func loadFixtures(t *testing.T) []fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures.json"))
	if err != nil {
		t.Fatalf("read fixtures: %v (run `bun run gen` in pmdoc/gen)", err)
	}

	var fixtures []fixture
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatalf("decode fixtures: %v", err)
	}
	for i := range fixtures {
		b, err := base64.StdEncoding.DecodeString(fixtures[i].YjsUpdateV1B64)
		if err != nil {
			t.Fatalf("fixture %s: decode update: %v", fixtures[i].Name, err)
		}
		fixtures[i].YjsUpdateV1 = b
	}
	return fixtures
}

// FromJSON decodes the ProseMirror JSON the TypeScript fixture generator emits
// (the inverse of Node.JSON); only tests read documents in that shape.
func FromJSON(b []byte) (*Node, error) {
	var j jsonNode
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("pmdoc: decode json: %w", err)
	}
	n := j.toNode()
	sortNodeMarks(n)
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return n, nil
}

func (j *jsonNode) toNode() *Node {
	n := &Node{Type: j.Type, Attrs: decodeNodeAttrs(j.Type, j.Attrs, false, false), Text: j.Text}
	for _, m := range j.Marks {
		n.Marks = append(n.Marks, Mark{Type: m.Type, Attrs: decodeMarkAttrs(m.Type, m.Attrs, false)})
	}
	for _, c := range j.Content {
		n.Children = append(n.Children, c.toNode())
	}
	return n
}

func loadSpliceFixtures(t *testing.T) []spliceFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "splices.json"))
	if err != nil {
		t.Fatalf("read splice fixtures: %v (run `bun run gen` in pmdoc/gen)", err)
	}
	var fixtureFile spliceFixtureFile
	if err := json.Unmarshal(raw, &fixtureFile); err != nil {
		t.Fatalf("decode splice fixtures: %v", err)
	}
	if fixtureFile.Schema != "pmdoc/replace-range-oracle/v1" {
		t.Fatalf("splice fixture schema = %q", fixtureFile.Schema)
	}
	return fixtureFile.Cases
}

func TestFixturesAreWithinSchema(t *testing.T) {
	t.Parallel()
	fixtures := loadFixtures(t)
	for _, fx := range fixtures {
		if _, err := FromJSON(fx.PMJSON); err != nil {
			t.Errorf("%s: %v", fx.Name, err)
		}
	}
}
