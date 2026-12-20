package pmdoc

import (
	"testing"
)

// TestSpellIsLinearInTheNodesOfOneBlock counts the statements Spell runs over blocks whose nodes
// it walks once for each node: a misread of a whole textblock that names every node of it, a
// misread in each of a block's paragraphs, a length check while a blank empty code block holds
// the document's context, and a run of nodes taken out side by side. The byte counters see none
// of these loops, since each walks nodes, spans or blocks and not bytes.
func TestSpellIsLinearInTheNodesOfOneBlock(t *testing.T) {
	runLinearRow(t)
}

// spellNodeShapes are the four blocks of TestSpellIsLinearInTheNodesOfOneBlock.
func spellNodeShapes() []countedShape {
	shapes := []countedShape{
		// Past level two a heading writes its hard break as a space, which no rung mends, so the
		// block reads back otherwise only outside its nodes (innocent).
		spellGrowthShape("a level-three heading of HTML values before a hard break", "value", 0, func(values int) *Node {
			var inline []*Node
			for range values {
				inline = append(inline, roundTripHTML("<a>"), roundTripText(" "))
			}
			inline = append(inline, roundTripHardBreak(), roundTripText("x"))
			return roundTripDoc(seededHeading(3, inline...))
		}),
		// In a typed block each code span's line feed makes a table after its paragraph's line of
		// one cell, so each paragraph misreads at its first choice and steps (culprits, innocent).
		spellGrowthShape("a typed block of paragraphs whose code spans misread", "paragraph", 0, func(paragraphs int) *Node {
			var blocks []*Node
			for range paragraphs {
				blocks = append(blocks, roundTripParagraph(roundTripText("x "), roundTripCode("b\n|-|\nc"), roundTripText(" y")))
			}
			typed := seededCallout(blocks...)
			// A fixed id keeps the rendering the same in the counted and the invoking build.
			typed.Attrs.BlockID = Some("typed")
			return roundTripDoc(typed)
		}),
		// Each title the bound takes is a length check with the blank block's other length read
		// (excess).
		spellGrowthShape("titles near the bound beside a blank empty code block", "title", 2, func(titles int) *Node {
			blank := bulletList(false, listItem(true, paragraph("item"), &Node{
				Type: "callout", Attrs: Attrs{BlockID: Some("blank-code"), Block: BlockValues{"kind": "note", "title": ""}},
				Children: []*Node{{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}},
			}))
			blocks := []*Node{blank, roundTripQuote(roundTripParagraph())}
			for range titles {
				blocks = append(blocks, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb")))
			}
			return roundTripDoc(blocks...)
		}),
		// Within the first choice less each value's bytes every HTML value is taken out, each
		// beside the last (removeEntry).
		spellGrowthShape("HTML values taken out side by side", "value", 3, func(values int) *Node {
			inline := []*Node{roundTripText("a ")}
			for range values {
				inline = append(inline, roundTripHTML("<i>"))
			}
			return roundTripDoc(roundTripParagraph(append(inline, roundTripText(" z"))...))
		}),
	}
	return withLinearReadings(shapes, spellNodeReadings)
}

// spellGrowthShape counts Spell of the tree build makes at each size, built outside the count:
// within no bound where squeeze is 0, and otherwise within the first choice's bytes less squeeze
// for each unit, which the spelling must fit.
func spellGrowthShape(shape, unit string, squeeze int, build func(int) *Node) countedShape {
	leaf := linearShape(shape, "Spell", unit)
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		tree := build(size)
		EnsureBlockIDs(tree)
		valid, err := ValidateDocument(tree, "counted")
		if err != nil {
			t.Fatal(err)
		}
		first := firstChoiceSize(t, tree)
		room := 0
		if squeeze > 0 {
			room = first - squeeze*size
		}
		return size, first, func() countedResult {
			spelling, err := Spell(valid, room)
			if err != nil {
				t.Fatalf("%s at %d %ss: %v", shape, size, unit, err)
			}
			if room > 0 && !spelling.Fits {
				t.Fatalf("%s at %d %ss: %d bytes do not fit %d", shape, size, unit, len(spelling.Markdown), room)
			}
			return countedResult{text: spelling.Markdown, rendered: true}
		}
	}
	return leaf
}

// Spell node readings (Go 1.27.3). Their statement targets are 0.5, not u/2: a loop over a
// block's nodes inside a loop over them runs about one statement for each pair of nodes, which is
// less than u/2 for a unit of several characters.
var spellNodeReadings = map[string]linearReading{
	"a level-three heading of HTML values before a hard break/Spell": {64, countedReading{past: 6352.270089285715, most: 6719.4375, scanMost: 21.78125, pastMost: 6611.4700892857145, bytesPastMost: 8171.082142857143, targetC: 0.5, bytesTargetC: 2}},
	"a typed block of paragraphs whose code spans misread/Spell":     {32, countedReading{past: 64305.81696428572, most: 64906.34375, scanMost: 165, pastMost: 64435.416964285716, bytesPastMost: 84473.14285714284, targetC: 0.5, bytesTargetC: 7.5}},
	"titles near the bound beside a blank empty code block/Spell":    {32, countedReading{past: 45806.34821428572, most: 45592.44140625, scanMost: 327.2734375, pastMost: 45935.948214285716, bytesPastMost: 58040.66428571428, targetC: 0.5, bytesTargetC: 18}},
	"HTML values taken out side by side/Spell":                       {64, countedReading{past: 18228.140625, most: 18562.828125, scanMost: 65.28515625, pastMost: 18487.340625, bytesPastMost: 31508.307142857142, targetC: 0.5, bytesTargetC: 1.5}},
}
