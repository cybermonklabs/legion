package doctext_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type displayCase struct {
	Name     string             `json:"name"`
	Mode     string             `json:"mode"`
	Markdown string             `json:"markdown"`
	Repeat   map[string]repeats `json:"repeat"`
	Tree     json.RawMessage    `json:"tree"`
	Go       json.RawMessage    `json:"go"`
	Why      string             `json:"why"`
}

type repeats struct {
	piece string
	times int
}

func (r *repeats) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &[]any{&r.piece, &r.times})
}

func (row displayCase) full(text string) string {
	for word, repeat := range row.Repeat {
		text = strings.ReplaceAll(text, word, strings.Repeat(repeat.piece, repeat.times))
	}
	return text
}

var displayModes = map[string]pmdoc.DisplayMode{
	"latest": pmdoc.DisplayLatest, "version": pmdoc.DisplayVersion, "body": pmdoc.DisplayBody, "answer": pmdoc.DisplayAnswer,
}

func TestTheGoCopyShowsEachCase(t *testing.T) {
	t.Parallel()
	file, err := os.Open("testdata/display/trees.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows []displayCase
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name+", "+row.Mode, func(t *testing.T) {
			t.Parallel()
			mode, known := displayModes[row.Mode]
			if !known {
				t.Fatalf("there is no mode %q", row.Mode)
			}
			if (row.Go == nil) != (row.Why == "") {
				t.Errorf("the row has the Go copy's own tree: %t, and its reason is %q", row.Go != nil, row.Why)
			}
			want := row.Tree
			if row.Go != nil {
				want = row.Go
			}
			trees, err := doctext.GoDisplay().Trees(t.Context(), []doctext.DisplayText{{Markdown: row.full(row.Markdown), Mode: mode}})
			if err != nil {
				t.Fatal(err)
			}
			if !sameDisplayTree(t, trees[0], []byte(row.full(string(want)))) {
				t.Errorf("the Go copy shows\n\t%.2000s\nwant\n\t%.2000s", trees[0], want)
			}
		})
	}
}

func sameDisplayTree(t *testing.T, got, want json.RawMessage) bool {
	t.Helper()
	if len(got) == 0 || len(want) == 0 {
		return len(got) == len(want)
	}
	trees := [2]*pmdoc.Node{}
	for index, raw := range []json.RawMessage{got, want} {
		tree, err := pmdoc.JSONTreeDecoder{}.FromJSON(raw)
		if err != nil {
			t.Fatalf("decode the tree %.200s: %v", raw, err)
		}
		trees[index] = tree
	}
	return trees[0].EqualWithBlockIDs(trees[1])
}
