package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestEachCommentStandsOnOnePlaceOfItsOwnWords(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}

	t.Run("a copy above the original, then a split of the original", func(t *testing.T) {
		newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceEveryRow...).run(t, []onePlaceStep{
			{[]onePlaceEdit{copyBlock(1, 0, freshBlockID)}, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"}},
			{[]onePlaceEdit{splitBlock(2, "blue")}, onePlaceWant{drawn: "A blue sky. | Intro. | A  | [blue] sky. | Other. | Tail.", quote: "blue"}},
		})
	})
	t.Run("a copy with the original's block id", func(t *testing.T) {
		newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceComments...).run(t, []onePlaceStep{
			{[]onePlaceEdit{copyBlock(1, 0, sameBlockID)}, onePlaceWant{drawn: "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue", cleared: true}},
			{[]onePlaceEdit{changeWords(3, "Other", "More")}, onePlaceWant{drawn: "A [blue] sky. | Intro. | A [blue] sky. | More. | Tail.", quote: "blue", cleared: true}},
		})
	})
	t.Run("the words twice in one paragraph, then one of them deleted", func(t *testing.T) {
		newOnePlaceDocument(t, service, "Intro.\n\nblue then , done.\n\nTail.\n", "blue", onePlaceComments...).run(t, []onePlaceStep{
			{[]onePlaceEdit{copyWords(1, "blue", 1, "then ")}, onePlaceWant{drawn: "Intro. | [blue] then [blue], done. | Tail.", quote: "blue"}},
			{[]onePlaceEdit{deleteWords(1, "blue then ")}, onePlaceWant{drawn: "Intro. | [blue], done. | Tail.", quote: "blue"}},
		})
	})
	t.Run("unmarked words pasted inside the commented words", func(t *testing.T) {
		newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceComments...).run(t, []onePlaceStep{
			{[]onePlaceEdit{pasteUnmarked(1, "blue", " red")}, onePlaceWant{drawn: "Intro. | A [blue] red[ sky]. | Other. | Tail.", quote: "blue sky"}},
		})
	})
	t.Run("half of the commented words moved to another paragraph", func(t *testing.T) {
		newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceComments...).run(t, []onePlaceStep{
			{[]onePlaceEdit{moveWords(1, " sky", 2, "Other.")}, onePlaceWant{drawn: "Intro. | A [blue]. | Other.[ sky] | Tail.", quote: "blue", names: "block 1"}},
		})
	})
	t.Run("a comment over two paragraphs with a paragraph written between them", func(t *testing.T) {
		d := newOnePlaceOverTwoParagraphs(t, service, "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n", 1, onePlaceComments...)
		d.run(t, []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "Between.")}, onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | Tail.", quote: "blue sky green sea"}},
			{[]onePlaceEdit{changeWords(3, "green", "grey")}, onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [grey sea] | Tail.", quote: "blue sky grey sea"}},
		})
		d.anchors = d.anchors[:1]
		d.upload(t, "Tail.", "Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [grey sea] | Tail, changed.", quote: "blue sky grey sea"})
	})
	t.Run("the accept of a replace while a copy carries its mark", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceReplace)
		d.peerEdits(t, copyBlock(1, 0, freshBlockID))
		if err := d.accept(bob); err != nil {
			t.Fatalf("accept the suggestion: %v", err)
		}
		d.requireDrawnUntilSettled(t, "after the accept", "A blue sky. | Intro. | A green sky. | Other. | Tail.")
	})
	t.Run("the accept of a replace on two equal texts", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, "Intro.\n\nblue then , done.\n\nTail.\n", "blue", onePlaceReplace)
		d.peerEdits(t, copyWords(1, "blue", 1, "then "))
		d.requireRefusedAccept(t, bob)
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | [blue] then [blue], done. | Tail.", quote: "blue"})
		d.requireRefusedAccept(t, bob)
	})
	t.Run("the reject of an insert on two equal texts", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, "Intro.\n\nblue then , done.\n\nTail.\n", "blue", onePlaceInsert)
		d.peerEdits(t, copyWords(1, "blue", 1, "then "))
		d.settle(t)
		d.requireStanding(t, "after the settlement", "Intro. | [blue] then [blue], done. | Tail.")
		if err := d.reject(bob); err != nil {
			t.Fatalf("reject the insert: %v", err)
		}
		d.requireDrawnUntilSettled(t, "after the reject", "Intro. |  then , done. | Tail.")
	})
	t.Run("a settlement that only takes marks off", func(t *testing.T) {
		d := newOnePlaceDocumentOnOccurrence(t, service, "Intro.\n\nA blue sky.\n\nA blue sea.\n", "blue", 0, onePlaceComments...)
		version := latestVersionNumber(t, service, d.artifactID)
		alice := model.Actor{Kind: "user", ID: "alice@example.com"}
		editAsConnectedPeer(t, service, d.artifactID, 1, alice, func(tree *pmdoc.Node) *pmdoc.Node {
			marks := takeRuns(t, tree.Children[1], "blue")[0].Marks
			for _, run := range takeRuns(t, tree.Children[2], "blue") {
				run.Marks = marks
			}
			return tree
		})
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | A [blue] sky. | A blue sea.", quote: "blue"})
		if after := latestVersionNumber(t, service, d.artifactID); after != version {
			t.Errorf("the settlement that took marks off left the document at version %d, want %d: it changed no text", after, version)
		}
		if notice, open := readEditNotice(t, service, d.artifactID); open {
			t.Errorf("the settlement that took marks off opened the edit notice %+v, want none", notice)
		}
	})
}

func TestACopyOfACommentedBlockLosesTheMark(t *testing.T) {
	t.Parallel()
	const whole = "Intro.\n\nblue\n\nTail.\n"
	above := onePlaceWant{drawn: "Intro. | A blue sky. | A [blue] sky. | Other. | Tail.", quote: "blue"}
	below := onePlaceWant{drawn: "Intro. | A [blue] sky. | A blue sky. | Other. | Tail.", quote: "blue"}
	atTheEnd := onePlaceWant{drawn: "Intro. | A [blue] sky. | Other. | Tail. | A blue sky.", quote: "blue"}
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"above it", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 1, freshBlockID)}, above}}},
		{"above it, with no block id", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 1, noBlockID)}, above}}},
		{"below it", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 2, freshBlockID)}, below}}},
		{"at the end, with no block id", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 4, noBlockID)}, atTheEnd}}},
		{"above it and below it", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 0, freshBlockID), copyBlock(2, 5, freshBlockID)},
			onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail. | A blue sky.", quote: "blue"}}}},
		{"a whole paragraph directly above it", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 1, freshBlockID)},
			onePlaceWant{drawn: "Intro. | blue | [blue] | Tail.", quote: "blue"}}}},
		{"a whole paragraph directly above it, with no block id", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 1, noBlockID)},
			onePlaceWant{drawn: "Intro. | blue | [blue] | Tail.", quote: "blue"}}}},
		{"a whole paragraph directly below it", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 2, freshBlockID)},
			onePlaceWant{drawn: "Intro. | [blue] | blue | Tail.", quote: "blue"}}}},
	})
}

func TestACopyOfCommentedWordsLosesTheMark(t *testing.T) {
	t.Parallel()
	const list = "- one\n- two\n\nA blue sky.\n\n- three\n"
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"in a paragraph above", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyWords(1, "blue", 0, "Intro.")},
			onePlaceWant{drawn: "Intro.blue | A [blue] sky. | Other. | Tail.", quote: "blue"}}}},
		{"in a paragraph below", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyWords(1, "blue", 3, "")},
			onePlaceWant{drawn: "Intro. | A [blue] sky. | Other. | blueTail.", quote: "blue"}}}},
		{"in a list item above", list, "blue", []onePlaceStep{{[]onePlaceEdit{copyWords(2, "blue", 0, "one")},
			onePlaceWant{drawn: "oneblue | two | A [blue] sky. | three", quote: "blue"}}}},
		{"in a list item below", list, "blue", []onePlaceStep{{[]onePlaceEdit{copyWords(2, "blue", 3, "three")},
			onePlaceWant{drawn: "one | two | A [blue] sky. | threeblue", quote: "blue"}}}},
		{"in another item of the comment's own list", "- one\n- two\n- blue sky\n", "blue", []onePlaceStep{{[]onePlaceEdit{copyWords(2, "blue", 1, "two")},
			onePlaceWant{drawn: "one | twoblue | [blue] sky", quote: "blue"}}}},
	})
}

func TestAfterACopysSettlementTheCommentFollowsItsOwnWords(t *testing.T) {
	t.Parallel()
	var deleted *pmdoc.Node
	copied := onePlaceStep{[]onePlaceEdit{copyBlock(1, 0, freshBlockID)}, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"}}
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"an edit of the original", onePlaceText, "blue", []onePlaceStep{copied,
			{[]onePlaceEdit{changeWords(2, "blue", "azure")}, onePlaceWant{drawn: "A blue sky. | Intro. | A [azure] sky. | Other. | Tail.", quote: "azure"}}}},
		{"an edit of the copy", onePlaceText, "blue", []onePlaceStep{copied,
			{[]onePlaceEdit{changeWords(0, "blue", "red")}, onePlaceWant{drawn: "A red sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"}}}},
		{"a move of the original above the copy", onePlaceText, "blue", []onePlaceStep{copied,
			{[]onePlaceEdit{moveBlock(2, 0)}, onePlaceWant{drawn: "A [blue] sky. | A blue sky. | Intro. | Other. | Tail.", quote: "blue"}}}},
		{"a cut of the words, pasted into another paragraph", onePlaceText, "blue", []onePlaceStep{copied,
			{[]onePlaceEdit{moveWords(2, "blue", 4, "Tail.")}, onePlaceWant{drawn: "A blue sky. | Intro. | A  sky. | Other. | Tail.[blue]", quote: "blue"}}}},
		{"a delete of the original, then its undo", onePlaceText, "blue", []onePlaceStep{copied,
			{[]onePlaceEdit{cutBlock(2, &deleted)}, onePlaceWant{drawn: "A blue sky. | Intro. | Other. | Tail.", quote: "blue"}},
			{[]onePlaceEdit{putBlock(2, &deleted)}, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"}}}},
	})
}

func TestACopyEditedBeforeTheSettlementKeepsTheMarkBesideTheComment(t *testing.T) {
	t.Parallel()
	const whole = "Intro.\n\nblue\n\nTail.\n"
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"in a block above", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 0, freshBlockID), changeWords(0, "blue", "red")},
			onePlaceWant{drawn: "A [red] sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue", names: "block 2"}}}},
		{"a whole paragraph directly above", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 1, freshBlockID), changeWords(1, "blue", "red")},
			onePlaceWant{drawn: "Intro. | [red] | [blue] | Tail.", quote: "blue", names: "block 2"}}}},
		{"a whole paragraph directly below", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 2, freshBlockID), changeWords(2, "blue", "red")},
			onePlaceWant{drawn: "Intro. | [blue] | [red] | Tail.", quote: "blue", names: "block 1"}}}},
		{"in the comment's own paragraph", "Intro.\n\nOn , a blue sky.\n\nTail.\n", "blue", []onePlaceStep{{[]onePlaceEdit{copyWords(1, "blue", 1, "On "), changeWords(1, "blue", "red")},
			onePlaceWant{drawn: "Intro. | On [red], a [blue] sky. | Tail.", quote: "blue"}}}},
	})
}

func TestMarkedWordsInTwoBlocksOfTheNamedIDKeepTheMarkWhereOneHoldsTheQuote(t *testing.T) {
	t.Parallel()
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"the copy above edited", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 0, sameBlockID), changeWords(0, "blue", "red")},
			onePlaceWant{drawn: "A [red] sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue", names: "block 2"}}}},
		{"the copy below edited", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 4, sameBlockID), changeWords(4, "blue", "red")},
			onePlaceWant{drawn: "Intro. | A [blue] sky. | Other. | Tail. | A [red] sky.", quote: "blue", names: "block 1"}}}},
		{"the original below the copy edited", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 0, sameBlockID), changeWords(2, "blue", "azure")},
			onePlaceWant{drawn: "A [blue] sky. | Intro. | A [azure] sky. | Other. | Tail.", quote: "blue", names: "block 0"}}}},
		{"the original above the copy edited", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 4, sameBlockID), changeWords(1, "blue", "azure")},
			onePlaceWant{drawn: "Intro. | A [azure] sky. | Other. | Tail. | A [blue] sky.", quote: "blue", names: "block 4"}}}},
	})
}

func TestTheOriginalEditedBesideACopyBeforeTheSettlement(t *testing.T) {
	t.Parallel()
	const whole = "Intro.\n\nblue\n\nTail.\n"
	var before *pmdoc.Node
	keepOriginal := func(_ *testing.T, tree *pmdoc.Node) { before = copyOfNode(tree.Children[2]) }
	undo := func(_ *testing.T, tree *pmdoc.Node) { tree.Children[2] = copyOfNode(before) }
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"to words without the quote, then the edit's undo", onePlaceText, "blue", []onePlaceStep{
			{[]onePlaceEdit{copyBlock(1, 0, freshBlockID), keepOriginal, changeWords(2, "blue", "azure")},
				onePlaceWant{drawn: "A [blue] sky. | Intro. | A [azure] sky. | Other. | Tail.", quote: "blue", names: "block 2"}},
			{[]onePlaceEdit{undo}, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"}}}},
		{"to words that still hold the quote", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 0, freshBlockID), changeWords(2, "blue", "blue!")},
			onePlaceWant{drawn: "A blue sky. | Intro. | A [blue!] sky. | Other. | Tail.", quote: "blue!"}}}},
		{"to words that still hold the quote, behind its copy in one paragraph", "Intro.\n\nTake  and blue today.\n\nTail.\n", "blue", []onePlaceStep{{
			[]onePlaceEdit{changeWords(1, "blue", "blue!"), copyWords(1, "blue", 1, "Take ")},
			onePlaceWant{drawn: "Intro. | Take [blue] and [blue!] today. | Tail.", quote: "blue"}}}},
		{"a whole paragraph directly below its copy", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 1, freshBlockID), changeWords(2, "blue", "azure")},
			onePlaceWant{drawn: "Intro. | [blue] | [azure] | Tail.", quote: "blue", names: "block 2"}}}},
		{"a whole paragraph directly above its copy", whole, "blue", []onePlaceStep{{[]onePlaceEdit{copyBlock(1, 2, freshBlockID), changeWords(1, "blue", "azure")},
			onePlaceWant{drawn: "Intro. | [azure] | [blue] | Tail.", quote: "blue", names: "block 1"}}}},
	})
}

func TestTornCommentedWordsKeepTheMarkOnEachPart(t *testing.T) {
	t.Parallel()
	var gone *pmdoc.Node
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"split, with a paragraph written between", onePlaceText, "blue sky", []onePlaceStep{{[]onePlaceEdit{splitBlock(1, " sky"), writeParagraph(2, "Between.")},
			onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sky]. | Other. | Tail.", quote: "blue", names: "block 1"}}}},
		{"both halves moved into one other paragraph", "Intro.\n\nA blue sky.\n\nOther.\n", "blue sky", []onePlaceStep{{[]onePlaceEdit{
			moveWords(1, " sky", 2, "Other."), pasteUnmarked(2, "Other.", " and"), moveWords(1, "blue", 2, "Other.")},
			onePlaceWant{drawn: "Intro. | A . | Other.[blue] and[ sky]", quote: "blue sky"}}}},
		{"the halves moved into two other paragraphs", onePlaceText, "blue sky", []onePlaceStep{{[]onePlaceEdit{moveWords(1, " sky", 2, "Other."), moveWords(1, "blue", 0, "Intro.")},
			onePlaceWant{drawn: "Intro.[blue] | A . | Other.[ sky] | Tail.", quote: "blue sky", names: "block 1"}}}},
		{"the halves moved into two other paragraphs and the named one deleted", onePlaceText, "blue sky", []onePlaceStep{{[]onePlaceEdit{
			moveWords(1, " sky", 2, "Other."), moveWords(1, "blue", 0, "Intro."), cutBlock(1, &gone)},
			onePlaceWant{drawn: "Intro.[blue] | Other.[ sky] | Tail.", quote: "blue sky"}}}},
	})
}

func TestTornWordsAreOnePlaceAgainOnceTheyStandTogether(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	kinds := []onePlaceKind{onePlaceReplace, onePlaceOpenComment, onePlaceOpenAsk}
	edits := func(edits ...onePlaceEdit) func(*testing.T, *onePlaceDocument) {
		return func(t *testing.T, d *onePlaceDocument) { d.peerEdits(t, edits...) }
	}
	uploads := func(markdown string) func(*testing.T, *onePlaceDocument) {
		return func(t *testing.T, d *onePlaceDocument) {
			if _, err := joinedReplaceText(d.service, d.artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("upload the text: %v", err)
			}
		}
	}
	joinHalves := func(_ *testing.T, tree *pmdoc.Node) {
		first, second := tree.Children[1], tree.Children[2]
		first.Children = append(slices.Clone(first.Children), second.Children...)
		tree.Children = slices.Delete(tree.Children, 2, 3)
	}
	const apart = "Intro. | A [blue] | [ sky]. | Other. | Tail."
	for _, row := range []struct {
		name            string
		change          []onePlaceEdit
		together        func(*testing.T, *onePlaceDocument)
		drawn, quote    string
		names, accepted string
	}{
		{"the paragraph between deleted", nil, edits(cutOutBlock(2)), apart, "blue sky", "block 1", "Intro. | A green | . | Other. | Tail."},
		{"the paragraph between deleted by an upload", nil, uploads("Intro.\n\nA blue\n\nsky.\n\nOther.\n\nTail.\n"),
			"Intro. | A [blue] | [sky]. | Other. | Tail.", "blue sky", "block 1", "Intro. | A green | . | Other. | Tail."},
		{"the paragraph between deleted and the halves joined", nil, edits(cutOutBlock(2), joinHalves),
			"Intro. | A [blue sky]. | Other. | Tail.", "blue sky", "", "Intro. | A green. | Other. | Tail."},
		{"the first half changed before", []onePlaceEdit{changeWords(1, "blue", "azure")}, edits(cutOutBlock(2)),
			"Intro. | A [azure] | [ sky]. | Other. | Tail.", "azure sky", "block 1", "Intro. | A green | . | Other. | Tail."},
		{"the second half changed before", []onePlaceEdit{changeWords(3, "sky", "sea")}, edits(cutOutBlock(2)),
			"Intro. | A [blue] | [ sea]. | Other. | Tail.", "blue sea", "block 1", "Intro. | A green | . | Other. | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), onePlaceText, "blue sky", kinds...)
			d.peerEdits(t, splitBlock(1, " sky"), writeParagraph(2, "Between."))
			d.settle(t)
			d.require(t, onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sky]. | Other. | Tail.", quote: "blue sky", names: "block 1"})
			d.requireRefusedAccept(t, bob)
			d.peerEdits(t, row.change...)
			d.settle(t)
			row.together(t, d)
			d.settle(t)
			d.require(t, onePlaceWant{drawn: row.drawn, quote: row.quote, names: row.names})
			if err := d.accept(bob); err != nil {
				t.Fatalf("accept the suggestion: %v", err)
			}
			if left := drawPlaces(liveTree(t, d.service, d.artifactID), "", ""); left != row.accepted {
				t.Errorf("after the accept the document reads\n\t%s\nwant\n\t%s", left, row.accepted)
			}
		})
	}
}

func TestAListItemThatLeavesItsListAndComesBackTakesNoMarkOffTheOther(t *testing.T) {
	t.Parallel()
	kinds := []onePlaceKind{onePlaceReplace, onePlaceOpenComment, onePlaceOpenAsk}
	moveBack := func(_ *testing.T, tree *pmdoc.Node) {
		list := tree.Children[1]
		item := copyOfNode(list.Children[0])
		item.Children = []*pmdoc.Node{tree.Children[3]}
		freshBlockID(item)
		list.Children = append(slices.Clone(list.Children), item)
		tree.Children = slices.Delete(tree.Children, 2, 4)
	}
	for _, items := range []struct{ name, first, second string }{
		{"the second begins with the words of the first", "Check pump", "Check pump twice"},
		{"two different items", "blue sky", "green sea"},
	} {
		for _, last := range []struct {
			name string
			move func(*testing.T, *onePlaceDocument)
		}{
			{"a page", func(t *testing.T, d *onePlaceDocument) { d.peerEdits(t, moveOutOfTheList(0)) }},
			{"an upload", func(t *testing.T, d *onePlaceDocument) {
				d.upload(t, "- "+items.first+"\n- "+items.second+"\n", "- "+items.second+"\n\nBetween.\n\n"+items.first+"\n")
			}},
		} {
			t.Run(items.name+", the first moved out by "+last.name, func(t *testing.T) {
				t.Parallel()
				d := newOnePlaceText(t, newOnePlaceService(t), "Intro.\n\n- "+items.first+"\n- "+items.second+"\n\nTail.\n")
				for _, kind := range kinds {
					d.anchorOnBlocks(t, kind, 1, 2)
				}
				quote := items.first + " " + items.second
				d.settle(t)
				d.peerEdits(t, moveOutOfTheList(1))
				d.settle(t)
				d.require(t, onePlaceWant{drawn: fmt.Sprintf("Intro. | [%s] | Between. | [%s] | Tail.", items.first, items.second), quote: quote, names: "bullet_list"})
				d.peerEdits(t, moveBack)
				d.settle(t)
				d.require(t, onePlaceWant{drawn: fmt.Sprintf("Intro. | [%s] | [%s] | Tail.", items.first, items.second), quote: quote, names: "bullet_list"})
				last.move(t, d)
				d.settle(t)
				d.require(t, onePlaceWant{drawn: fmt.Sprintf("Intro. | [%s] | Between. | [%s] | Tail.", items.second, items.first), quote: quote, names: "bullet_list"})
			})
		}
	}
}

func TestAPlaceThatStandsAloneIsTheCommentsOwn(t *testing.T) {
	t.Parallel()
	azure := onePlaceWant{drawn: "Intro. | A  sky. | Other.[azure] | Tail.", quote: "azure"}
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"changed, then Enter before it", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{changeWords(1, "blue", "blue!"), splitBlock(1, "blue!")},
			onePlaceWant{drawn: "Intro. | A  | [blue!] sky. | Other. | Tail.", quote: "blue!"}}}},
		{"changed, then cut and pasted into another paragraph", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{changeWords(1, "blue", "azure"), moveWords(1, "azure", 2, "Other.")}, azure}}},
		{"cut and pasted into another paragraph, then changed", onePlaceText, "blue", []onePlaceStep{{[]onePlaceEdit{moveWords(1, "blue", 2, "Other."), changeWords(2, "blue", "azure")}, azure}}},
	})
}

func TestAPlaceOnOtherWordsIsNotTheCommentsWhileItsBlockHoldsTheQuote(t *testing.T) {
	t.Parallel()
	var held []pmdoc.Mark
	const twice = "Intro.\n\nblue then blue.\n\nOther.\n\nTail.\n"
	runOnePlaceRows(t, onePlaceEveryRow, []onePlaceRow{
		{"the mark goes to other words, then its undo", onePlaceText, "blue", []onePlaceStep{
			{[]onePlaceEdit{takeMark(1, "blue", &held), putMark(2, "Other", &held)},
				onePlaceWant{drawn: "Intro. | A blue sky. | Other. | Tail.", quote: "blue", keeps: "A blue sky."}},
			{[]onePlaceEdit{putMark(1, "blue", &held)}, onePlaceWant{drawn: "Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"}},
		}},
		{"the mark goes to two words of another paragraph", "Intro.\n\nA blue sky.\n\nOther long words.\n", "blue", []onePlaceStep{
			{[]onePlaceEdit{takeMark(1, "blue", &held), putMark(2, "Other", &held), putMark(2, "words", &held)},
				onePlaceWant{drawn: "Intro. | A blue sky. | Other long words.", quote: "blue", keeps: "A blue sky."}},
		}},
	})
	service := newOnePlaceService(t)
	for _, row := range []onePlaceRow{
		{"one of the two is moved and changed", twice, "blue", []onePlaceStep{
			{[]onePlaceEdit{moveWords(1, "blue", 2, "Other."), changeWords(2, "blue", "azure")},
				onePlaceWant{drawn: "Intro. |  then blue. | Other.azure | Tail.", quote: "blue", keeps: " then blue."}},
		}},
		{"one of the two is moved, and changed after a settlement", twice, "blue", []onePlaceStep{
			{[]onePlaceEdit{moveWords(1, "blue", 2, "Other.")}, onePlaceWant{drawn: "Intro. |  then blue. | Other.[blue] | Tail.", quote: "blue"}},
			{[]onePlaceEdit{changeWords(2, "blue", "azure")}, onePlaceWant{drawn: "Intro. |  then blue. | Other.[azure] | Tail.", quote: "azure"}},
		}},
		{"one of the two is moved and changed to words that hold the quote", twice, "blue", []onePlaceStep{
			{[]onePlaceEdit{moveWords(1, "blue", 2, "Other."), changeWords(2, "blue", "blue!")},
				onePlaceWant{drawn: "Intro. |  then blue. | Other.[blue!] | Tail.", quote: "blue!"}},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			newOnePlaceDocumentOnOccurrence(t, service, row.markdown, row.quote, 0, onePlaceEveryRow...).run(t, row.steps)
		})
	}
}

func TestTheOtherSettlementsFindTheCommentsPlaceBeforeTheyRepairTheIDs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle func(context.Context, *Service) error
	}{
		{"the settlement before an issue closes", func(ctx context.Context, service *Service) error {
			return service.SettleIssueDocuments(ctx, "DOC-1")
		}},
		{"the backfill of block ids", func(ctx context.Context, service *Service) error {
			reports, err := service.BackfillBlockIDs(ctx)
			for _, report := range reports {
				if err == nil {
					err = report.Err
				}
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			service := newOnePlaceService(t)
			named := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceComments...)
			named.peerEdits(t, copyBlock(1, 0, freshBlockID), copyBlock(3, 5, sameBlockID))
			doubtful := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceComments...)
			doubtful.peerEdits(t, copyBlock(1, 0, sameBlockID))
			namedWant := onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail. | Other.", quote: "blue"}
			doubtfulWant := onePlaceWant{drawn: "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue", cleared: true}
			for _, d := range []*onePlaceDocument{named, doubtful} {
				waitForLandedAppends(t, service, d.artifactID)
			}
			if err := row.settle(context.Background(), service); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			named.require(t, namedWant)
			doubtful.require(t, doubtfulWant)
			for _, d := range []*onePlaceDocument{named, doubtful} {
				d.settle(t)
			}
			named.require(t, namedWant)
			doubtful.require(t, doubtfulWant)
		})
	}
}

func TestAPhraseThatLostTheMarkOfAWordIsStillOnePlace(t *testing.T) {
	t.Parallel()
	const text, phrase = "Intro.\n\nAlpha beta gamma delta end.\n\nTail.\n", "beta gamma delta"
	runOnePlaceRows(t, onePlaceComments, []onePlaceRow{
		{"the middle word, beside a marked copy", text, phrase, []onePlaceStep{{[]onePlaceEdit{copyWords(1, phrase, 0, "Intro."), unmarkWords(1, "gamma")},
			onePlaceWant{drawn: "Intro.beta gamma delta | Alpha [beta ]gamma[ delta] end. | Tail.", quote: phrase}}}},
		{"the first word, beside a marked copy", text, phrase, []onePlaceStep{{[]onePlaceEdit{copyWords(1, phrase, 0, "Intro."), unmarkWords(1, "beta")},
			onePlaceWant{drawn: "Intro.beta gamma delta | Alpha beta[ gamma delta] end. | Tail.", quote: phrase}}}},
	})
}

func TestAWordThatLostTheMarkStaysInTheQuote(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	const text, phrase = "Intro.\n\nSay ba be bi now.\n\nTail.\n", "ba be bi"
	for _, row := range []struct{ word, drawn string }{
		{"ba", "Intro. | Say ba[ be bi] now. | Tail."},
		{"be", "Intro. | Say [ba ]be[ bi] now. | Tail."},
		{"bi", "Intro. | Say [ba be ]bi now. | Tail."},
	} {
		t.Run(row.word, func(t *testing.T) {
			d := newOnePlaceDocument(t, service, text, phrase, onePlaceOpenComment)
			d.run(t, []onePlaceStep{{[]onePlaceEdit{unmarkWords(1, row.word)}, onePlaceWant{drawn: row.drawn, quote: phrase}}})
			d.upload(t, "Tail.", "Tail, changed.")
			d.settle(t)
			d.require(t, onePlaceWant{drawn: "Intro. | Say [ba be bi] now. | Tail, changed.", quote: phrase})
		})
	}
	t.Run("a word deleted from the text", func(t *testing.T) {
		newOnePlaceDocument(t, service, text, phrase, onePlaceComments...).run(t, []onePlaceStep{
			{[]onePlaceEdit{deleteWords(1, "ba ")}, onePlaceWant{drawn: "Intro. | Say [be bi] now. | Tail.", quote: "be bi"}},
		})
	})
	for _, row := range []struct {
		name string
		edit onePlaceEdit
		want onePlaceWant
	}{
		{"the middle word, then Enter before the phrase", splitBlock(1, "ba"),
			onePlaceWant{drawn: "Intro. | Say  | [ba ]be[ bi] now. | Tail.", quote: phrase}},
		{"the middle word, then Enter after the phrase", splitBlock(1, " now"),
			onePlaceWant{drawn: "Intro. | Say [ba ]be[ bi] |  now. | Tail.", quote: phrase}},
		{"the middle word, then a copy of the paragraph above it", copyBlock(1, 0, freshBlockID),
			onePlaceWant{drawn: "Say [ba ]be[ bi] now. | Intro. | Say [ba ]be[ bi] now. | Tail.", quote: phrase, names: "block 2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			newOnePlaceDocument(t, service, text, phrase, onePlaceComments...).run(t, []onePlaceStep{
				{[]onePlaceEdit{unmarkWords(1, "be"), row.edit}, row.want},
			})
		})
	}
	t.Run("each word cut and pasted back, one after the other", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, text, phrase, onePlaceComments...)
		d.run(t, []onePlaceStep{
			{[]onePlaceEdit{unmarkWords(1, "ba")}, onePlaceWant{drawn: "Intro. | Say ba[ be bi] now. | Tail.", quote: phrase}},
			{[]onePlaceEdit{unmarkWords(1, "be")}, onePlaceWant{drawn: "Intro. | Say ba[ ]be[ bi] now. | Tail.", quote: phrase}},
			{[]onePlaceEdit{unmarkWords(1, "bi")}, onePlaceWant{drawn: "Intro. | Say ba[ ]be[ ]bi now. | Tail.", quote: phrase}},
		})
		d.anchors = d.anchors[:1]
		d.upload(t, "Tail.", "Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | Say [ba be bi] now. | Tail, changed.", quote: phrase})
	})
}

func TestAPhraseThatOverlapsItselfHasOnePlaceWhereItsPartsTogetherHaveOne(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	const (
		four   = "Intro.\n\nSay ha ha ha ha now.\n\nTail.\n"
		five   = "Intro.\n\nSay ha ha ha ha ha now.\n\nTail.\n"
		phrase = "ha ha ha"
	)
	for _, row := range []struct {
		name, markdown string
		edits          []onePlaceEdit
		want           onePlaceWant
	}{
		{"four words, the first and the third marked", four, []onePlaceEdit{leaveMarkOn(1, "ha", 1, 3)},
			onePlaceWant{drawn: "Intro. | Say [ha] ha [ha] ha now. | Tail.", quote: phrase}},
		{"four words, the first and the last marked", four, []onePlaceEdit{leaveMarkOn(1, "ha", 1, 4)},
			onePlaceWant{drawn: "Intro. | Say [ha] ha ha [ha] now. | Tail.", quote: phrase}},
		{"four words, copied with a block id of the copy's own", four, []onePlaceEdit{leaveMarkOn(1, "ha", 1, 3), copyBlock(1, 0, freshBlockID)},
			onePlaceWant{drawn: "Say [ha] ha [ha] ha now. | Intro. | Say [ha] ha [ha] ha now. | Tail.", quote: phrase, names: "block 2"}},
		{"four words, copied with the original's block id", four, []onePlaceEdit{leaveMarkOn(1, "ha", 1, 3), copyBlock(1, 0, sameBlockID)},
			onePlaceWant{drawn: "Say [ha] ha [ha] ha now. | Intro. | Say [ha] ha [ha] ha now. | Tail.", quote: phrase, names: "no block of the document"}},
		{"five words, the first and the third marked", five, []onePlaceEdit{leaveMarkOn(1, "ha", 1, 3)},
			onePlaceWant{drawn: "Intro. | Say [ha] ha [ha] ha ha now. | Tail.", quote: phrase}},
		{"five words, the second and the fourth marked", five, []onePlaceEdit{leaveMarkOn(1, "ha", 2, 4)},
			onePlaceWant{drawn: "Intro. | Say ha [ha] ha [ha] ha now. | Tail.", quote: phrase}},
		{"five words, the first and the last marked", five, []onePlaceEdit{leaveMarkOn(1, "ha", 1, 5)},
			onePlaceWant{drawn: "Intro. | Say [ha] ha ha ha [ha] now. | Tail.", quote: phrase}},
		{"five words, the second and the third marked", five, []onePlaceEdit{leaveMarkOn(1, "ha", 2, 3)},
			onePlaceWant{drawn: "Intro. | Say ha [ha] [ha] ha ha now. | Tail.", quote: phrase}},
	} {
		t.Run(row.name, func(t *testing.T) {
			newOnePlaceDocumentOnOccurrence(t, service, row.markdown, phrase, 0, onePlaceComments...).run(t, []onePlaceStep{{row.edits, row.want}})
		})
	}
	for _, row := range []struct {
		name  string
		edits []onePlaceEdit
		want  onePlaceWant
	}{
		{"an upload", nil, onePlaceWant{drawn: "Intro. | Say [ha ha ha] ha now. | Tail, changed.", quote: phrase}},
		{"an upload beside a copy with a block id of its own", []onePlaceEdit{copyBlock(1, 0, freshBlockID)},
			onePlaceWant{drawn: "Say [ha] ha [ha] ha now. | Intro. | Say [ha ha ha] ha now. | Tail, changed.", quote: phrase, names: "block 2"}},
		{"an upload beside a copy with the original's block id", []onePlaceEdit{copyBlock(1, 0, sameBlockID)},
			onePlaceWant{drawn: "Say [ha ha ha] ha now. | Intro. | Say [ha] ha [ha] ha now. | Tail, changed.", quote: phrase, names: "block 0"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocumentOnOccurrence(t, service, four, phrase, 0, onePlaceOpenComment)
			d.peerEdits(t, append([]onePlaceEdit{leaveMarkOn(1, "ha", 1, 3)}, row.edits...)...)
			d.upload(t, "Tail.", "Tail, changed.")
			d.settle(t)
			d.require(t, row.want)
		})
	}
}

func TestMarkedWordsOnBothSidesOfAParagraphBorderAreTwoPlaces(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	newOnePlaceDocumentOnOccurrence(t, service, "Intro words\n\nOther beta two\n\nbeta own\n\nOutro\n", "beta", 1, onePlaceComments...).run(t, []onePlaceStep{
		{[]onePlaceEdit{pasteUnmarked(1, "two", " "), copyWords(2, "beta", 1, "two ")},
			onePlaceWant{drawn: "Intro words | Other beta two beta | [beta] own | Outro", quote: "beta"}},
	})
}

func TestAClosedCommentOnTwoEqualTextsOfItsBlockKeepsBothMarks(t *testing.T) {
	t.Parallel()
	d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nblue then , done.\n\nTail.\n", "blue", onePlaceResolvedComment)
	d.peerEdits(t, copyWords(1, "blue", 1, "then "))
	d.settle(t)
	d.require(t, onePlaceWant{drawn: "Intro. | [blue] then [blue], done. | Tail.", quote: "blue"})
}

func TestAClosedRowWhoseDeletedBlockComesBackTwiceKeepsBothMarks(t *testing.T) {
	t.Parallel()
	d := newOnePlaceDocument(t, newOnePlaceService(t), onePlaceText, "blue", onePlaceResolvedComment, onePlaceAnsweredAsk)
	var held *pmdoc.Node
	d.run(t, []onePlaceStep{
		{[]onePlaceEdit{cutBlock(1, &held)}, onePlaceWant{drawn: "Intro. | Other. | Tail.", quote: "blue", cleared: true}},
		{[]onePlaceEdit{putBlock(1, &held), putBlock(3, &held)}, onePlaceWant{drawn: "Intro. | A [blue] sky. | Other. | A [blue] sky. | Tail.", quote: "blue", cleared: true}},
	})
}

func (d *onePlaceDocument) storeOrphansWithoutBlocks(t *testing.T) {
	t.Helper()
	for _, anchor := range d.anchors {
		if _, err := d.service.store.Pool.Exec(context.Background(),
			fmt.Sprintf(`update %s set anchor = anchor - 'block_id' || '{"orphaned": true}' where id = $1`, anchor.table), anchor.id); err != nil {
			t.Fatalf("make %s an orphan that names no block: %v", anchor.name, err)
		}
	}
}

func keepMarksOf(at int, words string, into *[]pmdoc.Mark) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		*into = slices.Clone(takeRuns(t, onePlaceTextblocks(tree)[at], words)[0].Marks)
	}
}

func TestAClosedOrphanThatNamesNoBlockStandsAgainWhereItsMarkComesBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind   onePlaceKind
		reopen string
	}{
		{onePlaceResolvedComment, ""},
		{onePlaceAnsweredAsk, ""},
		{onePlaceResolvedComment, `update comments set resolved = false, resolved_by = null, resolved_at = null where id = $1`},
		{onePlaceAnsweredAsk, `update asks set state = 'open', answer = null where id = $1`},
	} {
		t.Run(fmt.Sprintf("%s, reopened %t", row.kind.name, row.reopen != ""), func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nblue then , done.\n\nTail.\n", "blue", row.kind)
			var held []pmdoc.Mark
			d.peerEdits(t, takeMark(1, "blue", &held))
			d.storeOrphansWithoutBlocks(t)
			d.settle(t)
			d.requireDrawn(t, "without its mark", "Intro. | blue then , done. | Tail.")
			if stored := d.row(t, d.anchors[0]); !stored.orphaned {
				t.Fatalf("%s is no orphan without its mark: %s", row.kind.name, stored.raw)
			}
			if row.reopen != "" {
				if _, err := d.service.store.Pool.Exec(context.Background(), row.reopen, d.anchors[0].id); err != nil {
					t.Fatalf("reopen %s: %v", row.kind.name, err)
				}
			}
			d.peerEdits(t, putMark(1, "blue", &held))
			d.settle(t)
			d.requireDrawn(t, "after the mark came back", "Intro. | [blue] then , done. | Tail.")
			if stored := d.row(t, d.anchors[0]); stored.orphaned || stored.quote != "blue" {
				t.Errorf("after the mark came back the row of %s reads %s, want no orphan and the quote %q", row.kind.name, stored.raw, "blue")
			}
		})
	}
}

func TestARowOverSeveralBlocksWhoseJoinedQuoteStandsInOneOfThemKeepsBothMarks(t *testing.T) {
	t.Parallel()
	d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nblue\n\nred green\n\nMiddle.\n\ngreen\n\nTail.\n", "blue", onePlaceOpenComment)
	var held []pmdoc.Mark
	var gone *pmdoc.Node
	d.peerEdits(t, keepMarksOf(1, "blue", &held), putMark(2, "red", &held), putMark(4, "green", &held), cutBlock(1, &gone))
	d.settle(t)
	d.require(t, onePlaceWant{drawn: "Intro. | [red] green | Middle. | [green] | Tail.", quote: "red green"})
}

func typeMarked(at int, after, words string, marks *[]pmdoc.Mark) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		putRuns(t, onePlaceTextblocks(tree)[at], after, []*pmdoc.Node{{Type: "text", Text: words, Marks: slices.Clone(*marks)}})
	}
}

func TestAnOrphanStandsAgainWhereAnUndoBringsItsMarkBack(t *testing.T) {
	t.Parallel()
	const text = "Intro.\n\nAlpha beta one.\n\nTail.\n"
	orphanOf := func(quote string) onePlaceWant {
		return onePlaceWant{drawn: "Intro. | Alpha  one. | Tail.", quote: quote, keeps: "Alpha  one."}
	}
	onWord := func(word string) onePlaceWant {
		return onePlaceWant{drawn: "Intro. | Alpha [" + word + "] one. | Tail.", quote: word}
	}
	var late, pieces, letters, together, changed []pmdoc.Mark
	runOnePlaceRows(t, []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk, onePlaceResolvedComment, onePlaceAnsweredAsk}, []onePlaceRow{
		{"a letter typed inside the words arrives after they went", text, "beta", []onePlaceStep{
			{[]onePlaceEdit{keepMarksOf(1, "beta", &late), deleteWords(1, "beta")}, orphanOf("beta")},
			{[]onePlaceEdit{typeMarked(1, "Alpha ", "X", &late)}, onWord("X")},
		}},
	})
	runOnePlaceRows(t, []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk}, []onePlaceRow{
		{"an undo brings the word back in two pieces", text, "beta", []onePlaceStep{
			{[]onePlaceEdit{keepMarksOf(1, "beta", &pieces), deleteWords(1, "beta")}, orphanOf("beta")},
			{[]onePlaceEdit{typeMarked(1, "Alpha ", "be", &pieces)}, onWord("be")},
			{[]onePlaceEdit{typeMarked(1, "Alpha be", "ta", &pieces)}, onWord("beta")},
		}},
		{"the word goes letter by letter, and one undo brings it back", text, "beta", []onePlaceStep{
			{[]onePlaceEdit{keepMarksOf(1, "beta", &letters), changeWords(1, "beta", "bet")}, onWord("bet")},
			{[]onePlaceEdit{changeWords(1, "bet", "be")}, onWord("be")},
			{[]onePlaceEdit{changeWords(1, "be", "b")}, onWord("b")},
			{[]onePlaceEdit{deleteWords(1, "b")}, orphanOf("b")},
			{[]onePlaceEdit{typeMarked(1, "Alpha ", "beta", &letters)}, onWord("beta")},
		}},
		{"the words go and the letter arrives before one settlement", text, "beta", []onePlaceStep{
			{[]onePlaceEdit{keepMarksOf(1, "beta", &together), deleteWords(1, "beta"), typeMarked(1, "Alpha ", "X", &together)}, onWord("X")},
		}},
		{"one of two words comes back beside another", "Intro.\n\nAlpha beta gamma one.\n\nTail.\n", "beta gamma", []onePlaceStep{
			{[]onePlaceEdit{keepMarksOf(1, "beta gamma", &changed), deleteWords(1, "beta gamma")}, orphanOf("beta gamma")},
			{[]onePlaceEdit{typeMarked(1, "Alpha ", "delta gamma", &changed)}, onWord("delta gamma")},
		}},
	})
}

func TestAWriteBesideALateLetterPutsTheCommentOnTheLetter(t *testing.T) {
	t.Parallel()
	d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nAlpha beta one.\n\nTail.\n", "beta", onePlaceOpenComment, onePlaceOpenAsk)
	var held []pmdoc.Mark
	d.peerEdits(t, keepMarksOf(1, "beta", &held), deleteWords(1, "beta"))
	d.settle(t)
	d.peerEdits(t, typeMarked(1, "Alpha ", "X", &held))
	if _, err := joinedApplyOps(d.service, d.artifactID, []model.EditOp{{Op: "replace", Find: "Tail.", With: "End."}}, model.Actor{Kind: "user", ID: "bob"}, nil); err != nil {
		t.Fatalf("write beside the late letter: %v", err)
	}
	for _, anchor := range d.anchors {
		if row := d.row(t, anchor); row.orphaned || row.quote != "X" {
			t.Errorf("after the write the row of %s reads %s, want it on the letter with the quote %q", anchor.name, row.raw, "X")
		}
	}
	d.settle(t)
	d.require(t, onePlaceWant{drawn: "Intro. | Alpha [X] one. | End.", quote: "X"})
}

func putBetween(at int, after string, node func(tree *pmdoc.Node) *pmdoc.Node) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		putRuns(t, onePlaceTextblocks(tree)[at], after, []*pmdoc.Node{node(tree)})
	}
}

func takeInline(kind string) func(tree *pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range onePlaceTextblocks(tree) {
			for index, node := range block.Children {
				if node.Type == kind {
					block.Children = slices.Delete(slices.Clone(block.Children), index, index+1)
					return node
				}
			}
		}
		return nil
	}
}

func TestAnAcceptRemovesNothingThatStandsUnmarkedBetweenTheWords(t *testing.T) {
	t.Parallel()
	const text = "Intro.\n\nA blue sky.\n\nOther ![a](https://example.com/a.png) and <kbd> and[^1] too.\n\n[^1]: Note.\n"
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, suggestion := range []onePlaceKind{onePlaceReplace, onePlaceDelete} {
		for _, inline := range []string{"image", "html", "footnote_reference"} {
			t.Run(suggestion.name+" around a node "+inline, func(t *testing.T) {
				t.Parallel()
				d := newOnePlaceDocument(t, newOnePlaceService(t), text, "blue sky", suggestion)
				d.peerEdits(t, putBetween(1, "blue", takeInline(inline)))
				requireKept := func(when string) {
					t.Helper()
					d.requireRefusedAccept(t, bob)
					if kept := takeInline(inline)(liveTree(t, d.service, d.artifactID)); kept == nil {
						t.Fatalf("%s the refused accept left no node %s in the document", when, inline)
					}
				}
				requireKept("before a settlement")
				d.settle(t)
				requireKept("after a settlement")
				if err := d.reject(bob); err != nil {
					t.Fatalf("reject the suggestion: %v", err)
				}
				tree := liveTree(t, d.service, d.artifactID)
				if drawn := drawPlaces(tree, MarkSuggestion, d.anchors[0].id); len(markedBlocks(drawn)) != 0 || takeInline(inline)(tree) == nil {
					t.Errorf("the reject left\n\t%s\nwant no mark and the node %s", drawn, inline)
				}
			})
		}
	}
	t.Run("a line break is white space", func(t *testing.T) {
		t.Parallel()
		d := newOnePlaceDocument(t, newOnePlaceService(t), text, "blue sky", onePlaceReplace)
		d.peerEdits(t, putBetween(1, "blue", func(*pmdoc.Node) *pmdoc.Node {
			return &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}}
		}))
		if err := d.accept(bob); err != nil {
			t.Fatalf("accept over a line break: %v", err)
		}
		if drawn := drawPlaces(liveTree(t, d.service, d.artifactID), "", ""); !strings.Contains(drawn, "A green.") {
			t.Errorf("the accept left\n\t%s\nwant %q in it", drawn, "A green.")
		}
	})
}

func TestACommentOnSeveralTableCellsStandsOnAllOfThem(t *testing.T) {
	t.Parallel()
	const text = "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| a1 | b1 |\n| a2 | b2 |\n\nTail.\n"
	for _, test := range []struct {
		name          string
		cells         []int
		holder        string
		drawn, quote  string
		edit          onePlaceEdit
		edited, reads string
	}{
		{"a column", []int{4, 6}, "table", "Intro. | h1 | h2 | a1 | [b1] | a2 | [b2] | Tail.", "b1 b2",
			changeWords(6, "b2", "new"), "Intro. | h1 | h2 | a1 | [b1] | a2 | [new] | Tail.", "b1 new"},
		{"a table row", []int{3, 4}, "table_row", "Intro. | h1 | h2 | [a1] | [b1] | a2 | b2 | Tail.", "a1 b1",
			changeWords(4, "b1", "new"), "Intro. | h1 | h2 | [a1] | [new] | a2 | b2 | Tail.", "a1 new"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service := newOnePlaceService(t)
			d := newOnePlaceText(t, service, text)
			for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk} {
				anchored := d.anchorOnBlocks(t, kind, test.cells...)
				holder := ""
				pmdoc.Walk(liveTree(t, service, d.artifactID), func(node *pmdoc.Node) bool {
					if node.ID() == anchored.BlockID && node.ID() != "" {
						holder = node.Type
					}
					return true
				})
				if anchored.Quote != test.quote || holder != test.holder {
					t.Fatalf("%s was created on %q in a %q, want %q in a %q", kind.name, anchored.Quote, holder, test.quote, test.holder)
				}
			}
			requireCells := func(when, drawn, quote string) {
				t.Helper()
				d.settle(t)
				d.requireStanding(t, when, drawn)
				for _, anchor := range d.anchors {
					if row := d.row(t, anchor); row.quote != quote || row.block != anchor.block {
						t.Errorf("%s the row of %s reads %s, want the quote %q and the block %q", when, anchor.name, row.raw, quote, anchor.block)
					}
				}
			}
			requireCells("after the create", test.drawn, test.quote)
			d.upload(t, "Tail.", "End.")
			requireCells("after an upload", strings.Replace(test.drawn, "Tail.", "End.", 1), test.quote)
			d.peerEdits(t, test.edit)
			requireCells("after a cell is edited", strings.Replace(test.edited, "Tail.", "End.", 1), test.reads)
		})
	}
}

func suggestOver(t *testing.T, service *Service, markdown string, kind onePlaceKind, blocks ...int) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceText(t, service, markdown)
	d.anchorOnBlocks(t, kind, blocks...)
	d.settle(t)
	return d
}

func insertColumn(at int, words string) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "table_header_row" || node.Type == "table_row" {
				cell := copyOfNode(node.Children[at])
				cell.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: words}}
				freshBlockID(cell)
				freshBlockID(cell.Children[0])
				node.Children = slices.Insert(slices.Clone(node.Children), at, cell)
			}
			return true
		})
	}
}

func TestACommentOverTwoParagraphsStaysOnThemBesideACopyOfOne(t *testing.T) {
	t.Parallel()
	const text, both = "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n", "blue sky green sea"
	service := newOnePlaceService(t)
	for _, test := range []struct {
		name  string
		steps []onePlaceStep
	}{
		{"other text between", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "Between.")}, onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | Tail.", quote: both}}}},
		{"the second one's words between", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "green sea")}, onePlaceWant{drawn: "Intro. | [blue sky] | green sea | [green sea] | Tail.", quote: both}}}},
		{"the first one's words between", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "blue sky")}, onePlaceWant{drawn: "Intro. | [blue sky] | blue sky | [green sea] | Tail.", quote: both}}}},
		{"the second one's words below", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(3, "green sea")}, onePlaceWant{drawn: "Intro. | [blue sky] | [green sea] | green sea | Tail.", quote: both}}}},
		{"the first one's words above", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(1, "blue sky")}, onePlaceWant{drawn: "Intro. | blue sky | [blue sky] | [green sea] | Tail.", quote: both}}}},
		{"the second one's words between, and the first one changed", []onePlaceStep{
			{[]onePlaceEdit{changeWords(1, "blue", "blew"), writeParagraph(2, "green sea")},
				onePlaceWant{drawn: "Intro. | [blew sky] | green sea | [green sea] | Tail.", quote: "blew sky green sea"}}}},
		{"the second one's words between, and the second one changed", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "green sea"), changeWords(3, "sea", "seal")},
				onePlaceWant{drawn: "Intro. | [blue sky] | green sea | [green seal] | Tail.", quote: "blue sky green seal"}}}},
		{"other text between, then the second one's words beside the first", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "Between.")}, onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | Tail.", quote: both}},
			{[]onePlaceEdit{writeParagraph(2, "green sea")}, onePlaceWant{drawn: "Intro. | [blue sky] | green sea | Between. | [green sea] | Tail.", quote: both}}}},
		{"other text between, and the words of both at the end", []onePlaceStep{
			{[]onePlaceEdit{writeParagraph(2, "Between."), writeParagraph(4, "blue sky"), writeParagraph(5, "green sea")},
				onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | blue sky | green sea | Tail.", quote: both}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			newOnePlaceOverTwoParagraphs(t, service, text, 1, onePlaceOpenComment, onePlaceOpenAsk).run(t, test.steps)
		})
	}
}

func putBlockOf(at int, markdown string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		parsed, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		block := copyOfNode(parsed.Children[0])
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.ID() == "" {
				freshBlockID(node)
			}
			return true
		})
		tree.Children = slices.Insert(tree.Children, at, block)
	}
}

func TestABlockWithoutTextBetweenTheSuggestedOnesIsKept(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, suggestion := range []onePlaceKind{onePlaceReplace, onePlaceDelete} {
		for _, test := range []struct {
			name, markdown, kind string
		}{
			{"a divider", "***\n", "hr"},
			{"a check that holds only its fields", ":::check{#c-first run=\"Press the button.\"}\n:::\n", "check"},
			{"an empty paragraph", "", "paragraph"},
		} {
			held := func(t *testing.T, d *onePlaceDocument) int {
				count := 0
				for _, block := range liveTree(t, d.service, d.artifactID).Children {
					if block.Type == test.kind && pmdoc.QuotableText(block) == "" {
						count++
					}
				}
				return count
			}
			for _, settled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, a settlement %t", suggestion.name, test.name, settled), func(t *testing.T) {
					t.Parallel()
					d := suggestOver(t, newOnePlaceService(t), "Intro.\n\none\n\ntwo\n\nTail.\n", suggestion, 1, 2)
					between := putBlockOf(2, test.markdown)
					if test.markdown == "" {
						between = writeParagraph(2, "")
					}
					d.peerEdits(t, between)
					if settled {
						d.settle(t)
					}
					if test.markdown == "" {
						if err := d.accept(bob); err != nil {
							t.Fatalf("accept over an empty paragraph: %v", err)
						}
						return
					}
					d.requireRefusedAccept(t, bob)
					if count := held(t, d); count != 1 {
						t.Fatalf("the refused accept left %d blocks %s without text, want 1", count, test.kind)
					}
				})
			}
			t.Run(fmt.Sprintf("%s, %s, the reject", suggestion.name, test.name), func(t *testing.T) {
				t.Parallel()
				d := suggestOver(t, newOnePlaceService(t), "Intro.\n\none\n\ntwo\n\nTail.\n", suggestion, 1, 2)
				if test.markdown == "" {
					d.peerEdits(t, writeParagraph(2, ""))
				} else {
					d.peerEdits(t, putBlockOf(2, test.markdown))
				}
				before := drawPlaces(liveTree(t, d.service, d.artifactID), "", "")
				if err := d.reject(bob); err != nil {
					t.Fatalf("reject: %v", err)
				}
				tree := liveTree(t, d.service, d.artifactID)
				if after := drawPlaces(tree, d.anchors[0].mark, d.anchors[0].id); after != before || held(t, d) != 1 {
					t.Errorf("the reject left\n\t%s\nwith %d blocks %s without text, want\n\t%s\nwith 1", after, held(t, d), test.kind, before)
				}
			})
		}
	}
}

func TestAnAcceptRemovesNoBlockWrittenBetweenTheSuggestedOnes(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, suggestion := range []onePlaceKind{onePlaceReplace, onePlaceDelete} {
		for _, test := range []struct {
			name, text string
			blocks     []int
			between    onePlaceEdit
		}{
			{"a paragraph between two paragraphs", "Intro.\n\none\n\ntwo\n\nTail.\n", []int{1, 2}, writeParagraph(2, "Between.")},
			{"a column between two cells", "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| a1 | b1 |\n\nTail.\n", []int{3, 4}, insertColumn(1, "new")},
		} {
			t.Run(suggestion.name+", "+test.name, func(t *testing.T) {
				t.Parallel()
				d := suggestOver(t, newOnePlaceService(t), test.text, suggestion, test.blocks...)
				d.peerEdits(t, test.between)
				d.requireRefusedAccept(t, bob)
				d.settle(t)
				d.requireRefusedAccept(t, bob)
			})
		}
	}
}

func TestALetterTypedInsideDeletedWordsLosesNoTextInAnyOrderOfArrival(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		for _, between := range []bool{false, true} {
			t.Run(fmt.Sprintf("the order %v, a settlement between %t", order, between), func(t *testing.T) {
				d := newOnePlaceDocument(t, service, "Intro.\n\nAlpha beta one.\n\nTail.\n", "beta", onePlaceOpenComment)
				if err := service.warmLiveDocument(context.Background(), d.artifactID); err != nil {
					t.Fatalf("load the room: %v", err)
				}
				room := service.srv.GetDoc(d.artifactID)
				var held []pmdoc.Mark
				var updates [][]byte
				for _, edits := range [][]onePlaceEdit{
					{deleteWords(1, "be")}, {deleteWords(1, "ta")}, {keepMarksOf(1, "beta", &held), typeMarked(1, "Alpha be", "X", &held)},
				} {
					_, update := peerEdit(t, room, func(tree *pmdoc.Node) *pmdoc.Node {
						for _, edit := range edits {
							edit(t, tree)
						}
						return tree
					})
					updates = append(updates, update)
				}
				for _, next := range order {
					if err := crdt.ApplyUpdateV1(room, updates[next], "peer"); err != nil {
						t.Fatalf("apply the update %d: %v", next, err)
					}
					if between {
						d.settle(t)
					}
				}
				d.settle(t)
				drawn, row := drawPlaces(liveTree(t, service, d.artifactID), d.anchors[0].mark, d.anchors[0].id), d.row(t, d.anchors[0])
				const onLetter, nowhere = "Intro. | Alpha [X] one. | Tail.", "Intro. | Alpha X one. | Tail."
				if drawn != onLetter && drawn != nowhere || row.orphaned != (drawn == nowhere) {
					t.Errorf("the comment stands on\n\t%s\nwith the row %s, want it on the letter alone or an orphan with no mark", drawn, row.raw)
				}
			})
		}
	}
}

func (d *onePlaceDocument) storeQuote(t *testing.T, quote string) {
	t.Helper()
	for _, anchor := range d.anchors {
		if _, err := d.service.store.Pool.Exec(context.Background(),
			fmt.Sprintf(`update %s set anchor = jsonb_set(anchor, '{quote}', to_jsonb($2::text)) where id = $1`, anchor.table), anchor.id, quote); err != nil {
			t.Fatalf("store the quote of %s: %v", anchor.name, err)
		}
	}
}

func TestAStoredQuoteOfAnotherPlaceLeavesTheCommentInItsBlock(t *testing.T) {
	t.Parallel()
	const text, phrase = "Intro.\n\nThe old blue sky is wide today.\n\nOther.\n\nTail.\n", "old blue sky is wide"
	for _, test := range []struct {
		name, text, phrase string
		edits              []onePlaceEdit
		stored             string
		want               onePlaceWant
	}{
		{"the copy above was changed", text, phrase, []onePlaceEdit{copyBlock(1, 0, freshBlockID), changeWords(0, "wide", "vast")}, "old blue sky is vast",
			onePlaceWant{drawn: "The old blue sky is vast today. | Intro. | The [old blue sky is wide] today. | Other. | Tail.", quote: phrase}},
		{"the original was changed", text, phrase, []onePlaceEdit{copyBlock(1, 0, freshBlockID), changeWords(2, "blue", "grey")}, phrase,
			onePlaceWant{drawn: "The old blue sky is wide today. | Intro. | The [old grey sky is wide] today. | Other. | Tail.", quote: "old grey sky is wide"}},
		{"one word, whose copy was changed", onePlaceText, "blue", []onePlaceEdit{copyBlock(1, 0, freshBlockID), changeWords(0, "blue", "azure")}, "azure",
			onePlaceWant{drawn: "A [azure] sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "azure", names: "block 2"}},
		{"the words moved while a letter was typed inside them", text, phrase, []onePlaceEdit{copyWords(1, phrase, 2, "Other."), changeWords(1, phrase, "x")}, phrase,
			onePlaceWant{drawn: "Intro. | The [x] today. | Other.[old blue sky is wide] | Tail.", quote: phrase, names: "block 1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), test.text, test.phrase, onePlaceOpenComment, onePlaceOpenAsk)
			d.peerEdits(t, test.edits...)
			d.storeQuote(t, test.stored)
			d.settle(t)
			d.require(t, test.want)
		})
	}
}

func TestAnUploadThatChangesOneCellOfACommentLeavesItOnTheOthers(t *testing.T) {
	t.Parallel()
	const text = "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| a1 | b1 |\n| a2 | b2 |\n\nTail.\n"
	numbers := strings.NewReplacer("a1", "5", "b1", "10").Replace(text)
	for _, test := range []struct {
		name  string
		text  string
		cells []int
		edits []onePlaceEdit
		find  string
		want  onePlaceWant
	}{
		{"a table row", text, []int{3, 4}, nil, "b1",
			onePlaceWant{drawn: "Intro. | h1 | h2 | [a1] | other words | a2 | b2 | Tail.", quote: "a1"}},
		{"a column", text, []int{4, 6}, nil, "b1",
			onePlaceWant{drawn: "Intro. | h1 | h2 | a1 | other words | a2 | [b2] | Tail.", quote: "b2"}},
		{"a table row, its other cell edited before", text, []int{3, 4}, []onePlaceEdit{changeWords(4, "b1", "new")}, "a1",
			onePlaceWant{drawn: "Intro. | h1 | h2 | other words | [new] | a2 | b2 | Tail.", quote: "new"}},
		{"a column, its other cell edited before", text, []int{4, 6}, []onePlaceEdit{changeWords(4, "b1", "new")}, "b2",
			onePlaceWant{drawn: "Intro. | h1 | h2 | a1 | [new] | a2 | other words | Tail.", quote: "new"}},
		{"a table row, a number in its other cell grown before", numbers, []int{3, 4}, []onePlaceEdit{changeWords(4, "10", "100")}, "5",
			onePlaceWant{drawn: "Intro. | h1 | h2 | other words | [100] | a2 | b2 | Tail.", quote: "100"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), test.text)
			for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk} {
				d.anchorOnBlocks(t, kind, test.cells...)
			}
			d.settle(t)
			d.peerEdits(t, test.edits...)
			d.upload(t, test.find, "other words")
			d.settle(t)
			d.require(t, test.want)
		})
	}
}

func TestACommentCreatedOnAMarkOverTwoParagraphsApartStandsOnTheFirst(t *testing.T) {
	t.Parallel()
	d := newOnePlaceText(t, newOnePlaceService(t), "Intro.\n\nA blue sky.\n\nOther.\n\nA blue sky.\n\nTail.\n")
	for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk} {
		if anchored := d.anchorOnBlocks(t, kind, 1, 3); anchored.Quote != "A blue sky." {
			t.Errorf("%s was created on %q, want the first marked paragraph alone", kind.name, anchored.Quote)
		}
	}
	d.settle(t)
	d.require(t, onePlaceWant{drawn: "Intro. | [A blue sky.] | Other. | A blue sky. | Tail.", quote: "A blue sky."})
}

func TestACommentCreatedAroundACodeBlockStandsOnBothParagraphs(t *testing.T) {
	t.Parallel()
	d := newOnePlaceText(t, newOnePlaceService(t), "Intro.\n\nfirst words\n\n```\ncode\n```\n\nsecond words\n\nTail.\n")
	for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk} {
		d.anchorOnBlocks(t, kind, 1, 2)
	}
	d.settle(t)
	d.require(t, onePlaceWant{drawn: "Intro. | [first words] | [second words] | Tail.", quote: "first words second words"})
}
