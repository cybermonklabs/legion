package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

func checkStoredTaskIDs(t *testing.T, markdown string, layout *Layout) {
	t.Helper()
	ids, err := layout.StoredTaskIDs().IDs()
	var want []string
	var wantErr error
	if strings.Contains(markdown, "plan_task") {
		var blocks []SourceBlock
		blocks, wantErr = VersionSource(markdown)
		for _, block := range blocks {
			if block.Type == "plan_task" && block.SavedID != "" {
				want = append(want, block.SavedID)
			}
		}
	}
	if fmt.Sprint(err) != fmt.Sprint(wantErr) {
		t.Fatalf("stored task refusal = %v, exact stored source = %v", err, wantErr)
	}
	if err == nil && !slices.Equal(slices.Collect(ids), want) {
		t.Fatalf("stored task IDs differ from VersionSource of %q", markdown)
	}
}

func TestStoredTaskIDsOrdinarySpliceMatchesVersionSource(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"Intro.\n\n:::plan_task{#one}\nKeep.\n:::\n\nTail.\n",
		"Intro.\n\n> :::plan_task{#nested}\n> Keep.\n> :::\n\nTail.\n",
		"Intro mentions plan_task.\n\n`:::plan_task` and `:::plan_task{#fake}`.\n\nTail.\n",
		"Intro.\n\n```\n:::plan_task{#fake}\n```\n\nTail.\n",
		"Intro.\n\n\\:::plan_task{#fake}\n\nTail.\n",
		"Intro.\n\n:::plan_task{#same}\nOne.\n:::\n\n:::plan_task{#same}\nTwo.\n:::\n\nTail.\n",
		"\ufeffIntro.\r\n\r\n:::plan_task{#one}\r\nNUL \x00.\r\n:::\r\n\r\nTail.\r\n",
	} {
		for _, measured := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/measured=%t", source, measured), func(t *testing.T) {
				doc, err := Parse(LineFeeds(source))
				if err != nil {
					t.Fatal(err)
				}
				markdown, offsets, layout, err := RenderWithLayout(doc)
				if err != nil {
					t.Fatal(err)
				}
				checkStoredTaskIDs(t, markdown, layout)
				if measured {
					measureLayout(t, markdown, layout, doc)
				}
				last := len(doc.Children) - 1
				next := replaceBlocks(doc, map[int]*Node{last: oneBlock(t, "Changed tail.\n")})
				got, _, updated, ok, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(len(doc.Children), []int{last}), func(index int) (*Node, error) {
					if index != last {
						t.Fatalf("read kept block %d", index)
					}
					return next.Children[index], nil
				})
				if !ok {
					t.Fatalf("ordinary splice declined: %s", cause)
				}
				updated = updated.WithAdmittedStoredTaskIDs()
				checkStoredTaskIDs(t, got, updated)
				checkStoredTaskIDs(t, markdown, layout)
				if len(layout.tasks.blocks) > 0 && unsafe.SliceData(layout.tasks.blocks) != unsafe.SliceData(updated.tasks.blocks) {
					t.Fatal("untouched sparse inventory was copied")
				}
			})
		}
	}
}

func TestStoredTaskIDsDistinguishesMissingAndEmpty(t *testing.T) {
	t.Parallel()
	if _, err := (StoredTaskIDs{}).IDs(); err == nil {
		t.Fatal("missing inventory was accepted as empty")
	}
	for _, markdown := range []string{"", "Ordinary prose.\n", "Literal plan_task prose.\n", ":::unknown{}\nBad.\n:::\n", ":::unknown{}\nplan_task\n:::\n", ":::plan_task\nNo saved ID.\n:::\n"} {
		result := StoredTaskIDsFromText(markdown)
		layout := &Layout{tasks: result.inventory}
		checkStoredTaskIDs(t, markdown, layout)
	}
}

func TestStoredTaskIDsCountsRetainedPayload(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Intro.\n\n:::plan_task{#retained-task}\nKeep.\n:::\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	_, parts := layout.AddedBytesForTest()
	minimum := int(unsafe.Sizeof(storedTaskInventory{})) + cap(layout.tasks.blocks)*int(unsafe.Sizeof(blockTaskIDs{}))
	for _, block := range layout.tasks.blocks {
		minimum += cap(block.ids) * int(unsafe.Sizeof(""))
		for _, id := range block.ids {
			minimum += len(id)
		}
	}
	if layout.tasks.whole != nil {
		minimum += int(unsafe.Sizeof(*layout.tasks.whole)) + cap(layout.tasks.whole.ids)*int(unsafe.Sizeof(""))
		for _, id := range layout.tasks.whole.ids {
			minimum += len(id)
		}
	}
	if parts["stored task identities"] != minimum || minimum <= int(unsafe.Sizeof(storedTaskInventory{})) {
		t.Fatalf("retained task bytes = %d, want %d including payload", parts["stored task identities"], minimum)
	}
}

func TestStoredTaskIDsHoldNoSpareCapacity(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Intro.\n\n:::plan_task{#one}\nOne.\n:::\n\n:::plan_task{#two}\nTwo.\n:::\n\n:::plan_task{#three}\nThree.\n:::\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if held := layout.tasks.blocks; len(held) != 3 || cap(held) != 3 {
		t.Fatalf("whole render holds %d task holders with room for %d, want 3 with room for 3", len(held), cap(held))
	}
	kept := doc.Children
	for _, row := range []struct {
		name     string
		runs     []BlockRun
		children []*Node
		shared   bool
	}{
		{"delete a holder", []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}}, []*Node{kept[0], kept[2], kept[3], kept[4]}, false},
		{"insert a holder", []BlockRun{{Edit: BlockKept, Blocks: 4}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}, []*Node{kept[0], kept[1], kept[2], kept[3], oneBlock(t, ":::plan_task{#four}\nFour.\n:::\n"), kept[4]}, false},
		{"insert prose", []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}}, []*Node{kept[0], kept[1], paragraph("Added."), kept[2], kept[3], kept[4]}, false},
		{"change prose", changedRuns(len(kept), []int{4}), []*Node{kept[0], kept[1], kept[2], kept[3], paragraph("Sail.")}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			next := &Node{Type: "doc", Children: row.children}
			final, _, spliced, ok := layout.Splice(markdown, offsets, row.runs, blocksOf(next))
			if !ok {
				t.Fatal("splice declined")
			}
			want, _, whole, err := RenderWithLayout(next)
			if err != nil || final != want {
				t.Fatalf("splice differs from the whole render: %v", err)
			}
			got, held := spliced.tasks.blocks, whole.tasks.blocks
			if len(got) != len(held) || cap(got) != len(got) || cap(held) != len(held) {
				t.Fatalf("splice holds %d task holders with room for %d, the whole render %d with room for %d", len(got), cap(got), len(held), cap(held))
			}
			if gotBytes, wantBytes := spliced.StoredTaskIDs().AddedBytesForTest(), whole.StoredTaskIDs().AddedBytesForTest(); gotBytes != wantBytes {
				t.Fatalf("splice retains %d task bytes, the whole render %d", gotBytes, wantBytes)
			}
			if shared := unsafe.SliceData(got) == unsafe.SliceData(layout.tasks.blocks); shared != row.shared {
				t.Fatalf("splice shares the old task holders: %t, want %t", shared, row.shared)
			}
		})
	}
	t.Run("stored reader refuses the whole render", func(t *testing.T) {
		code := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("&amp;")}}, Children: []*Node{{Type: "text", Text: "x"}}}
		refusedMarkdown, _, refused, err := RenderWithLayout(&Node{Type: "doc", Children: []*Node{kept[0], kept[1], kept[2], kept[3], code, kept[4]}})
		if err != nil {
			t.Fatal(err)
		}
		_, refusal := refused.StoredTaskIDs().IDs()
		if refused.tasks.whole == nil || !errors.Is(refusal, ErrSchema) || !strings.Contains(refusal.Error(), "backslash escape or a character reference") {
			t.Fatalf("refused whole render retained %v, want the stored reader's code-language refusal", refusal)
		}
		checkStoredTaskIDs(t, refusedMarkdown, refused)
		held := refused.tasks.blocks
		if len(held) != 3 || cap(held) != 3 {
			t.Fatalf("refused whole render holds %d task holders with room for %d, want 3 with room for 3", len(held), cap(held))
		}
		for at, want := range []struct {
			block int32
			id    string
		}{{1, "one"}, {2, "two"}, {3, "three"}} {
			if got := held[at]; got.block != want.block || got.refused || !slices.Equal(got.ids, []string{want.id}) {
				t.Fatalf("refused whole render's task holder %d = %+v, want block %d saving %q", at, got, want.block, want.id)
			}
		}
		without := *refused.tasks
		without.blocks = nil
		counted := refused.StoredTaskIDs().AddedBytesForTest() - (StoredTaskIDs{&without}).AddedBytesForTest()
		if want := 3*int(unsafe.Sizeof(blockTaskIDs{})) + 3*int(unsafe.Sizeof("")) + len("one") + len("two") + len("three"); counted != want {
			t.Fatalf("refused whole render counts %d bytes for its task holders, want %d", counted, want)
		}
	})
}

func TestStoredTaskIDsWholeCorpusMatchesVersionSource(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, doc *Node) {
		t.Helper()
		markdown, _, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		checkStoredTaskIDs(t, markdown, layout)
	}
	for _, fixture := range loadFixtures(t) {
		t.Run(fixture.Name, func(t *testing.T) {
			doc, err := FromJSON(fixture.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			check(t, doc)
		})
	}
	paths, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %d paths, %v", len(paths), err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := Parse(string(source))
			if err != nil {
				return
			}
			check(t, doc)
		})
	}
}

func TestStoredTaskIDsDuplicateDeleteAndReinsert(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Intro.\n\n:::plan_task{#same}\nOne.\n:::\n\n:::plan_task{#same}\nTwo.\n:::\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	original, originalLayout := markdown, layout
	for _, operation := range []struct {
		runs     []BlockRun
		children []*Node
	}{
		{[]BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}}, []*Node{doc.Children[0], doc.Children[2], doc.Children[3]}},
		{[]BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}, []*Node{doc.Children[0], doc.Children[3]}},
		{[]BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}, []*Node{doc.Children[0], doc.Children[1], doc.Children[3]}},
	} {
		next := &Node{Type: "doc", Children: operation.children}
		var ok bool
		var cause string
		markdown, offsets, layout, ok, cause, _ = layout.AgentSplice(markdown, offsets, operation.runs, blocksOf(next))
		if !ok {
			t.Fatalf("duplicate splice declined: %s", cause)
		}
		layout = layout.WithAdmittedStoredTaskIDs()
		checkStoredTaskIDs(t, markdown, layout)
		checkStoredTaskIDs(t, original, originalLayout)
	}
}

func TestStoredTaskIDsExistingGuardsSelectWhole(t *testing.T) {
	t.Parallel()
	task := oneBlock(t, ":::plan_task{#kept}\nKeep.\n:::\n")
	t.Run("stored-only bare opener", func(t *testing.T) {
		doc := document(paragraphOf(narrowedHTML(":::requirement\nBare requirement.\n:::")), cloneNode(task), paragraph("Tail."))
		EnsureBlockIDs(doc)
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VersionSource(markdown); err != nil {
			t.Fatalf("stored reader refused its known bare opener: %v", err)
		}
		if _, err := ParseRendering(markdown); err == nil {
			t.Fatal("block-mode reader admitted the stored-only bare opener")
		}
		next := replaceBlocks(doc, map[int]*Node{2: paragraph("Changed tail.")})
		_, _, _, ok, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(len(doc.Children), []int{2}), blocksOf(next))
		if ok || cause != verbatimTextCause {
			t.Fatalf("bare-opener edit: ok=%t cause=%q, want the existing %q whole path", ok, cause, verbatimTextCause)
		}
		final, _, whole, err := RenderWithLayout(next)
		if err != nil {
			t.Fatal(err)
		}
		checkStoredTaskIDs(t, final, whole)
	})
	t.Run("reader-stage refusal precedes earlier conversion refusal", func(t *testing.T) {
		earlier := ":::plan_task{#bad undeclared=\"value\"}\nEarlier.\n:::\n\n"
		later := strings.Repeat("> ", maxNesting+1) + "Later.\n"
		_, conversion := VersionSource(earlier)
		if !errors.Is(conversion, ErrUnknownElement) {
			t.Fatalf("earlier conversion fixture returned %v", conversion)
		}
		_, refusal := VersionSource(earlier + later)
		var nesting nestingError
		if !errors.As(refusal, &nesting) {
			t.Fatalf("combined source returned %v, want the later parser-stage nesting refusal", refusal)
		}
		checkStoredTaskIDs(t, earlier+later, &Layout{tasks: StoredTaskIDsFromText(earlier + later).inventory})
	})
	t.Run("cumulative padding and last recorded error", func(t *testing.T) {
		two := tablePaddingBomb(225) + "\n" + tablePaddingBomb(225)
		three := two + "\n" + tablePaddingBomb(225) + "\nLiteral plan_task.\n"
		_, second := VersionSource(two + "\nLiteral plan_task.\n")
		_, third := VersionSource(three)
		if !errors.Is(second, ErrTablePadding) || !strings.Contains(second.Error(), "table 2 writes") || !strings.Contains(second.Error(), "100800 cells") {
			t.Fatalf("two-table refusal = %v", second)
		}
		if !errors.Is(third, ErrTablePadding) || !strings.Contains(third.Error(), "table 3 writes") || !strings.Contains(third.Error(), "151200 cells") {
			t.Fatalf("three-table refusal = %v, want the last recorded cumulative refusal", third)
		}
		checkStoredTaskIDs(t, three, &Layout{tasks: StoredTaskIDsFromText(three).inventory})
	})
	t.Run("measured cumulative guard after successful splice", func(t *testing.T) {
		table := func() *Node {
			header := &Node{Type: "table_header_row"}
			for range 145 {
				header.Children = append(header.Children, &Node{Type: "table_header", Children: []*Node{paragraph("h")}})
			}
			result := &Node{Type: "table", Children: []*Node{header}}
			for range 145 {
				result.Children = append(result.Children, &Node{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{paragraph("v")}}}})
			}
			return result
		}
		doc := document(paragraph("Intro."), table(), table(), table(), table(), table(), cloneNode(task), paragraph("Tail."))
		EnsureBlockIDs(doc)
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, markdown, layout, doc)
		if cause := layout.storedGuard(); cause != "spans past budget" {
			t.Fatalf("actual measured tables select %q, want the existing cumulative-padding guard", cause)
		}
		last := len(doc.Children) - 1
		next := replaceBlocks(doc, map[int]*Node{last: paragraph("Changed tail.")})
		final, _, spliced, ok, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(len(doc.Children), []int{last}), blocksOf(next))
		if !ok {
			t.Fatalf("table-preserving splice declined: %s", cause)
		}
		if _, cause := spliced.StoredVerdictFromBlocks(layout, WholeDocument(doc), WholeDocument(next)); cause != "spans past budget" {
			t.Fatalf("post-splice stored verdict cause = %q, want spans past budget", cause)
		}
		checkStoredTaskIDs(t, final, spliced.WithWholeStoredTaskIDs(final))
	})
}

func TestStoredTaskIDsPlainSpliceStaysUnjudged(t *testing.T) {
	t.Parallel()
	for _, measured := range []bool{false, true} {
		t.Run(fmt.Sprintf("measured=%t", measured), func(t *testing.T) {
			doc := document(paragraph("Intro."), paragraphOf(narrowedHTML("<div>x</div>"), textOf(" after.")), oneBlock(t, ":::plan_task{#kept}\nKeep.\n:::\n"), paragraph("Tail."))
			EnsureBlockIDs(doc)
			markdown, offsets, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := VersionSource(markdown); !errors.Is(err, ErrBlockHTML) {
				t.Fatalf("flagged-room fixture returned %v, want block HTML", err)
			}
			if measured {
				measureLayout(t, markdown, layout, doc)
			}
			next := replaceBlocks(doc, map[int]*Node{3: paragraph("Sail.")})
			final, _, unjudged, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{3}), blocksOf(next))
			if !ok || final == markdown || len(final) != len(markdown) {
				t.Fatalf("plain changed room splice: ok=%t final=%q, want different bytes of the same length", ok, final)
			}
			if _, err := unjudged.StoredTaskIDs().IDs(); err == nil || unjudged.tasks.exact {
				t.Fatal("plain changed room Splice retained an exact outcome")
			}
			if _, err := unjudged.WithSameBytesStoredTaskIDs(unjudged).StoredTaskIDs().IDs(); err == nil {
				t.Fatal("same-byte carry promoted an unjudged source")
			}
			proven, _, source, err := RenderWithLayout(next)
			if err != nil || proven != final {
				t.Fatalf("whole source for final bytes: error=%v markdown=%q, want %q", err, proven, final)
			}
			checkStoredTaskIDs(t, final, unjudged.WithSameBytesStoredTaskIDs(source))
			_, _, _, agentOK, cause, _ := unjudged.AgentSplice(final, nil, changedRuns(len(doc.Children), []int{3}), blocksOf(next))
			if agentOK || cause != verbatimTextCause {
				t.Fatalf("later agent edit: ok=%t cause=%q, want existing verbatim whole path", agentOK, cause)
			}
		})
	}
}

func TestStoredTaskIDsG5AndMovedFirstMatchStoredSource(t *testing.T) {
	t.Parallel()
	t.Run("G5 rerenders a kept task holder", func(t *testing.T) {
		task := oneBlock(t, ":::plan_task{#nested}\nKeep.\n:::\n")
		doc := document(bulletList(false, listItem(false, paragraph("One."))), paragraph(""), bulletList(false, listItem(false, paragraph("Two."), task)), paragraph("Tail."))
		EnsureBlockIDs(doc)
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		next := replaceBlocks(doc, map[int]*Node{1: paragraph("Between.")})
		final, _, spliced, ok, cause, rerendered := layout.AgentSplice(markdown, offsets, changedRuns(len(doc.Children), []int{1}), blocksOf(next))
		if !ok || !slices.Equal(rerendered, []int{2}) {
			t.Fatalf("G5 splice: ok=%t cause=%q rerendered=%v, want holder 2 rerendered", ok, cause, rerendered)
		}
		want, _, _, err := RenderWithLayout(next)
		if err != nil || final != want {
			t.Fatalf("G5 final differs from whole render: %v", err)
		}
		checkStoredTaskIDs(t, final, spliced.WithAdmittedStoredTaskIDs())
		checkStoredTaskIDs(t, markdown, layout)
	})
	t.Run("a kept task becomes first", func(t *testing.T) {
		doc, err := Parse("Intro.\n\n:::plan_task{#moved}\nKeep.\n:::\n\nTail.\n")
		if err != nil {
			t.Fatal(err)
		}
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		next := &Node{Type: "doc", Children: doc.Children[1:]}
		final, _, spliced, ok, cause, _ := layout.AgentSplice(markdown, offsets, []BlockRun{{Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}}, blocksOf(next))
		if !ok {
			t.Fatalf("moved-first splice declined: %s", cause)
		}
		want, _, _, err := RenderWithLayout(next)
		if err != nil || final != want {
			t.Fatalf("moved-first final differs from whole render: %v", err)
		}
		checkStoredTaskIDs(t, final, spliced.WithAdmittedStoredTaskIDs())
		checkStoredTaskIDs(t, markdown, layout)
	})
}

func TestStoredTaskIDsRoomSplicePreservesOnlySameBytes(t *testing.T) {
	t.Parallel()
	for _, totals := range []bool{false, true} {
		t.Run(fmt.Sprintf("totals=%t", totals), func(t *testing.T) {
			doc, err := Parse("Intro.\n\n:::plan_task{#kept}\nKeep.\n:::\n\nTail.\n")
			if err != nil {
				t.Fatal(err)
			}
			markdown, offsets, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			if totals {
				layout, err = layout.WithMeasuredTotals(markdown, blocksOf(doc))
				if err != nil {
					t.Fatal(err)
				}
			} else {
				measureLayout(t, markdown, layout, doc)
			}
			t.Run("changed bytes need admission", func(t *testing.T) {
				next := replaceBlocks(doc, map[int]*Node{2: paragraph("Sail.")})
				final, finalOffsets, roomLayout, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{2}), blocksOf(next))
				if !ok || final == markdown || len(final) != len(markdown) {
					t.Fatalf("changed room splice: ok=%t final=%q, want different bytes of the same length", ok, final)
				}
				if _, err := roomLayout.StoredTaskIDs().IDs(); err == nil || roomLayout.tasks.exact {
					t.Fatal("changed-byte plain room splice was silently treated as admitted")
				}
				if _, err := roomLayout.WithSameBytesStoredTaskIDs(roomLayout).StoredTaskIDs().IDs(); err == nil {
					t.Fatal("same-byte carry from an unjudged layout invented admission")
				}
				if _, cause := roomLayout.StoredVerdictFromBlocks(layout, WholeDocument(doc), WholeDocument(next)); cause != "" {
					t.Fatalf("complete block admission returned existing whole cause %q, want none", cause)
				}
				checkStoredTaskIDs(t, final, roomLayout.WithAdmittedStoredTaskIDs())
				proven, _, source, err := RenderWithLayout(next)
				if err != nil || proven != final {
					t.Fatalf("whole source for final bytes: error=%v markdown=%q, want %q", err, proven, final)
				}
				checkStoredTaskIDs(t, final, roomLayout.WithSameBytesStoredTaskIDs(source))
				t.Run("identical unjudged prior stays unjudged", func(t *testing.T) {
					clone := replaceBlocks(next, map[int]*Node{2: cloneNode(next.Children[2])})
					got, _, unjudged, ok := roomLayout.Splice(final, finalOffsets, changedRuns(len(next.Children), []int{2}), blocksOf(clone))
					if !ok || got != final {
						t.Fatalf("identical unjudged splice: ok=%t markdown=%q, want %q", ok, got, final)
					}
					if _, err := unjudged.StoredTaskIDs().IDs(); err == nil || unjudged.tasks.exact {
						t.Fatal("identical splice promoted an unjudged prior")
					}
					if _, err := unjudged.WithSameBytesStoredTaskIDs(unjudged).StoredTaskIDs().IDs(); err == nil {
						t.Fatal("same-byte carry from an identically spliced unjudged source invented admission")
					}
				})
			})
			t.Run("identical bytes keep admission", func(t *testing.T) {
				for _, row := range []struct {
					name    string
					touched []int
				}{
					{"one clone", []int{1}},
					{"all clones", []int{0, 1, 2}},
					{"no changed blocks", nil},
				} {
					t.Run(row.name, func(t *testing.T) {
						changes := make(map[int]*Node, len(row.touched))
						for _, index := range row.touched {
							changes[index] = cloneNode(doc.Children[index])
						}
						next := replaceBlocks(doc, changes)
						final, _, spliced, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), row.touched), blocksOf(next))
						if !ok || final != markdown {
							t.Fatalf("identical room splice: ok=%t markdown=%q, want %q", ok, final, markdown)
						}
						checkStoredTaskIDs(t, final, spliced)
					})
				}
			})
			t.Run("identical bytes keep exact refusal", func(t *testing.T) {
				flagged := document(paragraph("Intro."), paragraphOf(narrowedHTML("<div>x</div>"), textOf(" after.")), cloneNode(doc.Children[1]), paragraph("Tail."))
				EnsureBlockIDs(flagged)
				before, beforeOffsets, refused, err := RenderWithLayout(flagged)
				if err != nil {
					t.Fatal(err)
				}
				_, priorRefusal := refused.StoredTaskIDs().IDs()
				if !refused.tasks.exact || !errors.Is(priorRefusal, ErrBlockHTML) || refused.tasks.whole == nil || refused.tasks.whole.stages == nil {
					t.Fatalf("flagged-room fixture has no exact staged block HTML refusal: %v", priorRefusal)
				}
				if totals {
					refused, err = refused.WithMeasuredTotals(before, blocksOf(flagged))
					if err != nil {
						t.Fatal(err)
					}
				} else {
					measureLayout(t, before, refused, flagged)
				}
				clone := replaceBlocks(flagged, map[int]*Node{3: cloneNode(flagged.Children[3])})
				final, _, spliced, ok := refused.Splice(before, beforeOffsets, changedRuns(len(flagged.Children), []int{3}), blocksOf(clone))
				if !ok || final != before {
					t.Fatalf("identical refused splice: ok=%t markdown=%q, want %q", ok, final, before)
				}
				if spliced.tasks.whole != refused.tasks.whole {
					t.Fatal("identical refused splice did not keep the prior exact refusal and its parser stages")
				}
				checkStoredTaskIDs(t, final, spliced)
			})
			t.Run("another parser identity stays unjudged", func(t *testing.T) {
				schema := schemaContextFixture(t)
				for index := range schema.Types {
					if schema.Types[index].Name == "callout" {
						schema.Types[index].Content = BlockContentParagraphs
					}
				}
				other := compileContextFixture(t, schema)
				if other.Identity() == layout.tasks.schema || other.Version() != layout.SchemaContext().Version() {
					t.Fatal("fixture needs different effective parser identities with the same schema version")
				}
				otherMarkdown, otherOffsets, rendered, err := other.RenderWithLayout(doc)
				if err != nil || otherMarkdown != markdown {
					t.Fatalf("render under the other parser identity: %v; markdown %q, want %q", err, otherMarkdown, markdown)
				}
				if totals {
					rendered, err = rendered.WithMeasuredTotals(otherMarkdown, blocksOf(doc))
					if err != nil {
						t.Fatal(err)
					}
				} else {
					measureLayout(t, otherMarkdown, rendered, doc)
				}
				stale := rendered.WithSameBytesStoredTaskIDs(layout)
				if !stale.SchemaContext().EqualEffective(other) || stale.StoredTaskIDs().Context() != layout.tasks.schema || !stale.tasks.exact {
					t.Fatal("fixture needs a layout of the other parser identity holding the exact outcome its bytes have under the first")
				}
				for _, touched := range [][]int{{2}, nil} {
					clone := replaceBlocks(doc, map[int]*Node{2: cloneNode(doc.Children[2])})
					final, _, spliced, ok := stale.Splice(otherMarkdown, otherOffsets, changedRuns(len(doc.Children), touched), blocksOf(clone))
					if !ok || final != markdown {
						t.Fatalf("context-mismatched identical splice: ok=%t markdown=%q, want %q", ok, final, markdown)
					}
					if _, err := spliced.StoredTaskIDs().IDs(); err == nil || spliced.tasks.exact {
						t.Fatalf("identical bytes under another parser identity inherited admission: touched=%v", touched)
					}
				}
			})
			t.Run("structural edits stay unjudged", func(t *testing.T) {
				for _, row := range []struct {
					name     string
					runs     []BlockRun
					children []*Node
				}{
					{
						"insert",
						[]BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}},
						[]*Node{doc.Children[0], doc.Children[1], paragraph("Added."), doc.Children[2]},
					},
					{
						"delete",
						[]BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockDeleted, Blocks: 1}},
						[]*Node{doc.Children[0], doc.Children[1]},
					},
					{
						"move",
						[]BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}},
						[]*Node{doc.Children[0], doc.Children[2], doc.Children[1]},
					},
				} {
					t.Run(row.name, func(t *testing.T) {
						next := &Node{Type: "doc", Children: row.children}
						final, _, spliced, ok := layout.Splice(markdown, offsets, row.runs, blocksOf(next))
						if !ok || final == markdown {
							t.Fatalf("structural splice: ok=%t markdown=%q, want different bytes", ok, final)
						}
						if _, err := spliced.StoredTaskIDs().IDs(); err == nil || spliced.tasks.exact {
							t.Fatal("structural splice inherited exact admission without a differing replacement span")
						}
					})
				}
			})
			checkStoredTaskIDs(t, markdown, layout)
		})
	}
}
