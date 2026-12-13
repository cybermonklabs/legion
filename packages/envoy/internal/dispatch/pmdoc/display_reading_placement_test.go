package pmdoc

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDisplayReadingPlacement(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/display-reading-placement.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rows []struct {
			Name     string          `json:"name"`
			Markdown string          `json:"markdown"`
			Latest   json.RawMessage `json:"latest"`
			Version  json.RawMessage `json:"version"`
			Body     json.RawMessage `json:"body"`
			Blocks   map[string][][2]int `json:"blocks"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Rows) != 35 {
		t.Fatalf("placement fixture holds %d rows, want 35", len(fixture.Rows))
	}
	for _, row := range fixture.Rows {
		t.Run(row.Name, func(t *testing.T) {
			for _, mode := range []struct {
				name string
				mode DisplayMode
				want json.RawMessage
			}{
				{"latest", DisplayLatest, row.Latest},
				{"version", DisplayVersion, row.Version},
				{"body", DisplayBody, row.Body},
			} {
				t.Run(mode.name, func(t *testing.T) {
					for _, read := range []struct {
						name string
						tree json.RawMessage
					}{
						{"ReadForDisplay", displayReading(t, row.Markdown, mode.mode)},
						{"DisplayJSON", DisplayJSON(row.Markdown, mode.mode)},
						{"DisplayTreeToStore", DisplayTreeToStore(row.Markdown, mode.mode)},
					} {
						if !sameDisplayJSON(t, read.tree, mode.want) {
							t.Errorf("%s(%q) = %s, want main's %s", read.name, row.Markdown, read.tree, mode.want)
						}
					}
					places := readDisplayPlaces(row.Markdown, mode.mode, "", "").blocks
					want := row.Blocks[mode.name]
					if len(places) != len(want) {
						t.Fatalf("display source blocks = %v, want main's %v", places, want)
					}
					for index, block := range places {
						if block != (textRange{want[index][0], want[index][1]}) {
							t.Errorf("display source block %d = %v, want main's %v", index, block, want[index])
						}
					}
				})
			}
		})
	}
	if _, err := Parse(":::reading{#r1}\nThe agent reads it as Friday.\n:::\n"); err == nil {
		t.Error("strict Parse accepted a misplaced reading")
	}
	if _, err := FromJSON([]byte(`{"type":"doc","content":[{"type":"no_such_node"}]}`)); err == nil {
		t.Error("unknown-node control was accepted")
	}
}
