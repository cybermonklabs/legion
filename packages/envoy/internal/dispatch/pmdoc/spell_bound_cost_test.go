package pmdoc

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/alonetest"
)

func TestBoundTrialsReuseUnchangedBlocks(t *testing.T) {
	t.Parallel()
	for _, count := range []int{8, 32, 128} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			const faithfulLink = "[x](https://u.test \"a\n&#10;b\")"
			const removedTitleLink = "[x](https://u.test)"
			filler := strings.TrimSpace(strings.Repeat("filler text ", 30))
			blocks := []*Node{roundTripCodeBlock("a\nb", "x")}
			for range 200 {
				blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
			}
			var inline []*Node
			// Each faithful title costs four bytes past the base. A touched title must
			// therefore reach removal, which saves eleven bytes, before this block fits.
			removed := (2*count + 10) / 11
			var wanted strings.Builder
			wanted.WriteString("```a&#10;b\nx\n```\n\n")
			wanted.WriteString(strings.Repeat(filler+"\n\n", 200))
			for index := range count {
				if index > 0 {
					inline = append(inline, roundTripText(" "))
					wanted.WriteByte(' ')
				}
				inline = append(inline, roundTripLink("x", "a\n\nb"))
				if index < count-removed {
					wanted.WriteString(faithfulLink)
				} else {
					wanted.WriteString(removedTitleLink)
				}
			}
			wanted.WriteByte('\n')
			blocks = append(blocks, roundTripParagraph(inline...))
			tree, want := roundTripDoc(blocks...), wanted.String()
			room := len(want) + 11*removed - 2*count
			spelling, s, missed := spelledWith(t, tree, room)
			if !spelling.Fits || spelling.Markdown != want {
				t.Fatalf("Spell() fits %v and writes %d bytes, want the last %d titles removed in %d bytes within %d", spelling.Fits, len(spelling.Markdown), removed, len(want), room)
			}
			if len(missed) != 0 {
				t.Fatalf("Spell() misread blocks %v in their document", missed)
			}
			if got := lossKeys(spelling.Losses); !slices.Equal(got, slices.Repeat([]string{"title/removed/bound"}, removed)) {
				t.Fatalf("Spell() losses = %v, want only the last %d titles removed", got, removed)
			}
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			if s.contextAssemblies != 0 {
				t.Fatalf("Spell() assembled the document %d extra times without an empty-code dependency", s.contextAssemblies)
			}
			if s.writes != 1 || s.baseWrites != 1 || s.assemblies != 1 {
				t.Fatalf("Spell() made %d full spelled writes, %d base writes and %d cached assemblies for %d candidates, want 1, 1, 1", s.writes, s.baseWrites, s.assemblies, count)
			}
			public, err := (Form{}).Within(room).Spell(tree)
			if err != nil || !public.Fits || public.Markdown != want {
				t.Fatalf("Form.Within().Spell() fits %v and writes %d bytes: %v", public.Fits, len(public.Markdown), err)
			}
		})
	}
}

func TestBoundTrialsRestoreTheFaithfulStateWhenNothingFits(t *testing.T) {
	t.Parallel()
	var inline []*Node
	for range 32 {
		inline = append(inline, roundTripText(" see "), roundTripLink("x", "a\n\nb"))
	}
	tree := roundTripDoc(roundTripParagraph(roundTripHTML("~~~")), roundTripParagraph(roundTripText(strings.Repeat("filler ", 100))), roundTripParagraph(inline...))
	faithful, _, _ := spelledWith(t, tree, 0)
	spelling, s, missed := spelledWith(t, tree, 1)
	if spelling.Fits || spelling.Markdown != faithful.Markdown || !spelling.Tree.Equal(faithful.Tree) || !slices.Equal(spelling.Losses, faithful.Losses) {
		t.Fatalf("Spell() did not restore its faithful spelling after exhausting the fallbacks: fits %v, losses %v", spelling.Fits, spelling.Losses)
	}
	if !reflect.DeepEqual(spelling.Offsets, faithful.Offsets) || !reflect.DeepEqual(spelling.Layout, faithful.Layout) || len(missed) != 0 {
		t.Fatalf("Spell() did not restore its faithful offsets, layout and readings: missed %v", missed)
	}
	requireReadsBack(t, spelling.Markdown, spelling.Tree)
	if s.writes != 1 || s.baseWrites != 1 || s.assemblies != 0 {
		t.Fatalf("Spell() made %d full spelled writes, %d base writes and %d cached assemblies after a failed fit, want 1, 1, 0", s.writes, s.baseWrites, s.assemblies)
	}
}

func TestBoundTrialsKeepDocumentContext(t *testing.T) {
	t.Parallel()
	context, err := ParseRendering("- first\n\n- second\n\nx[^n]\n\n[^n]: note\n\n| h |\n| --- |\n| body |\n")
	if err != nil {
		t.Fatal(err)
	}
	cell := context.Children[len(context.Children)-1].Children[0].Children[0]
	attrs := attrsOf[TableCellAttrs](cell.Attrs.Core)
	attrs.Colspan = Some(float64(3))
	cell.Attrs.Core = attrs
	for _, withBlank := range []bool{false, true} {
		for _, count := range []int{8, 32} {
			t.Run(fmt.Sprintf("blank=%v/count=%d", withBlank, count), func(t *testing.T) {
				t.Parallel()
				blocks := slices.Clone(context.Children)
				if withBlank {
					blank := bulletList(false, listItem(true, paragraph("item"), &Node{
						Type: "callout", Attrs: Attrs{BlockID: Some("blank-code"), Block: BlockValues{"kind": "note", "title": ""}},
						Children: []*Node{{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}},
					}))
					blocks = append(blocks, blank, roundTripQuote(roundTripParagraph()))
				}
				for range 100 {
					blocks = append(blocks, roundTripParagraph(roundTripText(strings.Repeat("filler ", 40))))
				}
				wantBlocks := slices.Clone(blocks)
				for index := range count {
					title := "a\n\nb"
					if index >= count/2 {
						title = "a  b"
					}
					blocks = append(blocks, roundTripItem(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb"))))
					wantBlocks = append(wantBlocks, roundTripItem(roundTripParagraph(roundTripText("see "), roundTripLink("x", title))))
				}
				wantMarkdown, wantOffsets, wantLayout, err := RenderWithLayout(roundTripDoc(wantBlocks...))
				if err != nil {
					t.Fatal(err)
				}
				spelling, s, missed := spelledWith(t, roundTripDoc(blocks...), len(wantMarkdown))
				if !spelling.Fits || spelling.Markdown != wantMarkdown || len(missed) != 0 {
					t.Fatalf("Spell() fits %v, writes %d bytes and misreads %v, want %d context-preserving bytes", spelling.Fits, len(spelling.Markdown), missed, len(wantMarkdown))
				}
				parsed, err := ParseRendering(wantMarkdown)
				if err != nil {
					t.Fatal(err)
				}
				requireReadsBack(t, spelling.Markdown, parsed)
				if !reflect.DeepEqual(spelling.Offsets, wantOffsets) || !reflect.DeepEqual(spelling.Layout, wantLayout) {
					t.Fatal("Spell() changed the context's offsets or list-marker/span layout")
				}
				if s.writes > 2 || s.baseWrites > 2 || s.assemblies != 1 {
					t.Fatalf("Spell() made %d whole spelled writes, %d base writes and %d final assemblies", s.writes, s.baseWrites, s.assemblies)
				}
				if !withBlank && s.contextAssemblies != 0 {
					t.Fatalf("Spell() assembled an ordinary document %d extra times", s.contextAssemblies)
				}
				t.Logf("%d candidates, blank empty code %v: %d spelled writes, %d base writes, %d final assemblies, %d global empty-code trial assemblies",
					count, withBlank, s.writes, s.baseWrites, s.assemblies, s.contextAssemblies)
			})
		}
	}
}

func TestBoundTrialsKeepTheirByteWorkBudget(t *testing.T) {
	const child = "PMDOC_BOUND_BYTE_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 4)
		return
	}
	for _, withBlank := range []bool{false, true} {
		var perByte []float64
		for _, count := range []int{250, 1_000} {
			var blocks []*Node
			if withBlank {
				blocks = append(blocks, bulletList(false, listItem(true, paragraph("item"), &Node{
					Type: "callout", Attrs: Attrs{BlockID: Some("blank-code"), Block: BlockValues{"kind": "note", "title": ""}},
					Children: []*Node{{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}},
				})), roundTripQuote(roundTripParagraph()))
			}
			var inline []*Node
			for range count {
				inline = append(inline, roundTripText(" see "), roundTripLink("x", "a\n\nb"))
			}
			blocks = append(blocks, roundTripParagraph(inline...))
			// The filler scales with the candidates, so a row whose work grows linearly reads the
			// same work per byte at both counts; at 1,000 the document stands near the bound.
			filler := strings.TrimSpace(strings.Repeat("filler text ", 30))
			for range (MaxDocumentBytes - 64*1024) / (len(filler) + 2) * count / 1_000 {
				blocks = append(blocks, paragraph(filler))
			}
			tree := roundTripDoc(blocks...)
			first := firstChoiceSize(t, tree)
			// The excess scales with the candidates as well, so the bound takes the same share of
			// the titles at both counts, and work it does for each node it takes shows as growth.
			room := first - 2*count
			before, started := spellWorkSnapshot(), time.Now()
			spelling, s, missed := spelledWith(t, tree, room)
			took := time.Since(started)
			work := spellWorkSnapshot().minus(before)
			if !spelling.Fits || len(spelling.Markdown) > room || len(missed) != 0 {
				t.Fatalf("Spell() fits %v, writes %d bytes within %d and misreads %v", spelling.Fits, len(spelling.Markdown), room, missed)
			}
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			name := fmt.Sprintf("near the bound, blank empty code %v", withBlank)
			requireSpellByteBudget(t, fmt.Sprintf("%s, %d candidates", name, count), first, len(spelling.Markdown), work)
			perByte = append(perByte, workPerByte(first, len(spelling.Markdown), work))
			alonetest.Measured(t, "%s, %d candidates: first=%d final=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, %v; %d global context assemblies",
				name, count, first, len(spelling.Markdown), work.rendered, work.parsed, work.scanned, work.copied, work.total(), took, s.contextAssemblies)
		}
		requireWorkGrowsLinearly(t, fmt.Sprintf("near the bound, blank empty code %v", withBlank), perByte[0], perByte[1])
	}
}
