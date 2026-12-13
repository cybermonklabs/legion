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
			Name        string                     `json:"name"`
			Markdown    string                     `json:"markdown"`
			Latest      json.RawMessage            `json:"latest"`
			Version     json.RawMessage            `json:"version"`
			Body        json.RawMessage            `json:"body"`
			DisplayJSON map[string]json.RawMessage `json:"displayJSON"`
			Blocks      map[string][][2]int        `json:"blocks"`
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
					tree, err := ReadForDisplay(row.Markdown, mode.mode).JSON()
					if err != nil {
						t.Fatal(err)
					}
					for _, read := range []struct {
						name string
						tree json.RawMessage
						want json.RawMessage
					}{
						{"ReadForDisplay", tree, mode.want},
						{"DisplayJSON", DisplayJSON(row.Markdown, mode.mode), row.DisplayJSON[mode.name]},
						{"DisplayTreeToStore", DisplayTreeToStore(row.Markdown, mode.mode), row.DisplayJSON[mode.name]},
					} {
						if !sameDisplayJSON(t, read.tree, read.want) {
							t.Errorf("%s(%q) = %s, want main's %s", read.name, row.Markdown, read.tree, read.want)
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
