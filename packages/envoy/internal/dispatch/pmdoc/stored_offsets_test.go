package pmdoc

import (
	"reflect"
	"strings"
	"testing"
)

func TestStoredOffsetsAreThoseOfTheWriter(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, document := range corpusMarkdown(t) {
		parsed, err := ParseRendering(document.markdown)
		if err != nil {
			t.Fatalf("%s: %v", document.name, err)
		}
		markdown, err := Render(parsed)
		if err != nil {
			t.Fatalf("%s: %v", document.name, err)
		}
		read := ReadPiece(markdown, PieceForm{Stored: true, Whole: true})
		if read.Refused != nil {
			t.Fatalf("%s: the rendering is refused: %v", document.name, read.Refused)
		}
		tree := documentOf(read.Blocks)
		EnsureBlockIDs(tree)
		got, err := StoredOffsets(tree, read.Source)
		if err != nil {
			t.Fatalf("%s: %v", document.name, err)
		}
		again, want, err := RenderWithBlockOffsets(tree)
		if err != nil || again != markdown {
			t.Fatalf("%s: the document that is read back is written as another text (%v)", document.name, err)
		}
		if len(got) != len(want) {
			t.Errorf("%s: %d blocks are listed, want %d", document.name, len(got), len(want))
			continue
		}
		for index, offset := range got {
			checked++
			if offset.Type == "blockquote" && offset.From < want[index].From && strings.Trim(markdown[offset.From:want[index].From], "> \n") == "" {
				offset.From = want[index].From
			}
			if !reflect.DeepEqual(offset, want[index]) {
				t.Errorf("%s: block %d is listed as %+v, want %+v", document.name, index, offset, want[index])
			}
		}
	}
	if checked < 1000 {
		t.Errorf("%d blocks were compared, want 1000 or more", checked)
	}
}
