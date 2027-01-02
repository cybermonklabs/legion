package pmdoc

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type scratchRow struct {
	Name, Mode, Markdown string
	Repeat               map[string][]json.RawMessage
	Places               map[string]json.RawMessage
}

func (row scratchRow) full(t *testing.T) string {
	markdown := row.Markdown
	for mark, parts := range row.Repeat {
		var piece string
		var times int
		if json.Unmarshal(parts[0], &piece) != nil || json.Unmarshal(parts[1], &times) != nil {
			t.Fatal(row.Name)
		}
		markdown = strings.ReplaceAll(markdown, mark, strings.Repeat(piece, times))
	}
	return markdown
}

func TestScratchOutlines(t *testing.T) {
	data, err := os.ReadFile("../doctext/testdata/display/places.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []scratchRow
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	modes := map[string]DisplayMode{"latest": DisplayLatest, "version": DisplayVersion, "body": DisplayBody, "answer": DisplayAnswer}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		markdown := row.full(t)
		if len(markdown) > 100_000 {
			out = append(out, map[string]any{"name": row.Name})
			continue
		}
		reading := ReadTaskFormComments(markdown)
		comments := []any{}
		for _, place := range reading.Comments {
			comments = append(comments, map[string]any{"start": place.Start, "end": place.Stop, "form": place.Form, "closed": place.Closed})
		}
		ranges := func(all []textRange) []any {
			list := []any{}
			for _, each := range all {
				list = append(list, map[string]any{"start": each.start, "end": each.stop})
			}
			return list
		}
		code := []any{}
		for _, each := range text.CodeRanges(markdown) {
			code = append(code, map[string]any{"start": each.Start, "end": each.End, "block": each.Block})
		}
		images := []int{}
		for start := range drawnBodyReferenceImages(markdown) {
			images = append(images, start)
		}
		places := readDisplayPlaces(markdown, modes[row.Mode], "", "")
		markers := []int{}
		for _, kind := range []string{"bullet_list", "ordered_list"} {
			if other, ok := WithOtherListMarker(markdown, BlockOffset{Type: kind, From: 0, To: len(markdown)}); ok {
				for at := range len(markdown) {
					if markdown[at] != other[at] {
						markers = append(markers, at)
					}
				}
			}
		}
		out = append(out, map[string]any{"name": row.Name, "comments": comments, "code": code, "drawn": ranges(places.code), "blocks": ranges(places.blocks), "prose": ranges(bodyPartyRanges(markdown)), "images": images, "markers": markers})
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("SCRATCH_OUT"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}
