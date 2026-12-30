package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	judge.replayInStages(doc)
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

// A page that lost one frame goes on sending, so very many messages can wait for that frame. One
// message's landing or refusal holds the document's lock, and must not cost more for the others.
func TestALandingAndARefusalCostTheSameBesideManyWaitingMessages(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts what the whole process allocates (runtime.MemStats),
	// and a count is the same on a slow machine.
	const few, many = 100, 1000
	state := stateOfText(t, textOfBytes(strings.Repeat("a", 1_000_000)+"\n\n", pmdoc.MaxDocumentBytes-few/2))
	first := copyPageDocument(t, state, 1130)
	predecessor := docspeer.Transact(first, typeParagraph(first, "First."))
	after := crdt.EncodeStateAsUpdateV1(first, nil)
	origin := lastTextID(xmlTextWithPrefix(t, first.GetXmlFragment(fragmentName), "First."))
	for _, row := range []struct {
		name   string
		update func(writer *crdt.Doc, at int) []byte
		lands  bool
	}{
		{"typed characters land", func(writer *crdt.Doc, at int) []byte {
			run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), "First.")
			return docspeer.Transact(writer, func(tx *crdt.Transaction) { run.Insert(tx, len("First.")+at, "x", nil) })
		}, true},
		{"pastes are refused", func(_ *crdt.Doc, at int) []byte {
			const stringContent = 4
			return craftedItemAfter(uint64(2000+at), 0, origin, stringContent, func(e *encoding.Encoder) {
				e.WriteVarString(strings.Repeat("p", maxTypedInsertBytes+1))
			})
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			perMessage := func(n int) float64 {
				writer := copyPageDocument(t, after, 1131)
				updates := make([][]byte, n)
				for at := range updates {
					updates[at] = row.update(writer, at)
				}
				var waits []*crdt.Doc
				for range 2 {
					live, judge := liveSizeJudge(t, state)
					live.SetGuardedParking(true)
					live.SetGuardedRefusalNote(func(_ *crdt.ApplyView, items []crdt.ID, _ error) {
						judge.refusedBy(items, nil)
						judge.dropRefused(items)
					})
					for _, update := range updates {
						arriveWaiting(t, live, judge, update)
					}
					waits = append(waits, live)
				}
				size := len(markdownOf(first))
				if row.lands {
					size += n
				}
				allocs := testing.AllocsPerRun(1, func() {
					live := waits[0]
					waits = waits[1:]
					if err := crdt.ApplyUpdateV1(live, predecessor, "server"); err != nil {
						t.Fatal(err)
					}
					if waiting, got := live.PendingStats().Guarded, len(markdownOf(live)); waiting != 0 || got != size {
						t.Fatalf("%d parts still wait and the text is %d bytes, want none and %d", waiting, got, size)
					}
				})
				return allocs / float64(n)
			}
			beside, besideMany := perMessage(few), perMessage(many)
			t.Logf("allocations for each message: %.0f of %d, %.0f of %d", beside, few, besideMany, many)
			if besideMany > 1.5*beside {
				t.Fatalf("each of %d messages allocated %.0f times, and each of %d allocated %.0f times", few, beside, many, besideMany)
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
	err := crdt.ApplyUpdateV1(live, mergedEdits(t, predecessor, firstMark), "page")
	var partial *crdt.PartialApplyError
	if !errors.As(err, &partial) || len(partial.Rest[1131]) == 0 {
		t.Fatalf("the frame that repeats half of the refused message returned %v, want an error that names what is not kept of it", err)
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
			state := stateOfText(t, textOfBytes(strings.Repeat("\\`", 5_000)+"\n\n", 1_047_000))
			live, judge := liveSizeJudge(t, state)
			if got := judge.textBytes(); got != 1_047_000 {
				t.Fatalf("the document renders as %d bytes, want 1047000 with each of its 5,000 backticks escaped", got)
			}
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
			const start = waitingStart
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

func TestARefusedWaitingAttributeWinnerLeavesNoValueOfItsOwn(t *testing.T) {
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
	// A waiting message's deletions apply once what they delete is there, before the message's own
	// landing is judged. So the value that the refused message replaced stays deleted.
	if text := r.text(t); len(text) != start-len("go") || !strings.HasPrefix(text, "```\ncode\n") {
		t.Fatalf("the refused attribute left a text of %d bytes that starts %.20q, want the block without a language", len(text), text)
	}
}

func TestTwoWaitingDeletionOwnersKeepTheirOwnMarkdownGrowth(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, "Earlier.\n")
	supplyWriter := copyPageDocument(t, state, 1140)
	fragment := supplyWriter.GetXmlFragment(fragmentName)
	supply := docspeer.Transact(supplyWriter, func(tx *crdt.Transaction) {
		for _, text := range []string{"*", "``"} {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(tx, fragment.Len(), paragraph)
			run := crdt.NewYXmlText()
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, text, nil)
		}
	})
	if got, want := markdownOf(supplyWriter), "Earlier.\n\n\\*\n\n\\`\\`\n"; got != want {
		t.Fatalf("the two supplied paragraphs render as %q, want %q: 4 and 6 bytes with their separators", got, want)
	}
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
	r.service.beforeGuardedRefusal = func(string, []crdt.ID) {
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
	testwait.Span(t, time.Second, "a frame that waits for the refusal's write changes nothing that a test can read")
	unblock()
	if !replay.readUntilWithin(resyncWait, func() bool { return replay.ended != nil }) {
		t.Fatal("a piece of the refused message was admitted while its database marker waited")
	}
	requireSizeClose(t, replay, "the refused message sent in pieces", "DOC_TOO_LARGE", [][2]uint64{{1161, 0}})
	if got := r.text(t); got != "before\n\nEarlier.\n" {
		t.Fatalf("the refused message returned before its marker was stored: %q", got)
	}
}

func TestAMessageRefusedForAnEarlierSizeRefusalKeepsThatReasonForItsOtherClients(t *testing.T) {
	t.Parallel()
	const refusedForSize, refusedForContent, other, unrelated = crdt.ClientID(1191), crdt.ClientID(1192), crdt.ClientID(1193), crdt.ClientID(1194)
	for _, row := range []struct {
		name     string
		tooLarge []crdt.ClientID
		want     map[crdt.ClientID]bool
	}{
		{"one earlier refusal was for size", []crdt.ClientID{refusedForSize}, map[crdt.ClientID]bool{refusedForSize: true, refusedForContent: false, other: true}},
		{"no earlier refusal was for size", nil, map[crdt.ClientID]bool{refusedForSize: false, refusedForContent: false, other: false}},
	} {
		for _, beside := range []string{"", ", beside an earlier unrelated message", ", beside a later unrelated message"} {
			t.Run(row.name+beside, func(t *testing.T) {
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
				messages, wantText := [][]byte{mergedEdits(t, edits...)}, "before\n\nEarlier.\n"
				if beside != "" {
					messages, wantText = append(messages, insertedText(t, copyPageDocument(t, after, unrelated), "u", nil)), "u"+wantText
				}
				if beside == ", beside an earlier unrelated message" {
					slices.Reverse(messages)
				}
				for _, message := range messages {
					arriveWaiting(t, live, judge, message)
				}
				judge.instance.knowRefused(refusedForSize, 0)
				judge.instance.knowRefused(refusedForContent, 0)
				judge.noteRefusedForSize(row.tooLarge)

				if err := crdt.ApplyUpdateV1(live, predecessor, "server"); err != nil {
					t.Fatal(err)
				}
				if got := markdownOf(live); got != wantText {
					t.Fatalf("the message of two refused clients left %q, want nothing of it: %q", got, wantText)
				}
				for client, want := range row.want {
					if got := judge.refusedForSize([][2]uint64{{uint64(client), 0}}); got != want {
						t.Errorf("client %d is refused for size %t, want %t", client, got, want)
					}
				}
				for client, want := range map[crdt.ClientID]bool{other: true, unrelated: false} {
					if got := len(judge.instance.refusedSuffixesOf([]guardedRange{{client: client, length: 1}})) > 0; got != want {
						t.Errorf("client %d is refused %t, want %t", client, got, want)
					}
				}
				if judge.refusedForSize([][2]uint64{{uint64(unrelated), 0}}) {
					t.Error("the client of the unrelated message is refused for size")
				}
			})
		}
	}
	t.Run("a message with later clocks of a refused client", func(t *testing.T) {
		t.Parallel()
		const kept, last = crdt.ClientID(1195), crdt.ClientID(1196)
		judge := &roomRendering{}
		for _, ranges := range [][]guardedRange{
			{{client: refusedForSize, clock: 0, length: 2}, {client: kept, clock: 0, length: 1}},
			{{client: other, clock: 1, length: 1}, {client: last, clock: 0, length: 1}},
			{{client: refusedForSize, clock: 2, length: 1}, {client: other, clock: 0, length: 1}},
			{{client: unrelated, clock: 0, length: 1}},
		} {
			judge.messages.waiting = append(judge.messages.waiting, arrivedMessage(ranges, nil, nil))
		}
		want := []crdt.ID{{Client: refusedForSize, Clock: 2}, {Client: other, Clock: 0}, {Client: other, Clock: 1}, {Client: last, Clock: 0}}
		var got []crdt.ID
		for _, message := range judge.refusedBy([]crdt.ID{{Client: refusedForSize, Clock: 0}}, nil) {
			got = append(got, firstClocks(message.ranges)...)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the refusal also refuses %v, want %v: each message that needs a refused clock, and no other", got, want)
		}
	})
}

func TestTheFirstStoredRefusalRefusesEachMessageThatNeedsIt(t *testing.T) {
	t.Parallel()
	const first, other, later, unrelated, last = crdt.ClientID(1201), crdt.ClientID(1202), crdt.ClientID(1203), crdt.ClientID(1204), crdt.ClientID(1205)
	size, content := error(&textLimitRefusal{text: 1_047_000, inserted: insertedContent{shown: 4096}}), errors.New("membership")
	for _, row := range []struct {
		name           string
		cause, earlier error
		tooLarge       []crdt.ClientID
	}{
		{"for size", size, content, []crdt.ClientID{first, other}},
		{"for content", content, size, []crdt.ClientID{later}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := storetest.Open(t)
			room := createDocument(t, db, "Earlier.")
			p := NewPgVersioned(db)
			state := stateOfText(t, "Earlier.\n")
			appendUpdates(t, p, room, state)
			predecessorWriter := copyPageDocument(t, state, 1200)
			predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
			after := crdt.EncodeStateAsUpdateV1(predecessorWriter, nil)
			writers := make(map[crdt.ClientID]*crdt.Doc)
			typed := func(client crdt.ClientID, text string) []byte {
				if writers[client] == nil {
					writers[client] = copyPageDocument(t, after, client)
				}
				return insertedText(t, writers[client], text, nil)
			}
			refuse := func(item crdt.ID, cause error) {
				t.Helper()
				if _, _, err := p.RefuseGuarded(ctx, room, []crdt.ID{item}, cause); err != nil {
					t.Fatal(err)
				}
			}
			appendWaitingMessage(t, p, room, typed(first, "a"), messageSize{})
			sibling := typed(other, "b")
			message := appendWaitingMessage(t, p, room, mergedEdits(t, typed(first, "c"), sibling), messageSize{})
			refuse(crdt.ID{Client: later, Clock: 5}, row.earlier)
			appendWaitingMessage(t, p, room, mergedEdits(t, typed(other, "d"), typed(later, "e")), messageSize{})
			appendWaitingMessage(t, p, room, typed(unrelated, "u"), messageSize{})
			refuse(crdt.ID{Client: first, Clock: 0}, row.cause)

			refused, tooLarge, err := readRefusedSuffixes(ctx, db.Pool, room)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(tooLarge)
			if want := map[crdt.ClientID]uint64{first: 0, other: 0, later: 0}; !maps.Equal(refused, want) || !slices.Equal(tooLarge, row.tooLarge) {
				t.Fatalf("one refusal left the refused clients %v, %v of them for size, want %v and %v", refused, tooLarge, want, row.tooLarge)
			}
			rows := len(storedRows(t, db, room))
			requireUnchanged := func(when string) {
				t.Helper()
				if got, markers := len(storedRows(t, db, room)), guardedMarkerCount(t, db, room); got != rows || markers != 1 {
					t.Fatalf("%s the document has %d rows and %d markers, want %d and the unrelated message's one", when, got, markers, rows)
				}
			}
			requireUnchanged("after the refusal")

			next := mergedEdits(t, typed(first, "f"), typed(last, "g"))
			ranges, err := insertedRanges(next)
			if err != nil {
				t.Fatal(err)
			}
			_, cut, err := p.AppendGuardedUpdate(ctx, room, next, arrivedMessage(ranges, nil, &messageSize{}).record)
			if want := [][2]uint64{{uint64(first), 0}}; err != nil || !slices.Equal(cut, want) {
				t.Fatalf("the append of a later message of the refused client cut %v (%v), want %v", cut, err, want)
			}
			requireUnchanged("after the append of a later message of the refused client")

			landing := BrowserUpdate{Update: sibling, ContentChanged: true, partial: []waitingMessage{
				factsAfter(message, []guardedRange{{client: other, clock: 0, length: 1}}, messageSize{}),
			}}
			if _, err := p.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{landing}); !errors.Is(err, ErrRoomBehindHead) {
				t.Fatalf("a room that had not read the refusal landed another client's part: %v, want %v", err, ErrRoomBehindHead)
			}
			requireUnchanged("after the landing by a room that had not read the refusal")

			service := newTestServiceOn(t, storetest.SecondProcess(t, db))
			service.settle = time.Hour
			if err := service.warmLiveDocument(ctx, room); err != nil {
				t.Fatal(err)
			}
			live := service.srv.GetDoc(room)
			applyPredecessor(t, live, predecessor)
			waitForLandedAppends(t, service, room)
			if got, want := markdownOf(live), "ubefore\n\nEarlier.\n"; got != want {
				t.Fatalf("the process that loaded the room after one refusal left %q, want only the unrelated message: %q", got, want)
			}
		})
	}
}

func TestAMessageBehindARefusedOneStaysRefusedAfterProcessLoss(t *testing.T) {
	t.Parallel()
	const first, other, unrelated = crdt.ClientID(1211), crdt.ClientID(1212), crdt.ClientID(1213)
	for _, beside := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside an unrelated message %t", beside), func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, "Earlier.\n", nil)
			release, stored := make(chan struct{}), make(chan error, 8)
			r.service.beforeGuardedRefusal = func(_ string, items []crdt.ID) {
				if !slices.Contains(items, crdt.ID{Client: first}) {
					<-release
				}
			}
			r.service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { stored <- err }
			t.Cleanup(func() { close(release) })
			predecessorWriter := r.writer(t, 1210)
			predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
			after := crdt.EncodeStateAsUpdateV1(predecessorWriter, nil)
			writer := copyPageDocument(t, after, first)
			tooLarge := mergedEdits(t, insertedText(t, writer, "a", authorMark(strings.Repeat("a", 600_000))),
				insertedText(t, writer, "b", authorMark(strings.Repeat("b", 600_000))))
			messages := [][]byte{tooLarge, mergedEdits(t, insertedText(t, writer, "c", nil), insertedText(t, copyPageDocument(t, after, other), "o", nil))}
			markers, wantText := 3, "before\n\nEarlier.\n"
			if beside {
				messages = append(messages, insertedText(t, copyPageDocument(t, after, unrelated), "u", nil))
				markers, wantText = markers+1, "u"+wantText
			}
			for _, message := range messages {
				page := r.dial(t, currentPageCapabilities)
				answered := len(page.statuses)
				page.sendOwnEdit(message)
				page.awaitAnsweredZero(answered, "a waiting message")
			}
			testwait.Until(t, "the markers of each waiting message", func() (int, bool) {
				count := guardedMarkerCount(t, r.service.store, r.room)
				return count, count == markers
			})
			requireSaved(t, r.dial(t, currentPageCapabilities), "the predecessor", predecessor)
			if err := testwait.Receive(t, "the first stored refusal", stored); err != nil {
				t.Fatal(err)
			}
			if got := r.text(t); got != wantText {
				t.Fatalf("the room left %q, want nothing of the message behind the refused one: %q", got, wantText)
			}
			_, reloaded := openInAnotherProcess(t, r)
			if got := markdownOf(reloaded); got != wantText {
				t.Fatalf("a process that loaded the room after one stored refusal left %q, want %q", got, wantText)
			}
			refused, forSize, err := readRefusedSuffixes(context.Background(), r.service.store.Pool, r.room)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(forSize)
			if want := map[crdt.ClientID]uint64{first: 0, other: 0}; !maps.Equal(refused, want) || !slices.Equal(forSize, []crdt.ClientID{first, other}) {
				t.Fatalf("the first stored refusal left the refused clients %v, %v of them for size, want both of %v for size", refused, forSize, want)
			}
		})
	}
}

func TestAProcessThatRecordsNoSizesJudgesTheRestOfASavedStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		hidden int
		saved  bool
	}{{400_000, true}, {600_000, false}} {
		for _, waits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d hidden bytes in each part, the rest waits %t", row.hidden, waits), func(t *testing.T) {
				t.Parallel()
				full, page := openFullRoom(t, row.hidden, row.hidden)
				full.saveStart(t, page)
				closeWaitingRoom(t, full.sizeRoom)
				service := newTestServiceOn(t, storetest.SecondProcess(t, full.service.store))
				service.settle, service.recordsMessageFacts = time.Hour, false
				ended := make(chan struct{})
				if !row.saved && !waits {
					service.beforeGuardedRefusal = func(string, []crdt.ID) { testwait.Within(ended, time.Second) }
				}
				if err := service.warmLiveDocument(context.Background(), full.room); err != nil {
					t.Fatal(err)
				}
				if service.renderingOf(service.srv.GetDoc(full.room)).recordsFacts {
					t.Fatal("the second process records the sizes of new messages")
				}
				r := sizeRoom{service: service, room: full.room, url: newTestServer(t, service).URL}
				again := r.dial(t, currentPageCapabilities)
				rest, text := full.last, "mtbefore"
				var unsent []byte
				if waits {
					unsent, rest = full.restBehindUnsent(t, r, row.hidden)
					text = "tunsent"
				}
				answered := len(again.statuses)
				again.sendOwnEdit(mergedEdits(t, full.predecessor, full.waiting, full.first, rest))
				if waits {
					again.awaitAnsweredZero(answered, "the rest before what it waits for")
					answered = len(again.statuses)
					requireSaved(t, r.dial(t, currentPageCapabilities), "what the rest waits for", unsent)
				}
				if !row.saved && !waits {
					if !again.readUntilEndWithin(resyncWait) {
						t.Fatalf("the page whose message is too large stayed open (statuses %v)", again.statuses)
					}
					refused, _, err := readRefusedSuffixes(context.Background(), service.store.Pool, full.room)
					close(ended)
					if _, stored := refused[replayClient]; err != nil || !stored {
						t.Fatalf("the page read its refusal while the database held the refused clients %v (%v)", refused, err)
					}
				}
				requireRestEnd(t, r, again, answered, row.saved, text)
			})
		}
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
