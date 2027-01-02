package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	tornAnchors = []onePlaceKind{onePlaceReplace, onePlaceOpenComment, onePlaceOpenAsk}
	tornBob     = model.Actor{Kind: "user", ID: "bob"}

	tornApart = onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sky]. | Other. | Tail.", quote: "blue", names: "block 1"}
	tornWhole = onePlaceWant{drawn: "Intro. | A [blue] | [ sky]. | Other. | Tail.", quote: "blue sky", names: "block 1"}
)

const tornAccepted = "Intro. | A green. | Other. | Tail."

type tornWrite func(*testing.T, *onePlaceDocument)

type tornStep struct {
	writes []tornWrite
	want   onePlaceWant
}

type tornRow struct {
	name, markdown, quote string
	blocks                []int
	steps                 []tornStep
	accepted              string
}

func onPage(edits ...onePlaceEdit) tornWrite {
	return func(t *testing.T, d *onePlaceDocument) { d.peerEdits(t, edits...) }
}

func byUpload(find, with string) tornWrite {
	return func(t *testing.T, d *onePlaceDocument) { d.upload(t, find, with) }
}

func byAgent(op model.EditOp) tornWrite {
	return func(t *testing.T, d *onePlaceDocument) {
		if _, err := joinedApplyOps(d.service, d.artifactID, []model.EditOp{op}, reuseAgent, nil); err != nil {
			t.Fatalf("the agent's %s: %v", op.Op, err)
		}
	}
}

func tearWords() tornWrite { return onPage(splitBlock(1, " sky"), writeParagraph(2, "Between.")) }

func deleteBlockAt(at int) tornWrite {
	return func(t *testing.T, d *onePlaceDocument) { d.peerEdits(t, cutBlock(at, new(*pmdoc.Node))) }
}

func joinHalves(_ *testing.T, tree *pmdoc.Node) {
	tree.Children[1].Children = append(copyOfNode(tree.Children[1]).Children, tree.Children[2].Children...)
	tree.Children = append(copyOfNode(tree).Children[:2], tree.Children[3:]...)
}

func moveBackIntoTheList(_ *testing.T, tree *pmdoc.Node) {
	list := copyOfNode(tree.Children[1])
	item := copyOfNode(list.Children[0])
	item.Children = []*pmdoc.Node{tree.Children[3]}
	freshBlockID(item)
	list.Children = append(list.Children, item)
	tree.Children = append(copyOfNode(tree).Children[:1], append([]*pmdoc.Node{list}, tree.Children[4:]...)...)
}

func requireTornAccept(t *testing.T, d *onePlaceDocument, want string) {
	t.Helper()
	if err := d.accept(tornBob); err != nil {
		t.Fatalf("accept the suggestion: %v", err)
	}
	if left := drawPlaces(liveTree(t, d.service, d.artifactID), "", ""); left != want {
		t.Errorf("the accept leaves\n\t%s\nwant\n\t%s", left, want)
	}
}

func runTornRows(t *testing.T, rows []tornRow) {
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), row.markdown)
			for _, kind := range tornAnchors {
				if row.blocks == nil {
					d.anchorOn(t, row.quote, kind)
				} else {
					d.anchorOnBlocks(t, kind, row.blocks...)
				}
			}
			d.settle(t)
			for index, step := range row.steps {
				t.Logf("step %d of %d", index+1, len(row.steps))
				for _, write := range step.writes {
					write(t, d)
				}
				if settled := step.want.drawn != ""; !settled {
					break
				}
				d.settle(t)
				d.require(t, step.want)
			}
			if row.accepted == "" {
				d.requireRefusedAccept(t, tornBob)
				return
			}
			requireTornAccept(t, d, row.accepted)
		})
	}
}

func TestTheHalfOfATornMarkGoesBackOnItsWordsBesideNewOnesUnlessItIsASuggestion(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		kinds        []onePlaceKind
		apart, whole onePlaceWant
	}{
		"a suggestion": {
			kinds: []onePlaceKind{onePlaceReplace},
			apart: onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ ]sky. It holds. | Other. | Tail.", quote: "blue", names: "block 1"},
			whole: onePlaceWant{drawn: "Intro. | A [blue] | [ ]sky. It holds. | Other. | Tail.", quote: "blue", names: "block 1"},
		},
		"a comment and an ask": {
			kinds: []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk},
			apart: onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sky]. It holds. | Other. | Tail.", quote: "blue", names: "block 1"},
			whole: onePlaceWant{drawn: "Intro. | A [blue] | [ sky]. It holds. | Other. | Tail.", quote: "blue sky", names: "block 1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), onePlaceText)
			for _, kind := range test.kinds {
				d.anchorOn(t, "blue sky", kind)
			}
			d.settle(t)
			for _, step := range []tornStep{
				{[]tornWrite{tearWords()}, tornApart},
				{[]tornWrite{byAgent(model.EditOp{Op: "replace", Find: "sky.", With: "sky. It holds."})}, test.apart},
				{[]tornWrite{deleteBlockAt(2)}, test.whole},
			} {
				for _, write := range step.writes {
					write(t, d)
				}
				d.settle(t)
				d.require(t, step.want)
			}
			if slices.Contains(test.kinds, onePlaceReplace) {
				d.requireRefusedAccept(t, tornBob)
			}
		})
	}
}

func TestTornWordsAreOnePlaceAgainOnceTheyStandTogether(t *testing.T) {
	t.Parallel()
	tear := tornStep{[]tornWrite{tearWords()}, tornApart}
	joined := tornStep{[]tornWrite{deleteBlockAt(2)}, tornWhole}
	pasteWhole := func(t *testing.T, tree *pmdoc.Node) {
		copyBlock(1, len(tree.Children), freshBlockID)(t, tree)
		changeWords(len(tree.Children)-1, "blue", "blue sky")(t, tree)
	}
	var first, second, again, named, alone *pmdoc.Node
	const three = "Intro.\n\nred blue sky\n\nTail.\n"
	runTornRows(t, []tornRow{
		{"the paragraph between deleted on a page", onePlaceText, "blue sky", nil, []tornStep{tear, joined}, tornAccepted},
		{"the paragraph between deleted by an upload", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{byUpload("Between.\n\n", "")}, tornWhole}}, tornAccepted},
		{"the paragraph between written and deleted by an agent", onePlaceText, "blue sky", nil, []tornStep{
			{[]tornWrite{onPage(splitBlock(1, " sky")), byAgent(model.EditOp{Op: "insert", After: "A blue", Markdown: "Between."})}, tornApart},
			{[]tornWrite{byAgent(model.EditOp{Op: "delete", Find: "Between."})}, tornWhole}}, tornAccepted},
		{"the second half written again by an agent", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{byAgent(model.EditOp{Op: "replace", Find: "sky.", With: "sky."})}, tornApart},
			{[]tornWrite{deleteBlockAt(2)}, tornWhole}}, tornAccepted},
		{"the second half moved up to the first", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(moveBlock(3, 2))}, onePlaceWant{drawn: "Intro. | A [blue] | [ sky]. | Between. | Other. | Tail.", quote: "blue sky", names: "block 1"}}},
			"Intro. | A green. | Between. | Other. | Tail."},
		{"the halves joined in one paragraph", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{deleteBlockAt(2), onPage(joinHalves)}, onePlaceWant{drawn: "Intro. | A [blue sky]. | Other. | Tail.", quote: "blue sky"}}}, "Intro. | A green. | Other. | Tail."},
		{"the first half changed while they are apart", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(changeWords(1, "blue", "azure"))}, onePlaceWant{drawn: "Intro. | A [azure] | Between. | [ sky]. | Other. | Tail.", quote: "azure", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [azure] | [ sky]. | Other. | Tail.", quote: "azure sky", names: "block 1"}}}, tornAccepted},
		{"both halves changed while they are apart", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(changeWords(3, "sky", "sea"))}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sea]. | Other. | Tail.", quote: "blue", names: "block 1"}},
			{[]tornWrite{onPage(changeWords(1, "blue", "azure"))}, onePlaceWant{drawn: "Intro. | A [azure] | Between. | [ sea]. | Other. | Tail.", quote: "azure", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [azure] | [ sea]. | Other. | Tail.", quote: "azure sea", names: "block 1"}}}, tornAccepted},
		{"the first half changed before the first settlement", onePlaceText, "blue sky", nil, []tornStep{
			{[]tornWrite{tearWords(), onPage(changeWords(1, "blue", "azure"))}, onePlaceWant{drawn: "Intro. | A [azure] | Between. | [ sky]. | Other. | Tail.", quote: "azure", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [azure] | [ sky]. | Other. | Tail.", quote: "azure sky", names: "block 1"}}}, tornAccepted},
		{"the second half changed before the first settlement", onePlaceText, "blue sky", nil, []tornStep{
			{[]tornWrite{tearWords(), onPage(changeWords(3, "sky", "sea"))}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sea]. | Other. | Tail.", quote: "blue", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue] | [ sea]. | Other. | Tail.", quote: "blue sea", names: "block 1"}}}, tornAccepted},
		{"the first half changed and the paragraph between deleted in one step", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(changeWords(1, "blue", "azure")), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [azure] | [ sky]. | Other. | Tail.", quote: "azure sky", names: "block 1"}}}, tornAccepted},
		{"a marked copy of all the words pasted elsewhere", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(pasteWhole)}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sky]. | Other. | Tail. | A [blue sky]", quote: "blue", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue] | [ sky]. | Other. | Tail. | A [blue sky]", quote: "blue", names: "block 1"}}}, ""},
		{"the marked copy deleted again", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(pasteWhole), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue] | [ sky]. | Other. | Tail. | A [blue sky]", quote: "blue", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(5)}, tornWhole}}, tornAccepted},
		{"the second half deleted and its words typed again", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{deleteBlockAt(3), deleteBlockAt(2), onPage(pasteUnmarked(1, "blue", " sky"))}, onePlaceWant{drawn: "Intro. | A [blue] sky | Other. | Tail.", quote: "blue"}}},
			"Intro. | A green sky | Other. | Tail."},
		{"the second half deleted, and back by an undo", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(cutBlock(3, &second))}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | Other. | Tail.", quote: "blue"}},
			{[]tornWrite{onPage(putBlock(3, &second))}, tornApart}, joined}, tornAccepted},
		{"the first half deleted, and back by an undo", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(cutBlock(1, &named))}, onePlaceWant{drawn: "Intro. | Between. | [ sky]. | Other. | Tail.", quote: "sky"}},
			{[]tornWrite{onPage(putBlock(1, &named))}, onePlaceWant{drawn: tornApart.drawn, quote: "sky", names: "block 3"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: tornWhole.drawn, quote: "blue sky", names: "block 2"}}}, tornAccepted},
		{"the second half deleted for good, and the first parted and joined", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{deleteBlockAt(3)}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | Other. | Tail.", quote: "blue"}},
			{[]tornWrite{onPage(splitBlock(1, "ue"), writeParagraph(2, "Again."))}, onePlaceWant{drawn: "Intro. | A [bl] | Again. | [ue] | Between. | Other. | Tail.", quote: "bl", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2), onPage(joinHalves)}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | Other. | Tail.", quote: "blue"}}},
			"Intro. | A green | Between. | Other. | Tail."},
		{"both halves deleted, the words uploaded elsewhere, and the halves back by an undo", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(cutBlock(3, &again), cutBlock(1, &first), writeParagraph(3, "blue sky"))}, onePlaceWant{drawn: "Intro. | Between. | Other. | blue sky | Tail.", quote: "blue"}},
			{[]tornWrite{byUpload("Tail.", "Tail, blue sky.")}, onePlaceWant{drawn: "Intro. | Between. | Other. | blue sky | Tail, blue sky.", quote: "blue"}},
			{[]tornWrite{onPage(putBlock(1, &first), putBlock(3, &again))}, onePlaceWant{drawn: "Intro. | A [blue] | Between. | [ sky]. | Other. | blue sky | Tail, blue sky.", quote: "blue"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue] | [ sky]. | Other. | blue sky | Tail, blue sky.", quote: "blue sky"}}},
			"Intro. | A green. | Other. | blue sky | Tail, blue sky."},
		{"three pieces, two of them together first", three, "red blue sky", nil, []tornStep{
			{[]tornWrite{onPage(splitBlock(1, " sky"), splitBlock(1, " blue"), writeParagraph(2, "One."), writeParagraph(4, "Two."))},
				onePlaceWant{drawn: "Intro. | [red] | One. | [ blue] | Two. | [ sky] | Tail.", quote: "red", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | [red] | [ blue] | Two. | [ sky] | Tail.", quote: "red", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(3)}, onePlaceWant{drawn: "Intro. | [red] | [ blue] | [ sky] | Tail.", quote: "red blue sky", names: "block 1"}}},
			"Intro. | green | Tail."},
		{"no part of it: a copy and the original both changed, and then together", "Intro.\n\nblue sky\n\nOther.\n\nTail.\n", "blue sky", nil, []tornStep{
			{[]tornWrite{onPage(copyBlock(1, 3, freshBlockID), changeWords(3, "blue", "grey"), changeWords(1, "blue", "azure"))},
				onePlaceWant{drawn: "Intro. | [azure sky] | Other. | [grey sky] | Tail.", quote: "azure sky", names: "block 1"}},
			{[]tornWrite{onPage(cutBlock(2, &alone))}, onePlaceWant{drawn: "Intro. | [azure sky] | [grey sky] | Tail.", quote: "azure sky", names: "block 1"}}}, ""},
	})
}

func TestACommentOnTwoListItemsThatLeaveTheirListAndComeBack(t *testing.T) {
	t.Parallel()
	inTwoLists := func(_ *testing.T, tree *pmdoc.Node) {
		above, below := copyOfNode(tree.Children[1]), copyOfNode(tree.Children[1])
		above.Children, below.Children = above.Children[:1], below.Children[1:]
		freshBlockID(below)
		tree.Children = slices.Concat(tree.Children[:1], []*pmdoc.Node{above, {Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Between."}}}, below}, tree.Children[2:])
	}
	inOneList := func(_ *testing.T, tree *pmdoc.Node) {
		list := copyOfNode(tree.Children[1])
		list.Children = append(list.Children, copyOfNode(tree.Children[2]).Children...)
		tree.Children = slices.Concat(tree.Children[:1], []*pmdoc.Node{list}, tree.Children[3:])
	}
	var rows []tornRow
	for _, items := range [][2]string{{"Check pump", "Check pump twice"}, {"blue sky", "green sea"}} {
		first, second, changed := items[0], items[1], items[0]+"s"
		markdown := "Intro.\n\n- " + first + "\n- " + second + "\n\nTail.\n"
		out := func(stays, left, quote string) onePlaceWant {
			return onePlaceWant{drawn: "Intro. | [" + stays + "] | Between. | [" + left + "] | Tail.", quote: quote, names: "bullet_list"}
		}
		secondOut := tornStep{[]tornWrite{onPage(moveOutOfTheList(1))}, out(first, second, first)}
		back := tornStep{[]tornWrite{onPage(moveBackIntoTheList)}, onePlaceWant{drawn: "Intro. | [" + first + "] | [" + second + "] | Tail.", quote: first + " " + second, names: "bullet_list"}}
		firstOutByUpload := tornStep{[]tornWrite{byUpload("- "+first+"\n- "+second+"\n", "- "+second+"\n\nBetween.\n\n"+first+"\n")},
			onePlaceWant{drawn: "Intro. | " + second + " | Between. | " + first + " | Tail.", quote: first + " " + second}}
		parted := tornStep{[]tornWrite{onPage(inTwoLists)}, out(first, second, first)}
		rows = append(rows,
			tornRow{first + ": a paragraph typed between them, and deleted again", markdown, "", []int{1, 2},
				[]tornStep{parted, {[]tornWrite{deleteBlockAt(2)}, back.want}}, "Intro. | green | Tail."},
			tornRow{first + ": a paragraph typed between them, deleted again, and the two lists joined", markdown, "", []int{1, 2},
				[]tornStep{parted, {[]tornWrite{deleteBlockAt(2), onPage(inOneList)}, back.want}}, "Intro. | green | Tail."},
			tornRow{first + ": never torn, the first out by an upload, and the comment is an orphan", markdown, "", []int{1, 2}, []tornStep{firstOutByUpload}, ""},
			tornRow{first + ": the second out and back, the first out by an upload, and the comment is an orphan", markdown, "", []int{1, 2},
				[]tornStep{secondOut, back, firstOutByUpload}, ""},
			tornRow{first + ": the second out and back, then the first out", markdown, "", []int{1, 2}, []tornStep{secondOut, back,
				{[]tornWrite{onPage(moveOutOfTheList(0))}, out(second, first, second)}}, ""},
			tornRow{first + ": the second out, and back by an upload", markdown, "", []int{1, 2}, []tornStep{secondOut,
				{[]tornWrite{byUpload("- "+first+"\n\nBetween.\n\n"+second+"\n", "- "+first+"\n- "+second+"\n\nBetween.\n")},
					onePlaceWant{drawn: "Intro. | [" + first + "] | [" + second + "] | Between. | Tail.", quote: first + " " + second, names: "bullet_list"}}},
				"Intro. | green | Between. | Tail."},
			tornRow{first + ": the two change places in one step", markdown, "", []int{1, 2}, []tornStep{secondOut,
				{[]tornWrite{onPage(moveBackIntoTheList, moveOutOfTheList(0))}, out(second, first, first)}}, ""},
			tornRow{first + ": the two change places in one step, then the first back", markdown, "", []int{1, 2}, []tornStep{secondOut,
				{[]tornWrite{onPage(moveBackIntoTheList, moveOutOfTheList(0))}, out(second, first, first)},
				{[]tornWrite{onPage(moveBackIntoTheList)}, onePlaceWant{drawn: "Intro. | [" + second + "] | [" + first + "] | Tail.", quote: second + " " + first, names: "bullet_list"}}},
				"Intro. | green | Tail."},
			tornRow{first + ": the first changed while the second is out", markdown, "", []int{1, 2}, []tornStep{secondOut,
				{[]tornWrite{onPage(changeWords(1, first, changed))}, out(changed, second, first)},
				{[]tornWrite{onPage(moveBackIntoTheList)}, onePlaceWant{drawn: "Intro. | [" + changed + "] | [" + second + "] | Tail.", quote: changed + " " + second, names: "bullet_list"}}},
				"Intro. | green | Tail."},
		)
	}
	runTornRows(t, rows)
}

func TestTornWordsAreWholeAgainAfterAWriteThatLeftTheirQuoteAlone(t *testing.T) {
	t.Parallel()
	setResolved := func(t *testing.T, d *onePlaceDocument, resolved bool) {
		t.Helper()
		for index := range d.anchors {
			if _, err := d.service.store.Pool.Exec(context.Background(), `update comments set resolved = $2, resolved_by = case when $2 then author end, resolved_at = case when $2 then now() end where id = $1`,
				d.anchors[index].id, resolved); err != nil {
				t.Fatalf("resolve %s or open it again: %v", d.anchors[index].name, err)
			}
			d.anchors[index].closed, d.anchors[index].quote = resolved, d.row(t, d.anchors[index]).quote
		}
	}
	const asking = "\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	for _, row := range []struct {
		name, asking string
		together     tornWrite
	}{
		{"the comment is resolved meanwhile", "", func(t *testing.T, d *onePlaceDocument) {
			setResolved(t, d, true)
			deleteBlockAt(2)(t, d)
			d.settle(t)
			d.require(t, tornWhole)
			setResolved(t, d, false)
		}},
		{"the copy lock is busy", asking, func(t *testing.T, d *onePlaceDocument) {
			d.peerEdits(t, cutBlock(6, new(*pmdoc.Node)), cutBlock(2, new(*pmdoc.Node)))
			settleWhileTheCopyLockIsBusy(t, d.service, d.artifactID)
		}},
		{"a release that does not know the part writes the quote", "", func(t *testing.T, d *onePlaceDocument) {
			onPage(changeWords(1, "blue", "azure"))(t, d)
			d.storeQuote(t, "azure")
			onPage(changeWords(1, "azure", "blue"), cutBlock(2, new(*pmdoc.Node)))(t, d)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := newOnePlaceService(t)
			createDocument(t, service.store, "# The issue of the comments")
			d := &onePlaceDocument{service: service, artifactID: createProjectDocument(t, service.store, "# First")}
			seedServiceText(t, service, d.artifactID, onePlaceText+row.asking)
			for _, kind := range []onePlaceKind{onePlaceReplace, onePlaceOpenComment} {
				d.anchorOn(t, "blue sky", kind)
			}
			d.settle(t)
			tearWords()(t, d)
			d.settle(t)
			apart := tornApart
			if row.asking != "" {
				apart.drawn += " | Which region?"
			}
			d.require(t, apart)
			row.together(t, d)
			d.peerEdits(t, changeWords(4, "Tail.", "End."))
			d.settle(t)
			whole := tornWhole
			whole.drawn = "Intro. | A [blue] | [ sky]. | Other. | End."
			d.require(t, whole)
		})
	}
}

func TestAChangedPartOfTornWordsIsAPartOfThemStill(t *testing.T) {
	t.Parallel()
	tear := tornStep{[]tornWrite{tearWords()}, tornApart}
	blue := func(words, between, later string) onePlaceWant {
		return onePlaceWant{drawn: "Intro. | A [" + words + "]" + between + later + " | Other. | Tail.", quote: words, names: "block 1"}
	}
	const between, sky = " | Between.", " | [ sky]."
	const three, items = "Intro.\n\nred blue sky\n\nTail.\n", "Intro.\n\n- Check pump\n- Check pump twice\n\nTail.\n"
	pieces := tornStep{[]tornWrite{onPage(splitBlock(1, " sky"), splitBlock(1, " blue"), writeParagraph(2, "One."), writeParagraph(4, "Two."))},
		onePlaceWant{drawn: "Intro. | [red] | One. | [ blue] | Two. | [ sky] | Tail.", quote: "red", names: "block 1"}}
	lastIsTheFirst := []tornWrite{onPage(changeWords(5, "sky", "red")), deleteBlockAt(2)}
	secondOut := tornStep{[]tornWrite{onPage(moveOutOfTheList(1))},
		onePlaceWant{drawn: "Intro. | [Check pump] | Between. | [Check pump twice] | Tail.", quote: "Check pump", names: "bullet_list"}}
	secondIsTheFirst := tornStep{[]tornWrite{onPage(deleteWords(3, " twice"))},
		onePlaceWant{drawn: "Intro. | [Check pump] | Between. | [Check pump] | Tail.", quote: "Check pump", names: "bullet_list"}}
	var moon, taken *pmdoc.Node
	runTornRows(t, []tornRow{
		{"the second half changed and the paragraph between deleted in one step", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(changeWords(3, "sky", "sea")), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue] | [ sea]. | Other. | Tail.", quote: "blue sea", names: "block 1"}}}, tornAccepted},
		{"both halves changed and the paragraph between deleted in one step", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(changeWords(3, "sky", "sea"), changeWords(1, "blue", "azure")), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [azure] | [ sea]. | Other. | Tail.", quote: "azure sea", names: "block 1"}}}, tornAccepted},
		{"a word typed behind the first half while the second is deleted", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(cutBlock(3, &moon))}, blue("blue", between, "")},
			{[]tornWrite{onPage(changeWords(1, "blue", "blue moon"))}, blue("blue moon", between, "")},
			{[]tornWrite{onPage(putBlock(3, &moon))}, blue("blue moon", between, sky)},
			{[]tornWrite{deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue moon] | [ sky]. | Other. | Tail.", quote: "blue moon sky", names: "block 1"}}}, tornAccepted},
		{"a word typed behind the first half while the second is deleted, and taken back", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(cutBlock(3, &taken))}, blue("blue", between, "")},
			{[]tornWrite{onPage(changeWords(1, "blue", "blue moon"))}, blue("blue moon", between, "")},
			{[]tornWrite{onPage(changeWords(1, "blue moon", "blue"))}, blue("blue", between, "")},
			{[]tornWrite{onPage(putBlock(3, &taken))}, tornApart}, {[]tornWrite{deleteBlockAt(2)}, tornWhole}}, tornAccepted},
		{"the later half torn again", three, "red blue sky", nil, []tornStep{
			{[]tornWrite{onPage(splitBlock(1, " blue"), writeParagraph(2, "One."))}, onePlaceWant{drawn: "Intro. | [red] | One. | [ blue sky] | Tail.", quote: "red", names: "block 1"}},
			{[]tornWrite{onPage(splitBlock(3, " sky"), writeParagraph(4, "Two."))}, pieces.want},
			{[]tornWrite{deleteBlockAt(4), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | [red] | [ blue] | [ sky] | Tail.", quote: "red blue sky", names: "block 1"}}}, "Intro. | green | Tail."},
		{"the later half torn again, and its last piece is the quote", "Intro.\n\nblue sky blue\n\nTail.\n", "blue sky blue", nil, []tornStep{
			{[]tornWrite{onPage(splitBlock(1, " sky"), writeParagraph(2, "One."))}, onePlaceWant{drawn: "Intro. | [blue] | One. | [ sky blue] | Tail.", quote: "blue", names: "block 1"}},
			{[]tornWrite{onPage(splitBlock(3, " blue"), writeParagraph(4, "Two."))}, onePlaceWant{drawn: "Intro. | [blue] | One. | [ sky] | Two. | [ blue] | Tail.", quote: "blue", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(4), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | [blue] | [ sky] | [ blue] | Tail.", quote: "blue sky blue", names: "block 1"}}}, "Intro. | green | Tail."},
		{"the last of three pieces changed until it is the quote", three, "red blue sky", nil, []tornStep{pieces,
			{lastIsTheFirst, onePlaceWant{drawn: "Intro. | [red] | [ blue] | Two. | [ red] | Tail.", quote: "red", names: "block 1"}},
			{[]tornWrite{deleteBlockAt(3)}, onePlaceWant{drawn: "Intro. | [red] | [ blue] | [ red] | Tail.", quote: "red blue red", names: "block 1"}}}, "Intro. | green | Tail."},
		{"the last of three pieces changed until it is the quote, and the accept before a settlement", three, "red blue sky", nil, []tornStep{pieces, {writes: lastIsTheFirst}}, ""},
		{"the second item changed until it is the first, and the accept while it is out", items, "", []int{1, 2}, []tornStep{secondOut, secondIsTheFirst}, ""},
		{"the second item changed until it is the first, and back", items, "", []int{1, 2}, []tornStep{secondOut, secondIsTheFirst,
			{[]tornWrite{onPage(moveBackIntoTheList)}, onePlaceWant{drawn: "Intro. | [Check pump] | [Check pump] | Tail.", quote: "Check pump Check pump", names: "bullet_list"}}}, "Intro. | green | Tail."},
	})
}

func TestAnEditedCopyIsNoPartOfTornWords(t *testing.T) {
	t.Parallel()
	tear := tornStep{[]tornWrite{tearWords()}, tornApart}
	secondGone := tornStep{[]tornWrite{deleteBlockAt(3), deleteBlockAt(2)}, onePlaceWant{drawn: "Intro. | A [blue] | Other. | Tail.", quote: "blue"}}
	copyWithTheSameID := []tornWrite{onPage(copyBlock(3, 2, sameBlockID), changeWords(2, "sky", "sea"))}
	pasteFirstItem := func(_ *testing.T, tree *pmdoc.Node) {
		pasted := copyOfNode(tree.Children[1].Children[0].Children[0])
		freshBlockID(pasted)
		tree.Children = append(tree.Children, pasted)
	}
	beside := func(drawn, quote, names string) onePlaceWant {
		return onePlaceWant{drawn: "Intro. | " + drawn + " | Other. | Tail.", quote: quote, names: names}
	}
	runTornRows(t, []tornRow{
		{"below the words, which were changed in the step that joined them", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(changeWords(1, "blue", "azure")), deleteBlockAt(2), onPage(joinHalves)}, beside("A [azure sky].", "azure sky", "block 1")},
			{[]tornWrite{onPage(copyBlock(1, 2, freshBlockID), changeWords(2, "azure", "grey"))}, beside("A [azure sky]. | A [grey sky].", "azure sky", "block 1")}}, ""},
		{"below the words, which are whole again", onePlaceText, "blue sky", nil, []tornStep{tear, {[]tornWrite{deleteBlockAt(2)}, tornWhole},
			{[]tornWrite{onPage(copyBlock(2, 3, freshBlockID), changeWords(3, "sky", "sea"))}, beside("A [blue] | [ sky]. | [ sea].", "blue sky", "block 1")}}, ""},
		{"below the first half, and the second is deleted", onePlaceText, "blue sky", nil, []tornStep{tear, secondGone,
			{[]tornWrite{onPage(copyBlock(1, 2, freshBlockID), changeWords(2, "blue", "grey"))}, beside("A [blue] | A [grey]", "blue", "block 1")}}, ""},
		{"above the first half, and the second is deleted", onePlaceText, "blue sky", nil, []tornStep{tear, secondGone,
			{[]tornWrite{onPage(copyBlock(1, 1, freshBlockID), changeWords(1, "blue", "grey"))}, beside("A [grey] | A [blue]", "blue", "block 2")}}, ""},
		{"between the halves", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{onPage(copyBlock(1, 2, freshBlockID), changeWords(2, "blue", "grey"))}, beside("A [blue] | A [grey] | Between. | [ sky].", "blue", "block 1")},
			{[]tornWrite{deleteBlockAt(3)}, beside("A [blue] | A [grey] | [ sky].", "blue", "block 1")}}, ""},
		{"between the halves, with the block id of the second", onePlaceText, "blue sky", nil, []tornStep{tear,
			{copyWithTheSameID, beside("A [blue] | [ sea]. | Between. | [ sky].", "blue", "block 1")}}, ""},
		{"between the halves, with the block id of the second, and the accept before a settlement", onePlaceText, "blue sky", nil, []tornStep{tear, {writes: copyWithTheSameID}}, ""},
		{"white space that an agent leaves of the second half", onePlaceText, "blue sky", nil, []tornStep{tear,
			{[]tornWrite{byAgent(model.EditOp{Op: "replace", Find: "sky.", With: "snow now."})}, beside("A [blue] | Between. | [ ]snow now.", "blue", "block 1")},
			{[]tornWrite{deleteBlockAt(2)}, beside("A [blue] | [ ]snow now.", "blue", "block 1")}}, ""},
		{"an exact copy of the quote loses its mark, though the second item holds its words", "Intro.\n\n- Check pump\n- Check pump twice\n\nTail.\n", "", []int{1, 2}, []tornStep{
			{[]tornWrite{onPage(moveOutOfTheList(1))}, onePlaceWant{drawn: "Intro. | [Check pump] | Between. | [Check pump twice] | Tail.", quote: "Check pump", names: "bullet_list"}},
			{[]tornWrite{onPage(pasteFirstItem)}, onePlaceWant{drawn: "Intro. | [Check pump] | Between. | [Check pump twice] | Tail. | Check pump", quote: "Check pump", names: "bullet_list"}}}, ""},
	})
}

func TestASettlementEndsWhereAMarkOfTornWordsStandsOnFrontMatter(t *testing.T) {
	t.Parallel()
	d := newOnePlaceText(t, newOnePlaceService(t), "---\ntitle: Demo\n---\n\n"+onePlaceText)
	for _, kind := range tornAnchors {
		d.anchorOn(t, "blue sky", kind)
	}
	d.settle(t)
	d.peerEdits(t, splitBlock(2, " sky"), writeParagraph(3, "Between."), func(t *testing.T, tree *pmdoc.Node) {
		front, torn := tree.Children[0], tree.Children[2].Children
		if front.Type != "frontmatter" || len(front.Children) != 1 || len(torn[len(torn)-1].Marks) != len(tornAnchors) {
			t.Fatalf("the document begins with %q of %d runs, and the torn words carry %d marks", front.Type, len(front.Children), len(torn[len(torn)-1].Marks))
		}
		front.Children[0].Marks = torn[len(torn)-1].Marks
	})
	d.settle(t)
	d.require(t, tornApart)
	before := latestVersionNumber(t, d.service, d.artifactID)
	d.peerEdits(t, cutBlock(3, new(*pmdoc.Node)))
	d.settle(t)
	if after := latestVersionNumber(t, d.service, d.artifactID); after <= before {
		t.Errorf("the settlement of the deleted paragraph left the document at version %d, want one after %d", after, before)
	}
	d.require(t, tornWhole)
	requireTornAccept(t, d, tornAccepted)
}

func TestAChangeOfTheRecordAloneIsToldInNoEvent(t *testing.T) {
	t.Parallel()
	d := newOnePlaceText(t, newOnePlaceService(t), onePlaceText)
	for _, kind := range tornAnchors {
		d.anchorOn(t, "blue sky", kind)
	}
	d.settle(t)
	tearWords()(t, d)
	d.settle(t)
	refreshes := func() (told int) {
		t.Helper()
		if err := d.service.store.Pool.QueryRow(context.Background(), `select count(*) from events where type like '%.anchor_refreshed'`).Scan(&told); err != nil {
			t.Fatalf("count the refreshes: %v", err)
		}
		return told
	}
	before := refreshes()
	if before < len(tornAnchors) {
		t.Fatalf("%d refreshes told that the words are torn, want one of each of the %d rows", before, len(tornAnchors))
	}
	onPage(changeWords(3, "sky", "sea"))(t, d)
	d.settle(t)
	if told := refreshes() - before; told != 0 {
		t.Errorf("the change of the second half was told in %d events, want none", told)
	}
	for _, anchor := range d.anchors {
		var words []string
		if err := d.service.store.Pool.QueryRow(context.Background(), `select array(select jsonb_path_query(anchor, '$.torn_parts[*].words') #>> '{}') from `+anchor.table+` where id = $1`, anchor.id).Scan(&words); err != nil {
			t.Fatalf("read the record of %s: %v", anchor.name, err)
		}
		if !slices.Equal(words, []string{"blue", "sea"}) {
			t.Errorf("the record of %s holds %q, want blue and sea", anchor.name, words)
		}
	}
}
