package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func liveSizeJudge(t *testing.T, state []byte) (*crdt.Doc, *roomRendering) {
	t.Helper()
	doc := newDocumentCopy(crdt.WithGC(false))
	testcleanup.Add(t, doc.Destroy)
	if err := decodeStoredState(doc, state); err != nil {
		t.Fatal(err)
	}
	fragment := doc.GetXmlFragment(fragmentName)
	judge := textJudge(fragment)
	doc.View(func(view *crdt.ApplyView) {
		judge.blocks = appendChildBlocks(nil, view, fragment)
		tree, err := pmdoc.ReadInView(view, fragment)
		if err == nil {
			judge.rendering = renderMeasured(tree)
		}
		judge.noteText(view)
	})
	judge.arm(doc)
	doc.SetJudgedOrigins(func(origin any) bool { return origin == "page" || isGuardedLanding(origin) })
	doc.SetApplyCheck(pageUpdateCheck(func(any, *crdt.ApplyView) error { return nil }, judge))
	return doc, judge
}

func arriveWaiting(t *testing.T, live *crdt.Doc, judge *roomRendering, update []byte) {
	t.Helper()
	if judge.instance == nil {
		judge.instance = &roomInstance{}
	}
	judge.instance.resyncs.frames = map[any]*resyncFrame{"page": {reach: frameReach(update), past: true}}
	if judge.messages.pageApplies == nil {
		judge.messages.pageApplies = &sync.Map{}
	}
	judge.messages.pageApplies.Store("page", update)
	defer judge.messages.pageApplies.Delete("page")
	defer delete(judge.instance.resyncs.frames, "page")
	var note *commitNote
	live.SetCommitNote(func(tx *crdt.Transaction, view *crdt.ApplyView) any {
		value := judge.note(tx, view)
		if tx.Origin == "page" {
			note, _ = value.(*commitNote)
		}
		return value
	})
	if err := crdt.ApplyUpdateV1(live, update, "page"); err != nil {
		t.Fatal(err)
	}
	live.SetCommitNote(judge.note)
	content, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatal(err)
	}
	var ranges, deletes []guardedRange
	live.View(func(view *crdt.ApplyView) {
		ranges = waitingRanges(view, guardedRangesOf(content.Inserts))
		deletes = waitingRanges(view, guardedRangesOf(content.Deletes))
	})
	judge.settleArrival(note, ranges, deletes)
}

func TestAPartThatLandsBesideAnotherMessageKeepsItsOwnGrowth(t *testing.T) {
	t.Parallel()
	for size, lands := range map[int]bool{9_000: true, 9_001: false} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, textOfBytes(strings.Repeat("a", 10_010)+"\n\n", 1_000_000))
			firstWriter, secondWriter := copyPageDocument(t, state, 1120), copyPageDocument(t, state, 1121)
			first := docspeer.Transact(firstWriter, typeParagraph(firstWriter, "First."))
			second := docspeer.Transact(secondWriter, typeParagraph(secondWriter, "Second."))
			after := mergedEdits(t, state, first, second)
			writer := copyPageDocument(t, after, 1123)
			fragment := writer.GetXmlFragment(fragmentName)
			opening, inFirst, inSecond := xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, "First."), xmlTextWithPrefix(t, fragment, "Second.")
			message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, 10_000)
				inFirst.Insert(tx, 0, strings.Repeat("f", 1_000), nil)
				inSecond.Insert(tx, 0, strings.Repeat("s", size), nil)
			})
			otherWriter := copyPageDocument(t, after, 1124)
			otherRun := xmlTextWithPrefix(t, otherWriter.GetXmlFragment(fragmentName), "First.")
			other := docspeer.Transact(otherWriter, func(tx *crdt.Transaction) { otherRun.Insert(tx, 0, strings.Repeat("n", 5_000), nil) })
			live, judge := liveSizeJudge(t, state)
			live.SetGuardedParking(true)
			arriveWaiting(t, live, judge, message)
			arriveWaiting(t, live, judge, other)
			if err := crdt.ApplyUpdateV1(live, first, "server"); err != nil {
				t.Fatal(err)
			}
			if got := len(markdownOf(live)); got != 996_008 {
				t.Fatalf("after the first part and the other message the text is %d bytes, want 996008", got)
			}
			serverWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 1125)
			serverRun := xmlTextWithPrefix(t, serverWriter.GetXmlFragment(fragmentName), "aaaa")
			grown := docspeer.Transact(serverWriter, func(tx *crdt.Transaction) { serverRun.Insert(tx, 0, strings.Repeat("g", 60_000), nil) })
			for _, update := range [][]byte{grown, second} {
				if err := crdt.ApplyUpdateV1(live, update, "server"); err != nil {
					t.Fatal(err)
				}
			}
			wantClock, wantText := uint64(1_000), 1_056_017
			if lands {
				wantClock, wantText = 10_000, 1_065_017
			}
			if clock, text := live.StateVector()[1123], len(markdownOf(live)); clock != wantClock || text != wantText {
				t.Fatalf("the message landed through clock %d and the text is %d bytes, want %d and %d", clock, text, wantClock, wantText)
			}
		})
	}
}

func TestSendingPartOfAWaitingMessageAgainDoesNotSplitItsLimit(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, "Earlier.\n")
	predecessorWriter := copyPageDocument(t, state, 1130)
	predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1131)
	firstMark := insertedText(t, writer, "s", authorMark(strings.Repeat("v", 600_000)))
	message := mergedEdits(t, firstMark, insertedText(t, writer, "s", authorMark(strings.Repeat("w", 600_000))))
	live, judge := liveSizeJudge(t, state)
	live.SetGuardedParking(true)
	arriveWaiting(t, live, judge, message)
	if err := crdt.ApplyUpdateV1(live, mergedEdits(t, predecessor, firstMark), "page"); err != nil && textLimitRefusalIn(err) == nil {
		t.Fatal(err)
	}
	if got, whole := live.StateVector()[1131], writer.StateVector()[1131]; got == whole {
		t.Fatalf("a message with 1,200,000 hidden bytes was saved whole through clock %d after its page sent half of it again", got)
	}
}

func TestLosingAndRegainingRenderingKeepsOnlyInsertedBytesSinceTheLastRendering(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"page", "server"} {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, textOfBytes(strings.Repeat("\\*", 5_000)+"\n\n", 1_047_000))
			live, judge := liveSizeJudge(t, state)
			writer := copyPageDocument(t, state, 1101)
			fragment := writer.GetXmlFragment(fragmentName)
			paragraph := elementOfType(t, fragment, "paragraph")
			run := editedText(t, writer)
			broken := crdt.NewYXmlElement("callout")
			if err := crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) {
				paragraph.InsertElement(tx, paragraph.Len(), broken)
				run.Insert(tx, 0, "x", nil)
			}), origin); err != nil {
				t.Fatal(err)
			}
			if judge.rendering != nil {
				t.Fatal("the empty callout still renders")
			}
			if got := judge.textBytes(); got != 1_047_002 {
				t.Fatalf("the malformed text counts %d bytes, want the last rendering plus one type and one character: 1047002", got)
			}
			if err := crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) {
				run.Delete(tx, 1, 5_000)
				run.Insert(tx, 0, strings.Repeat("b", 4_000), nil)
			}), "page"); err != nil {
				t.Fatalf("the shrinking replacement while malformed: %v", err)
			}
			if err := crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) {
				paragraph.Delete(tx, paragraph.Len()-1, 1)
			}), "page"); err != nil {
				t.Fatal(err)
			}
			if got := judge.textBytes(); got != 1_041_001 {
				t.Fatalf("the repaired document counts %d bytes, want 1041001", got)
			}
			if err := crdt.ApplyUpdateV1(live, insertedText(t, writer, strings.Repeat("c", 2_000), nil), "page"); err != nil {
				t.Fatalf("the edit that fits after rendering returns: %v", err)
			}
		})
	}
}

func TestHiddenContentAtExactlyTheLimitIsSaved(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		bytes   int
		refused bool
	}{{1_048_576, false}, {1_048_577, true}} {
		t.Run(fmt.Sprint(row.bytes), func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, "Earlier.\n")
			live, _ := liveSizeJudge(t, state)
			update := craftedItemInUnopenedRoot(1102, binaryContent, func(e *encoding.Encoder) {
				e.WriteVarBytes(make([]byte, row.bytes))
			})
			err := crdt.ApplyUpdateV1(live, update, "page")
			var refusal *crdt.RefusedItemsError
			if errors.As(err, &refusal) != row.refused || err != nil && !row.refused {
				t.Fatalf("%d hidden bytes: %v, want refused %t", row.bytes, err, row.refused)
			}
		})
	}
}

func TestAPartlyWaitingMessageKeepsHiddenBytesFromItsArrival(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, "Earlier.\n")
	predecessorWriter := copyPageDocument(t, state, 1103)
	predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
	waitingWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1104)
	waiting := insertedText(t, waitingWriter, "s", authorMark(strings.Repeat("w", 600_000)))
	immediate := insertedText(t, copyPageDocument(t, state, 1105), "i", authorMark(strings.Repeat("i", 600_000)))
	update := mergedEdits(t, immediate, waiting)
	live, judge := liveSizeJudge(t, state)
	live.SetGuardedParking(true)
	judge.instance = &roomInstance{}
	judge.instance.resyncs.frames = map[any]*resyncFrame{"page": {reach: frameReach(update)}}
	var facts *messageSize
	live.SetCommitNote(func(tx *crdt.Transaction, view *crdt.ApplyView) any {
		note := judge.note(tx, view).(*commitNote)
		if tx.Origin == "page" {
			facts = &note.size
		}
		return note
	})
	if err := crdt.ApplyUpdateV1(live, update, "page"); err != nil {
		t.Fatal(err)
	}
	if facts == nil || facts.hidden < 600_000 || facts.hidden > 601_000 {
		t.Fatalf("the waiting message kept arrival facts %v, want its first mark's 600000 hidden bytes and metadata", facts)
	}
	ranges, err := insertedRanges(waiting)
	if err != nil {
		t.Fatal(err)
	}
	judge.awaitMessages([]waitingMessage{{version: 1, ranges: ranges, size: facts}})
	if err := crdt.ApplyUpdateV1(live, predecessor, "server"); err != nil {
		t.Fatal(err)
	}
	if text := markdownOf(live); text != "before\n\niEarlier.\n" {
		t.Fatalf("the message's two marks together exceeded the limit: text %q, want only its already applied part", text)
	}
}

func TestAWaitingShrinkingReplacementSurvivesBesideARefusedPaste(t *testing.T) {
	t.Parallel()
	for _, pasteFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("paste first %t", pasteFirst), func(t *testing.T) {
			t.Parallel()
			const start = 1_200_000
			r := openSizeRoom(t, textOfBytes(strings.Repeat("a", 10_000)+"\n\n", start), nil)
			replacing, pasting := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			first := r.writer(t, 1110)
			predecessor := docspeer.Transact(first, typeParagraph(first, "before"))
			state := crdt.EncodeStateAsUpdateV1(first, nil)
			replacementWriter := copyPageDocument(t, state, 1111)
			fragment := replacementWriter.GetXmlFragment(fragmentName)
			opening := xmlTextWithPrefix(t, fragment, "aaaa")
			waiting := xmlTextWithPrefix(t, fragment, "before")
			replacement := docspeer.Transact(replacementWriter, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, 10_000)
				waiting.Insert(tx, 0, strings.Repeat("r", 9_000), nil)
			})
			pasteWriter := copyPageDocument(t, state, 1112)
			pasteRun := xmlTextWithPrefix(t, pasteWriter.GetXmlFragment(fragmentName), "before")
			paste := docspeer.Transact(pasteWriter, func(tx *crdt.Transaction) {
				pasteRun.Insert(tx, 0, strings.Repeat("z", 20_000), nil)
			})
			send := func(page *statusFramePage, update []byte) int {
				answered := len(page.statuses)
				page.sendOwnEdit(update)
				page.awaitAnsweredZero(answered, "the waiting message")
				return answered
			}
			var answer int
			if pasteFirst {
				send(pasting, paste)
				answer = send(replacing, replacement)
			} else {
				answer = send(replacing, replacement)
				send(pasting, paste)
			}
			requireSaved(t, r.dial(t, currentPageCapabilities), "the predecessor", predecessor)
			replacing.requireResyncedTo1(answer, "the shrinking replacement became ready")
			r.requireTextBytes(t, "after the two messages", start-1_000+len("before\n\n"))
			if text := r.text(t); !strings.Contains(text, strings.Repeat("r", 9_000)) || strings.Contains(text, "zz") {
				t.Fatal("the landing did not preserve only the shrinking replacement")
			}
			if !pasting.readUntilWithin(resyncWait, func() bool { return pasting.ended != nil }) {
				t.Fatal("the oversized paste's page stayed open")
			}
			requireSizeClose(t, pasting, "the waiting paste", "DOC_TOO_LARGE", [][2]uint64{{1112, 0}})
			if !strings.Contains(markdownOf(pasting.doc), strings.Repeat("z", 20_000)) {
				t.Fatal("the refused paste left its browser copy")
			}
			closeWaitingRoom(t, r)
			_, live := openInAnotherProcess(t, r)
			if got := markdownOf(live); len(got) != start-1_000+len("before\n\n") || strings.Contains(got, "zz") {
				t.Fatalf("the stored text after a restart has %d bytes and refused paste %t", len(got), strings.Contains(got, "zz"))
			}
		})
	}
}

func TestASecondWaitingReplacementKeepsTheDeletionItsPredecessorDrains(t *testing.T) {
	t.Parallel()
	r, _ := openWaitingRoom(t)
	pageA, pageB := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	predecessor := typedPredecessor(t, r, 1113, "before")
	writerA := r.writer(t, 1114)
	if err := decodeStoredState(writerA, predecessor); err != nil {
		t.Fatal(err)
	}
	fragmentA := writerA.GetXmlFragment(fragmentName)
	opening := xmlTextWithPrefix(t, fragmentA, "aaaa")
	runA := xmlTextWithPrefix(t, fragmentA, "before")
	messageA := docspeer.Transact(writerA, func(tx *crdt.Transaction) {
		opening.Delete(tx, 0, 10_000)
		runA.Insert(tx, 0, strings.Repeat("a", 9_000), nil)
	})
	writerB := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writerA, nil), 1115)
	runB := xmlTextWithPrefix(t, writerB.GetXmlFragment(fragmentName), strings.Repeat("a", 9_000))
	messageB := docspeer.Transact(writerB, func(tx *crdt.Transaction) {
		runB.Delete(tx, 0, 9_000)
		runB.Insert(tx, 0, strings.Repeat("b", 8_000), nil)
	})
	answeredA, answeredB := len(pageA.statuses), len(pageB.statuses)
	pageA.sendOwnEdit(messageA)
	pageA.awaitAnsweredZero(answeredA, "the first replacement")
	pageB.sendOwnEdit(messageB)
	pageB.awaitAnsweredZero(answeredB, "the second replacement")
	requireSaved(t, r.dial(t, currentPageCapabilities), "the predecessor", predecessor)
	pageA.requireResyncedTo1(answeredA, "the first replacement became ready")
	pageB.requireResyncedTo1(answeredB, "the second replacement became ready")
	r.requireTextBytes(t, "after both replacements", waitingStart-2_000+len("before\n\n"))
	if text := r.text(t); !strings.Contains(text, strings.Repeat("b", 8_000)) || strings.Contains(text, strings.Repeat("a", 9_000)) {
		t.Fatal("the second replacement lost its deletion credit")
	}
	closeWaitingRoom(t, r)
	_, live := openInAnotherProcess(t, r)
	if got := markdownOf(live); len(got) != waitingStart-2_000+len("before\n\n") || !strings.Contains(got, strings.Repeat("b", 8_000)) {
		t.Fatalf("the stored text after a restart has %d bytes and replacement %t", len(got), strings.Contains(got, strings.Repeat("b", 8_000)))
	}
}

func TestARefusedWaitingAttributeWinnerLeavesTheAcceptedValue(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	r := openSizeRoom(t, textOfBytes("```go\ncode\n```\n\n", start), nil)
	accepted, refused := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	predecessorWriter := r.writer(t, 1116)
	code := elementOfType(t, predecessorWriter.GetXmlFragment(fragmentName), "code_block")
	predecessor := docspeer.Transact(predecessorWriter, func(tx *crdt.Transaction) {
		code.SetAttribute(tx, "language", "before")
	})
	writerA := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1117)
	codeA := elementOfType(t, writerA.GetXmlFragment(fragmentName), "code_block")
	messageA := docspeer.Transact(writerA, func(tx *crdt.Transaction) {
		codeA.SetAttribute(tx, "language", strings.Repeat("a", 900))
	})
	writerB := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writerA, nil), 1118)
	codeB := elementOfType(t, writerB.GetXmlFragment(fragmentName), "code_block")
	runB := firstPageText(t, codeB)
	messageB := docspeer.Transact(writerB, func(tx *crdt.Transaction) {
		codeB.SetAttribute(tx, "language", strings.Repeat("b", 900))
		runB.Insert(tx, 0, strings.Repeat("z", 20_000), nil)
	})
	answer := len(accepted.statuses)
	accepted.sendOwnEdit(messageA)
	accepted.awaitAnsweredZero(answer, "the accepted attribute")
	refusedAnswer := len(refused.statuses)
	refused.sendOwnEdit(messageB)
	refused.awaitAnsweredZero(refusedAnswer, "the oversized attribute winner")
	requireSaved(t, r.dial(t, currentPageCapabilities), "the predecessor attribute", predecessor)
	accepted.requireResyncedTo1(answer, "its attribute became ready")
	if !refused.readUntilWithin(resyncWait, func() bool { return refused.ended != nil }) {
		t.Fatal("the page with the oversized attribute winner stayed open")
	}
	requireSizeClose(t, refused, "the attribute winner", "DOC_TOO_LARGE", [][2]uint64{{1118, 0}})
	if text := r.text(t); len(text) != start+898 || !strings.HasPrefix(text, "```"+strings.Repeat("a", 900)+"\ncode\n") {
		t.Fatalf("the accepted attribute was not restored: text bytes %d", len(text))
	}
}

func TestTwoWaitingDeletionOwnersKeepTheirOwnMarkdownGrowth(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, "Earlier.\n")
	supplyWriter := copyPageDocument(t, state, 1140)
	fragment := supplyWriter.GetXmlFragment(fragmentName)
	supply := docspeer.Transact(supplyWriter, func(tx *crdt.Transaction) {
		for _, text := range []string{"*", "**"} {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(tx, fragment.Len(), paragraph)
			run := crdt.NewYXmlText()
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, text, nil)
		}
	})
	afterSupply := crdt.EncodeStateAsUpdateV1(supplyWriter, nil)
	dependencyWriter := copyPageDocument(t, afterSupply, 1141)
	dependency := docspeer.Transact(dependencyWriter, typeParagraph(dependencyWriter, "later"))
	afterDependency := mergedEdits(t, afterSupply, dependency)
	updates := make([][]byte, 2)
	for index := range 2 {
		writer := copyPageDocument(t, afterDependency, crdt.ClientID(1142+index))
		fragment := writer.GetXmlFragment(fragmentName)
		later := xmlTextWithPrefix(t, fragment, "later")
		updates[index] = docspeer.Transact(writer, func(tx *crdt.Transaction) {
			fragment.Delete(tx, 2+index, 1)
			later.Insert(tx, 0, "x", nil)
		})
	}
	live, judge := liveSizeJudge(t, state)
	live.SetGuardedParking(true)
	for _, update := range updates {
		arriveWaiting(t, live, judge, update)
	}
	if err := crdt.ApplyUpdateV1(live, supply, "server"); err != nil {
		t.Fatal(err)
	}
	if got := markdownOf(live); got != "Earlier.\n" {
		t.Fatalf("after the two pending deletions the text is %q, want Earlier and one newline", got)
	}
	judge.messages.mu.Lock()
	defer judge.messages.mu.Unlock()
	for index, want := range []int64{-4, -6} {
		at := slices.IndexFunc(judge.messages.waiting, func(message *waitingMessage) bool {
			return len(message.ranges) == 1 && message.ranges[0].client == crdt.ClientID(1142+index)
		})
		if at < 0 || judge.messages.waiting[at].size == nil {
			t.Fatalf("the deletion owner %d has no waiting facts", 1142+index)
		}
		if got := judge.messages.waiting[at].size.growth; got != want {
			t.Fatalf("the deletion owner %d kept growth %d, want %d", 1142+index, got, want)
		}
	}
}

func TestARefusedDrainKeepsItsDeletionOwnerUntilTheDeletionCommits(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, "Earlier.\n")
	supplyWriter := copyPageDocument(t, state, 1150)
	fragment := supplyWriter.GetXmlFragment(fragmentName)
	supply := docspeer.Transact(supplyWriter, func(tx *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(tx, fragment.Len(), paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "*", nil)
	})
	dependencyWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(supplyWriter, nil), 1151)
	dependency := docspeer.Transact(dependencyWriter, typeParagraph(dependencyWriter, "later"))
	writer := copyPageDocument(t, mergedEdits(t, crdt.EncodeStateAsUpdateV1(supplyWriter, nil), dependency), 1152)
	fragment = writer.GetXmlFragment(fragmentName)
	later := xmlTextWithPrefix(t, fragment, "later")
	message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.Delete(tx, 2, 1)
		later.Insert(tx, 0, "x", nil)
	})
	live, judge := liveSizeJudge(t, state)
	live.SetGuardedParking(true)
	arriveWaiting(t, live, judge, message)
	refuseDrain := true
	refusal := errors.New("the drain is refused")
	live.SetApplyCheck(pageUpdateCheck(func(_ any, view *crdt.ApplyView) error {
		if refuseDrain && view.Drained() {
			return refusal
		}
		return nil
	}, judge))
	if err := crdt.ApplyUpdateV1(live, supply, "page"); !errors.Is(err, crdt.ErrApplyCheckDrain) {
		t.Fatalf("supply with a refused drain: %v, want ErrApplyCheckDrain", err)
	}
	if got := markdownOf(live); got != "Earlier.\n\n\\*\n" {
		t.Fatalf("the refused drain left %q, want its supplied paragraph", got)
	}
	judge.messages.mu.Lock()
	if len(judge.messages.waiting) != 1 || len(judge.messages.waiting[0].deletes) == 0 || judge.messages.waiting[0].size.growth != 0 {
		judge.messages.mu.Unlock()
		t.Fatal("the refused drain changed its owner's deletion or growth")
	}
	judge.messages.mu.Unlock()
	refuseDrain = false
	if err := crdt.ApplyUpdateV1(live, emptyUpdateV1, "server"); err != nil {
		t.Fatal(err)
	}
	if got := markdownOf(live); got != "Earlier.\n" {
		t.Fatalf("the later drain left %q, want Earlier and one newline", got)
	}
	judge.messages.mu.Lock()
	defer judge.messages.mu.Unlock()
	if len(judge.messages.waiting) != 1 || len(judge.messages.waiting[0].deletes) != 0 || judge.messages.waiting[0].size.growth != -4 {
		t.Fatal("the later committed deletion did not credit its owner exactly four markdown bytes")
	}
}

func TestACommitWhoseDeletionCouldNotBeMeasuredIsNotStored(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, "Earlier.\n", nil)
	page := r.dial(t, currentPageCapabilities)
	supplyWriter := r.writer(t, 1195)
	fragment := supplyWriter.GetXmlFragment(fragmentName)
	supply := docspeer.Transact(supplyWriter, func(tx *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(tx, fragment.Len(), paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "*", nil)
	})
	dependencyWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(supplyWriter, nil), 1196)
	dependency := docspeer.Transact(dependencyWriter, typeParagraph(dependencyWriter, "later"))
	writer := copyPageDocument(t, mergedEdits(t, crdt.EncodeStateAsUpdateV1(supplyWriter, nil), dependency), 1197)
	fragment = writer.GetXmlFragment(fragmentName)
	later := xmlTextWithPrefix(t, fragment, "later")
	message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.Delete(tx, 2, 1)
		later.Insert(tx, 0, "x", nil)
	})
	answered := len(page.statuses)
	page.sendOwnEdit(message)
	page.awaitAnsweredZero(answered, "the waiting message")
	awaitStoredMessage(t, r)
	waitForLandedAppends(t, r.service, r.room)
	requireFirstMessageFacts(t, r, "before its deletion was ready", messageSize{})
	before := len(storedRows(t, r.service.store, r.room))

	live := r.service.srv.GetDoc(r.room)
	rendering := r.service.renderingOf(live)
	const fault = "the text before a deletion could not be measured"
	live.SetDeleteOwners(rendering.deleteOwners, func(*crdt.ApplyView, crdt.DeleteStep) any { panic(fault) }, rendering.afterDeletion)
	raised := func() (raised any) {
		defer func() { raised = recover() }()
		_ = crdt.ApplyUpdateV1(live, supply, "trusted supply")
		return nil
	}()
	if raised != fault {
		t.Fatalf("the deletion's commit raised %v, want %q", raised, fault)
	}
	awaitRecovered(t, r.service, r.room)
	if got := len(storedRows(t, r.service.store, r.room)); got != before {
		t.Fatalf("the store holds %d rows after a commit whose deletion nothing measured, want %d", got, before)
	}
	if r.service.srv.GetDoc(r.room) == live {
		t.Fatal("the room still serves a commit that no store holds")
	}
	requireFirstMessageFacts(t, r, "after the commit that was not stored", messageSize{})

	elsewhere, reloaded := openInAnotherProcess(t, r)
	applyPredecessor(t, reloaded, supply)
	waitForLandedAppends(t, elsewhere, r.room)
	if got := markdownOf(reloaded); got != "Earlier.\n" {
		t.Fatalf("the reloaded room left %q, want the deletion applied", got)
	}
	requireFirstMessageFacts(t, r, "after its deletion was measured", messageSize{growth: -4})
}

func TestARefusedWaitingMessageCannotReturnBeforeItsRefusalIsStored(t *testing.T) {
	t.Parallel()
	blocked, release := make(chan struct{}), make(chan struct{})
	var entered, released sync.Once
	unblock := func() { released.Do(func() { close(release) }) }
	r := openSizeRoom(t, "Earlier.\n", nil)
	r.service.beforeGuardedRefusal = func(string) {
		entered.Do(func() { close(blocked) })
		<-release
	}
	t.Cleanup(unblock)
	original, replay, supplier := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	predecessorWriter := r.writer(t, 1160)
	predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1161)
	first := insertedText(t, writer, "s", authorMark(strings.Repeat("a", 600_000)))
	message := mergedEdits(t, first, insertedText(t, writer, "s", authorMark(strings.Repeat("b", 600_000))))
	answer := len(original.statuses)
	original.sendOwnEdit(message)
	original.awaitAnsweredZero(answer, "the waiting message")
	supplier.sendOwnEdit(predecessor)
	testwait.Receive(t, "the refusal waiting before its database write", blocked)
	replay.sendOwnEdit(first)
	if !replay.readUntilWithin(resyncWait, func() bool { return replay.ended != nil }) {
		t.Fatal("a piece of the refused message was admitted while its database marker waited")
	}
	requireSizeClose(t, replay, "the refused message sent in pieces", "DOC_TOO_LARGE", [][2]uint64{{1161, 0}})
	if got := r.text(t); got != "before\n\nEarlier.\n" {
		t.Fatalf("the refused message returned before its marker was stored: %q", got)
	}
	unblock()
}

func TestAMessageRefusedForAnEarlierSizeRefusalKeepsThatReasonForItsOtherClients(t *testing.T) {
	t.Parallel()
	const refusedForSize, refusedForContent, other = crdt.ClientID(1191), crdt.ClientID(1192), crdt.ClientID(1193)
	for _, row := range []struct {
		name     string
		tooLarge []crdt.ClientID
		want     map[crdt.ClientID]bool
	}{
		{"one earlier refusal was for size", []crdt.ClientID{refusedForSize}, map[crdt.ClientID]bool{refusedForSize: true, refusedForContent: false, other: true}},
		{"no earlier refusal was for size", nil, map[crdt.ClientID]bool{refusedForSize: false, refusedForContent: false, other: false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, "Earlier.\n")
			predecessorWriter := copyPageDocument(t, state, 1190)
			predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
			after := crdt.EncodeStateAsUpdateV1(predecessorWriter, nil)
			var edits [][]byte
			for _, client := range []crdt.ClientID{refusedForSize, refusedForContent, other} {
				edits = append(edits, insertedText(t, copyPageDocument(t, after, client), "s", nil))
			}
			live, judge := liveSizeJudge(t, state)
			live.SetGuardedParking(true)
			live.SetApplyCheck(refusedSuffixCheck(judge, pageUpdateCheck(func(any, *crdt.ApplyView) error { return nil }, judge)))
			live.SetGuardedRefusalNote(func(_ *crdt.ApplyView, items []crdt.ID, cause error) { judge.knowRefused(items, cause) })
			arriveWaiting(t, live, judge, mergedEdits(t, edits...))
			judge.instance.knowRefused(refusedForSize, 0)
			judge.instance.knowRefused(refusedForContent, 0)
			judge.noteRefusedForSize(row.tooLarge)

			if err := crdt.ApplyUpdateV1(live, predecessor, "server"); err != nil {
				t.Fatal(err)
			}
			if got := markdownOf(live); got != "before\n\nEarlier.\n" {
				t.Fatalf("the message of two refused clients left %q, want nothing of it", got)
			}
			for client, want := range row.want {
				if got := judge.refusedForSize([][2]uint64{{uint64(client), 0}}); got != want {
					t.Errorf("client %d is refused for size %t, want %t", client, got, want)
				}
			}
		})
	}
}

func TestAFrameThatCarriesAWaitingMessageAgainIsJudgedForItsOwnContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		own   int
		saved bool
	}{{"each message fits by itself", 500_000, true}, {"the frame's own content is too large", 1_100_000, false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, "Earlier.\n")
			predecessorWriter := copyPageDocument(t, state, 1170)
			predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1171)
			message := insertedText(t, writer, "s", authorMark(strings.Repeat("m", 600_000)))
			own := insertedText(t, copyPageDocument(t, state, 1172), "n", authorMark(strings.Repeat("n", row.own)))
			live, judge := liveSizeJudge(t, state)
			live.SetGuardedParking(true)
			arriveWaiting(t, live, judge, message)
			err := crdt.ApplyUpdateV1(live, mergedEdits(t, predecessor, message, own), "page")
			if row.saved {
				if got := markdownOf(live); err != nil || got != "sbefore\n\nnEarlier.\n" {
					t.Fatalf("the frame left %q (%v), want both messages saved", got, err)
				}
				return
			}
			if textLimitRefusalIn(err) == nil {
				t.Fatalf("the frame with 1,100,000 hidden bytes of its own: %v, want a refusal for size", err)
			}
			if got := markdownOf(live); got != "Earlier.\n" {
				t.Fatalf("the refused frame left %q, want nothing of it", got)
			}
			if err := crdt.ApplyUpdateV1(live, predecessor, "server"); err != nil {
				t.Fatal(err)
			}
			if got := markdownOf(live); got != "sbefore\n\nEarlier.\n" {
				t.Fatalf("after the refused frame the waiting message left %q, want it saved once its predecessor arrived", got)
			}
		})
	}
}

func TestAReplayedFramesLaterPartKeepsItsFirstPartsHiddenBytes(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, "Earlier.\n")
	predecessorWriter := copyPageDocument(t, state, 1180)
	predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
	waitingWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1181)
	waiting := insertedText(t, waitingWriter, "m", nil)
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(waitingWriter, nil), 1182)
	fragment := writer.GetXmlFragment(fragmentName)
	earlier := xmlTextWithPrefix(t, fragment, "Earlier.")
	first := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		earlier.Insert(tx, 0, "n", authorMark(strings.Repeat("n", 600_000)))
	})
	firstEnd := writer.StateVector()[1182]
	waitingRun := xmlTextWithPrefix(t, fragment, "mbefore")
	last := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		waitingRun.Insert(tx, 1, "t", authorMark(strings.Repeat("t", 600_000)))
	})
	live, judge := liveSizeJudge(t, state)
	live.SetGuardedParking(true)
	arriveWaiting(t, live, judge, waiting)
	arriveWaiting(t, live, judge, mergedEdits(t, predecessor, waiting, first, last))
	if got := markdownOf(live); got != "mbefore\n\nnEarlier.\n" {
		t.Fatalf("the replay frame's cumulative hidden limit left %q, want only its accepted first part", got)
	}
	if got := live.StateVector()[1182]; got != firstEnd {
		t.Fatalf("the replay frame landed through clock %d, want only its first part through %d", got, firstEnd)
	}
}
