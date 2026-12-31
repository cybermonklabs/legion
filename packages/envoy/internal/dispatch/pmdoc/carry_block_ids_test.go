package pmdoc

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAnUploadKeepsTheIDsOfTheBlocksItLeavesUnchanged(t *testing.T) {
	t.Parallel()
	spec, _, _ := crafted.LoadSpec(rand.New(rand.NewPCG(715, 1)), "LOAD-1", 25_000)

	const ask = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich transport should we expose?\n\n- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n"

	oneToken := func(t *testing.T, old, replacement string, wantTypes []string) {
		t.Helper()
		parsed, err := Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		if count := strings.Count(markdown, old); count != 1 {
			t.Fatalf("the rendered spec holds %q %d times, want once", old, count)
		}
		after, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, old, replacement, 1))
		t.Logf("upload of %d markdown bytes changing %q to %q: diff update %d bytes", len(markdown), old, replacement, diff)
		requireOnlyTheChangedLeafChangesID(t, live, after, wantTypes)
	}
	t.Run("a token in a top-level paragraph", func(t *testing.T) {
		oneToken(t, "Revision token r0", "Revision token r1", []string{"paragraph"})
	})
	t.Run("a token in a table cell", func(t *testing.T) {
		oneToken(t, "Requirement LOAD-1-R5 holds", "Requirement LOAD-1-R5 fails", []string{"table", "table_row", "table_cell", "paragraph"})
	})

	t.Run("an ask replaced by one naming no id", func(t *testing.T) {
		for _, test := range []struct {
			name  string
			edit  func(string) string
			keeps bool
		}{
			{name: "with the same content", edit: func(markdown string) string { return markdown }, keeps: true},
			{name: "with another question", edit: func(markdown string) string {
				return strings.Replace(markdown, "Which transport should we expose?", "Which transport should we drop?", 1)
			}},
		} {
			t.Run(test.name, func(t *testing.T) {
				parsed, err := Parse("Opening paragraph.\n\n" + ask + "\nClosing paragraph.\n")
				if err != nil {
					t.Fatal(err)
				}
				doc, frag, live := writeLiveDocument(t, parsed)
				markdown, err := Render(live)
				if err != nil {
					t.Fatal(err)
				}
				unnamed := strings.Replace(markdown, "{#ask-1 ", "{", 1)
				if unnamed == markdown {
					t.Fatalf("the rendered document names no ask-1:\n%s", markdown)
				}
				after, diff := uploadOver(t, doc, frag, live, test.edit(unnamed))
				t.Logf("diff update %d bytes", diff)
				oldAsk, newAsk := live.Children[1], after.Children[1]
				if newAsk.Type != "ask" {
					t.Fatalf("block 1 after the upload is a %s, want the ask", newAsk.Type)
				}
				oldID, _ := storedBlockID(oldAsk)
				newID, _ := storedBlockID(newAsk)
				oldInner := blockIDsOf(&Node{Type: "doc", Children: oldAsk.Children})
				newInner := blockIDsOf(&Node{Type: "doc", Children: newAsk.Children})
				if test.keeps {
					if newID != oldID {
						t.Errorf("the unchanged ask naming no id has id %q, want the live ask's %q", newID, oldID)
					}
					if !slices.Equal(newInner, oldInner) {
						t.Errorf("the blocks inside the unchanged ask have ids %q, want live's %q", newInner, oldInner)
					}
					return
				}
				if newID == "ask-1" || slices.Contains(blockIDsOf(live), newID) {
					t.Fatalf("the ask naming no id has id %q, a live block's; want a fresh one", newID)
				}
				if slices.Contains(blockIDsOf(live), newInner[0]) {
					t.Errorf("the changed question took live id %q, want a fresh one", newInner[0])
				}
				if !slices.Equal(newInner[1:], oldInner[1:]) {
					t.Errorf("the unchanged options inside the new ask have ids %q, want live's %q", newInner[1:], oldInner[1:])
				}
			})
		}
	})

	t.Run("two asks of one question, both naming no id", func(t *testing.T) {
		parsed, err := Parse("Opening paragraph.\n\n" + ask + "\n" + strings.Replace(ask, "{#ask-1 ", "{#ask-2 ", 1) + "\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		unnamed := strings.NewReplacer("{#ask-1 ", "{", "{#ask-2 ", "{").Replace(markdown)
		if strings.Contains(unnamed, "#ask-") {
			t.Fatalf("the upload still names an ask id:\n%s", unnamed)
		}
		after, diff := uploadOver(t, doc, frag, live, unnamed)
		t.Logf("diff update %d bytes", diff)
		for _, index := range []int{1, 2} {
			got, _ := storedBlockID(after.Children[index])
			want, _ := storedBlockID(live.Children[index])
			if after.Children[index].Type != "ask" || got != want {
				t.Errorf("block %d after the upload is a %s with id %q, want the ask holding live's %q; the document's ids are now %q, live's were %q", index, after.Children[index].Type, got, want, blockIDsOf(after), blockIDsOf(live))
			}
		}
	})

	t.Run("an unchanged ask the upload moves", func(t *testing.T) {
		parsed, err := Parse("Opening paragraph.\n\n" + ask + "\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(markdown, ":::ask{")
		if start < 0 {
			t.Fatalf("the rendered document holds no ask block:\n%s", markdown)
		}
		end := strings.Index(markdown[start:], "\n:::\n")
		if end < 0 {
			t.Fatalf("the ask block of the rendered document does not close:\n%s", markdown)
		}
		block := markdown[start : start+end+len("\n:::\n")]
		moved := strings.Replace(markdown, block, "", 1) + "\n" + strings.Replace(block, "{#ask-1 ", "{", 1)
		after, diff := uploadOver(t, doc, frag, live, moved)
		t.Logf("diff update %d bytes", diff)
		last := after.Children[len(after.Children)-1]
		if last.Type != "ask" {
			t.Fatalf("the last block after the upload is a %s, want the ask the upload moved there", last.Type)
		}
		want, _ := storedBlockID(live.Children[1])
		if id, _ := storedBlockID(last); id != want {
			t.Fatalf("the moved ask has id %q, want the live ask's %q: no other block of either text holds its content", id, want)
		}
	})

	t.Run("an uploaded ask naming an id of its own", func(t *testing.T) {
		for _, test := range []struct{ name, named string }{
			{name: "the id the live ask carries", named: "ask-1"},
			{name: "an id the live ask does not carry", named: "ask-9"},
		} {
			t.Run(test.name, func(t *testing.T) {
				parsed, err := Parse("Opening paragraph.\n\n" + ask + "\nClosing paragraph.\n")
				if err != nil {
					t.Fatal(err)
				}
				doc, frag, live := writeLiveDocument(t, parsed)
				markdown, err := Render(live)
				if err != nil {
					t.Fatal(err)
				}
				renamed := strings.Replace(markdown, "{#ask-1 ", "{#"+test.named+" ", 1)
				if !strings.Contains(renamed, "{#"+test.named+" ") {
					t.Fatalf("the upload names no ask %s:\n%s", test.named, renamed)
				}
				after, diff := uploadOver(t, doc, frag, live, renamed)
				t.Logf("diff update %d bytes", diff)
				newAsk := after.Children[1]
				id, _ := storedBlockID(newAsk)
				if newAsk.Type != "ask" || id != test.named {
					t.Fatalf("block 1 after the upload is a %s with id %q, want the ask holding the id its markdown names, %q", newAsk.Type, id, test.named)
				}
				oldInner := blockIDsOf(&Node{Type: "doc", Children: live.Children[1].Children})
				newInner := blockIDsOf(&Node{Type: "doc", Children: newAsk.Children})
				if !slices.Equal(newInner, oldInner) {
					t.Errorf("the blocks inside the ask naming %q have ids %q, want live's %q", test.named, newInner, oldInner)
				}
			})
		}
	})

	t.Run("an answered ask re-uploaded with no id and no server state", func(t *testing.T) {
		const answered = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;REST&#x22;]\" answer=\"Ship REST first.\"}\nWhich transport should we expose?\n\n- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n"
		parsed, err := Parse("Opening paragraph.\n\n" + answered + "\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		if got := fmt.Sprint(live.Children[1].Attrs.Block["answer"]); got != "Ship REST first." {
			t.Fatalf("the live ask holds answer %q, want the one it was written with", got)
		}
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(markdown, ":::ask{")
		if start < 0 {
			t.Fatalf("the rendered document holds no ask block:\n%s", markdown)
		}
		opening, _, _ := strings.Cut(markdown[start:], "\n")
		if !strings.Contains(opening, `state="answered"`) {
			t.Fatalf("the rendered ask opens with %q, want the answered one", opening)
		}
		composed := strings.Replace(markdown, opening, `:::ask{urgency="med" multiple="false"}`, 1)
		after, diff := uploadOver(t, doc, frag, live, composed)
		t.Logf("diff update %d bytes", diff)
		newAsk := after.Children[1]
		got, _ := storedBlockID(newAsk)
		want, _ := storedBlockID(live.Children[1])
		if newAsk.Type != "ask" || got != want {
			t.Fatalf("the answered ask after the upload is a %s with id %q, want the ask holding live's %q; the document's ids are now %q", newAsk.Type, got, want, blockIDsOf(after))
		}
	})

	t.Run("a callout re-uploaded with no id", func(t *testing.T) {
		parsed, err := Parse("Opening paragraph.\n\n:::callout{#note kind=\"warning\" title=\"Heads up\"}\nA note.\n:::\n\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		unnamed := strings.Replace(markdown, "{#note ", "{", 1)
		if unnamed == markdown {
			t.Fatalf("the rendered document names no callout note:\n%s", markdown)
		}
		after, diff := uploadOver(t, doc, frag, live, unnamed)
		t.Logf("diff update %d bytes", diff)
		newCallout := after.Children[1]
		got, _ := storedBlockID(newCallout)
		if want, _ := storedBlockID(live.Children[1]); newCallout.Type != "callout" || got != want {
			t.Fatalf("block 1 after the upload is a %s with id %q, want the callout holding live's %q; the document's ids are now %q", newCallout.Type, got, want, blockIDsOf(after))
		}
	})

	t.Run("markdown naming a held typed block's id on another block is refused", func(t *testing.T) {
		parsed, err := Parse(":::callout{#note}\nA note.\n:::\n\nFirst paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		_, _, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ParseForWrite(markdown+"\n:::callout{#note}\nAnother note.\n:::\n", live)
		if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `block id "note" would name two blocks`) {
			t.Fatalf("ParseForWrite = %v, want ErrSchema naming note twice", err)
		}
	})

	t.Run("a typed block naming an untyped live block's id keeps it", func(t *testing.T) {
		parsed, err := Parse("First paragraph.\n\nSecond paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		held, _ := storedBlockID(live.Children[0])
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		after, diff := uploadOver(t, doc, frag, live, fmt.Sprintf(":::callout{#%s}\nA note.\n:::\n\n", held)+markdown)
		t.Logf("diff update %d bytes", diff)
		if id, _ := storedBlockID(after.Children[0]); after.Children[0].Type != "callout" || id != held {
			t.Fatalf("block 0 after the upload is a %s with id %q, want the callout naming %q", after.Children[0].Type, id, held)
		}
		if id, _ := storedBlockID(after.Children[1]); id == held {
			t.Fatalf("the unchanged paragraph kept id %q, which the callout names", held)
		}
		if err := RepeatedBlockID(nil, after, after); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("two swapped paragraphs", func(t *testing.T) {
		parsed, err := Parse("Opening paragraph.\n\nAlpha paragraph.\n\nBeta paragraph.\n\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		swapped := strings.Replace(markdown, "Alpha paragraph.\n\nBeta paragraph.", "Beta paragraph.\n\nAlpha paragraph.", 1)
		if swapped == markdown {
			t.Fatalf("the rendered document does not hold the two paragraphs in order:\n%s", markdown)
		}
		after, diff := uploadOver(t, doc, frag, live, swapped)
		t.Logf("diff update %d bytes", diff)
		for index, from := range map[int]int{0: 0, 1: 2, 2: 1, 3: 3} {
			got, _ := storedBlockID(after.Children[index])
			if want, _ := storedBlockID(live.Children[from]); got != want {
				t.Errorf("paragraph %d (%q) has id %q, want live's %q", index, TextContent(after.Children[index]), got, want)
			}
		}
	})

	t.Run("a moved block whose content another block holds", func(t *testing.T) {
		parsed, err := Parse("Opening paragraph.\n\nSame paragraph.\n\nMiddle paragraph.\n\nSame paragraph.\n\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		moved := "Opening paragraph.\n\nMiddle paragraph.\n\nSame paragraph.\n\nClosing paragraph.\n\nSame paragraph.\n"
		after, diff := uploadOver(t, doc, frag, live, moved)
		t.Logf("diff update %d bytes", diff)
		for index, from := range map[int]int{0: 0, 1: 2, 3: 4} {
			got, _ := storedBlockID(after.Children[index])
			if want, _ := storedBlockID(live.Children[from]); got != want {
				t.Errorf("unchanged paragraph %d (%q) has id %q, want live's %q", index, TextContent(after.Children[index]), got, want)
			}
		}
		first, _ := storedBlockID(live.Children[1])
		second, _ := storedBlockID(live.Children[3])
		for _, index := range []int{2, 4} {
			if id, _ := storedBlockID(after.Children[index]); slices.Contains(blockIDsOf(live), id) && id != first && id != second {
				t.Errorf("the copy of the shared paragraph at %d has live id %q of another block", index, id)
			}
		}
		if err := RepeatedBlockID(nil, after, after); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a repeat live carries", func(t *testing.T) {
		parsed, err := Parse("First paragraph.\n\nSecond paragraph.\n\nThird paragraph.\n\nFourth paragraph r0.\n")
		if err != nil {
			t.Fatal(err)
		}
		repeated, _ := storedBlockID(parsed.Children[0])
		parsed.Children[1].Attrs.BlockID = Some(repeated)
		doc, frag, live := writeLiveDocument(t, parsed)
		if id, _ := storedBlockID(live.Children[1]); id != repeated {
			t.Fatalf("live's second paragraph has id %q, want the repeat %q", id, repeated)
		}
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		after, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, "Fourth paragraph r0.", "Fourth paragraph r1.", 1))
		t.Logf("diff update %d bytes", diff)
		if id, _ := storedBlockID(after.Children[0]); id != repeated {
			t.Errorf("the repeat's first holder has id %q, want %q", id, repeated)
		}
		if id, _ := storedBlockID(after.Children[1]); slices.Contains(blockIDsOf(live), id) {
			t.Errorf("the repeat's second holder has live id %q, want a fresh one", id)
		}
		third, _ := storedBlockID(after.Children[2])
		if want, _ := storedBlockID(live.Children[2]); third != want {
			t.Errorf("the unchanged third paragraph has id %q, want live's %q", third, want)
		}
		if err := RepeatedBlockID(nil, after, after); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a paragraph retyped as a heading", func(t *testing.T) {
		parsed, err := Parse("Opening paragraph.\n\nRetyped text\n\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		retyped := strings.Replace(markdown, "Retyped text", "## Retyped text", 1)
		after, diff := uploadOver(t, doc, frag, live, retyped)
		t.Logf("diff update %d bytes", diff)
		if after.Children[1].Type != "heading" || TextContent(after.Children[1]) != "Retyped text" {
			t.Fatalf("block 1 after the upload is a %s holding %q, want the heading", after.Children[1].Type, TextContent(after.Children[1]))
		}
		if id, _ := storedBlockID(after.Children[1]); slices.Contains(blockIDsOf(live), id) {
			t.Fatalf("the retyped heading has live id %q, want a fresh one", id)
		}
	})

	t.Run("typed blocks reordered, one edited, their children repeating lines", func(t *testing.T) {
		task := func(id, last string) string {
			return ":::plan_task{#" + id + "}\nStatus: open.\n\n" + last + "\n:::\n"
		}
		doc, frag, live, _ := liveMarkdown(t, "Intro.\n\nMover paragraph.\n\n"+task("t1", "Do X.")+"\n"+task("t2", "Do Y."))
		if len(live.Children) != 4 || live.Children[2].Type != "plan_task" || live.Children[3].Type != "plan_task" {
			t.Fatalf("the live document holds %d blocks, want the intro, the mover and two plan tasks", len(live.Children))
		}
		after, diff := uploadOver(t, doc, frag, live, "Intro.\n\n"+task("t1", "Do X now.")+"\nMover paragraph.\n\n"+task("t2", "Do Y."))
		t.Logf("diff update %d bytes", diff)
		liveT1, liveT2 := live.Children[2], live.Children[3]
		t1, mover, t2 := after.Children[1], after.Children[2], after.Children[3]
		for _, pair := range []struct {
			what      string
			got, want *Node
		}{
			{"the intro", after.Children[0], live.Children[0]},
			{"the mover", mover, live.Children[1]},
			{"t1", t1, liveT1},
			{"t1's unchanged first line", t1.Children[0], liveT1.Children[0]},
			{"t2", t2, liveT2},
			{"t2's first line", t2.Children[0], liveT2.Children[0]},
			{"t2's last line", t2.Children[1], liveT2.Children[1]},
		} {
			if got, want := blockIDOfNode(t, pair.got), blockIDOfNode(t, pair.want); got != want {
				t.Errorf("%s (%q) has id %q, want live's %q", pair.what, TextContent(pair.got), got, want)
			}
		}
		if id := blockIDOfNode(t, t1.Children[1]); slices.Contains(blockIDsOf(live), id) {
			t.Errorf("t1's changed line has live id %q, want a fresh one", id)
		}
	})
}

func TestAnUploadKeepsAnUntypedContainersIDWhenItsContentsChange(t *testing.T) {
	t.Parallel()
	const listDocument = "Opening paragraph.\n\n- Alpha item\n- Beta item\n- Gamma item\n\nClosing paragraph.\n"

	t.Run("a list whose one item's text changed keeps its id", func(t *testing.T) {
		doc, frag, live, markdown := liveMarkdown(t, listDocument)
		after, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, "Beta item", "Beta item, revised", 1))
		t.Logf("diff update %d bytes", diff)
		liveList, list := live.Children[1], after.Children[1]
		if list.Type != "bullet_list" || len(list.Children) != 3 {
			t.Fatalf("block 1 after the upload is a %s with %d children, want the three-item bullet list", list.Type, len(list.Children))
		}
		if got, want := blockIDOfNode(t, list), blockIDOfNode(t, liveList); got != want {
			t.Errorf("the list holding the changed item has id %q, want live's %q", got, want)
		}
		for index, item := range list.Children {
			if got, want := blockIDOfNode(t, item), blockIDOfNode(t, liveList.Children[index]); got != want {
				t.Errorf("item %d (%q) has id %q, want live's %q", index, TextContent(item), got, want)
			}
		}
	})

	t.Run("a changed leaf takes a fresh id", func(t *testing.T) {
		for _, test := range []struct {
			name    string
			old     string
			edited  string
			changed func(after *Node) *Node
		}{
			{
				name:    "a top-level paragraph",
				old:     "Closing paragraph.",
				edited:  "Closing paragraph, revised.",
				changed: func(after *Node) *Node { return after.Children[2] },
			},
			{
				name:    "a paragraph inside the list item the upload keeps",
				old:     "Beta item",
				edited:  "Beta item, revised",
				changed: func(after *Node) *Node { return after.Children[1].Children[1].Children[0] },
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				doc, frag, live, markdown := liveMarkdown(t, listDocument)
				after, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, test.old, test.edited, 1))
				t.Logf("diff update %d bytes", diff)
				changed := test.changed(after)
				if changed.Type != "paragraph" || TextContent(changed) != test.edited {
					t.Fatalf("the block the upload changed is a %s holding %q, want the paragraph holding %q", changed.Type, TextContent(changed), test.edited)
				}
				if id := blockIDOfNode(t, changed); slices.Contains(blockIDsOf(live), id) {
					t.Errorf("the changed paragraph has live id %q, want a fresh one", id)
				}
			})
		}
	})

	t.Run("a typed block keeps the id its markdown names", func(t *testing.T) {
		const typedDocument = "Opening paragraph.\n\n" +
			":::callout{#held kind=\"note\" title=\"\"}\nFirst inside.\n\nSecond inside.\n:::\n\n" +
			"Closing paragraph.\n"
		doc, frag, live, markdown := liveMarkdown(t, typedDocument)
		liveCallout := live.Children[1]
		if liveCallout.Type != "callout" || blockIDOfNode(t, liveCallout) != "held" || len(liveCallout.Children) != 2 {
			t.Fatalf("block 1 of the live document is a %s with id %q and %d children, want the callout held of two paragraphs",
				liveCallout.Type, blockIDOfNode(t, liveCallout), len(liveCallout.Children))
		}
		after, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, "Second inside.", "Second inside, revised.", 1))
		t.Logf("the upload editing inside the callout: diff update %d bytes", diff)
		callout := after.Children[1]
		if got := blockIDOfNode(t, callout); got != "held" {
			t.Errorf("the callout whose contents changed has id %q, want %q, the id its markdown names", got, "held")
		}
		if got, want := blockIDOfNode(t, callout.Children[0]), blockIDOfNode(t, liveCallout.Children[0]); got != want {
			t.Errorf("the callout's unchanged paragraph has id %q, want live's %q", got, want)
		}
		if id := blockIDOfNode(t, callout.Children[1]); slices.Contains(blockIDsOf(live), id) {
			t.Errorf("the callout's changed paragraph has live id %q, want a fresh one", id)
		}

		doc, frag, live, markdown = liveMarkdown(t, typedDocument)
		liveCallout = live.Children[1]
		renamed, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, "{#held ", "{#renamed ", 1))
		t.Logf("the upload naming the callout anew: diff update %d bytes", diff)
		callout = renamed.Children[1]
		if got := blockIDOfNode(t, callout); got != "renamed" {
			t.Fatalf("the callout the upload names renamed has id %q", got)
		}
		for index, child := range callout.Children {
			if got, want := blockIDOfNode(t, child), blockIDOfNode(t, liveCallout.Children[index]); got != want {
				t.Errorf("paragraph %d of the callout named anew has id %q, want live's %q", index, got, want)
			}
		}
	})

	t.Run("a container the upload does not keep takes a fresh id", func(t *testing.T) {
		for _, test := range []struct {
			name     string
			document string
			old      string
			written  string
			list     func(after *Node) *Node
		}{
			{
				name:     "another kind of list in its place",
				document: listDocument,
				old:      "- Alpha item\n- Beta item\n- Gamma item",
				written:  "1. Alpha item\n2. Beta item\n3. Gamma item",
				list:     func(after *Node) *Node { return after.Children[1] },
			},
			{
				name:     "a list live never held",
				document: "Opening paragraph.\n\nClosing paragraph.\n",
				old:      "Closing paragraph.",
				written:  "- Alpha item\n- Beta item\n\nClosing paragraph.",
				list:     func(after *Node) *Node { return after.Children[1] },
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				doc, frag, live, markdown := liveMarkdown(t, test.document)
				replaced := strings.Replace(markdown, test.old, test.written, 1)
				if replaced == markdown {
					t.Fatalf("the rendered document does not hold %q:\n%s", test.old, markdown)
				}
				after, diff := uploadOver(t, doc, frag, live, replaced)
				t.Logf("diff update %d bytes", diff)
				list := test.list(after)
				if list.Type != "bullet_list" && list.Type != "ordered_list" {
					t.Fatalf("the block the upload wrote is a %s, want the list", list.Type)
				}
				if id := blockIDOfNode(t, list); slices.Contains(blockIDsOf(live), id) {
					t.Errorf("the %s has live id %q, want a fresh one", list.Type, id)
				}
			})
		}
	})

	t.Run("an unchanged list moved under another parent keeps its ids", func(t *testing.T) {
		doc, frag, live, markdown := liveMarkdown(t, listDocument)
		old := "- Alpha item\n- Beta item\n- Gamma item"
		quoted := strings.Replace(markdown, old, "> - Alpha item\n> - Beta item\n> - Gamma item", 1)
		if quoted == markdown {
			t.Fatalf("the rendered document does not hold %q:\n%s", old, markdown)
		}
		after, diff := uploadOver(t, doc, frag, live, quoted)
		t.Logf("diff update %d bytes", diff)
		list := after.Children[1].Children[0]
		if list.Type != "bullet_list" {
			t.Fatalf("the block inside the quote is a %s, want the list", list.Type)
		}
		if got, want := blockIDsOf(&Node{Type: "doc", Children: []*Node{list}}), blockIDsOf(&Node{Type: "doc", Children: []*Node{live.Children[1]}}); !slices.Equal(got, want) {
			t.Errorf("the moved list and its blocks have ids %q, want live's %q", got, want)
		}
		if id := blockIDOfNode(t, after.Children[1]); slices.Contains(blockIDsOf(live), id) {
			t.Errorf("the new quote has live id %q, want a fresh one", id)
		}
	})

	t.Run("a reference naming the kept list still resolves", func(t *testing.T) {
		doc, frag, live, markdown := liveMarkdown(t, listDocument)
		listID := blockIDOfNode(t, live.Children[1])
		reference := "dispatch://LOAD-1/spec#b-" + listID
		cited, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, "Closing paragraph.", "Closing paragraph. See "+reference+".", 1))
		t.Logf("the upload citing the list: diff update %d bytes", diff)
		if got := blockIDOfNode(t, cited.Children[1]); got != listID {
			t.Fatalf("the list the citing upload left unchanged has id %q, want %q", got, listID)
		}
		citedMarkdown, err := Render(cited)
		if err != nil {
			t.Fatal(err)
		}
		after, diff := uploadOver(t, doc, frag, cited, strings.Replace(citedMarkdown, "Beta item", "Beta item, revised", 1))
		t.Logf("the upload editing the item: diff update %d bytes", diff)
		stored, err := Render(after)
		if err != nil {
			t.Fatal(err)
		}
		found := text.Extract(stored, text.Origins{})
		if len(found) != 1 || found[0].Kind != "block" {
			t.Fatalf("the markdown the upload stored holds %d references (%v), want the one block reference:\n%s", len(found), found, stored)
		}
		if !slices.Contains(blockIDsOf(after), found[0].Block) {
			t.Fatalf("%s names a block the document no longer holds", text.TargetID(found[0]))
		}
		if got := blockIDOfNode(t, after.Children[1]); got != found[0].Block {
			t.Fatalf("%s resolves past the bullet list, whose id is %q", text.TargetID(found[0]), got)
		}
	})
}

func TestAnUploadGivesAChangedLeafAFreshID(t *testing.T) {
	t.Parallel()
	const document = "---\ntitle: Alpha\n---\n\nOpening paragraph.\n\n- Alpha item\n- Beta item\n\nClosing paragraph.\n"
	const old, edited = "title: Alpha", "title: Beta"
	doc, frag, live, markdown := liveMarkdown(t, document)
	if count := strings.Count(markdown, old); count != 1 {
		t.Fatalf("the rendered document holds %q %d times, want once:\n%s", old, count, markdown)
	}
	after, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, old, edited, 1))
	t.Logf("diff update %d bytes", diff)
	if len(after.Children) != len(live.Children) {
		t.Fatalf("the upload left %d top-level blocks, want live's %d", len(after.Children), len(live.Children))
	}
	changed := after.Children[0]
	if want := "---\ntitle: Beta\n---"; changed.Type != "frontmatter" || TextContent(changed) != want {
		t.Fatalf("block 0 after the upload is a %s holding %q, want the frontmatter holding %q", changed.Type, TextContent(changed), want)
	}
	if id := blockIDOfNode(t, changed); slices.Contains(blockIDsOf(live), id) {
		t.Errorf("the changed %s has live id %q, want a fresh one", changed.Type, id)
	}
	for index, block := range after.Children[1:] {
		if got, want := blockIDsOf(block), blockIDsOf(live.Children[index+1]); !slices.Equal(got, want) {
			t.Errorf("the unchanged %s at block %d has ids %q, want live's %q", block.Type, index+1, got, want)
		}
	}
}

func writeLiveDocument(t *testing.T, tree *Node) (*crdt.Doc, *crdt.YXmlFragment, *Node) {
	t.Helper()
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, frag, tree)
	live, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	return doc, frag, live
}

func liveMarkdown(t *testing.T, markdown string) (*crdt.Doc, *crdt.YXmlFragment, *Node, string) {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc, frag, live := writeLiveDocument(t, parsed)
	rendered, err := Render(live)
	if err != nil {
		t.Fatal(err)
	}
	return doc, frag, live, rendered
}

func uploadOver(t *testing.T, doc *crdt.Doc, frag *crdt.YXmlFragment, live *Node, markdown string) (*Node, int) {
	t.Helper()
	next, err := ParseForWrite(markdown, live)
	if err != nil {
		t.Fatalf("ParseForWrite: %v", err)
	}
	before := doc.StateVector()
	writeUpdate(t, doc, frag, next)
	after, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	return after, len(crdt.EncodeStateAsUpdateV1(doc, before))
}

func requireOnlyTheChangedLeafChangesID(t *testing.T, before, after *Node, wantTypes []string) {
	t.Helper()
	var changedText [][]int
	var changedIDs []string
	blocks := 0
	var walk func(a, b *Node, path []int)
	walk = func(a, b *Node, path []int) {
		if a.Type != b.Type || len(a.Children) != len(b.Children) {
			t.Fatalf("at %v the upload changed the shape: %s with %d children became %s with %d", path, a.Type, len(a.Children), b.Type, len(b.Children))
		}
		if a.Type == "text" && (a.Text != b.Text || fmt.Sprint(a.Marks) != fmt.Sprint(b.Marks)) {
			changedText = append(changedText, slices.Clone(path))
		}
		if a.Type != "doc" && !isInlineNodeType(a.Type) {
			blocks++
			if idA, _ := storedBlockID(a); idA != b.ID() {
				changedIDs = append(changedIDs, fmt.Sprint(path))
			}
		}
		for index := range a.Children {
			walk(a.Children[index], b.Children[index], append(path, index))
		}
	}
	walk(before, after, nil)
	if len(changedText) != 1 {
		t.Fatalf("the upload changed %d text nodes (%v), want 1", len(changedText), changedText)
	}
	changed := changedText[0]
	var gotTypes []string
	node := before
	for depth := 1; depth < len(changed); depth++ {
		node = node.Children[changed[depth-1]]
		gotTypes = append(gotTypes, node.Type)
	}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Fatalf("the changed text sits in %q, want %q", gotTypes, wantTypes)
	}
	leaf := changed[:len(changed)-1]
	if !slices.Equal(changedIDs, []string{fmt.Sprint(leaf)}) {
		shown := changedIDs[:min(len(changedIDs), 8)]
		t.Fatalf("%d of %d blocks changed id, want 1 (the block holding the changed text, at %v); first changed: %q", len(changedIDs), blocks, leaf, shown)
	}
	node = after
	for depth := 1; depth < len(changed); depth++ {
		node = node.Children[changed[depth-1]]
	}
	if id, ok := storedBlockID(node); !ok || slices.Contains(blockIDsOf(before), id) {
		t.Fatalf("the changed %s at %v has id %q, want a fresh one", node.Type, leaf, id)
	}
}

func blockIDsOf(tree *Node) []string {
	var ids []string
	walkBlockIDs(tree, func(id string) bool {
		ids = append(ids, id)
		return true
	})
	return ids
}

func blockIDOfNode(t *testing.T, node *Node) string {
	t.Helper()
	id, ok := storedBlockID(node)
	if !ok {
		t.Fatalf("the %s holding %q carries no block id", node.Type, TextContent(node))
	}
	return id
}

func standInCallout(id, text string) string {
	named := `kind="note" title=""`
	if id != "" {
		named = "#" + id + " " + named
	}
	return ":::callout{" + named + "}\n" + text + "\n:::\n"
}

func standInTable(cell string) string {
	return "| Name | Value |\n| --- | --- |\n| alpha | first cell |\n| beta | " + cell + " |\n"
}

func blockPaths(tree *Node) map[*Node]string {
	paths := map[*Node]string{}
	var read func(node *Node, path string)
	read = func(node *Node, path string) {
		for index, child := range blockChildren(node) {
			key := blockPathKey(path, index)
			paths[child] = key
			read(child, key)
		}
	}
	read(tree, "")
	return paths
}

type standInRow struct {
	name, live, upload string
	noBlocks           bool
	outside            []string
	stands             map[string]string
}

var standInRows = []standInRow{
	{
		name: "two blocks the upload leaves alone", live: "A\n\nB\n", upload: "A\n\nB\n",
		stands: map[string]string{"0": "0", "1": "1"},
	},
	{
		name: "two unchanged blocks moved", live: "A\n\nB\n", upload: "B\n\nA\n",
		stands: map[string]string{"0": "1", "1": "0"},
	},
	{
		name: "one block changed in place", live: "A\n\nB\n\nC\n", upload: "A\n\nB!\n\nC\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2"},
	},
	{
		name: "one block retyped in place", live: "A\n\nB\n\nC\n", upload: "A\n\n```\nB\n```\n\nC\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2"},
	},
	{
		name: "two blocks holding the quote, one deleted and one changed",
		live: "red Q\n\nblue Q\n", upload: "blue Q!\n",
		stands: map[string]string{},
	},
	{
		name: "two blocks of equal text, one deleted",
		live: "Same.\n\nSame.\n\nC\n", upload: "Same.\n\nC\n",
		stands: map[string]string{"2": "1"},
	},
	{
		name: "two blocks of equal text, both kept",
		live: "Same.\n\nSame.\n", upload: "Same.\n\nSame.\n\nD\n",
		stands: map[string]string{"0": "0", "1": "1"},
	},
	{
		name: "one block uploaded as two", live: "A\n\nB\n", upload: "A\n\nB1\n\nB2\n",
		stands: map[string]string{"0": "0"},
	},
	{
		name: "two blocks of one type, both changed", live: "A\n\nB\n", upload: "A!\n\nB!\n",
		stands: map[string]string{},
	},
	{
		name: "two blocks of one type, one deleted and one added",
		live: "red Q\n\nblue Q\n", upload: "blue Q!\n\nUnrelated.\n",
		stands: map[string]string{},
	},
	{
		name: "one block changed beside a block the upload leaves alone", live: "A\n\nB\n", upload: "A!\n\nB\n",
		stands: map[string]string{"0": "0", "1": "1"},
	},
	{
		name: "two equal paragraphs, the second edited", live: "S.\n\nS.\n", upload: "S.\n\nS!\n",
		stands: map[string]string{},
	},
	{
		name: "two equal paragraphs, the second replaced", live: "Same.\n\nSame.\n", upload: "Same.\n\nOther.\n",
		stands: map[string]string{},
	},
	{
		name: "a changed paragraph moved past two equal ones", live: "Plan Q.\n\nS.\n\nS.\n", upload: "S.\n\nS.\n\nPlan Q revised.\n",
		stands: map[string]string{"1": "0", "2": "1"},
	},
	{
		name: "a changed paragraph moved to the front past one of two equal ones", live: "S.\n\nE.\n\nS.\n", upload: "E!\n\nS.\n\nS.\n",
		stands: map[string]string{"0": "1", "2": "2"},
	},
	{
		name: "a table whose paragraph, row and cell changed",
		live: "Intro.\n\n" + standInTable("second cell"), upload: "Intro, revised.\n\n" + standInTable("other cell"),
		stands: map[string]string{
			"0": "0", "1": "1",
			"1/0": "1/0", "1/0/0": "1/0/0", "1/0/0/0": "1/0/0/0", "1/0/1": "1/0/1", "1/0/1/0": "1/0/1/0",
			"1/1": "1/1", "1/1/0": "1/1/0", "1/1/0/0": "1/1/0/0", "1/1/1": "1/1/1", "1/1/1/0": "1/1/1/0",
			"1/2": "1/2", "1/2/0": "1/2/0", "1/2/0/0": "1/2/0/0", "1/2/1": "1/2/1", "1/2/1/0": "1/2/1/0",
		},
	},
	{
		name: "a list whose second item changed", live: "- x\n- y\n", upload: "- x\n- y!\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/1": "0/1", "0/1/0": "0/1/0"},
	},
	{
		name: "the one block deleted", live: "A\n", noBlocks: true,
		stands: map[string]string{},
	},
	{
		name: "a written id naming another block",
		live: standInCallout("old", "Q"), upload: standInCallout("new", "Q"),
		stands: map[string]string{"0/0": "0/0"},
	},
	{
		name: "a changed typed block naming no id",
		live: standInCallout("old", "Q"), upload: standInCallout("", "Q!"),
		stands: map[string]string{"0": "0", "0/0": "0/0"},
	},
	{
		name: "a changed typed block naming its own id",
		live: standInCallout("k", "Q"), upload: standInCallout("k", "Q!"),
		stands: map[string]string{"0": "0", "0/0": "0/0"},
	},
	{
		name: "a typed block that moved across a changed block",
		live: "P\n\n" + standInCallout("k", "K"), upload: standInCallout("k", "K") + "\nP!\n",
		stands: map[string]string{"1": "0", "1/0": "0/0"},
	},
	{
		name:   "an unchanged block of unique content moved into a callout",
		live:   "Intro.\n\nMover unique words.\n\n" + standInCallout("c1", "Inside one.") + "\nOutro.\n",
		upload: "Intro.\n\n" + standInCallout("c1", "Inside one.\n\nMover unique words.") + "\nOutro.\n",
		stands: map[string]string{"0": "0", "1": "1/1", "2": "1", "2/0": "1/0", "3": "2"},
	},
	{
		name:   "an unchanged block of unique content moved out of a callout",
		live:   "Intro.\n\n" + standInCallout("c1", "Inside one.\n\nLeaver unique words.") + "\nOutro.\n",
		upload: "Intro.\n\n" + standInCallout("c1", "Inside one.") + "\nLeaver unique words.\n\nOutro.\n",
		stands: map[string]string{"0": "0", "1": "1", "1/0": "1/0", "1/1": "2", "2": "3"},
	},
	{
		name: "an unchanged paragraph in a changed list item whose sibling item is deleted",
		live: "Q\n\n- Q\n\n  red\n- Z\n", upload: "Q\n\n- Q\n\n  red!\n",
		stands: map[string]string{"0": "0", "1": "1", "1/0": "1/0", "1/0/0": "1/0/0", "1/0/1": "1/0/1"},
	},
	{
		name: "an unchanged paragraph whose copy sits in an item whose sibling item is deleted",
		live: "Q\n\n- Q\n- Z\n", upload: "Q\n\n- Q\n",
		stands: map[string]string{"0": "0", "1": "1", "1/0": "1/0", "1/0/0": "1/0/0"},
	},
	{
		name:   "an unchanged paragraph whose copy sits in an unchanged item of a changed list",
		live:   "## Status\n\nTBD.\n\n- TBD.\n- Owner: Ann\n",
		upload: "## Status\n\nTBD.\n\n- TBD.\n- Owner: Bob\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2", "2/0": "2/0", "2/0/0": "2/0/0", "2/1": "2/1", "2/1/0": "2/1/0"},
	},
	{
		name:   "an unchanged paragraph whose copies sit in two items swapped and edited",
		live:   "TBD\n\n- TBD\n\n  a\n- TBD\n\n  b\n",
		upload: "TBD\n\n- TBD\n\n  b!\n- TBD\n\n  a!\n",
		stands: map[string]string{"0": "0", "1": "1"},
	},
	{
		name:   "two items of one paragraph's words, each with another paragraph edited",
		live:   "- TBD\n\n  a\n- TBD\n\n  b\n",
		upload: "- TBD\n\n  a!\n- TBD\n\n  b!\n",
		stands: map[string]string{"0": "0"},
	},
	{
		name:   "two equal paragraphs of a changed item whose sibling item is deleted",
		live:   "- TBD\n\n  TBD\n\n  alpha\n- Z\n",
		upload: "- TBD\n\n  TBD\n\n  alpha!\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/0/1": "0/0/1", "0/0/2": "0/0/2"},
	},
	{
		name:   "two quotes of one paragraph swapped and edited",
		live:   "> Q\n>\n> a\n\n> Q\n>\n> b\n",
		upload: "> Q\n>\n> b!\n\n> Q\n>\n> a!\n",
		stands: map[string]string{},
	},
	{
		name:   "two quotes of one paragraph swapped across a unique heading and edited",
		live:   "> Q\n>\n> a\n\n## Notes\n\n> Q\n>\n> b\n",
		upload: "> Q\n>\n> b!\n\n## Notes\n\n> Q\n>\n> a!\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "0/1": "0/1", "1": "1", "2": "2", "2/0": "2/0", "2/1": "2/1"},
	},
	{
		name:   "two quotes of one paragraph swapped and edited before a unique heading, a third edited after it",
		live:   "> Q\n>\n> a\n\n> Q\n>\n> b\n\n## Notes\n\n> Q\n>\n> c\n",
		upload: "> Q\n>\n> b!\n\n> Q\n>\n> a!\n\n## Notes\n\n> Q\n>\n> c!\n",
		stands: map[string]string{"2": "2", "3": "3", "3/0": "3/0", "3/1": "3/1"},
	},
	{
		name:   "the first of two equal quotes when the second changes",
		live:   "Start unique.\n\n> Q\n>\n> X\n\n> Q\n>\n> X\n\nEnd unique.\n",
		upload: "Start unique.\n\n> Q\n>\n> X\n\n> Q\n>\n> X!\n\nEnd unique.\n",
		stands: map[string]string{"0": "0", "3": "3"},
	},
	{
		name:   "a changed quote beside a paragraph whose content its list also holds",
		live:   "> Q\n>\n> - Q\n> - U\n> - red\n\nU\n\n> Other\n",
		upload: "> Q\n>\n> - Q\n> - U\n> - blue!\n\nU\n",
		stands: map[string]string{
			"0": "0", "0/0": "0/0", "0/1": "0/1", "0/1/0": "0/1/0", "0/1/0/0": "0/1/0/0", "0/1/1": "0/1/1",
			"0/1/1/0": "0/1/1/0", "0/1/2": "0/1/2", "0/1/2/0": "0/1/2/0", "1": "1",
		},
	},
	{
		name: "two repeated paragraphs that swap, each with a copy in a list",
		live: "Q\n\nS\n\n- Q\n- S\n", upload: "S\n\nQ\n\n- Q\n- S\n",
		stands: map[string]string{"0": "1", "1": "0", "2": "2", "2/0": "2/0", "2/0/0": "2/0/0", "2/1": "2/1", "2/1/0": "2/1/0"},
	},
	{
		name: "an unchanged paragraph that a unique paragraph moved past, its copy in an item",
		live: "Q\n\nU\n\n- Q\n", upload: "U\n\nQ\n\n- Q\n",
		stands: map[string]string{"0": "1", "1": "0", "2": "2", "2/0": "2/0", "2/0/0": "2/0/0"},
	},
	{
		name:   "an unchanged cell in a changed row whose sibling row is deleted",
		live:   "| k | v |\n| --- | --- |\n| a | TBD |\n| c | x |\n| d | TBD |\n",
		upload: "| k | v |\n| --- | --- |\n| a2 | TBD |\n| d | TBD |\n",
		stands: map[string]string{
			"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/0/0/0": "0/0/0/0", "0/0/1": "0/0/1", "0/0/1/0": "0/0/1/0",
			"0/1": "0/1", "0/1/0": "0/1/0", "0/1/0/0": "0/1/0/0", "0/1/1": "0/1/1", "0/1/1/0": "0/1/1/0",
			"0/3": "0/2", "0/3/0": "0/2/0", "0/3/0/0": "0/2/0/0", "0/3/1": "0/2/1", "0/3/1/0": "0/2/1/0",
		},
	},
	{
		name: "a quoted paragraph changed to the text of a deleted paragraph",
		live: "> red Q\n\nblue Q\n\nblue Q\n", upload: "> blue Q\n\nblue Q\n",
		stands: map[string]string{"0": "0"},
	},
	{
		name: "an unchanged paragraph of one of two equal items, a copy of it inserted above them",
		live: "- Q\n\n  red\n- Q\n\n  blue\n", upload: "Q\n\n- Q\n\n  blue!\n",
		stands: map[string]string{"0": "1"},
	},
	{
		name: "an unchanged paragraph whose equal is deleted past a unique neighbour",
		live: "a\n\nQ\n\nb\n\nQ\n", upload: "a\n\nQ\n\nb\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2"},
	},
	{
		name: "a copy of an item pasted past a unique sibling",
		live: "- red Q\n- blue\n", upload: "- red Q\n- blue\n- red Q\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/1": "0/1", "0/1/0": "0/1/0"},
	},
	{
		name: "a copy of an item pasted beside it",
		live: "- red Q\n- blue\n", upload: "- red Q\n- red Q\n- blue\n",
		stands: map[string]string{"0": "0", "0/1": "0/2", "0/1/0": "0/2/0"},
	},
	{
		name: "an item's paragraph beside a new item of the same paragraph",
		live: "- Q\n\n  blue\n", upload: "- Q\n\n  red\n- Q\n\n  blue!\n",
		stands: map[string]string{"0": "0"},
	},
	{
		name: "two items of one paragraph swapped and edited",
		live: "- TBD\n\n  alpha\n- TBD\n\n  beta\n", upload: "- TBD\n\n  beta!\n- TBD\n\n  alpha!\n",
		stands: map[string]string{"0": "0"},
	},
	{
		name: "an edited item beside a copy of its words",
		live: "- red Q\n- blue\n", upload: "- red Q!\n- red Q\n- blue\n",
		stands: map[string]string{"0": "0", "0/0": "0/1", "0/0/0": "0/1/0", "0/1": "0/2", "0/1/0": "0/2/0"},
	},
	{
		name: "a paragraph unique in both texts moved without change",
		live: "x\n\nunique Q\n\ny\n", upload: "unique Q\n\nx\n\ny\n",
		stands: map[string]string{"0": "1", "1": "0", "2": "2"},
	},
	{
		name: "a typed block's paragraph whose equal is deleted with another typed block",
		live: standInCallout("x", "TBD") + "\n" + standInCallout("y", "TBD"), upload: standInCallout("x", "TBD"),
		stands: map[string]string{"0": "0", "0/0": "0/0"},
	},
	{
		name:   "an unchanged unique row whose neighbour row moved and changed",
		live:   "| k | v |\n| --- | --- |\n| a | x |\n| b | y |\n",
		upload: "| k | v |\n| --- | --- |\n| b | y! |\n| a | x |\n",
		stands: map[string]string{
			"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/0/0/0": "0/0/0/0", "0/0/1": "0/0/1", "0/0/1/0": "0/0/1/0",
			"0/1": "0/2", "0/1/0": "0/2/0", "0/1/0/0": "0/2/0/0", "0/1/1": "0/2/1", "0/1/1/0": "0/2/1/0",
			"0/2/0": "0/1/0", "0/2/0/0": "0/1/0/0", "0/2/1": "0/1/1", "0/2/1/0": "0/1/1/0",
		},
	},
	{
		name: "a quoted paragraph changed to the text of a live item the run rule pairs as changed",
		live: "> red Q\n\n- blue Q\n\nblue Q\n", upload: "> blue Q\n\n- green\n\nblue Q\n",
		stands: map[string]string{"0": "0", "1": "1", "1/0": "1/0", "1/0/0": "0/0", "2": "2"},
	},
	{
		name: "a quoted paragraph changed beside two new copies of its old words",
		live: "> red Q\n\nred Q\n", upload: "> blue Q!\n\nred Q\n\nred Q\n",
		stands: map[string]string{"0": "0"},
	},
	{
		name: "a quoted paragraph changed to the words of a live item that stands",
		live: "> red Q\n\n- blue Q\n", upload: "> blue Q\n\n- blue Q\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "1": "1", "1/0": "1/0", "1/0/0": "1/0/0"},
	},
	{
		name: "a paragraph changed to the words of the paragraph after it",
		live: "red Q\n\nblue Q\n", upload: "blue Q\n\nblue Q\n",
		stands: map[string]string{},
	},
	{
		name: "the first of two equal paragraphs changed",
		live: "red Q\n\nred Q\n", upload: "blue Q\n\nred Q\n",
		stands: map[string]string{},
	},
	{
		name: "the first of two equal paragraphs changed between unique neighbours",
		live: "a\n\nred Q\n\nb\n\nred Q\n", upload: "a\n\nblue Q\n\nb\n\nred Q\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2", "3": "3"},
	},
	{
		name:   "a section of a heading and a repeated paragraph moved past two others",
		live:   "## A\n\nTBD.\n\n## B\n\nTBD.\n\n## C\n\nTBD.\n",
		upload: "## B\n\nTBD.\n\n## C\n\nTBD.\n\n## A\n\nTBD.\n",
		stands: map[string]string{"0": "4", "2": "0", "3": "1", "4": "2"},
	},
	{
		name:   "a repeated paragraph moved past a unique block that the longest common subsequence leaves out",
		live:   "TBD.\n\n## Section\n\nWords five.\n\nTBD.\n\nFinal words.\n",
		upload: "## Section\n\nWords five.\n\nTBD. Changed.\n\nFinal words.\n\nTBD.\n",
		stands: map[string]string{"1": "0", "2": "1", "4": "3"},
	},
	{
		name:   "two equal paragraphs around a list at the start, the list's copy moved to the end and a longer list dropped: both paragraphs are certain and stand in",
		live:   "Same.\n\n- a\n- b\n\nSame.\n\n- a\n- b\n- x\n\nOne.\n\nTwo.\n",
		upload: "Same.\n\n- a\n- b\n\nSame.\n\nOne.\n\nTwo.\n\n- a\n- b\n",
		stands: map[string]string{"0": "0", "2": "2", "4": "3", "5": "4"},
	},
	{
		name:   "the same upload after an unchanged named callout, which does not end the shared start: both paragraphs are certain and stand in",
		live:   standInCallout("c", "Kept.") + "\nSame.\n\n- a\n- b\n\nSame.\n\n- a\n- b\n- x\n\nOne.\n\nTwo.\n",
		upload: standInCallout("c", "Kept.") + "\nSame.\n\n- a\n- b\n\nSame.\n\nOne.\n\nTwo.\n\n- a\n- b\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "1": "1", "3": "3", "5": "4", "6": "5"},
	},
	{
		name:   "the same upload after a named callout whose words change, which ends the shared start though it keeps its id: neither paragraph is certain, and neither stands in",
		live:   standInCallout("c", "Kept.") + "\nSame.\n\n- a\n- b\n\nSame.\n\n- a\n- b\n- x\n\nOne.\n\nTwo.\n",
		upload: standInCallout("c", "Kept!") + "\nSame.\n\n- a\n- b\n\nSame.\n\nOne.\n\nTwo.\n\n- a\n- b\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "5": "4", "6": "5"},
	},
	{
		name:   "two equal quotes a best reading may swap around a changed one, beside a longer run of repeated paragraphs: the paragraphs' common subsequence gives the quotes no stand-in",
		live:   "# H\n\n> p\n\n> k\n\n> p\n\n# D\n\n" + strings.Repeat("R\n\n", 6),
		upload: "# H\n\n> p\n\n> p\n\n> k\n>\n> z\n\n# D\n\n" + strings.Repeat("R\n\n", 7),
		stands: map[string]string{"0": "0", "2/0": "3/0", "4": "4"},
	},
	{
		name:   "two paragraphs changed on either side of a unique heading, while two repeated paragraphs trade places",
		live:   "S\n\nT\n\na\n\n## H\n\nb\n\nT\n\nS\n",
		upload: "S\n\nT\n\na!\n\n## H\n\nb!\n\nS\n\nT\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2", "3": "3", "4": "4", "5": "6", "6": "5"},
	},
	{
		name:   "a paragraph changed before two repeated ones, between two unique ones that swap",
		live:   "U1.\n\na\n\nS\n\nS\n\nU2.\n",
		upload: "U2.\n\na!\n\nS\n\nS\n\nU1.\n",
		stands: map[string]string{"0": "4", "1": "1", "2": "2", "3": "3", "4": "0"},
	},
	{
		name:   "a paragraph changed after the last copy of a repeated one, a deleted rule and another changed paragraph before it",
		live:   "> TBD.\n\nS\n\nT\n\nT\n\nS\n\nx1\n\n---\n\nTBD.\n\nc\n",
		upload: "> TBD.\n\nS\n\nT\n\nS\n\nT\n\ny1\n\nTBD.\n\nc!\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "1": "1", "4": "3", "7": "6"},
	},
	{
		name: "a copy pasted before a unique block, after which the original stays",
		live: "Status: open.\n\nDo thing 1.\n", upload: "Do thing 1.\n\nStatus: open.\n\nDo thing 1.\n",
		stands: map[string]string{"0": "1", "1": "2"},
	},
	{
		name:   "one of two equal lists in places their unique neighbours tell apart changed in place",
		live:   "Unique words 4.\n\n- TBD\n- Same\n\n## Notes\n\n- TBD\n- Same\n",
		upload: "Unique words 4.\n\n- TBD\n- Same!\n\n## Notes\n\n- TBD\n- Same\n",
		stands: map[string]string{
			"0": "0", "1": "1", "1/0": "1/0", "1/0/0": "1/0/0", "1/1": "1/1", "1/1/0": "1/1/0",
			"2": "2", "3": "3", "3/0": "3/0", "3/0/0": "3/0/0", "3/1": "3/1", "3/1/0": "3/1/0",
		},
	},
	{
		name:    "a table whose words another table holds but for a value no markdown writes",
		live:    "Intro.\n\n" + standInTable("b") + "\nMiddle.\n\n" + standInTable("d"),
		upload:  "Intro.\n\n" + standInTable("d") + "\nMiddle.\n",
		outside: []string{"3/2/0/0"},
		stands: map[string]string{
			"0": "0", "2": "2", "3": "1",
			"3/0": "1/0", "3/0/0": "1/0/0", "3/0/0/0": "1/0/0/0", "3/0/1": "1/0/1", "3/0/1/0": "1/0/1/0",
			"3/1": "1/1", "3/1/0": "1/1/0", "3/1/0/0": "1/1/0/0", "3/1/1": "1/1/1", "3/1/1/0": "1/1/1/0",
			"3/2": "1/2", "3/2/0": "1/2/0", "3/2/0/0": "1/2/0/0", "3/2/1": "1/2/1", "3/2/1/0": "1/2/1/0",
		},
	},
	{
		name:   "the second of two equal paragraphs either side of a unique one changed",
		live:   "red Q\n\nUnique words.\n\nred Q\n",
		upload: "red Q\n\nUnique words.\n\nblue Q\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2"},
	},
	{
		name:   "a paragraph and its copy deeper in its own changed item, the other item, which holds neither, deleted",
		live:   "- Q\n\n  - Q\n\n  red\n- Z\n",
		upload: "- Q\n\n  - Q\n\n  red!\n",
		stands: map[string]string{"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/0/1": "0/0/1", "0/0/1/0": "0/0/1/0", "0/0/1/0/0": "0/0/1/0/0", "0/0/2": "0/0/2"},
	},
	{
		name:   "a paragraph beside a sibling unique among the root's children whose words repeat deeper, its own copy deleted",
		live:   "Q\n\nS\n\nQ\n\n- S\n",
		upload: "Q\n\nS\n\n- S\n",
		stands: map[string]string{"0": "0", "1": "1", "3": "2", "3/0": "2/0", "3/0/0": "2/0/0"},
	},
	{
		name:   "a paragraph changed beside a sibling whose words repeat deeper, its old words again past that sibling",
		live:   "red Q\n\nx\n\nred Q\n\n- x\n",
		upload: "blue Q\n\nx\n\nred Q\n\n- x\n",
		stands: map[string]string{"0": "0", "1": "1", "2": "2", "3": "3", "3/0": "3/0", "3/0/0": "3/0/0"},
	},
	{
		name:   "a sibling unique among the root's children whose deeper copy's item changes",
		live:   "Q\n\nS\n\nQ\n\n- S\n\n  X\n",
		upload: "Q\n\nS\n\n- X\n",
		stands: map[string]string{"0": "0", "1": "1", "3": "2", "3/0": "2/0", "3/0/1": "2/0/0"},
	},
	{
		name:   "a paragraph whose words repeat deeper moved past two equal paragraphs, which keep their places",
		live:   "S\n\nA\n\nA\n\n> S\n",
		upload: "A\n\nA\n\nS\n\n> S\n",
		stands: map[string]string{"0": "2", "1": "0", "2": "1", "3": "3", "3/0": "3/0"},
	},
	{
		name:   "a paragraph swapped with a quote of its words",
		live:   "Q\n\n> Q\n",
		upload: "> Q\n\nQ\n",
		stands: map[string]string{"0": "1", "1": "0", "1/0": "0/0"},
	},
	{
		name:   "a list holding a paragraph's words moved above it",
		live:   "Q\n\n- Q\n- Z\n",
		upload: "- Q\n- Z\n\nQ\n",
		stands: map[string]string{"0": "1", "1": "0", "1/0": "0/0", "1/0/0": "0/0/0", "1/1": "0/1", "1/1/0": "0/1/0"},
	},
	{
		name:   "a paragraph swapped with a quote of its words that changes",
		live:   "Q\n\n> Q\n>\n> x\n",
		upload: "> Q\n>\n> y\n\nQ\n",
		stands: map[string]string{"0": "1", "1/0": "0/0", "1/1": "0/1"},
	},
	{
		name:   "an item's paragraph beside an item that holds its words below, the first item edited",
		live:   "- TBD\n\n  a\n- x\n\n  - TBD\n",
		upload: "- TBD\n\n  a!\n- x\n\n  - TBD\n",
		stands: map[string]string{
			"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/0/1": "0/0/1", "0/1": "0/1", "0/1/0": "0/1/0",
			"0/1/1": "0/1/1", "0/1/1/0": "0/1/1/0", "0/1/1/0/0": "0/1/1/0/0",
		},
	},
	{
		name:   "an item's paragraph in a changed item, beside items that stand in and hold its words below",
		live:   "- TBD\n\n  a\n- Z\n- x\n\n  - TBD\n- x\n\n  - TBD\n",
		upload: "- TBD\n\n  a!\n- x\n\n  - TBD\n- x\n\n  - TBD\n",
		stands: map[string]string{
			"0": "0", "0/0": "0/0", "0/0/0": "0/0/0", "0/0/1": "0/0/1", "0/2": "0/1", "0/2/0": "0/1/0", "0/2/1": "0/1/1",
			"0/2/1/0": "0/1/1/0", "0/2/1/0/0": "0/1/1/0/0", "0/3": "0/2", "0/3/0": "0/2/0", "0/3/1": "0/2/1",
			"0/3/1/0": "0/2/1/0", "0/3/1/0/0": "0/2/1/0/0",
		},
	},
	{
		name:   "a paragraph's two unique containers of its words swapped across unique blocks that stay, each copy beside them unique in its gap",
		live:   "Q\n\n> Q\n\nA\n\nL\n\nB\n\n- Q\n\nQ\n",
		upload: "Q\n\n- Q\n\nA\n\nL\n\nB\n\n> Q\n\nQ\n",
		stands: map[string]string{
			"0": "0", "1": "5", "1/0": "5/0", "2": "2", "3": "3", "4": "4", "5": "1", "5/0": "1/0", "5/0/0": "1/0/0", "6": "6",
		},
	},
	{
		name:   "a paragraph and its equal either side of a sibling whose words repeat deeper, past a unique block outside the kept run",
		live:   "A\n\nS\n\nQ\n\nU\n\nQ\n\nB\n\n- S\n",
		upload: "U\n\nA\n\nQ\n\nS\n\nQ\n\nB\n\n- S\n",
		stands: map[string]string{"0": "1", "1": "3", "3": "0", "5": "5", "6": "6", "6/0": "6/0", "6/0/0": "6/0/0"},
	},
	{
		name:   "two siblings whose words repeat deeper swapped, the first taking the tie",
		live:   "S\n\nT\n\nQ\n\n- S\n- T\n",
		upload: "T\n\nS\n\nQ\n\n- S\n- T\n",
		stands: map[string]string{"0": "1", "1": "0", "2": "2", "3": "3", "3/0": "3/0", "3/0/0": "3/0/0", "3/1": "3/1", "3/1/0": "3/1/0"},
	},
	{
		name:   "a unique paragraph and the equal paragraphs either side of it reversed, which keep their order",
		live:   "Start\n\nP\n\nP\n\nP\n\nEnd\n",
		upload: "End\n\nP\n\nP\n\nP\n\nStart\n",
		stands: map[string]string{"0": "4", "1": "1", "2": "2", "3": "3", "4": "0"},
	},
	{
		name:   "a unique paragraph between two equal ones moved to the front, which ties the subsequence",
		live:   "S\n\nU\n\nS\n",
		upload: "U\n\nS\n\nS\n",
		stands: map[string]string{"1": "0"},
	},
	{
		name:   "a unique paragraph among equal ones moved one place, which ties the subsequence",
		live:   "S\n\nS\n\nU\n\nS\n",
		upload: "S\n\nU\n\nS\n\nS\n",
		stands: map[string]string{"2": "1"},
	},
	{
		name:   "a unique paragraph moved to the front past two of four equal ones, which a cut and paste of two can also explain",
		live:   "S\n\nS\n\nU\n\nS\n\nS\n",
		upload: "U\n\nS\n\nS\n\nS\n\nS\n",
		stands: map[string]string{"0": "1", "1": "2", "2": "0", "3": "3", "4": "4"},
	},
	{
		name:   "a unique paragraph between two equal ones, the second moved before it",
		live:   "S\n\nU\n\nS\n",
		upload: "S\n\nS\n\nU\n",
		stands: map[string]string{"1": "2"},
	},
	{
		name:   "a repeated paragraph after a unique one, its equal before it deleted",
		live:   "X\n\nQ\n\nT\n\nQ\n",
		upload: "T\n\nQ\n",
		stands: map[string]string{"2": "0", "3": "1"},
	},
	{
		name:    "a repeated paragraph after a paragraph whose equal holds a value no markdown writes",
		live:    "T\n\nQ\n\nT\n\nQ\n",
		upload:  "T\n\nQ\n",
		outside: []string{"0"},
		stands:  map[string]string{},
	},
	{
		name:   "a repeated paragraph between two unique ones that swap, its equal after them",
		live:   "U\n\nS\n\nV\n\nS\n",
		upload: "V\n\nS\n\nU\n\nS\n",
		stands: map[string]string{"0": "2", "2": "0"},
	},
	{
		name:   "a unique paragraph moved past several unique ones, between equal paragraphs that straddle it",
		live:   "S\n\nS\n\nA1\n\nA2\n\nA3\n\nU\n\nS\n\nS\n",
		upload: "S\n\nU\n\nS\n\nA1\n\nA2\n\nA3\n\nS\n\nS\n",
		stands: map[string]string{"0": "0", "1": "2", "2": "3", "3": "4", "4": "5", "5": "1", "6": "6", "7": "7"},
	},
	{
		name:   "a paragraph between two unique ones that cross, its words on both sides of them in the upload",
		live:   "U\n\nS\n\nV\n",
		upload: "S\n\nV\n\nU\n\nS\n",
		stands: map[string]string{"0": "2", "2": "1"},
	},
	{
		name:   "a paragraph whose words repeat deeper between two unique ones that swap",
		live:   "U\n\nS\n\nV\n\n> S\n",
		upload: "V\n\nS\n\nU\n\n> S\n",
		stands: map[string]string{"0": "2", "1": "1", "2": "0", "3": "3", "3/0": "3/0"},
	},
	{
		name:   "two equal paragraphs before a unique one, one moved past it and a quote of their words inserted",
		live:   "S\n\nS\n\nU\n",
		upload: "S\n\n> S\n\nU\n\nS\n",
		stands: map[string]string{"2": "2"},
	},
	{
		name:   "a paragraph uploaded twice",
		live:   "S\n",
		upload: "S\n\nS\n",
		stands: map[string]string{},
	},
	{
		name:   "two equal paragraphs before a unique one, the unique one moved between them",
		live:   "S\n\nS\n\nU\n",
		upload: "S\n\nU\n\nS\n",
		stands: map[string]string{"2": "1"},
	},
	{
		name:   "a unique paragraph moved past two equal paragraphs and another unique one, an equal paragraph after them all",
		live:   "U\n\nS\n\nS\n\nT\n\nS\n",
		upload: "S\n\nS\n\nT\n\nU\n\nS\n",
		stands: map[string]string{"0": "3", "1": "0", "2": "1", "3": "2", "4": "4"},
	},
	{
		name:   "a repeated paragraph after a unique one, the three blocks before that one reversed",
		live:   "T\n\nS\n\nc\n\nf\n\nT\n",
		upload: "c\n\nS\n\nT\n\nf\n\nT\n",
		stands: map[string]string{"0": "2", "1": "1", "2": "0", "3": "3", "4": "4"},
	},
	{
		name:   "a left-over paragraph whose one edit in order before a common end costs the left a run",
		live:   "Alpha.\n\nBeta.\n\nDelta.\n\nFoxtrot.\n\nTBD.\n",
		upload: "TBD.\n\nAlpha.\n\nBeta.\n\nFoxtrot.\n\nTBD.\n",
		stands: map[string]string{"0": "1", "1": "2", "3": "3", "4": "4"},
	},
	{
		name:   "two equal paragraphs among unique ones that all move, as many crossing them as they hold and one more",
		live:   "A.\n\nB.\n\nS.\n\nS.\n\nC.\n",
		upload: "C.\n\nS.\n\nS.\n\nA.\n\nB.\n",
		stands: map[string]string{"0": "3", "1": "4", "4": "0"},
	},
	{
		name:   "a row of four equal counts edited into five, two of them kept",
		live:   "| A | B | C | D |\n| --- | --- | --- | --- |\n| 0 | 0 | 0 | 0 |\n",
		upload: "| A | B | C | D | E |\n| --- | --- | --- | --- | --- |\n| 2 | 1 | 1 | 0 | 0 |\n",
		stands: map[string]string{"0/0/0/0": "0/0/0/0", "0/0/0": "0/0/0", "0/0/1/0": "0/0/1/0", "0/0/1": "0/0/1", "0/0/2/0": "0/0/2/0", "0/0/2": "0/0/2", "0/0/3/0": "0/0/3/0", "0/0/3": "0/0/3", "0/0": "0/0", "0/1": "0/1", "0": "0"},
	},
	{
		name:   "a count shared by two edited rows, edited past its surplus",
		live:   "Alpha unique.\n\n| A | B |\n| --- | --- |\n| 0 | 0 |\n| 0 | 0 |\n\nBeta unique.\n\nSame.\n\nGamma unique.\n",
		upload: "Beta unique.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 0 |\n| 1 | 0 | 0 |\n\nGamma unique.\n\nSame.\n\nAlpha unique.\n",
		stands: map[string]string{"0": "4", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0": "1/0", "2": "0", "3": "3", "4": "2"},
	},
	{
		name:   "a column added to two of three tables and the third deleted",
		live:   "Alpha unique.\n\n| H1 | H2 |\n| --- | --- |\n| 0 | 0 |\n\n| K1 | K2 |\n| --- | --- |\n| 0 | 0 |\n\n| M1 | M2 |\n| --- | --- |\n| 0 | z |\n\nBeta unique.\n\nGamma unique.\n",
		upload: "Beta unique.\n\n| H1 | H2 | H3 |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n\n| K1 | K2 | K3 |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n\nGamma unique.\n\nAlpha unique.\n",
		stands: map[string]string{"0": "4", "1": "1", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0": "1/0", "1/1/0/0": "1/1/1/0", "1/1/0": "1/1/1", "1/1/1/0": "1/1/2/0", "1/1/1": "1/1/2", "1/1": "1/1", "2": "2", "2/0/0/0": "2/0/0/0", "2/0/0": "2/0/0", "2/0/1/0": "2/0/1/0", "2/0/1": "2/0/1", "2/0": "2/0", "2/1/0/0": "2/1/1/0", "2/1/0": "2/1/1", "2/1/1/0": "2/1/2/0", "2/1/1": "2/1/2", "2/1": "2/1", "4": "0", "5": "3"},
	},
	{
		name:   "three edited table rows whose unique cells rotate, so that the rows taken in turn keep as many in place",
		live:   "| X | Y |\n| --- | --- |\n| Alpha | Bravo |\n| Charlie | Delta |\n| Echo | Foxtrot |\n",
		upload: "| X | Y |\n| --- | --- |\n| Alpha | Foxtrot |\n| Bravo | Charlie |\n| Delta | Echo |\n",
		stands: map[string]string{"0/0/0/0": "0/0/0/0", "0/0/0": "0/0/0", "0/0/1/0": "0/0/1/0", "0/0/1": "0/0/1", "0/0": "0/0", "0/1/0/0": "0/1/0/0", "0/1/0": "0/1/0", "0/1/1/0": "0/2/0/0", "0/1/1": "0/2/0", "0/2/0/0": "0/2/1/0", "0/2/0": "0/2/1", "0/2/1/0": "0/3/0/0", "0/2/1": "0/3/0", "0/3/0/0": "0/3/1/0", "0/3/0": "0/3/1", "0/3/1/0": "0/1/1/0", "0/3/1": "0/1/1", "0": "0"},
	},
	{
		name:   "two edited table rows that may trade places, an unchanged cell moved from the second row to the first",
		live:   "Unique words 18 stand here.\n\n- 0\n\n  Unique words 19 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 0 | 1 |\n| 1 | 0 | 1 |\n\nUnique words 20 stand here.\n",
		upload: "Unique words 18 stand here.\n\n- 0\n\n  Unique words 19 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 0 | 1 |\n\nUnique words 20 stand here.\n\n1\n",
		stands: map[string]string{"0": "0", "1/0/0": "1/0/0", "1/0/1": "1/0/1", "1/0": "1/0", "1": "1", "2/0/0/0": "2/0/0/0", "2/0/0": "2/0/0", "2/0/1/0": "2/0/1/0", "2/0/1": "2/0/1", "2/0/2/0": "2/0/2/0", "2/0/2": "2/0/2", "2/0": "2/0", "2/2/0/0": "2/1/0/0", "2/2/0": "2/1/0", "2": "2", "3": "3"},
	},
	{
		name:   "two counts each edited in two list items past what their surplus leaves over",
		live:   "Alpha unique.\n\n- 0\n\n  x\n- 0\n\n  y\n\nGamma unique.\n\n- 9\n\n  v\n- 9\n\n  w\n\nBeta unique.\n",
		upload: "Beta unique.\n\n- 1\n\n  x\n- 2\n\n  y\n\n0\n\nGamma unique.\n\n- 8\n\n  v\n- 7\n\n  w\n\n9\n\nAlpha unique.\n",
		stands: map[string]string{"0": "6", "1": "1", "1/0/1": "1/0/1", "1/0": "1/0", "1/1/1": "1/1/1", "1/1": "1/1", "2": "3", "3": "4", "3/0/1": "4/0/1", "3/0": "4/0", "3/1/1": "4/1/1", "3/1": "4/1", "4": "0"},
	},
	{
		name:   "a count that binds again once its cells are capped",
		live:   "Alpha unique.\n\n| A | B |\n| --- | --- |\n| 0 | 0 |\n\n- 0\n\n  x\n- 0\n\n  y\n\nBeta unique.\n",
		upload: "Beta unique.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 0 |\n\n- 1\n\n  x\n- 2\n\n  y\n\n0\n\nAlpha unique.\n",
		stands: map[string]string{"0": "4", "1": "1", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0": "1/0", "1/1": "1/1", "2": "2", "2/0/1": "2/0/1", "2/0": "2/0", "2/1/1": "2/1/1", "2/1": "2/1", "3": "0"},
	},
	{
		name:   "an item copied to the end of a list that holds two equal items",
		live:   "1. Unique seven.\n2. TBD.\n3. Unique eight.\n4. Note nine.\n5. Note ten.\n6. Status: open.\n7. TBD.\n",
		upload: "1. Unique seven.\n2. TBD.\n3. Unique eight.\n4. Note ten.\n5. Status: open.\n6. TBD.\n7. Unique seven.\n",
		stands: map[string]string{"0/0/0": "0/0/0", "0/0": "0/0", "0/1/0": "0/1/0", "0/1": "0/1", "0/2/0": "0/2/0", "0/2": "0/2", "0/4/0": "0/3/0", "0/4": "0/3", "0/5/0": "0/4/0", "0/5": "0/4", "0/6/0": "0/5/0", "0/6": "0/5", "0": "0"},
	},
	{
		name:   "two pairs of equal paragraphs that trade places, each pair moved by one best reading",
		live:   "S.\n\nS.\n\nT.\n\nT.\n",
		upload: "T.\n\nT.\n\nS.\n\nS.\n",
		stands: map[string]string{},
	},
	{
		name:   "two tables of one header each edited in place, the second as good an edit of the first's upload alone",
		live:   "U.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 2 |\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 0 |\n\nV.\n",
		upload: "U.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 1 |\n\n1\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 1 | 0 |\n\nV.\n",
		stands: map[string]string{"0": "0", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0/2/0": "1/0/2/0", "1/0/2": "1/0/2", "1/0": "1/0", "1/1/0/0": "1/1/0/0", "1/1/0": "1/1/0", "1/1": "1/1", "1": "1", "2/0/0/0": "3/0/0/0", "2/0/0": "3/0/0", "2/0/1/0": "3/0/1/0", "2/0/1": "3/0/1", "2/0/2/0": "3/0/2/0", "2/0/2": "3/0/2", "2/0": "3/0", "2/1/0/0": "3/1/0/0", "2/1/0": "3/1/0", "2/1/1/0": "3/1/1/0", "2/1/1": "3/1/1", "2/1/2/0": "3/1/2/0", "2/1/2": "3/1/2", "2/1": "3/1", "2": "3", "3": "4"},
	},
	{
		name:   "a list of counts, two edited, a copy of each edited count's item kept whole on both sides",
		live:   "Unique words 1 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 0 |\n| 0 | 1 | 2 |\n\n- 0\n\n  Unique words 2 stand here.\n\n- 1\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 1\n\n  Unique words 5 stand here.\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n- 2\n\n  Unique words 8 stand here.\n\nUnique words 9 stand here.\n",
		upload: "Unique words 1 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 1 | 0 |\n| 0 | 2 | 2 |\n\n1\n\n- 0\n\n  Unique words 2 stand here.\n\n- 1\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 2\n\n  Unique words 5 stand here.\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n- 0\n\n  Unique words 8 stand here.\n\nUnique words 9 stand here.\n",
		stands: map[string]string{"0": "0", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0/2/0": "1/0/2/0", "1/0/2": "1/0/2", "1/0": "1/0", "1/1/1/0": "1/1/1/0", "1/1/1": "1/1/1", "1/1/2/0": "1/1/2/0", "1/1/2": "1/1/2", "1/1": "1/1", "1/2/0/0": "1/2/0/0", "1/2/0": "1/2/0", "1/2": "1/2", "1": "1", "2/0/0": "3/0/0", "2/0/1": "3/0/1", "2/0": "3/0", "2/1/0": "3/1/0", "2/1/1": "3/1/1", "2/1": "3/1", "2/2/0": "3/2/0", "2/2/1": "3/2/1", "2/2": "3/2", "2/3/1": "3/3/1", "2/3": "3/3", "2/4/0": "3/4/0", "2/4/1": "3/4/1", "2/4": "3/4", "2/5/0": "3/5/0", "2/5/1": "3/5/1", "2/5": "3/5", "2/6/0": "3/3/0", "2/6/1": "3/6/1", "2/6": "3/6", "2": "3", "3": "4"},
	},
	{
		name:   "a cell moved from an edited table into another, whose rows repeat, as good kept either way of two",
		live:   "Unique words 12 stand here.\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n\n| A | B |\n| --- | --- |\n| 2 | 1 |\n| 2 | 1 |\n| 0 | 1 |\n\nUnique words 13 stand here.\n",
		upload: "Unique words 12 stand here.\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n\n| A | B |\n| --- | --- |\n| 0 | 1 |\n| 2 | 1 |\n| 0 | 1 |\n\n0\n\n1\n\nUnique words 13 stand here.\n",
		stands: map[string]string{"0": "0", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0": "1/0", "1/1/1/0": "2/1/0/0", "1/1/1": "2/1/0", "1/1": "1/1", "1": "1", "2/0/0/0": "2/0/0/0", "2/0/0": "2/0/0", "2/0/1/0": "2/0/1/0", "2/0/1": "2/0/1", "2/0": "2/0", "2/3/0/0": "2/3/0/0", "2/3/0": "2/3/0", "2/3/1/0": "2/3/1/0", "2/3/1": "2/3/1", "2/3": "2/3", "2": "2", "3": "5"},
	},
	{
		name:   "a cell edited in a table row whose rows the loose readings may cross, which the edited ones keep in order",
		live:   "Unique words 3 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 2 |\n| 0 | 1 | 2 |\n| 2 | 0 | 2 |\n\n- 0\n\n  Unique words 4 stand here.\n\nUnique words 5 stand here.\n",
		upload: "0\n\nUnique words 3 stand here.\n\n0\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 0 |\n| 2 | 1 | 2 |\n| 2 | 0 | 1 |\n\n- 0\n\n  Unique words 4 stand here.\n\nUnique words 5 stand here.\n",
		stands: map[string]string{"0": "1", "1/0/0/0": "3/0/0/0", "1/0/0": "3/0/0", "1/0/1/0": "3/0/1/0", "1/0/1": "3/0/1", "1/0/2/0": "3/0/2/0", "1/0/2": "3/0/2", "1/0": "3/0", "1/1/0/0": "3/1/0/0", "1/1/0": "3/1/0", "1/1/1/0": "3/1/1/0", "1/1/1": "3/1/1", "1/1": "3/1", "1/2": "3/2", "1/3": "3/3", "1": "3", "2/0/0": "4/0/0", "2/0/1": "4/0/1", "2/0": "4/0", "2": "4", "3": "5"},
	},
	{
		name:   "a count list item copied whole on both sides beside an edited one, the count's other copies in a table",
		live:   "Unique words 4 stand here.\n\n- 2\n\n  Unique words 5 stand here.\n\n- 1\n\n  Unique words 6 stand here.\n\n- 0\n\n  Unique words 7 stand here.\n\n- 1\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 1 | 1 |\n\nUnique words 9 stand here.\n",
		upload: "Unique words 4 stand here.\n\n1\n\n- 0\n\n  Unique words 5 stand here.\n\n- 0\n\n  Unique words 6 stand here.\n\n- 0\n\n  Unique words 7 stand here.\n\n- 1\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 2 |\n| 1 | 1 | 1 |\n\nUnique words 9 stand here.\n",
		stands: map[string]string{"0": "0", "1/0/0": "2/0/0", "1/0/1": "2/0/1", "1/0": "2/0", "1/1/0": "1", "1/1/1": "2/1/1", "1/1": "2/1", "1/2/0": "2/2/0", "1/2/1": "2/2/1", "1/2": "2/2", "1/3/0": "2/3/0", "1/3/1": "2/3/1", "1/3": "2/3", "1": "2", "2/0/0/0": "3/0/0/0", "2/0/0": "3/0/0", "2/0/1/0": "3/0/1/0", "2/0/1": "3/0/1", "2/0/2/0": "3/0/2/0", "2/0/2": "3/0/2", "2/0": "3/0", "2/1/0/0": "3/1/0/0", "2/1/0": "3/1/0", "2/1": "3/1", "2/2": "3/2", "2": "3", "3": "4"},
	},
	{
		name:   "a cell moved between two edited tables whose last rows repeat",
		live:   "Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n- 1\n\n  Unique words 8 stand here.\n- 2\n\n  Unique words 9 stand here.\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n| 0 | 2 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n\n| A | B |\n| --- | --- |\n| 2 | 1 |\n| 0 | 1 |\n| 2 | 1 |\n\nUnique words 10 stand here.\n",
		upload: "Unique words 6 stand here.\n\n1\n\n- 1\n\n  Unique words 7 stand here.\n- 0\n\n  Unique words 8 stand here.\n- 2\n\n  Unique words 9 stand here.\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n| 0 | 2 |\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 1 |\n| 0 | 1 |\n| 0 | 1 |\n\nUnique words 10 stand here.\n",
		stands: map[string]string{"0": "0", "1/0/0": "2/0/0", "1/0/1": "2/0/1", "1/0": "2/0", "1/1/1": "2/1/1", "1/1": "2/1", "1/2/0": "2/2/0", "1/2/1": "2/2/1", "1/2": "2/2", "1": "2", "2/0/0/0": "3/0/0/0", "2/0/0": "3/0/0", "2/0/1/0": "3/0/1/0", "2/0/1": "3/0/1", "2/0": "3/0", "2/1/0/0": "3/1/0/0", "2/1/0": "3/1/0", "2/1/1/0": "3/1/1/0", "2/1/1": "3/1/1", "2/1": "3/1", "2/2/0/0": "3/2/0/0", "2/2/0": "3/2/0", "2/2/1/0": "3/2/1/0", "2/2/1": "3/2/1", "2/2": "3/2", "2": "3", "3/0/0/0": "4/0/0/0", "3/0/0": "4/0/0", "3/0/1/0": "4/0/1/0", "3/0/1": "4/0/1", "3/0": "4/0", "3/1": "4/1", "3": "4", "4/0/0/0": "5/0/0/0", "4/0/0": "5/0/0", "4/0/1/0": "5/0/1/0", "4/0/1": "5/0/1", "4/0": "5/0", "4/1/0/0": "5/1/0/0", "4/1/0": "5/1/0", "4/1/1/0": "5/1/1/0", "4/1/1": "5/1/1", "4/1": "5/1", "4/3/0/0": "4/1/1/0", "4/3/0": "4/1/1", "4": "5", "5": "6"},
	},
	{
		name:   "a table header repeated in a second edited table, kept in place by every reading",
		live:   "Unique words 9 stand here.\n\n| A | B |\n| --- | --- |\n| 1 | 0 |\n| 2 | 0 |\n| 1 | 0 |\n\n| A | B |\n| --- | --- |\n| 2 | 1 |\n\n- 2\n\n  Unique words 10 stand here.\n- 2\n\n  Unique words 11 stand here.\n- 1\n\n  Unique words 12 stand here.\n\nUnique words 13 stand here.\n",
		upload: "Unique words 9 stand here.\n\n| A | B |\n| --- | --- |\n| 1 | 0 |\n| 2 | 0 |\n| 0 | 0 |\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n\n- 2\n\n  Unique words 10 stand here.\n- 2\n\n  Unique words 11 stand here.\n- 1\n\n  Unique words 12 stand here.\n\nUnique words 13 stand here.\n\n2\n",
		stands: map[string]string{"0": "0", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0": "1/0", "1/1/0/0": "1/1/0/0", "1/1/0": "1/1/0", "1/1/1/0": "1/1/1/0", "1/1/1": "1/1/1", "1/1": "1/1", "1/2/0/0": "1/2/0/0", "1/2/0": "1/2/0", "1/2/1/0": "1/2/1/0", "1/2/1": "1/2/1", "1/2": "1/2", "1/3": "1/3", "1": "1", "2/0/0/0": "2/0/0/0", "2/0/0": "2/0/0", "2/0/1/0": "2/0/1/0", "2/0/1": "2/0/1", "2/0": "2/0", "2/1/0/0": "2/1/0/0", "2/1/0": "2/1/0", "2/1/1/0": "2/1/1/0", "2/1/1": "2/1/1", "2/1": "2/1", "2": "2", "3/0/0": "3/0/0", "3/0/1": "3/0/1", "3/0": "3/0", "3/1/0": "3/1/0", "3/1/1": "3/1/1", "3/1": "3/1", "3/2/0": "3/2/0", "3/2/1": "3/2/1", "3/2": "3/2", "3": "3", "4": "4"},
	},
	{
		name:   "a list item's count edited in place where a cell's copy of it could be the one kept at a pasted copy instead",
		live:   "Unique words 2 stand here.\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n| 0 | 2 |\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 1 |\n\n- 0\n\n  Unique words 3 stand here.\n\nUnique words 4 stand here.\n",
		upload: "Unique words 2 stand here.\n\n0\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n| 2 | 1 |\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 1 |\n\n- 1\n\n  Unique words 3 stand here.\n\n2\n\nUnique words 4 stand here.\n",
		stands: map[string]string{"0": "0", "1/0/0/0": "2/0/0/0", "1/0/0": "2/0/0", "1/0/1/0": "2/0/1/0", "1/0/1": "2/0/1", "1/0": "2/0", "1/1/0/0": "2/1/0/0", "1/1/0": "2/1/0", "1/1/1/0": "2/1/1/0", "1/1/1": "2/1/1", "1/1": "2/1", "1/2/1/0": "2/2/0/0", "1/2/1": "2/2/0", "1/2": "2/2", "1": "2", "2/0/0/0": "3/0/0/0", "2/0/0": "3/0/0", "2/0/1/0": "3/0/1/0", "2/0/1": "3/0/1", "2/0/2/0": "3/0/2/0", "2/0/2": "3/0/2", "2/0": "3/0", "2/1/0/0": "3/1/0/0", "2/1/0": "3/1/0", "2/1/1/0": "3/1/1/0", "2/1/1": "3/1/1", "2/1/2/0": "3/1/2/0", "2/1/2": "3/1/2", "2/1": "3/1", "2": "3", "3/0/1": "4/0/1", "3/0": "4/0", "3": "4", "4": "6"},
	},
	{
		name:   "a cell's count paragraph that an edited reading moves into the next cell, whose own moves out to a pasted copy",
		live:   "Unique words 7 stand here.\n\n- 0\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 0 | 1 |\n\n- 1\n\n  Unique words 9 stand here.\n- 0\n\n  Unique words 10 stand here.\n\nUnique words 11 stand here.\n",
		upload: "0\n\nUnique words 7 stand here.\n\n- 0\n\n  Unique words 8 stand here.\n\n0\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 2 | 2 |\n\n- 2\n\n  Unique words 9 stand here.\n- 0\n\n  Unique words 10 stand here.\n\nUnique words 11 stand here.\n",
		stands: map[string]string{"0": "1", "1/0/0": "2/0/0", "1/0/1": "2/0/1", "1/0": "2/0", "1": "2", "2/0/0/0": "4/0/0/0", "2/0/0": "4/0/0", "2/0/1/0": "4/0/1/0", "2/0/1": "4/0/1", "2/0/2/0": "4/0/2/0", "2/0/2": "4/0/2", "2/0": "4/0", "2/1": "4/1", "2": "4", "3/0/0": "5/0/0", "3/0/1": "5/0/1", "3/0": "5/0", "3/1/0": "5/1/0", "3/1/1": "5/1/1", "3/1": "5/1", "3": "5", "4": "6"},
	},
	{
		name:   "a count cell every reading edits in order beside cells that repeat",
		live:   "Unique words 5 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 2 |\n| 1 | 0 | 2 |\n\n- 2\n\n  Unique words 6 stand here.\n\n- 0\n\n  Unique words 7 stand here.\n\nUnique words 8 stand here.\n",
		upload: "Unique words 5 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 2 |\n| 1 | 0 | 2 |\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n1\n\nUnique words 8 stand here.\n",
		stands: map[string]string{"0": "0", "1/0/0/0": "1/0/0/0", "1/0/0": "1/0/0", "1/0/1/0": "1/0/1/0", "1/0/1": "1/0/1", "1/0/2/0": "1/0/2/0", "1/0/2": "1/0/2", "1/0": "1/0", "1/1": "1/1", "1/2/0/0": "1/2/0/0", "1/2/0": "1/2/0", "1/2/1/0": "1/2/1/0", "1/2/1": "1/2/1", "1/2/2/0": "1/2/2/0", "1/2/2": "1/2/2", "1/2": "1/2", "1": "1", "2/0/1": "2/0/1", "2/0": "2/0", "2/1/1": "2/1/1", "2/1": "2/1", "2": "2", "3": "4"},
	},
	{
		name:   "two tables of one run, the first copied and the copy's twin edited, which the readings with the free order match in any order",
		live:   "Alpha.\n\n| Ay | Bee |\n| --- | --- |\n| Zero | One |\n\n| Ay | Bee |\n| --- | --- |\n| One | Two |\n\nBeta.\n",
		upload: "Alpha.\n\n| Ay | Bee |\n| --- | --- |\n| Zero | One |\n\n| Ay | Bee |\n| --- | --- |\n| Zero | One |\n\n| Ay | Bee |\n| --- | --- |\n| One | Zero |\n\nBeta.\n",
		stands: map[string]string{"0": "0", "3": "4"},
	},
	{
		name:   "two equal items edited apart, each keeping its paragraph, which the loose readings trade at equal rank",
		live:   "- x\n- x\n",
		upload: "- x\n\n  y\n- x\n\n  z\n",
		stands: map[string]string{"0": "0"},
	},
}

func TestAnUploadedBlockStandsForALiveBlockOnlyWhereNoOtherCould(t *testing.T) {
	t.Parallel()
	for _, test := range standInRows {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			live, err := Parse(test.live)
			if err != nil {
				t.Fatalf("parse the live document: %v", err)
			}
			for block, path := range blockPaths(live) {
				if slices.Contains(test.outside, path) {
					block.Attrs.carried = carriedAttrs{"outside": "a browser's value"}
				}
			}
			next := &Node{Type: "doc"}
			var aligned *StandIns
			if test.noBlocks {
				aligned, err = carryBlockIDs(next, live, nil)
			} else {
				next, aligned, _, err = parseForWriteHolding(test.upload, live, live, true, "", dropLeadingMark, NewWriteBudget(), nil)
			}
			if err != nil {
				t.Fatalf("parse the upload: %v", err)
			}
			found, err := aligned.In(live, next)
			if err != nil {
				t.Fatalf("the parse's stand-ins: %v", err)
			}
			livePaths, nextPaths := blockPaths(live), blockPaths(next)
			stands := map[string]string{}
			for block, stand := range found {
				livePath, known := livePaths[block]
				nextPath, uploaded := nextPaths[stand]
				if !known || !uploaded {
					t.Fatalf("a stand-in names a node of neither document: %s for %s", stand.Type, block.Type)
				}
				stands[livePath] = nextPath
			}
			if !maps.Equal(stands, test.stands) {
				t.Errorf("the blocks standing in are %v, want %v", standInPaths(stands), standInPaths(test.stands))
			}
			if !test.noBlocks {
				unstamped, err := parseUnstamped(test.upload, NewWriteBudget())
				if err != nil {
					t.Fatalf("parse the upload: %v", err)
				}
				compared := stripAnchorMarksShared(live)
				comparedNext := stripAnchorMarksShared(unstamped)
				written := writtenBlockIDs(unstamped)
				if failure, _ := theWholeSearchAgrees(compared, comparedNext, written, alignForTest(compared, comparedNext, written, alignBudget)); failure != "" {
					t.Errorf("the search's pools and bounds change its answer: %s", failure)
				}
			}
		})
	}
}

func TestAnUploadedBlockHoldsItsLiveContentButForWhatNoMarkdownWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, upload string
		outside            bool
		unchanged          bool
	}{
		{name: "the same words and link", live: "Q and [Q](https://q.example)\n", upload: "Q and [Q](https://q.example)\n", unchanged: true},
		{name: "the same words and link, a value outside the schema on the block and the link", live: "Q and [Q](https://q.example)\n", upload: "Q and [Q](https://q.example)\n", outside: true, unchanged: true},
		{name: "other words beside a value outside the schema", live: "Q and [Q](https://q.example)\n", upload: "Q or [Q](https://q.example)\n", outside: true},
		{name: "a link to another place beside a value outside the schema", live: "Q and [Q](https://q.example)\n", upload: "Q and [Q](https://r.example)\n", outside: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, err := Parse(row.live)
			if err != nil {
				t.Fatalf("parse the live document: %v", err)
			}
			next, err := parseUnstamped(row.upload, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse the upload: %v", err)
			}
			block := live.Children[0]
			if row.outside {
				block.Attrs.carried = carriedAttrs{"outside": "a browser's value"}
				marks := 0
				for _, child := range block.Children {
					for at := range child.Marks {
						child.Marks[at].Attrs.carried = carriedAttrs{"outside": "a browser's value"}
						marks++
					}
				}
				if marks == 0 {
					t.Fatal("the live block holds no mark to give a value outside the schema")
				}
			}
			if got := UnchangedUploadedBlock(next.Children[0], block); got != row.unchanged {
				t.Errorf("UnchangedUploadedBlock = %t, want %t", got, row.unchanged)
			}
		})
	}
}

func standInPaths(stands map[string]string) string {
	pairs := make([]string, 0, len(stands))
	for live, next := range stands {
		pairs = append(pairs, live+"="+next)
	}
	slices.Sort(pairs)
	return "[" + strings.Join(pairs, " ") + "]"
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestThePairingOfAnUploadGrowsWithTheDocumentNotItsSquare(t *testing.T) {
	document := func(paragraphs int, first, last string) string {
		var markdown strings.Builder
		markdown.WriteString(first + "\n\n")
		for range paragraphs {
			markdown.WriteString("Same paragraph.\n\n")
		}
		markdown.WriteString(last + "\n")
		return markdown.String()
	}
	allocated := func(paragraphs int) uint64 {
		live, err := Parse(document(paragraphs, "Start unique.", "End unique."))
		if err != nil {
			t.Fatal(err)
		}
		next, err := parseUnstamped(document(paragraphs, "End unique.", "Start unique."), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		if _, err := carryBlockIDs(next, live, writtenBlockIDs(next)); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		last := len(live.Children) - 1
		for index := 1; index < last; index++ {
			if got, want := next.Children[index].ID(), live.Children[index].ID(); got != want {
				t.Fatalf("paragraph %d of %d has id %q, want live's %q", index, paragraphs, got, want)
			}
		}
		if next.Children[0].ID() != live.Children[last].ID() || next.Children[last].ID() != live.Children[0].ID() {
			t.Fatalf("the swapped ends hold %q and %q, want live's %q and %q",
				next.Children[0].ID(), next.Children[last].ID(), live.Children[last].ID(), live.Children[0].ID())
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	small, large := allocated(3_000), allocated(6_000)
	t.Logf("the pairing allocates %d bytes for 3,000 paragraphs and %d for 6,000", small, large)
	if large > 64<<20 {
		t.Errorf("the pairing of 6,000 paragraphs allocates %d bytes, want at most 64 MiB", large)
	}
	if large > 3*small {
		t.Errorf("the pairing allocates %d bytes for 6,000 paragraphs and %d for 3,000, want it to grow with their count, not its square", large, small)
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestTheStandInsOfAnUploadGrowWithTheBlocksAMovePassesNotTheirSquare(t *testing.T) {
	allocated := func(moved int) uint64 {
		var liveText, nextText strings.Builder
		liveText.WriteString("Same words.\n\nSame words.\n\n")
		nextText.WriteString("Same words.\n\nMoved words.\n\nSame words.\n\n")
		for at := range moved {
			fmt.Fprintf(&liveText, "Unique words %d.\n\n", at)
			fmt.Fprintf(&nextText, "Unique words %d.\n\n", at)
		}
		liveText.WriteString("Moved words.\n\nSame words.\n\nSame words.\n")
		nextText.WriteString("Same words.\n\nSame words.\n")
		live, err := Parse(liveText.String())
		if err != nil {
			t.Fatal(err)
		}
		next, err := parseUnstamped(nextText.String(), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := alignForTest(live, next, nil, alignBudget)
		runtime.ReadMemStats(&after)
		if got.fellBack {
			t.Fatalf("the upload of %d moved-past paragraphs fell back, having charged %d", moved, got.charged)
		}
		for at, held := range live.Children[2 : 3+moved] {
			want := next.Children[3+at]
			if at == moved {
				want = next.Children[1]
			}
			if pair, ok := got.pairs[held]; !ok || pair.next != want || !pair.standsIn {
				t.Fatalf("live %q does not stand in for its uploaded copy", held.Children[0].Text)
			}
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	small, large := allocated(1_000), allocated(4_000)
	t.Logf("the pairing allocates %d bytes for 1,000 crossed paragraphs and %d for 4,000", small, large)
	if large > 8*small {
		t.Errorf("the pairing allocates %d bytes for 4,000 crossed paragraphs and %d for 1,000, want it to grow with their count, not its square", large, small)
	}
}

func asUploadedCopy(parsed *Node) *Node {
	uploaded := StripAnchorMarks(parsed)
	StripServerOwnedAttrs(uploaded)
	return uploaded
}

func TestABlockOfAWholeContentUniqueInBothTextsKeepsItsIDAtEveryBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, upload  string
		outside, unique, at int
		stands              map[int]int
	}{
		{name: "TBD. holding a value, X. and TBD. uploaded as TBD. and X.", live: "TBD.\n\nX.\n\nTBD.\n", upload: "TBD.\n\nX.\n",
			outside: 0, unique: 2, at: 0, stands: map[int]int{0: 0, 1: 1}},
		{name: "TBD. holding a value and TBD. uploaded as TBD.", live: "TBD.\n\nTBD.\n", upload: "TBD.\n",
			outside: 0, unique: 1, at: 0, stands: map[int]int{}},
		{name: "One., Two. and Two. holding a value uploaded as One., See. and Two.", live: "One.\n\nTwo.\n\nTwo.\n", upload: "One.\n\nSee.\n\nTwo.\n",
			outside: 2, unique: 1, at: 2, stands: map[int]int{0: 0}},
	} {
		for _, budget := range []int{alignBudget, 0} {
			t.Run(fmt.Sprintf("%s, at budget %d", row.name, budget), func(t *testing.T) {
				t.Parallel()
				live, err := Parse(row.live)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(live)
				live.Children[row.outside].Attrs.carried = carriedAttrs{"outside": "a browser's value"}
				next, err := parseUnstamped(row.upload, NewWriteBudget())
				if err != nil {
					t.Fatal(err)
				}
				aligned, err := carryBlockIDsWithin(next, live, writtenBlockIDs(next), budget)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(next)
				if got, want := next.Children[row.at].ID(), live.Children[row.unique].ID(); got != want {
					t.Errorf("uploaded block %d holds %q, want live block %d's %q", row.at, got, row.unique, want)
				}
				if budget != alignBudget {
					return
				}
				stands, err := aligned.In(live, next)
				if err != nil {
					t.Fatal(err)
				}
				got := map[int]int{}
				for held, stand := range stands {
					got[slices.Index(live.Children, held)] = slices.Index(next.Children, stand)
				}
				if !maps.Equal(got, row.stands) {
					t.Errorf("the stand-ins are %v, want %v", got, row.stands)
				}
			})
		}
	}
}

func TestTheParseAnswersTheStandInsOfItsOwnAlignment(t *testing.T) {
	t.Parallel()
	for _, row := range alignStandRows() {
		t.Run(row.name, func(t *testing.T) {
			_, _, live, _ := liveMarkdown(t, row.live)
			parsed, aligned, _, err := ParseWritten(row.upload, live)
			if err != nil {
				t.Fatalf("ParseWritten: %v", err)
			}
			uploaded := asUploadedCopy(parsed)
			stands, err := aligned.In(live, uploaded)
			if err != nil {
				t.Fatalf("the parse's stand-ins in the uploaded copy: %v", err)
			}
			got := alignStandPaths(live, uploaded, stands)
			if !maps.Equal(got, row.stands) {
				t.Errorf("the parse's stand-ins are %v, want %v", standInPaths(got), standInPaths(row.stands))
			}
		})
	}
}

func TestTheParsesStandInsRefuseATreeWhoseBlocksStandElsewhere(t *testing.T) {
	t.Parallel()
	_, _, live, _ := liveMarkdown(t, "Intro words.\n\n- item one\n- item two\n\nOutro words.\n")
	parsed, aligned, _, err := ParseWritten("Intro words.\n\n- item one\n- item three\n\nOutro words.\n", live)
	if err != nil {
		t.Fatalf("ParseWritten: %v", err)
	}
	if stands, err := aligned.In(live, asUploadedCopy(parsed)); err != nil || len(stands) == 0 {
		t.Fatalf("the stand-ins in a copy of the parsed tree are %d, refused: %v; want each block's", len(stands), err)
	}
	for _, test := range []struct {
		name string
		in   func() (map[*Node]*Node, error)
	}{
		{"a copy missing its last block", func() (map[*Node]*Node, error) {
			uploaded := asUploadedCopy(parsed)
			uploaded.Children = uploaded.Children[:len(uploaded.Children)-1]
			return aligned.In(live, uploaded)
		}},
		{"a copy holding a paragraph where the parse put the list", func() (map[*Node]*Node, error) {
			uploaded := asUploadedCopy(parsed)
			uploaded.Children[1] = &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Other."}}}
			return aligned.In(live, uploaded)
		}},
		{"a copy whose list holds an item more", func() (map[*Node]*Node, error) {
			uploaded := asUploadedCopy(parsed)
			list := uploaded.Children[1]
			list.Children = append(list.Children, cloneNode(list.Children[0]))
			return aligned.In(live, uploaded)
		}},
		{"a live document other than the one the parse aligned", func() (map[*Node]*Node, error) {
			return aligned.In(cloneNode(live), asUploadedCopy(parsed))
		}},
		{"no live document", func() (map[*Node]*Node, error) {
			return aligned.In(nil, asUploadedCopy(parsed))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if stands, err := test.in(); err == nil {
				t.Errorf("the stand-ins were read as %d blocks, want a refusal", len(stands))
			}
		})
	}
	fresh, none, _, err := ParseWritten("Intro words.\n", nil)
	if err != nil {
		t.Fatalf("ParseWritten: %v", err)
	}
	if stands, err := none.In(nil, asUploadedCopy(fresh)); err != nil || len(stands) != 0 {
		t.Errorf("a parse over no live document reads %d stand-ins, refused: %v; want none", len(stands), err)
	}
	if _, err := none.In(live, asUploadedCopy(fresh)); err == nil {
		t.Error("a parse over no live document reads stand-ins for a live one, want a refusal")
	}
}

func TestAnUploadSupplyingAnAnchorSpanKeepsTheOriginalParagraphsIDAndStandIn(t *testing.T) {
	t.Parallel()
	const liveMD = "# Original\n\nred Q\n\n# Copies\n"
	for _, row := range []struct {
		name   string
		upload string
	}{
		{
			name:   "comment span",
			upload: "# Original\n\nred <span data-proof=\"comment\" data-id=\"c1\" data-by=\"user:x\">Q</span>\n\n# Copies\n\nred Q\n",
		},
		{
			name:   "suggestion span",
			upload: "# Original\n\nred <span data-proof=\"suggestion\" data-id=\"s1\" data-by=\"user:x\" data-kind=\"replace\">Q</span>\n\n# Copies\n\nred Q\n",
		},
		{
			name:   "ask span",
			upload: "# Original\n\nred <span data-dispatch=\"ask\" data-id=\"a1\" data-by=\"user:x\">Q</span>\n\n# Copies\n\nred Q\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, _, live, _ := liveMarkdown(t, liveMD)
			if stripAnchorMarksShared(live) != live {
				t.Fatal("stripAnchorMarksShared cloned a live document that holds no anchor marks")
			}
			parsed, aligned, _, err := ParseWritten(row.upload, live)
			if err != nil {
				t.Fatalf("ParseWritten: %v", err)
			}
			if stripAnchorMarksShared(parsed) == parsed {
				t.Fatal("stripAnchorMarksShared returned the marked upload node unchanged")
			}
			if len(parsed.Children) != 4 {
				t.Fatalf("parsed upload holds %d blocks, want 4", len(parsed.Children))
			}
			for index := range 3 {
				if got, want := parsed.Children[index].ID(), live.Children[index].ID(); got != want {
					t.Errorf("block %d has id %q, want live id %q", index, got, want)
				}
			}
			copyID := parsed.Children[3].ID()
			if copyID == "" {
				t.Fatal("the inserted copy holds no id, want a fresh id")
			}
			for index, held := range live.Children {
				if copyID == held.ID() {
					t.Errorf("the inserted copy took live block %d's id %q, want a fresh id", index, copyID)
				}
			}
			uploaded := asUploadedCopy(parsed)
			stands, err := aligned.In(live, uploaded)
			if err != nil {
				t.Fatalf("the parse's stand-ins: %v", err)
			}
			wantStands := map[string]string{"0": "0", "1": "1", "2": "2"}
			if got := alignStandPaths(live, uploaded, stands); !maps.Equal(got, wantStands) {
				t.Errorf("the parse's stand-ins are %v, want %v", standInPaths(got), standInPaths(wantStands))
			}
			if !UnchangedUploadedBlock(parsed.Children[1], live.Children[1]) {
				t.Error("UnchangedUploadedBlock = false for the marked original paragraph, want true")
			}
		})
	}
}
