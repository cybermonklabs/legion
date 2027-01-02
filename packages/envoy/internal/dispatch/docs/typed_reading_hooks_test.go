//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func newOpenedDocument(t *testing.T, markdown string) (closedDocument, *roomPeer) {
	t.Helper()
	service, logs := newClosedService(t)
	holdRoomsResident(t, service)
	document := closedDocument{service: service, logs: logs, id: createDocument(t, service.store, "# First")}
	document.seed(t, markdown)
	return document, document.openPage(t)
}

func (d closedDocument) openPage(t *testing.T) *roomPeer {
	t.Helper()
	return newRoomPeer(t, d.service, d.id, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
}

func (p *roomPeer) types(change func(tree *pmdoc.Node)) {
	p.t.Helper()
	p.sync()
	p.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		change(tree)
		return tree
	})
}

func (d closedDocument) editBesideTyping(t *testing.T, prepared bool, between func(), ops ...model.EditOp) (EditOutcome, error) {
	t.Helper()
	ctx := context.Background()
	if prepared {
		loaded, err := loadEdit(ctx, d.service, d.id)
		if err != nil {
			t.Fatalf("copy the open document before the lock: %v", err)
		}
		ctx = loaded
	}
	between()
	outcome, _, err := applyLoadedEdit(d.service, ctx, d.id, ops, nil, func() {})
	return outcome, err
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditBesideAPersonsTypingReadsTheWholeTextOnceAtMostAndBeforeItsLock(t *testing.T) {
	const rows, added = 120, 12
	var markdown strings.Builder
	markdown.WriteString("Before.\n\n| Key | What it says |\n| --- | --- |\n")
	for at := range rows {
		fmt.Fprintf(&markdown, "| key-%04d | A row says this. |\n", at)
	}
	markdown.WriteString("\nAfter.\n")
	ops := make([]model.EditOp, added)
	for at := range ops {
		ops[at] = model.EditOp{Op: "insert", After: fmt.Sprintf("key-%04d", at*rows/added), Markdown: "| another key | A new row says this. |"}
	}
	for _, typed := range []struct {
		name  string
		block func(tree *pmdoc.Node) *pmdoc.Node
	}{
		{"in the table that the edit changes", func(tree *pmdoc.Node) *pmdoc.Node { return tree.Children[1].Children[rows/2] }},
		{"in another block", func(tree *pmdoc.Node) *pmdoc.Node { return tree.Children[0] }},
	} {
		letter := func(tree *pmdoc.Node) {
			block := typed.block(tree)
			for len(block.Children) > 0 {
				block = block.Children[0]
			}
			block.Text += "q"
		}
		for _, when := range []struct {
			name            string
			before, between bool
		}{
			{name: "before the edit", before: true},
			{name: "between the edit's copy and its lock", between: true},
			{name: "at both times", before: true, between: true},
		} {
			t.Run(typed.name+", "+when.name, func(t *testing.T) {
				document, page := newOpenedDocument(t, markdown.String())
				var want []int
				if when.before {
					page.types(letter)
					want = []int{len(roomMarkdown(t, document.service, document.id))}
				}
				read := countWholeReads(t)
				var beforeTheLock []int
				outcome, err := document.editBesideTyping(t, true, func() {
					beforeTheLock, *read = *read, nil
					if when.between {
						page.types(letter)
					}
				}, ops...)
				if err != nil || !outcome.Changed || outcome.Applied != len(ops) {
					t.Fatalf("the edit answered %+v, %v", outcome, err)
				}
				if !slices.Equal(beforeTheLock, want) || len(*read) != 0 {
					t.Errorf("the edit read whole texts of %v bytes back before its lock and of %v under it, want %v and none", beforeTheLock, *read, want)
				}
			})
		}
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestABatchReadsTheWholeTextOnceAtMost(t *testing.T) {
	const held, added = 200, 20
	several := func(form string) string {
		var text strings.Builder
		for at := range held {
			fmt.Fprintf(&text, form, at)
		}
		return text.String()
	}
	edit := func(t *testing.T, document closedDocument, prepared bool, ops ...model.EditOp) {
		t.Helper()
		if outcome, err := document.editBesideTyping(t, prepared, func() {}, ops...); err != nil || !outcome.Changed || outcome.Applied != len(ops) {
			t.Fatalf("the edit answered %+v, %v", outcome, err)
		}
	}
	for _, block := range []struct {
		name, markdown string
		change         model.EditOp
	}{
		{"a callout", ":::callout{#c1 kind=\"note\"}\n" + several("Child %d says this.\n\n") + "Last.\n:::", model.EditOp{Op: "insert", After: "Lead", Markdown: "Put in."}},
		{"a child of a callout", ":::callout{#c1 kind=\"note\"}\n" + several("Child %d says this.\n\n") + "Last.\n:::", model.EditOp{Op: "replace", Find: "Last", With: "Latest"}},
		{"a cell of a table", "| What it says |\n| --- |\n" + several("| Row %d says this. |\n") + "| Last. |", model.EditOp{Op: "replace", Find: "Last", With: "Latest"}},
	} {
		ops := []model.EditOp{block.change}
		for at, after := 0, "Tail"; at < added; at++ {
			ops = append(ops, model.EditOp{Op: "insert", After: after, Markdown: fmt.Sprintf("Added %d times.", at)})
			after = fmt.Sprintf("Added %d times", at)
		}
		for _, start := range []struct {
			name                   string
			typed, edited, settled bool
		}{
			{name: "just opened"},
			{name: "after a letter", typed: true},
			{name: "after an edit that has not settled", edited: true},
			{name: "after an edit that has settled", edited: true, settled: true},
		} {
			for _, prepared := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, copied before its lock %t", block.name, start.name, prepared), func(t *testing.T) {
					document, page := newOpenedDocument(t, "Lead.\n\n"+block.markdown+"\n\nTail of it.\n")
					if start.typed {
						page.types(func(tree *pmdoc.Node) { tree.Children[0].Children[0].Text += "q" })
					}
					if start.edited {
						edit(t, document, prepared, model.EditOp{Op: "replace", Find: "Tail of", With: "Tail is of"})
					}
					if start.settled {
						settleCurrentGeneration(t, document.service, document.id)
					}
					read := countWholeReads(t)
					edit(t, document, prepared, ops...)
					t.Logf("%d operations read whole texts of %v bytes back", len(ops), *read)
					if len(*read) > 1 || len(*read) == 1 && prepared && !start.typed || len(*read) == 0 && start.typed {
						t.Error("want one at most, and none where the document starts from a reading")
					}
				})
			}
		}
	}
}

//nolint:paralleltest // it sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestAnEditTakesNoReadingPastTypingThatMakesTheTextReadOtherwise(t *testing.T) {
	const address = "https://a.example/x"
	for _, when := range []struct {
		name            string
		before, between bool
	}{
		{name: "before the edit", before: true},
		{name: "between the edit's copy and its lock", between: true},
	} {
		t.Run(when.name, func(t *testing.T) {
			bothWays(t, func(t *testing.T, unprepared bool) []closedAnswer {
				installCounterIDs(t, "block")
				document, page := newOpenedDocument(t, "Middle.\n\nKept.\n\n"+address+"\n\n"+numberedLines(20))
				text := roomMarkdown(t, document.service, document.id)
				unlink := func(now bool) {
					if !now {
						return
					}
					page.types(unlinkAddress(t, address))
					if typed := roomMarkdown(t, document.service, document.id); typed != text {
						t.Errorf("the page leaves the text %q, want it as it was, %q", typed, text)
					}
				}
				unlink(when.before)
				excused := document.excused()
				outcome, err := document.editBesideTyping(t, !unprepared, func() { unlink(when.between) }, model.EditOp{Op: "replace", Find: "Middle.", With: "Middle, changed."})
				answer := document.answered(t, excused, outcome, err)
				if err != nil || !outcome.Changed || answer.excused != 1 {
					t.Errorf("without a copy before its lock %t, the edit logged %d blocks that already read back otherwise, want 1; it answered %s", unprepared, answer.excused, answer.outcome)
				}
				return []closedAnswer{answer}
			})
		})
	}
}

var drawnIDOrToken = regexp.MustCompile(`drawn-[0-9]+|sha256:[0-9a-f]{64}`)

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestEditsBesideTypingAnswerAlikeWithAndWithoutACopyBeforeTheirLock(t *testing.T) {
	const seeds, edits, paragraphs = 12, 6, 24
	read := countWholeReads(t)
	stored, spared := 0, 0
	bothWays(t, func(t *testing.T, unprepared bool) []closedAnswer {
		service, logs := newClosedService(t)
		holdRoomsResident(t, service)
		var answers []closedAnswer
		for seed := range uint64(seeds) {
			installCounterIDs(t, "drawn")
			g := &batchGen{Rand: rand.New(rand.NewPCG(20270102, seed))}
			document := closedDocument{service: service, logs: logs, id: createIssueDocument(t, service.store, int(seed)+1, "# First")}
			document.seed(t, g.blocks(4+g.IntN(4))+"\n\n"+numberedLines(paragraphs))
			page := document.openPage(t)
			types := func(now bool) {
				if now {
					page.types(func(tree *pmdoc.Node) { browserTypesOrUnlinks(g, tree) })
				}
			}
			for range edits {
				types(g.IntN(3) == 0)
				page.sync()
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				var op model.EditOp
				switch g.IntN(3) {
				case 0:
					op = g.operation(tree)
				case 1:
					op = model.EditOp{Op: "replace", Find: g.quoteOf(tree), With: g.words()}
				default:
					op = model.EditOp{Op: "replace", Find: fmt.Sprintf("Paragraph %d of the document", g.IntN(paragraphs)), With: g.words()}
				}
				between, excused := g.IntN(2) == 0, document.excused()
				outcome, err := document.editBesideTyping(t, !unprepared, func() {
					types(between)
					*read = nil
				}, model.EditOp{Op: "insert", After: "end", Markdown: g.words()}, op, model.EditOp{Op: "insert", After: "start", Markdown: g.words()})
				answer := document.answered(t, excused, outcome, err)
				answer.text = roomMarkdown(t, service, document.id)
				for _, said := range []*string{&answer.outcome, &answer.text, &answer.version} {
					*said = drawnIDOrToken.ReplaceAllString(*said, "drawn")
				}
				answers = append(answers, answer)
				if err == nil && outcome.Changed && between && !unprepared {
					stored++
					if len(*read) == 0 {
						spared++
					}
				}
			}
		}
		return answers
	})
	t.Logf("%d of the %d stored edits with typing before their lock read no whole text under it", spared, stored)
	if spared < 4 {
		t.Error("too few of them to compare")
	}
}
