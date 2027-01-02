package doctext_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const displayTreesPath = "testdata/display/trees.json"

// displayTree is a text and the tree that the editor's code draws of it. Go is the Go copy's tree where it is
// another one, and Why the reason. A word of Repeat stands for a piece and how often the text holds it in a row.
type displayTree struct {
	Name     string             `json:"name"`
	Mode     string             `json:"mode"`
	Markdown string             `json:"markdown"`
	Repeat   map[string]repeats `json:"repeat,omitempty"`
	Tree     json.RawMessage    `json:"tree,omitempty"`
	Go       json.RawMessage    `json:"go,omitempty"`
	Why      string             `json:"why,omitempty"`
}

type repeats struct {
	piece string
	times int
}

func (r *repeats) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &[]any{&r.piece, &r.times})
}

func (r repeats) MarshalJSON() ([]byte, error) { return json.Marshal([]any{r.piece, r.times}) }

func (row displayTree) full(text string) string {
	for word, repeat := range row.Repeat {
		text = strings.ReplaceAll(text, word, strings.Repeat(repeat.piece, repeat.times))
	}
	return text
}

func (row displayTree) short(text string) string {
	for word, repeat := range row.Repeat {
		text = strings.ReplaceAll(text, strings.Repeat(repeat.piece, repeat.times), word)
	}
	return text
}

var displayModes = map[string]pmdoc.DisplayMode{
	"latest": pmdoc.DisplayLatest, "version": pmdoc.DisplayVersion, "body": pmdoc.DisplayBody, "answer": pmdoc.DisplayAnswer,
}

func decodeStrict(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func sameDisplayTree(t *testing.T, got, want string) bool {
	t.Helper()
	if got == "" || want == "" {
		return got == want
	}
	trees := [2]*pmdoc.Node{}
	for index, raw := range []string{got, want} {
		tree, err := pmdoc.JSONTreeDecoder{}.FromJSON([]byte(raw))
		if err != nil {
			t.Fatalf("decode the tree %.200s: %v", raw, err)
		}
		trees[index] = tree
	}
	return trees[0].EqualWithBlockIDs(trees[1])
}

func TestTheGoCopyDrawsEachDisplayCase(t *testing.T) {
	t.Parallel()
	var rows []displayTree
	decodeStrict(t, displayTreesPath, &rows)
	drawn := func(t *testing.T, row displayTree) string {
		mode, known := displayModes[row.Mode]
		if !known {
			t.Fatalf("%s: there is no mode %q", row.Name, row.Mode)
		}
		return string(pmdoc.DisplayJSONWithout(row.full(row.Markdown), mode, nil))
	}
	if *update {
		for index := range rows {
			rows[index].holdGo(t, drawn(t, rows[index]))
		}
		writeRows(t, displayTreesPath, rows)
		return
	}
	for _, row := range rows {
		t.Run(row.Name+", "+row.Mode, func(t *testing.T) {
			t.Parallel()
			want := row.Tree
			if row.Go != nil {
				want = row.Go
			}
			if (row.Go == nil) != (row.Why == "") {
				t.Errorf("the row has the Go copy's own tree: %t, and its reason is %q", row.Go != nil, row.Why)
			}
			if got := drawn(t, row); !sameDisplayTree(t, got, row.full(string(want))) {
				t.Errorf("the Go copy draws\n\t%.2000s\nwant\n\t%.2000s", row.short(got), want)
			}
		})
	}
}

func (row *displayTree) holdGo(t *testing.T, got string) {
	t.Helper()
	switch {
	case sameDisplayTree(t, got, row.full(string(row.Tree))):
		row.Go, row.Why = nil, ""
	case row.Go == nil || !sameDisplayTree(t, got, row.full(string(row.Go))):
		row.Go, row.Why = json.RawMessage(row.short(got)), ""
	}
}

func writeRows[Row any](t *testing.T, path string, rows []Row) {
	t.Helper()
	var out bytes.Buffer
	lines := json.NewEncoder(&out)
	lines.SetEscapeHTML(false)
	out.WriteString("[\n")
	for index, row := range rows {
		if index > 0 {
			out.WriteString(",")
		}
		if err := lines.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	out.WriteString("]\n")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
