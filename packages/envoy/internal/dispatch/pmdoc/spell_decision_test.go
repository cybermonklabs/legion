package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRestoringCodeSplitsTheHeadersOfLaterCode(t *testing.T) {
	t.Parallel()
	for _, count := range []int{3, 192} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			children := []*Node{seededText("a "), seededCodeSpan("p|``q")}
			for range count {
				children = append(children, seededText(" "), seededCodeSpan("x\n|-|\ny"))
			}
			children = append(children, seededText(" end"))
			b := newBlockSpeller(seededParagraph(children...), true)
			for _, n := range b.nodes {
				if n.kind == ladderCode && n.codeKey(false) == "x\n|-|\ny" {
					n.at = slices.Index(n.ladder, rungRemoval)
					if n.at < 0 {
						t.Fatal("the code has no removal spelling")
					}
				}
			}
			r, at := renderedRestoreBlock(t, b)
			if err := b.restore(r, at); err != nil {
				t.Fatal(err)
			}
			requireReadsBack(t, r.b.String(), &Node{Type: "doc", Children: []*Node{b.tree}})
			original, codes := 0, 0
			Walk(b.tree, func(node *Node) bool {
				if isCodeText(node) {
					codes++
					if node.Text == "x\n|-|\ny" {
						original++
					}
				}
				return true
			})
			if original == 0 || codes != count+1 {
				t.Fatalf("kept %d original multiline spans and %d code spans, want an original and all %d code spans", original, codes, count+1)
			}
			if count == 3 {
				requireRestoreFixedPoint(t, b)
			}
		})
	}
}

func TestSteppedTitlesKeepReferencesWithoutChangingTheirContent(t *testing.T) {
	t.Parallel()
	const count = 96
	children := []*Node{seededText(strings.Repeat("a", 1030) + " " + strings.Repeat("y|", 8192) + "y ")}
	for index := range count {
		children = append(children, seededLink(fmt.Sprintf("link%d", index), "c\n|-|-|\nd"), seededText(" "))
	}
	children = append(children, seededText("end"))
	b := newBlockSpeller(seededParagraph(children...), true)
	for _, n := range b.nodes {
		if n.kind == ladderLinkTitle {
			n.at = slices.Index(n.ladder, rungReferences)
		}
	}
	r, at := renderedRestoreBlock(t, b)
	before := r.b.String()
	if err := b.restore(r, at); err != nil {
		t.Fatal(err)
	}
	if r.b.String() != before {
		t.Fatal("an ordinary restore changed a faithful title's reference spelling")
	}
	requireReadsBack(t, before, &Node{Type: "doc", Children: []*Node{seededParagraph(children...)}})
}

func TestRawTitleRestorationReadsHeaderEdgesAndCodeChildren(t *testing.T) {
	t.Parallel()
	for _, outer := range []bool{false, true} {
		for _, slashes := range []string{"", "\\", "\\\\"} {
			for width := 2; width <= 5; width++ {
				for _, offset := range []int{-1, 0, 1, 2} {
					name := fmt.Sprintf("outer=%v/slashes=%d/width=%d/offset=%d", outer, len(slashes), width, offset)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						prefix := strings.Repeat("a", 1030) + " "
						if outer {
							prefix = "|" + prefix
						}
						for range width + offset - 1 {
							prefix += "y" + slashes + "|"
						}
						prefix += "y "
						row := strings.Repeat("|-", width)
						if !outer {
							row = strings.TrimPrefix(row, "|")
						}
						requireRawTitleRestore(t, []*Node{seededText(prefix), seededLink("x", "c\n"+row+"\nd"), seededText(" end")})
					})
				}
			}
		}
	}
	t.Run("an earlier long code span", func(t *testing.T) {
		t.Parallel()
		requireRawTitleRestore(t, []*Node{seededCodeSpan(strings.Repeat("a", 3000) + "``"), seededText(" "), seededLink("x", "c\n|-|-|\nd"), seededText(" end")})
	})
	t.Run("a multiline code child in a titled link", func(t *testing.T) {
		t.Parallel()
		code := seededCodeSpan("x\nz")
		code.Marks = append(code.Marks, seededLink("", "a\n# b").Marks...)
		requireRawTitleRestore(t, []*Node{seededText("a | b "), code, seededText(" end")})
	})
}

func TestCheckedRestoreKeepsAFirstChoiceThatAlreadyReadsBack(t *testing.T) {
	t.Parallel()
	b := newBlockSpeller(seededParagraph(seededText("see "), seededLink("x", "a\nb")), true)
	r, at := renderedRestoreBlock(t, b)
	before := r.b.String()
	if err := b.restore(r, at); err != nil {
		t.Fatal(err)
	}
	if r.b.String() != before {
		t.Fatal("a title that did not step changed its first-choice bytes")
	}
	requireReadsBack(t, before, &Node{Type: "doc", Children: []*Node{b.tree}})
}

func requireRawTitleRestore(t *testing.T, children []*Node) {
	t.Helper()
	b := newBlockSpeller(seededParagraph(children...), true)
	for _, n := range b.nodes {
		if n.kind == ladderLinkTitle {
			n.at = slices.Index(n.ladder, rungReferences)
			if n.at < 0 {
				t.Fatal("the title has no reference spelling")
			}
		}
	}
	r, at := renderedRestoreBlock(t, b)
	if err := b.restoreRawTitles(r, at); err != nil {
		t.Fatal(err)
	}
	requireReadsBack(t, r.b.String(), &Node{Type: "doc", Children: []*Node{b.tree}})
	if !asWritten(b.tree).Equal(asWritten(b.written)) {
		t.Fatal("trying raw titles changed the title attributes or label content")
	}
}

func TestRawTitleRestoreLeavesBoundTitlesAtTheirReferences(t *testing.T) {
	t.Parallel()
	b := newBlockSpeller(seededParagraph(seededText("see "), seededLink("x", "a\nb")), true)
	for _, n := range b.nodes {
		if n.kind == ladderLinkTitle {
			n.at = slices.Index(n.ladder, rungReferences)
			n.bound = true
		}
	}
	r, at := renderedRestoreBlock(t, b)
	before := r.b.String()
	if err := b.restoreRawTitles(r, at); err != nil {
		t.Fatal(err)
	}
	if r.b.String() != before {
		t.Fatal("raw title restoration changed a spelling owned by the byte bound")
	}
	requireReadsBack(t, before, &Node{Type: "doc", Children: []*Node{b.tree}})
}

func renderedRestoreBlock(t *testing.T, b *blockSpeller) (*renderer, blockPlace) {
	t.Helper()
	b.build()
	r := &renderer{spanBudget: maxSpanCells, mode: renderSpelled}
	at := blockPlace{first: true, last: true, notes: documentFootnotes(b.written), start: r.mark()}
	b.writeAt(r, at.index)
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r, at
}

func requireRestoreFixedPoint(t *testing.T, b *blockSpeller) {
	t.Helper()
	for _, n := range b.nodes {
		stored := n.at
		for next := range stored {
			n.at = next
			r, at := renderedRestoreBlock(t, b)
			verdict, err := b.readAt(r, at)
			if err != nil {
				t.Fatal(err)
			}
			if verdict.readsBack {
				t.Fatalf("a code span kept at rung %d reads back at rung %d", stored, next)
			}
		}
		n.at = stored
	}
	b.build()
}
