//go:build testhooks

package docs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var coAuthoredRuns = [4]string{"Some more ", "bold", " and ", "slanted"}

var longestAuthors = [2]string{"human:" + strings.Repeat("a", 39), "human:" + strings.Repeat("b", 39)}

func insertCoAuthored(tx *crdt.Transaction, fragment *crdt.YXmlFragment, at, count int) {
	marks := func(author string, more ...string) crdt.Attributes {
		all := crdt.Attributes{"proofAuthored": map[string]any{"by": author, "id": nil}}
		for _, mark := range more {
			all[mark] = map[string]any{}
		}
		return all
	}
	for index := range count {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(tx, at+index, paragraph)
		paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, uuid.NewString())
		run := crdt.NewYXmlText()
		paragraph.InsertText(tx, 0, run)
		run.ApplyDelta(tx, []crdt.Delta{
			{Op: crdt.DeltaOpInsert, Insert: coAuthoredRuns[0], Attributes: marks(longestAuthors[0])},
			{Op: crdt.DeltaOpInsert, Insert: coAuthoredRuns[1], Attributes: marks(longestAuthors[1], "strong")},
			{Op: crdt.DeltaOpInsert, Insert: coAuthoredRuns[2], Attributes: marks(longestAuthors[0])},
			{Op: crdt.DeltaOpInsert, Insert: coAuthoredRuns[3], Attributes: marks(longestAuthors[1], "emphasis")},
		})
	}
}

const wholeDocumentParagraphs = 25_000

func openCoAuthoredRoom(t *testing.T) sizeRoom {
	t.Helper()
	return openSizeRoom(t, "Kept.\n", func(seed *crdt.Doc) {
		fragment := seed.GetXmlFragment(fragmentName)
		docspeer.Transact(seed, func(tx *crdt.Transaction) { insertCoAuthored(tx, fragment, 1, wholeDocumentParagraphs) })
	})
}

func requireLargerThanTheTextLimit(t *testing.T, what string, update []byte) {
	t.Helper()
	if len(update) <= pmdoc.MaxDocumentBytes {
		t.Fatalf("%s is %d bytes, want more than the limit of the text", what, len(update))
	}
}

func TestEditsOfAWholeDocumentAreSaved(t *testing.T) {
	t.Parallel()
	r := openCoAuthoredRoom(t)
	page := r.dial(t, currentPageCapabilities)
	before := r.text(t)
	writer := r.writer(t, 1201)
	fragment := writer.GetXmlFragment(fragmentName)
	comment := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		mark := crdt.Attributes{string(MarkComment): map[string]any{"id": uuid.NewString(), "by": longestAuthors[0]}}
		for _, child := range fragment.Children()[1:] {
			run, at := firstPageText(t, child.(*crdt.YXmlElement)), 0
			for _, part := range coAuthoredRuns {
				run.Format(tx, at, len(part), mark)
				at += len(part)
			}
		}
	})
	requireLargerThanTheTextLimit(t, "the comment", comment)
	requireSaved(t, page, "a comment on the whole document", comment)
	requireSaved(t, page, "bold on the whole document", docspeer.Transact(writer, func(tx *crdt.Transaction) {
		for _, child := range fragment.Children()[1:] {
			run := firstPageText(t, child.(*crdt.YXmlElement))
			run.Format(tx, 0, len(strings.Join(coAuthoredRuns[:], "")), crdt.Attributes{"strong": map[string]any{}})
		}
	}))
	if bold := strings.Count(r.text(t), "**Some more"); bold != wholeDocumentParagraphs {
		t.Fatalf("%d paragraphs are bold from their first word on, want all %d", bold, wholeDocumentParagraphs)
	}
	requireSaved(t, page, "the deletion of all but the first paragraph", docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.Delete(tx, 1, wholeDocumentParagraphs)
	}))
	r.requireTextBytes(t, "after the deletion", len("Kept.\n"))
	undo := docspeer.Transact(writer, func(tx *crdt.Transaction) { insertCoAuthored(tx, fragment, 1, wholeDocumentParagraphs) })
	requireLargerThanTheTextLimit(t, "the undo", undo)
	requireSaved(t, page, "the undo of the deletion", undo)
	if after := r.text(t); after != before {
		t.Fatalf("the undo left a text of %d bytes, want the %d bytes from before the deletion", len(after), len(before))
	}
}

func TestAnEditHasTheSameLimitsInPartsAsAtOnce(t *testing.T) {
	t.Parallel()
	const marks, most = 600, maxRepeatedInsertBytes / (2 * 600 * 1040)
	mark := func(letter string, index int) crdt.Attributes {
		return authorMark(strings.Repeat(letter, 980) + fmt.Sprintf("%03d", index))
	}
	for _, row := range []struct {
		name          string
		first, second string
		times         int
		lands         bool
	}{
		{"600 marks in both parts", "a", "a", 1, true},
		{"600 marks in each part", "a", "b", 1, false},
		{"copies up to the limit of what repeats", "a", "a", most, true},
		{"copies past that limit", "a", "a", most + 2, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runs := marks * row.times
			state := stateOfText(t, "Earlier.\n")
			predecessorWriter := copyPageDocument(t, state, 1203)
			predecessor := docspeer.Transact(predecessorWriter, typeParagraph(predecessorWriter, "before"))
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(predecessorWriter, nil), 1204)
			fragment := writer.GetXmlFragment(fragmentName)
			earlier, before := xmlTextWithPrefix(t, fragment, "Earlier."), xmlTextWithPrefix(t, fragment, "before")
			update := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				for index := range runs {
					earlier.Insert(tx, 0, "x", mark(row.first, index%marks))
				}
				for index := range runs {
					before.Insert(tx, 0, "y", mark(row.second, index%marks))
				}
			})
			requireRuns := func(when string, live *crdt.Doc, first, second int) {
				t.Helper()
				text := markdownIn(live)
				if x, y := strings.Count(text, "x"), strings.Count(text, "y"); x != first || y != second {
					t.Fatalf("%s the document has %d and %d runs of the edit's two parts, want %d and %d", when, x, y, first, second)
				}
			}
			second := 0
			if row.lands {
				second = runs
			}

			whole, judge := liveSizeJudge(t, state)
			whole.SetGuardedParking(true)
			if err := crdt.ApplyUpdateV1(whole, predecessor, "server"); err != nil {
				t.Fatal(err)
			}
			if err := applyFromPage(t, whole, judge, update); (err == nil) != row.lands {
				t.Fatalf("the edit at once: %v, want it saved %t", err, row.lands)
			}
			requireRuns("after the edit at once", whole, second, second)

			parts, judge := liveSizeJudge(t, state)
			parts.SetGuardedParking(true)
			arriveWaiting(t, parts, judge, update)
			requireRuns("before the edit that its second part waits for", parts, runs, 0)
			if err := crdt.ApplyUpdateV1(parts, predecessor, "server"); err != nil {
				t.Fatal(err)
			}
			requireRuns("after the edit in parts", parts, runs, second)
		})
	}
}

func TestOnlyCopiesOfASmallMarkAreCountedApart(t *testing.T) {
	t.Parallel()
	for size, saved := range map[int]bool{maxRepeatedMarkBytes: true, maxRepeatedMarkBytes + 1: false} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, "Earlier.\n")
			live, _ := liveSizeJudge(t, state)
			writer := copyPageDocument(t, state, 1208)
			run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), "Earlier.")
			empty := authorMark("")
			update := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				for index := range 1100 {
					run.Insert(tx, 0, "x", authorMark(strings.Repeat([]string{"m", "n"}[index%2], size-jsonBytes(empty["proofAuthored"]))))
				}
			})
			requireLargerThanTheTextLimit(t, "the edit", update)
			if err := crdt.ApplyUpdateV1(live, update, "page"); (err == nil) != saved {
				t.Fatalf("1,100 copies of two marks of %d bytes: %v, want them saved %t", size, err, saved)
			}
		})
	}
}

func TestOnlyAMarkNamedAsTheEditorNamesItCountsAsACopy(t *testing.T) {
	t.Parallel()
	for name, copied := range map[string]bool{
		"proofAuthored": true, "proofAuthored--AbCd+/1=": true, "proofComment--AbCdEf12": true,
		"proofAuthored--AbCdEf123": false, "proofAuthored--": false, "proofAuthored--AbCdEf12--AbCdEf12": false, "link": false,
	} {
		for _, value := range []any{nil, map[string]any{"by": "user:alice"}} {
			if got := repeats(name, value); got != copied {
				t.Errorf("the mark %q with %v counts as a copy: %t, want %t", name, value, got, copied)
			}
		}
	}
}

func TestTheIDOfATypedBlockTakesNoHiddenContentOffTheCount(t *testing.T) {
	t.Parallel()
	for past := range 2 {
		state := stateOfText(t, "Earlier.\n")
		live, _ := liveSizeJudge(t, state)
		writer := copyPageDocument(t, state, 1209)
		fragment := writer.GetXmlFragment(fragmentName)
		err := crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) {
			callout, paragraph := crdt.NewYXmlElement("callout"), crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(tx, 1, callout)
			callout.SetAttribute(tx, pmdoc.BlockIDAttr, strings.Repeat("i", 36))
			callout.InsertElement(tx, 0, paragraph)
			paragraph.SetAttribute(tx, "note", strings.Repeat("n", maxHiddenInsertBytes-len(`note""`)+past))
		}), "page")
		if refused := textLimitRefusalIn(err) != nil; refused != (past > 0) || err != nil && !refused {
			t.Errorf("a callout beside %d bytes past the limit of hidden content: %v, want it refused %t", past, err, past > 0)
		}
	}
}

func TestTheIDsOfManyBlocksAreNotCountedAsHiddenContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		bytes int
		saved bool
	}{{"ids of 64 bytes", 64, true}, {"ids of 65 bytes", 65, false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := stateOfText(t, "Earlier.\n")
			live, _ := liveSizeJudge(t, state)
			writer := copyPageDocument(t, state, 1207)
			fragment := writer.GetXmlFragment(fragmentName)
			update := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				for index := range 16_000 {
					paragraph := crdt.NewYXmlElement("paragraph")
					fragment.InsertElement(tx, 1, paragraph)
					paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, fmt.Sprintf("%0*d", row.bytes, index))
				}
			})
			requireLargerThanTheTextLimit(t, "the edit", update)
			if err := crdt.ApplyUpdateV1(live, update, "page"); (err == nil) != row.saved {
				t.Fatalf("16,000 blocks with %s: %v, want them saved %t", row.name, err, row.saved)
			}
		})
	}
}

func TestAWaitingMarkIsReadBehindEveryKindOfStruct(t *testing.T) {
	t.Parallel()
	const client = 1205
	key := func(e *encoding.Encoder) { e.WriteVarString("key") }
	root := func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarString(marksMapName)
	}
	inBlock := func(e *encoding.Encoder) {
		e.WriteVarUint(0)
		e.WriteVarUint(client)
		e.WriteVarUint(0)
	}
	ids := func(count int) func(*encoding.Encoder) {
		return func(e *encoding.Encoder) {
			for range count {
				e.WriteVarUint(7)
				e.WriteVarUint(300)
			}
		}
	}
	value := func(value any) func(*encoding.Encoder) { return func(e *encoding.Encoder) { e.WriteAny(value) } }
	text := func(value string) func(*encoding.Encoder) {
		return func(e *encoding.Encoder) { e.WriteVarString(value) }
	}
	number := func(value uint64) func(*encoding.Encoder) { return func(e *encoding.Encoder) { e.WriteVarUint(value) } }
	kind := func(value uint8) func(*encoding.Encoder) { return func(e *encoding.Encoder) { e.WriteUint8(value) } }
	for _, row := range []struct {
		name   string
		info   uint8
		length uint64
		write  []func(*encoding.Encoder)
	}{
		{"collected content", structGC, 300, []func(*encoding.Encoder){number(300)}},
		{"a gap", structSkip, 300, []func(*encoding.Encoder){number(300)}},
		{"deleted content", structHasLeft | structDeleted, 300, []func(*encoding.Encoder){ids(1), number(300)}},
		{"bytes under a key of a root", structHasKey | structBinary, 1, []func(*encoding.Encoder){root, key, text("bytes")}},
		{"text with two code units for one letter", structHasLeft | structHasRight | structString, 3, []func(*encoding.Encoder){ids(2), text("a😀")}},
		{"text whose key its neighbor has", structHasRight | structHasKey | structString, 1, []func(*encoding.Encoder){ids(1), text("a")}},
		{"an object in the text", structHasLeft | structEmbed, 1, []func(*encoding.Encoder){ids(1), text(`{"a":1}`)}},
		{"an element", structType, 1, []func(*encoding.Encoder){inBlock, kind(typeElement), text("paragraph")}},
		{"a hook", structType, 1, []func(*encoding.Encoder){inBlock, kind(typeHook), text("hook")}},
		{"a text", structType, 1, []func(*encoding.Encoder){inBlock, kind(xmlTextType)}},
		{"two values", structHasKey | structAny, 2, []func(*encoding.Encoder){inBlock, key, number(2), value("one"), value(map[string]any{"two": 2.0})}},
		{"a document", structDoc, 1, []func(*encoding.Encoder){root, text("inner"), value(map[string]any{})}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			update := encoding.EncodeBytes(func(e *encoding.Encoder) {
				e.WriteVarUint(1)
				e.WriteVarUint(2)
				e.WriteVarUint(client)
				e.WriteVarUint(5)
				e.WriteUint8(row.info)
				for _, write := range row.write {
					write(e)
				}
				e.WriteUint8(structHasLeft | structFormat)
				ids(1)(e)
				e.WriteVarString("proofAuthored")
				e.WriteVarString("null")
				e.WriteVarUint(0)
			})
			if content, err := crdt.ContentIDsFromUpdateV1(update); err != nil {
				t.Fatalf("the document reads the update of %v otherwise: %v", content, err)
			}
			mark := []guardedRange{{client: client, clock: 5 + row.length, length: 1}}
			if got, want := newMarksIn(update, mark, &differentMarks{}), len("proofAuthored")+len("null"); got != want {
				t.Fatalf("the mark behind %s has %d bytes, want %d", row.name, got, want)
			}
			before := []guardedRange{{client: client, clock: 5, length: row.length}}
			if got := newMarksIn(update, before, &differentMarks{}); got != 0 {
				t.Fatalf("the clocks of %s have marks of %d bytes, want none", row.name, got)
			}
		})
	}
}

func TestJSONBytesAreWhatJSONWrites(t *testing.T) {
	t.Parallel()
	for letter := range rune(256) {
		text := "a" + string(letter)
		var written bytes.Buffer
		encoder := json.NewEncoder(&written)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(text); err != nil {
			t.Fatal(err)
		}
		if got, want := jsonBytes(text), written.Len()-len("\n"); got != want {
			t.Errorf("%q has %d bytes, want %d", text, got, want)
		}
	}
}

func TestAWaitingPartThatCannotBeReadCountsWhole(t *testing.T) {
	t.Parallel()
	update := craftedItemInMarks(1206, structJSON, func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarString(fmt.Sprintf("%q", strings.Repeat("j", 1000)))
	})
	if got := newMarksIn(update, []guardedRange{{client: 1206, clock: 0, length: 1}}, &differentMarks{}); got != len(update) {
		t.Fatalf("a part with a struct of a kind that no page writes has %d bytes of marks, want all its %d", got, len(update))
	}
}
