package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestDisplayKeepsBHTMLTrees(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/display-html-provenance.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Display []struct {
			Name     string          `json:"name"`
			Markdown []string        `json:"markdown"`
			Latest   json.RawMessage `json:"latest"`
			Version  json.RawMessage `json:"version"`
			HeadBody json.RawMessage `json:"bodyAtHead"`
		} `json:"display"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures.Display) != 32 {
		t.Fatalf("display fixture holds %d cases, want 24 HTML values and eight span cases", len(fixtures.Display))
	}
	for _, fixture := range fixtures.Display {
		t.Run(fixture.Name, func(t *testing.T) {
			for spelling, markdown := range fixture.Markdown {
				t.Run(fmt.Sprint(spelling), func(t *testing.T) {
					for _, mode := range []struct {
						name  string
						value DisplayMode
						want  json.RawMessage
					}{
						{"latest", DisplayLatest, fixture.Latest},
						{"version", DisplayVersion, fixture.Version},
						{"body", DisplayBody, fixture.HeadBody},
					} {
						t.Run(mode.name, func(t *testing.T) {
							for _, read := range []struct {
								name string
								got  json.RawMessage
							}{
								{"ReadForDisplay", displayReading(t, markdown, mode.value)},
								{"DisplayJSON", DisplayJSON(markdown, mode.value)},
								{"DisplayTreeToStore", DisplayTreeToStore(markdown, mode.value)},
							} {
								if !sameDisplayJSON(t, read.got, mode.want) {
									t.Errorf("%s(%q) = %s, want %s", read.name, markdown, read.got, mode.want)
								}
							}
						})
					}
				})
			}
		})
	}
}
