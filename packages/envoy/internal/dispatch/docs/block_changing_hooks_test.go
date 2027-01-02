//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	foxSentence = "The red fox walks over the old bridge."
	foxBlock    = foxSentence + " A second sentence stays here."
	foxText     = "Opening line.\n\n" + foxBlock + "\n\nClosing line.\n"
)

type pageChange func(page *roomPeer)

func pageSwaps(prefix, was, now string) pageChange {
	return func(page *roomPeer) {
		page.t.Helper()
		text := page.text(prefix)
		at := strings.Index(text.ToString(), was)
		if at < 0 {
			page.t.Fatalf("the page shows %q, which holds no %q", text.ToString(), was)
		}
		page.send(func(txn *crdt.Transaction) {
			if was != "" {
				text.Delete(txn, at, len(was))
			}
			if now != "" {
				text.Insert(txn, at, now, nil)
			}
		})
	}
}

func pageTypesBefore(prefix, before, words string) pageChange {
	return func(page *roomPeer) {
		page.t.Helper()
		text := page.text(prefix)
		at := strings.Index(text.ToString(), before)
		if at < 0 {
			page.t.Fatalf("the page shows %q, which holds no %q", text.ToString(), before)
		}
		for offset, letter := range words {
			page.send(func(txn *crdt.Transaction) { text.Insert(txn, at+offset, string(letter), nil) })
		}
	}
}

func pageAddsParagraph(after int, words string) pageChange {
	return pageAddsStampedParagraph(after, words, func(tree *pmdoc.Node) { pmdoc.EnsureBlockIDs(tree) })
}

func pageAddsParagraphWithoutID(after int, words string) pageChange {
	return pageAddsStampedParagraph(after, words, func(*pmdoc.Node) {})
}

func pageAddsStampedParagraph(after int, words string, stamp func(*pmdoc.Node)) pageChange {
	return func(page *roomPeer) {
		page.t.Helper()
		page.editTreeStamped(func(tree *pmdoc.Node) *pmdoc.Node {
			added := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: words}}}
			tree.Children = append(append(append([]*pmdoc.Node{}, tree.Children[:after]...), added), tree.Children[after:]...)
			return tree
		}, stamp)
	}
}

func pageRemovesBlock(prefix string) pageChange {
	return func(page *roomPeer) {
		page.t.Helper()
		page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			at := slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return strings.HasPrefix(pmdoc.TextContent(block), prefix) })
			if at < 0 {
				page.t.Fatalf("the page shows no paragraph that begins %q", prefix)
			}
			tree.Children = slices.Delete(slices.Clone(tree.Children), at, at+1)
			return tree
		})
	}
}

func replaced(find, with string) model.EditOp {
	return model.EditOp{Op: "replace", Find: find, With: with}
}

type openPageRig struct {
	t       *testing.T
	service *Service
	id      string
	page    *roomPeer
}

func newOpenPageRig(t *testing.T, markdown string) *openPageRig {
	t.Helper()
	service, _, _, id := newPreloadService(t, markdown)
	service.srv.RoomIdleTimeout = heldRoomIdleTimeout
	page := newRoomPeer(t, service, id, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
	return &openPageRig{t: t, service: service, id: id, page: page}
}

func (rig *openPageRig) edit(ctx context.Context, versioned func(), ops ...[]model.EditOp) error {
	rig.t.Helper()
	loaded, err := loadEdit(ctx, rig.service, rig.id)
	if err != nil {
		rig.t.Fatal(err)
	}
	return joinedWriteContext(loaded, rig.service, func(joined context.Context) error {
		for _, request := range ops {
			if _, err := rig.service.ApplyOps(joined, rig.id, request, preloadedAgent, nil); err != nil {
				return err
			}
		}
		if _, err := rig.service.SnapshotVersion(joined, rig.id, preloadedAgent); err != nil {
			return err
		}
		if versioned != nil {
			versioned()
		}
		return nil
	})
}

func (rig *openPageRig) requireText(want string) {
	rig.t.Helper()
	waitForLandedAppends(rig.t, rig.service, rig.id)
	live, err := rig.service.Text(context.Background(), rig.id)
	if err != nil {
		rig.t.Fatal(err)
	}
	if live != want {
		rig.t.Errorf("the open document reads\n%s\nwant\n%s", live, want)
	}
	if stored := storedMarkdown(rig.t, rig.service.store, rig.id); stored != want {
		rig.t.Errorf("the stored document reads\n%s\nwant\n%s", stored, want)
	}
	rig.page.sync()
	tree, err := treeOf(rig.page.doc)
	if err != nil {
		rig.t.Fatal(err)
	}
	if shown, err := renderTree(tree); err != nil || shown != want {
		rig.t.Errorf("the page shows\n%s\nwant\n%s (%v)", shown, want, err)
	}
}

func requireBlockChanging(t *testing.T, err error, want ErrBlockChanging) {
	t.Helper()
	var met *ErrBlockChanging
	if !errors.As(err, &met) {
		t.Fatalf("the edit ended with %v, want the refusal of a block that somebody changed", err)
	}
	if !errors.Is(err, ErrServiceUnavailable) {
		t.Errorf("the refusal %q is no ErrServiceUnavailable, so it answers no 503", err)
	}
	if met.Words != want.Words || met.List != want.List || met.Again != want.Again {
		t.Errorf("the refusal names %q (list %t, again %t), want %q (list %t, again %t)", met.Words, met.List, met.Again, want.Words, want.List, want.Again)
	}
	if named := met.Block != ""; named != (want.Words != "") {
		t.Errorf("the refusal names block %q beside the words %q", met.Block, met.Words)
	}
}

const foxWords = "The red fox walks over the old bridge. A"

func TestAnEditStoresNothingWhereThePageChangedItsBlock(t *testing.T) {
	t.Parallel()
	const boats = "Seven grey boats cross a quiet harbour."
	const numbered = "alfa kilo1x kilo2x kilo3x kilo4x kilo5x kilo31x omega"
	for _, row := range []struct {
		name  string
		text  string
		ops   []model.EditOp
		page  pageChange
		words string
		list  bool
		shown string
		again string
	}{
		{name: "the page swaps a word of a replaced sentence", ops: []model.EditOp{replaced(foxSentence, boats)}, page: pageSwaps("The red", "old", "new"), words: foxWords,
			shown: "Opening line.\n\nThe red fox walks over the new bridge. A second sentence stays here.\n\nClosing line.\n"},
		{name: "the page types a word into a replaced sentence", ops: []model.EditOp{replaced(foxSentence, boats)}, page: pageTypesBefore("The red", "bridge", "wooden "), words: foxWords,
			shown: "Opening line.\n\nThe red fox walks over the old wooden bridge. A second sentence stays here.\n\nClosing line.\n"},
		{name: "the page deletes a replaced sentence", ops: []model.EditOp{replaced(foxSentence, boats)}, page: pageSwaps("The red", foxSentence+" ", ""), words: foxWords,
			shown: "Opening line.\n\nA second sentence stays here.\n\nClosing line.\n"},
		{name: "one word each of the same paragraph", ops: []model.EditOp{replaced("fox", "wolf")}, page: pageSwaps("The red", "bridge", "tunnel"), words: foxWords,
			shown: "Opening line.\n\nThe red fox walks over the old tunnel. A second sentence stays here.\n\nClosing line.\n",
			again: "Opening line.\n\nThe red wolf walks over the old tunnel. A second sentence stays here.\n\nClosing line.\n"},
		{name: "both replace the same word", ops: []model.EditOp{replaced("fox", "wolf")}, page: pageSwaps("The red", "fox", "hare"), words: foxWords,
			shown: "Opening line.\n\nThe red hare walks over the old bridge. A second sentence stays here.\n\nClosing line.\n"},
		{name: "both add a paragraph", ops: []model.EditOp{{Op: "insert", After: "Opening line.", Markdown: "The agent's paragraph."}}, page: pageAddsParagraph(1, "The person's paragraph."), list: true,
			shown: "Opening line.\n\nThe person's paragraph.\n\n" + foxBlock + "\n\nClosing line.\n",
			again: "Opening line.\n\nThe agent's paragraph.\n\nThe person's paragraph.\n\n" + foxBlock + "\n\nClosing line.\n"},
		{name: "the page types between two replaced words", ops: []model.EditOp{replaced("red", "blue"), replaced("bridge", "tunnel")}, page: pageTypesBefore("The red", "walks", "slowly "), words: foxWords,
			shown: "Opening line.\n\nThe red fox slowly walks over the old bridge. A second sentence stays here.\n\nClosing line.\n",
			again: "Opening line.\n\nThe blue fox slowly walks over the old tunnel. A second sentence stays here.\n\nClosing line.\n"},
		{name: "the page types in a deleted paragraph", ops: []model.EditOp{{Op: "delete", Find: foxBlock}}, page: pageTypesBefore("The red", "bridge", "wooden "), words: foxWords,
			shown: "Opening line.\n\nThe red fox walks over the old wooden bridge. A second sentence stays here.\n\nClosing line.\n"},
		{name: "the page types in a paragraph that becomes a list", ops: []model.EditOp{replaced(foxBlock, "- first item\n- second item")}, page: pageTypesBefore("The red", "bridge", "wooden "), words: foxWords,
			shown: "Opening line.\n\nThe red fox walks over the old wooden bridge. A second sentence stays here.\n\nClosing line.\n"},
		{name: "the page deletes an edited paragraph", ops: []model.EditOp{replaced("fox", "wolf")}, page: pageRemovesBlock("The red"), words: foxWords,
			shown: "Opening line.\n\nClosing line.\n"},
		{name: "the page removes a replaced word and brings it back", ops: []model.EditOp{replaced("fox", "wolf")}, page: func(page *roomPeer) {
			pageSwaps("The red", "fox", "")(page)
			pageTypesBefore("The red", " walks", "fox")(page)
		}, words: foxWords, shown: foxText, again: strings.Replace(foxText, "fox", "wolf", 1)},
		{name: "the page types just before a word that stays among replaced ones", text: numbered + "\n", ops: []model.EditOp{
			replaced("kilo1x", "lima1x"), replaced("kilo2x", "lima2x"), replaced("kilo3x", "lima3x"), replaced("kilo4x", "lima4x"), replaced("kilo5x", "lima5x"),
		}, page: pageTypesBefore("alfa", "kilo31x", "pncz"), words: "alfa kilo1x kilo2x kilo3x kilo4x kilo5x",
			shown: "alfa kilo1x kilo2x kilo3x kilo4x kilo5x pnczkilo31x omega\n",
			again: "alfa lima1x lima2x lima3x lima4x lima5x pnczkilo31x omega\n"},
		{name: "the page types just before the replaced word", text: numbered + "\n", ops: []model.EditOp{replaced("kilo31x", "lima31x")},
			page: pageTypesBefore("alfa", "kilo31x", "but"), words: "alfa kilo1x kilo2x kilo3x kilo4x kilo5x",
			shown: "alfa kilo1x kilo2x kilo3x kilo4x kilo5x butkilo31x omega\n",
			again: "alfa kilo1x kilo2x kilo3x kilo4x kilo5x butlima31x omega\n"},
	} {
		for _, moment := range []string{"after the read", "after the version"} {
			t.Run(row.name+"/"+moment, func(t *testing.T) {
				t.Parallel()
				if row.text == "" {
					row.text = foxText
				}
				rig := newOpenPageRig(t, row.text)
				versions := latestVersionNumber(t, rig.service, rig.id)
				var versioned func()
				if moment == "after the read" {
					rig.service.afterForkRead = onFirst(rig.id, func() { row.page(rig.page) })
					versioned = func() { t.Error("the edit made a version of a text that the page had changed before") }
				} else {
					versioned = func() { row.page(rig.page) }
				}
				err := rig.edit(context.Background(), versioned, row.ops)
				rig.service.afterForkRead = nil
				requireBlockChanging(t, err, ErrBlockChanging{Words: row.words, List: row.list, Again: true})
				rig.requireText(row.shown)
				if now := latestVersionNumber(t, rig.service, rig.id); now != versions {
					t.Errorf("the refused edit left version %d, want the document still at %d", now, versions)
				}
				err = rig.edit(context.Background(), nil, row.ops)
				if row.again == "" {
					if err == nil && !strings.Contains(row.name, "deleted paragraph") && !strings.Contains(row.name, "becomes a list") {
						t.Errorf("the edit sent again was taken, want the refusal of words that the document no longer holds")
					}
					return
				}
				if err != nil {
					t.Fatalf("the edit sent again: %v", err)
				}
				rig.requireText(row.again)
			})
		}
	}
}

func TestAnEditLandsBesideAPagesChangeOfAnotherBlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before pageChange
		ops    []model.EditOp
		page   pageChange
		want   string
	}{
		{name: "a letter in another paragraph", ops: []model.EditOp{replaced("fox", "wolf")}, page: pageTypesBefore("Closing", "line", "x"),
			want: "Opening line.\n\nThe red wolf walks over the old bridge. A second sentence stays here.\n\nClosing xline.\n"},
		{name: "a new paragraph beside an edited word", ops: []model.EditOp{replaced("fox", "wolf")}, page: pageAddsParagraph(1, "The person's paragraph."),
			want: "Opening line.\n\nThe person's paragraph.\n\nThe red wolf walks over the old bridge. A second sentence stays here.\n\nClosing line.\n"},
		{name: "a letter in another paragraph beside a new one", ops: []model.EditOp{{Op: "insert", After: "Opening line.", Markdown: "The agent's paragraph."}}, page: pageTypesBefore("Closing", "line", "x"),
			want: "Opening line.\n\nThe agent's paragraph.\n\n" + foxBlock + "\n\nClosing xline.\n"},
		{name: "a letter in a new paragraph without an id", before: pageAddsParagraphWithoutID(1, "The person's paragraph."), ops: []model.EditOp{replaced("fox", "wolf")}, page: pageTypesBefore("The person", "person", "x"),
			want: "Opening line.\n\nThe xperson's paragraph.\n\nThe red wolf walks over the old bridge. A second sentence stays here.\n\nClosing line.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, foxText)
			if row.before != nil {
				row.before(rig.page)
			}
			if err := rig.edit(context.Background(), func() { row.page(rig.page) }, row.ops); err != nil {
				t.Fatalf("the edit beside a change of another block: %v", err)
			}
			rig.requireText(row.want)
		})
	}
}

func TestALaterEditOfARequestMeetsAPagesChangeAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		first  model.EditOp
		page   pageChange
		second model.EditOp
		refuse *ErrBlockChanging
		shown  string
	}{
		{name: "in a block of both edits", first: replaced("red", "blue"), page: pageTypesBefore("The red", "walks", "slowly "), second: replaced("bridge", "tunnel"),
			refuse: &ErrBlockChanging{Words: foxWords}, shown: strings.Replace(foxText, "walks", "slowly walks", 1)},
		{name: "in the block of the later edit", first: replaced("red", "blue"), page: pageTypesBefore("Closing", "line", "x"), second: replaced("Closing", "Final"),
			refuse: &ErrBlockChanging{Words: "Closing line."}, shown: strings.Replace(foxText, "Closing line", "Closing xline", 1)},
		{name: "in the block of the earlier edit", first: replaced("red", "blue"), page: pageTypesBefore("The red", "walks", "slowly "), second: replaced("Closing", "Final"),
			refuse: &ErrBlockChanging{Words: foxWords}, shown: strings.Replace(foxText, "walks", "slowly walks", 1)},
		{name: "in the list of blocks", first: replaced("red", "blue"), page: pageAddsParagraph(1, "The person's paragraph."), second: model.EditOp{Op: "insert", After: "Opening line.", Markdown: "The agent's paragraph."},
			refuse: &ErrBlockChanging{List: true}, shown: strings.Replace(foxText, "The red", "The person's paragraph.\n\nThe red", 1)},
		{name: "in another block", first: replaced("red", "blue"), page: pageTypesBefore("Closing", "line", "x"), second: replaced("bridge", "tunnel"),
			shown: strings.NewReplacer("red", "blue", "bridge", "tunnel", "Closing line", "Closing xline").Replace(foxText)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, foxText)
			err := joinedWrite(rig.service, func(joined context.Context) error {
				if _, err := rig.service.ApplyOps(joined, rig.id, []model.EditOp{row.first}, preloadedAgent, nil); err != nil {
					t.Fatal(err)
				}
				row.page(rig.page)
				if _, err := rig.service.ApplyOps(joined, rig.id, []model.EditOp{row.second}, preloadedAgent, nil); err != nil {
					return err
				}
				if row.refuse != nil {
					t.Error("the later edit was taken, want it refused before a version is made")
				}
				_, err := rig.service.SnapshotVersion(joined, rig.id, preloadedAgent)
				return err
			})
			if row.refuse != nil {
				requireBlockChanging(t, err, *row.refuse)
			} else if err != nil {
				t.Fatal(err)
			}
			rig.requireText(row.shown)
			if row.refuse == nil {
				if version, want := latestVersionMarkdown(t, rig.service, rig.id), strings.NewReplacer("red", "blue", "bridge", "tunnel").Replace(foxText); version != want {
					t.Errorf("the version reads\n%s\nwant the edits alone\n%s", version, want)
				}
			}
		})
	}
}

func TestAnEditNamesItsBlockByTheItemThatHoldsIt(t *testing.T) {
	t.Parallel()
	emptyParagraph := func(page *roomPeer) {
		page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			empty := &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("empty")}}
			tree.Children = append(append([]*pmdoc.Node{}, tree.Children[:1]...), append([]*pmdoc.Node{empty}, tree.Children[1:]...)...)
			return tree
		})
	}
	startsToType := func(page *roomPeer) {
		page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[1].Children = []*pmdoc.Node{{Type: "text", Text: "New words."}}
			return tree
		})
	}
	splits := func(page *roomPeer) {
		page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			split := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.TrimPrefix(foxBlock, "The red ")}}}
			tree.Children[1].Children = []*pmdoc.Node{{Type: "text", Text: "The red"}}
			tree.Children = append(append([]*pmdoc.Node{}, tree.Children[:2]...), split, tree.Children[2])
			return tree
		})
	}
	withoutID := func(page *roomPeer) {
		page.editTreeStamped(func(tree *pmdoc.Node) *pmdoc.Node {
			bare := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "No name here."}}}
			tree.Children = append(append([]*pmdoc.Node{}, tree.Children...), bare)
			return tree
		}, func(*pmdoc.Node) {})
	}
	for _, row := range []struct {
		name   string
		before pageChange
		op     func(tree *pmdoc.Node) model.EditOp
		page   pageChange
		words  string
		shown  string
		again  string
	}{
		{name: "a paragraph that becomes a callout", op: func(tree *pmdoc.Node) model.EditOp {
			return model.EditOp{Op: "retype", Block: tree.Children[1].ID(), Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"note"`)}}
		}, page: pageTypesBefore("The red", "walks", "x"), words: foxWords, shown: strings.Replace(foxText, "walks", "xwalks", 1),
			again: strings.Replace(foxText, foxBlock, ":::callout{#BLOCK kind=\"note\" title=\"\"}\n"+strings.Replace(foxBlock, "walks", "xwalks", 1)+"\n:::", 1)},
		{name: "a paragraph that the page splits", op: func(*pmdoc.Node) model.EditOp { return replaced("fox", "wolf") }, page: splits, words: foxWords,
			shown: strings.Replace(foxText, "red fox", "red\n\nfox", 1), again: strings.Replace(foxText, "red fox", "red\n\nwolf", 1)},
		{name: "an empty paragraph that the edit deletes", before: emptyParagraph, op: func(*pmdoc.Node) model.EditOp { return model.EditOp{Op: "delete", Block: "empty"} }, page: startsToType,
			shown: strings.Replace(foxText, "The red", "New words.\n\nThe red", 1), again: foxText},
		{name: "a paragraph without an id", before: withoutID, op: func(*pmdoc.Node) model.EditOp { return replaced("name", "title") }, page: pageTypesBefore("No name", "here", "x"), words: "No name here.",
			shown: foxText + "\nNo name xhere.\n", again: foxText + "\nNo title xhere.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, foxText)
			if row.before != nil {
				row.before(rig.page)
			}
			tree, err := treeOf(rig.page.doc)
			if err != nil {
				t.Fatal(err)
			}
			op := row.op(tree)
			err = rig.edit(context.Background(), func() { row.page(rig.page) }, []model.EditOp{op})
			var met *ErrBlockChanging
			if !errors.As(err, &met) || met.Words != row.words || met.List || !met.Again {
				t.Fatalf("the edit ended with %v, want the refusal of the block that begins %q", err, row.words)
			}
			rig.requireText(row.shown)
			if err := rig.edit(context.Background(), nil, []model.EditOp{op}); err != nil {
				t.Fatalf("the edit sent again: %v", err)
			}
			rig.requireText(strings.Replace(row.again, "BLOCK", tree.Children[1].ID(), 1))
		})
	}
}

func TestEditsLandWhileAPageTypesInAnotherBlock(t *testing.T) {
	t.Parallel()
	rig := newOpenPageRig(t, foxText)
	edited, typed := make(chan struct{}), make(chan int)
	go func() {
		letters := 0
		defer func() { typed <- letters }()
		for {
			pageTypesBefore("Closing", "line", "x")(rig.page)
			letters++
			select {
			case <-edited:
				return
			default:
			}
		}
	}()
	words := []string{"fox", "wolf"}
	for run := range 21 {
		if err := rig.edit(context.Background(), nil, []model.EditOp{replaced(words[run%2], words[(run+1)%2])}); err != nil {
			t.Errorf("edit %d: %v", run, err)
		}
	}
	close(edited)
	letters := testwait.Receive(t, "the page to stop", typed)
	rig.requireText(strings.NewReplacer("fox", "wolf", "Closing line", "Closing "+strings.Repeat("x", letters)+"line").Replace(foxText))
}

func TestAnAcceptedSuggestionIsNotStoredWhereThePageChangedItsBlock(t *testing.T) {
	t.Parallel()
	rig := newOpenPageRig(t, foxText)
	if _, err := joinedMarkQuote(rig.service, rig.id, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: preloadedAgent}, "fox", nil); err != nil {
		t.Fatal(err)
	}
	rig.page.sync()
	bob := model.Actor{Kind: "user", ID: "bob"}
	accept := func(versioned func()) error {
		return joinedWrite(rig.service, func(joined context.Context) error {
			if err := rig.service.AcceptSuggestion(joined, rig.id, "", "s1", "wolf", bob); err != nil {
				return err
			}
			if _, err := rig.service.NamedVersion(joined, rig.id, "Accepted suggestion", bob); err != nil {
				return err
			}
			versioned()
			return nil
		})
	}
	err := accept(func() { pageTypesBefore("The red", "red", "x")(rig.page) })
	requireBlockChanging(t, err, ErrBlockChanging{Words: foxWords, Again: true})
	if err := accept(func() {}); err != nil {
		t.Fatalf("the suggestion accepted again: %v", err)
	}
	rig.requireText(strings.NewReplacer("red", "xred", "fox", "wolf").Replace(foxText))
}

func TestAnEditOfAClosedDocumentMeetsAPageThatOpensIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		page pageChange
		want *ErrBlockChanging
		text string
	}{
		{name: "the page types in the edited paragraph", page: pageTypesBefore("The red", "bridge", "wooden "), want: &ErrBlockChanging{Words: foxWords, Again: true},
			text: strings.Replace(foxText, "bridge", "wooden bridge", 1)},
		{name: "the page types in another paragraph", page: pageTypesBefore("Closing", "line", "x"),
			text: strings.NewReplacer("fox", "wolf", "Closing line", "Closing xline").Replace(foxText)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, _, _, id := newPreloadService(t, foxText)
			service.srv.RoomIdleTimeout = heldRoomIdleTimeout
			rig := &openPageRig{t: t, service: service, id: id}
			err := rig.edit(context.Background(), func() {
				rig.page = newRoomPeer(t, service, id, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
				row.page(rig.page)
			}, []model.EditOp{replaced("fox", "wolf")})
			if row.want != nil {
				requireBlockChanging(t, err, *row.want)
			} else if err != nil {
				t.Fatalf("the edit beside a page that types elsewhere: %v", err)
			}
			rig.requireText(row.text)
		})
	}
}

func TestAnEditsRequestLineHoldsTheTimeOfACommitThatFails(t *testing.T) {
	t.Parallel()
	rig, fake := newOpenPageRig(t, foxText), clocktest.New(time.Now())
	line := editRequestLine(t, fake, func(ctx context.Context) error {
		tx, err := rig.service.store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		joined, ledger := rig.service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := rig.service.ApplyOps(joined, rig.id, []model.EditOp{replaced("fox", "wolf")}, preloadedAgent, nil); err != nil {
			return err
		}
		if _, err := rig.service.SnapshotVersion(joined, rig.id, preloadedAgent); err != nil {
			return err
		}
		if err := ledger.commitConsuming(ctx, func(ctx context.Context) error {
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			fake.Advance(50 * time.Millisecond)
			return errCommitAnswerLost
		}); !errors.Is(err, errCommitAnswerLost) {
			t.Errorf("the commit ended with %v, want its lost answer", err)
		}
		return nil
	})
	if !slices.Contains(strings.Fields(line), "edit_commit_ms=50") {
		t.Errorf("the request line of an edit whose commit failed after 50 ms has no edit_commit_ms=50:\n%s", line)
	}
}

func TestAWriteThatNoDocumentCanJudgeIsRefused(t *testing.T) {
	t.Parallel()
	service, _, _, id := newPreloadService(t, foxText)
	letters := []roombus.Answer{{Process: "another", Holds: true, Updates: crdt.EncodeStateAsUpdateV1(crdt.New(), nil)}}
	for _, row := range []struct {
		name    string
		cold    bool
		answers []roombus.Answer
		refused bool
	}{
		{name: "the document that it copied is closed", refused: true},
		{name: "the document that it copied is closed and another process has changes", answers: letters, refused: true},
		{name: "another process has changes of a document that is closed here", cold: true, answers: letters, refused: true},
		{name: "nobody has the document open", cold: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			write := &liveWrite{artifactID: id, cold: row.cold, written: pmdoc.ReadBlocks(nil, nil).With(nil, nil, nil)}
			err := service.refuseChangedByOthers(write, row.answers)
			if row.refused {
				requireBlockChanging(t, err, ErrBlockChanging{Again: true})
			} else if err != nil {
				t.Errorf("the write of a document that nobody has open: %v", err)
			}
		})
	}
}
