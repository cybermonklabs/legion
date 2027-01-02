//go:build testhooks

package editcompare

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type textCopy interface {
	Read(markdown string) string
	Same(blocks []json.RawMessage) bool
}

type goCopy struct{}

func (goCopy) Read(markdown string) string {
	minted := 0
	tree, err := pmdoc.ParseRenderingWithBlockIDs(markdown, func() string {
		minted++
		return strconv.Itoa(minted)
	})
	if err != nil {
		return ""
	}
	encoded, err := pmdoc.NodeJSONForTest(tree)
	if err != nil {
		return ""
	}
	return canonical(encoded)
}

func (goCopy) Same(blocks []json.RawMessage) bool {
	tree, err := documentOf(blocks)
	if err != nil {
		return false
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		return false
	}
	verdict, err := pmdoc.RefuseMisreadStored(nil, "", tree, markdown, nil)
	return err == nil && verdict.Refusal == nil
}

type side struct {
	answer docs.EditAnswerForTest
	text   textCopy
}

type kind string

const (
	sameAnswer      kind = ""
	readerDiffers   kind = "reader"
	textDiffers     kind = "text"
	refusalDiffers  kind = "refusal"
	blocksDiffer    kind = "blocks"
	marksDiffer     kind = "marks"
	factsDiffer     kind = "facts"
	spellingDiffers kind = "spelling"
)

type difference struct {
	kind   kind
	form   string
	detail string
}

func judge(asked edit, first, second side) difference {
	given := givenIDs(asked)
	one, other := settled(first.answer, given), settled(second.answer, given)
	miscount := cmp.Or(first.answer.Miscount, second.answer.Miscount)
	if miscount == "" && reflect.DeepEqual(one, other) && (one.markdown == "" || first.text == second.text) {
		return difference{}
	}
	for _, op := range asked.changes() {
		for _, text := range []string{op.Markdown, op.With} {
			if text == "" || first.text == second.text {
				continue
			}
			if was, now := first.text.Read(text), second.text.Read(text); was != now {
				return difference{kind: readerDiffers, detail: differing(was, now)}
			}
		}
	}
	if miscount != "" {
		return difference{kind: factsDiffer, detail: miscount}
	}
	lost := lostWords(one, other, first.text, second.text)
	if (lost != "" || one.misread() != other.misread()) && writerIsTheCause(asked, one, other, first, second) {
		return difference{kind: textDiffers, detail: cmp.Or(lost, differing(one.refusal, other.refusal))}
	}
	for _, compared := range []struct {
		kind       kind
		one, other string
	}{
		{refusalDiffers, one.refusal, other.refusal},
		{blocksDiffer, one.unmarked, other.unmarked},
		{marksDiffer, one.blocks, other.blocks},
		{factsDiffer, one.facts, other.facts},
	} {
		if compared.one != compared.other {
			return difference{kind: compared.kind, detail: differing(compared.one, compared.other)}
		}
	}
	if misplaced := misplacedBlock(one, other); misplaced != "" {
		return difference{kind: factsDiffer, detail: misplaced}
	}
	if one.markdown == other.markdown {
		return difference{}
	}
	return difference{kind: spellingDiffers, form: spellingForm(one.markdown, other.markdown), detail: differing(one.markdown, other.markdown)}
}

func writerIsTheCause(asked edit, one, other settledAnswer, first, second side) bool {
	if one.refusal == "" && other.refusal == "" && one.blocks == other.blocks {
		return true
	}
	cannotWrite := func(text textCopy, blocks []json.RawMessage) bool {
		changed := changedBlocks(asked.Document, blocks)
		return len(changed) > 0 && !text.Same(changed)
	}
	return cannotWrite(first.text, second.answer.Blocks) || cannotWrite(second.text, first.answer.Blocks)
}

func lostWords(one, other settledAnswer, first, second textCopy) string {
	if one.refusal != "" || other.refusal != "" {
		return ""
	}
	if !compare.SameWords(one.markdown, other.markdown) {
		return "other words: " + differing(one.markdown, other.markdown)
	}
	read := first.Read(one.markdown)
	for _, reading := range []struct {
		text     textCopy
		markdown string
	}{{first, other.markdown}, {second, one.markdown}, {second, other.markdown}} {
		if reading.text == first && reading.markdown == one.markdown {
			continue
		}
		if again := reading.text.Read(reading.markdown); again != read {
			return "other readings: " + differing(read, again)
		}
	}
	return ""
}

func misplacedBlock(one, other settledAnswer) string {
	if len(one.places) != len(other.places) {
		return fmt.Sprintf("the places of %d blocks, and of %d", len(one.places), len(other.places))
	}
	for index, place := range one.places {
		if against := other.places[index]; place.ID != against.ID || !compare.SameWords(place.text, against.text) {
			return fmt.Sprintf("at the place of %s stands %q, and at that of %s %q", place.ID, place.text, against.ID, against.text)
		}
	}
	return ""
}

func changedBlocks(document json.RawMessage, blocks []json.RawMessage) []json.RawMessage {
	var held struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(document, &held); err != nil {
		return blocks
	}
	stood := map[string]struct{}{}
	for _, block := range held.Content {
		stood[canonical(block)] = struct{}{}
	}
	return slices.DeleteFunc(slices.Clone(blocks), func(block json.RawMessage) bool {
		_, stands := stood[canonical(block)]
		return stands
	})
}

type settledAnswer struct {
	blocks, unmarked, markdown, facts, refusal string
	places                                     []blockText
}

type blockText struct{ ID, text string }

var blockID = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func givenIDs(asked edit) map[string]struct{} {
	given := map[string]struct{}{}
	for _, id := range blockID.FindAllString(string(asked.Document), -1) {
		given[id] = struct{}{}
	}
	ops, _ := json.Marshal(asked.changes())
	for _, id := range blockID.FindAllString(string(ops), -1) {
		given[id] = struct{}{}
	}
	return given
}

func settled(answer docs.EditAnswerForTest, given map[string]struct{}) settledAnswer {
	named := map[string]string{}
	rename := func(text string) string {
		return blockID.ReplaceAllStringFunc(text, func(id string) string {
			if _, stood := given[id]; stood {
				return id
			}
			if named[id] == "" {
				named[id] = fmt.Sprintf("new%d", len(named)+1)
			}
			return named[id]
		})
	}
	blocks := "[" + strings.Join(mapped(answer.Blocks, func(block json.RawMessage) string { return canonical(block) }), ",\n") + "]"
	unmarked := "[" + strings.Join(mapped(answer.Blocks, unmarkedBlock), ",\n") + "]"
	made := settledAnswer{blocks: rename(blocks), unmarked: rename(unmarked), markdown: rename(answer.Markdown), facts: rename(canonical([]byte(answer.Facts)))}
	made.refusal = idList.ReplaceAllStringFunc(rename(withoutSizes(canonical([]byte(answer.Refusal)))), func(list string) string {
		return strings.Join(slices.Sorted(strings.SplitSeq(list, ", ")), ", ")
	})
	for _, offset := range answer.Offsets {
		if offset.From == offset.To {
			continue
		}
		made.places = append(made.places, blockText{ID: rename(offset.ID), text: rename(answer.Markdown[offset.From:offset.To])})
	}
	return made
}

var idList = regexp.MustCompile(`(?:[\w-]+, )*\bnew[0-9]+\b(?:, [\w-]+)*`)

func (a settledAnswer) misread() bool {
	return strings.Contains(a.refusal, pmdoc.ErrMisreadRendering.Error()) || strings.Contains(a.refusal, pmdoc.ErrRenderingRefused.Error())
}

var wholeNumber = regexp.MustCompile(`[0-9]+`)

func withoutSizes(refusal string) string {
	if !strings.Contains(refusal, docs.ErrDocumentTooLarge.Error()) {
		return refusal
	}
	limits := []string{strconv.Itoa(pmdoc.MaxDocumentBytes), strconv.Itoa(pmdoc.MaxDocumentElements)}
	return wholeNumber.ReplaceAllStringFunc(refusal, func(number string) string {
		if slices.Contains(limits, number) {
			return number
		}
		return "N"
	})
}

func canonical(encoded []byte) string { return rewritten(encoded, func(map[string]any) {}) }

func unmarkedBlock(block json.RawMessage) string {
	return rewritten(block, func(node map[string]any) {
		if marks, marked := node["marks"].([]any); marked {
			marks = slices.DeleteFunc(marks, func(mark any) bool {
				held, _ := mark.(map[string]any)
				name, _ := held["type"].(string)
				switch docs.MarkKind(name) {
				case docs.MarkComment, docs.MarkSuggestion:
					return true
				}
				return false
			})
			if node["marks"] = marks; len(marks) == 0 {
				delete(node, "marks")
			}
		}
		if content, holds := node["content"].([]any); holds {
			node["content"] = joinedText(content)
		}
	})
}

func joinedText(content []any) []any {
	var joined []any
	for _, item := range content {
		if len(joined) > 0 {
			last, _ := joined[len(joined)-1].(map[string]any)
			next, _ := item.(map[string]any)
			before, isText := last["text"].(string)
			after, follows := next["text"].(string)
			if isText && follows && reflect.DeepEqual(last["marks"], next["marks"]) {
				last["text"] = before + after
				continue
			}
		}
		joined = append(joined, item)
	}
	return joined
}

func rewritten(encoded []byte, change func(node map[string]any)) string {
	if len(encoded) == 0 {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "no JSON: " + string(encoded)
	}
	var settle func(value any)
	settle = func(value any) {
		switch held := value.(type) {
		case []any:
			for _, item := range held {
				settle(item)
			}
		case map[string]any:
			for _, item := range held {
				settle(item)
			}
			maps.DeleteFunc(held, func(name string, item any) bool {
				fields, isObject := item.(map[string]any)
				return item == nil || name == "attrs" && isObject && len(fields) == 0
			})
			change(held)
		}
	}
	settle(value)
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "no JSON: " + err.Error()
	}
	return strings.TrimSuffix(out.String(), "\n")
}

func mapped[From, To any](items []From, to func(From) To) []To {
	out := make([]To, len(items))
	for index, item := range items {
		out[index] = to(item)
	}
	return out
}

func firstDifference(a, b string) int {
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	return at
}

func differing(a, b string) string {
	const around = 80
	at := firstDifference(a, b)
	cut := func(text string) string { return text[max(0, at-around):min(len(text), at+around)] }
	return fmt.Sprintf("%q against %q", cut(a), cut(b))
}

func spellingForm(a, b string) string {
	at := firstDifference(a, b)
	if back := strings.LastIndexByte(a[max(0, at-10):at], '&'); back >= 0 && !strings.Contains(a[max(0, at-10)+back:at], ";") {
		at = max(0, at-10) + back
	}
	forms := []string{signAt(a, at), signAt(b, at)}
	slices.Sort(forms)
	return strings.Join(forms, " against ")
}

var characterReference = regexp.MustCompile(`^&#?[0-9A-Za-z]+;`)

func signAt(text string, at int) string {
	if at >= len(text) {
		return "the end"
	}
	switch character := text[at]; {
	case character == '\\':
		return "a backslash"
	case characterReference.MatchString(text[at:]):
		return "a character reference"
	case character == ' ' || character == '\t' || character == '\n':
		return "a blank"
	case character >= 0x80 || character >= '0' && character <= '9' || character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z':
		return "a word"
	default:
		return strconv.QuoteRune(rune(character))
	}
}

type otherCopy struct {
	goCopy
	reads      map[string]string
	writesNone *bool
}

func (c *otherCopy) Read(markdown string) string {
	if read, given := c.reads[markdown]; given {
		return read
	}
	return c.goCopy.Read(markdown)
}

func (c *otherCopy) Same(blocks []json.RawMessage) bool {
	return c.writesNone == nil && c.goCopy.Same(blocks)
}

func answerOf(t *testing.T, markdown string, change ...func(*docs.EditAnswerForTest)) docs.EditAnswerForTest {
	t.Helper()
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("b%d", minted)
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := docs.EditAnswerForTest{Markdown: markdown, Facts: `{"changed":true}`}
	for _, block := range tree.Children {
		encoded, err := pmdoc.NodeJSONForTest(block)
		if err != nil {
			t.Fatal(err)
		}
		answer.Blocks = append(answer.Blocks, encoded)
	}
	for _, edit := range change {
		edit(&answer)
	}
	return answer
}

func inBlocks(from, to string) func(*docs.EditAnswerForTest) {
	return func(answer *docs.EditAnswerForTest) {
		for index, block := range answer.Blocks {
			answer.Blocks[index] = json.RawMessage(strings.ReplaceAll(string(block), from, to))
		}
	}
}

func refusedAs(typ, message, fields string) docs.EditAnswerForTest {
	return docs.EditAnswerForTest{Refusal: fmt.Sprintf(`[{"type":%q,"message":%q,"fields":%s}]`, typ, message, fields)}
}

func TestTheJudgeTellsEachKind(t *testing.T) {
	t.Parallel()
	facts := func(facts string) func(*docs.EditAnswerForTest) {
		return func(answer *docs.EditAnswerForTest) { answer.Facts = facts }
	}
	written := func(markdown string) func(*docs.EditAnswerForTest) {
		return func(answer *docs.EditAnswerForTest) { answer.Markdown = markdown }
	}
	places := func(offsets ...pmdoc.BlockOffset) func(*docs.EditAnswerForTest) {
		return func(answer *docs.EditAnswerForTest) { answer.Offsets = offsets }
	}
	const (
		answeredAsk = ":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"answered\"}\nWhich?\n:::\n"
		table       = "| a | b |\n| --- | --- |\n| one | two |\n"
		newID       = "1b4e28ba-2fa1-41d2-883f-0016d3cca427"
		otherID     = "6fa459ea-ee8a-4ca4-894e-db77e160355e"
		comment     = `"marks":[{"attrs":{"by":"user:alice","id":"m1"},"type":"proofComment"}]`
	)
	paragraph := func(content string) func(*docs.EditAnswerForTest) {
		return func(answer *docs.EditAnswerForTest) {
			answer.Blocks = []json.RawMessage{json.RawMessage(`{"type":"paragraph","attrs":{"id":"b1"},"content":[` + content + `]}`)}
		}
	}
	misread := refusedAs("*docs.ErrInvalidOp", pmdoc.ErrMisreadRendering.Error(), `{"Field":"with"}`)
	document := json.RawMessage(`{"type":"doc","content":[]}`)
	writesNone := true
	for _, test := range []struct {
		name       string
		ops        []model.EditOp
		one, other docs.EditAnswerForTest
		second     textCopy
		want       kind
		form       string
	}{
		{name: "nothing", one: answerOf(t, "One.\n"), other: answerOf(t, "One.\n")},
		{name: "a changed letter", one: answerOf(t, "One.\n"), other: answerOf(t, "Ona.\n"), want: blocksDiffer},
		{name: "a lost block id", one: answerOf(t, "One.\n"), other: answerOf(t, "One.\n", inBlocks(`"b1"`, `null`)), want: blocksDiffer},
		{name: "a new block id", one: answerOf(t, "One.\n", inBlocks("b1", newID)), other: answerOf(t, "One.\n", inBlocks("b1", otherID))},
		{
			name:  "two new block ids in each other's place",
			one:   answerOf(t, "One.\n", inBlocks("b1", newID), facts(`{"wrote":[["`+newID+`"]]}`)),
			other: answerOf(t, "One.\n", inBlocks("b1", newID), facts(`{"wrote":[["`+otherID+`"]]}`)),
			want:  factsDiffer,
		},
		{name: "an attribute without a value", one: answerOf(t, "One.\n"), other: answerOf(t, "One.\n", inBlocks(`"b1"`, `"b1","align":null`))},
		{name: "an unknown attribute", one: answerOf(t, "One.\n"), other: answerOf(t, "One.\n", inBlocks(`"b1"`, `"b1","tint":"red"`)), want: blocksDiffer},
		{name: "an answered question without its state", one: answerOf(t, answeredAsk), other: answerOf(t, answeredAsk, inBlocks(`"state":"answered"`, `"state":null`)), want: blocksDiffer},
		{
			name:  "a comment one letter further",
			one:   answerOf(t, "abc\n", paragraph(`{"type":"text","text":"a",`+comment+`},{"type":"text","text":"bc"}`)),
			other: answerOf(t, "abc\n", paragraph(`{"type":"text","text":"ab",`+comment+`},{"type":"text","text":"c"}`)),
			want:  marksDiffer,
		},
		{
			name:  "bold one letter further",
			one:   answerOf(t, "abc\n", paragraph(`{"type":"text","text":"a","marks":[{"type":"strong"}]},{"type":"text","text":"bc"}`)),
			other: answerOf(t, "abc\n", paragraph(`{"type":"text","text":"ab","marks":[{"type":"strong"}]},{"type":"text","text":"c"}`)),
			want:  blocksDiffer,
		},
		{name: "another refusal", one: refusedAs("*docs.ErrInvalidOp", "one", `{}`), other: refusedAs("*docs.ErrInvalidOp", "two", `{}`), want: refusalDiffers},
		{name: "a refusal on one side", one: refusedAs("*docs.ErrInvalidOp", "one", `{}`), other: answerOf(t, "One.\n"), want: refusalDiffers},
		{
			name:  "a refusal with other places",
			one:   refusedAs("*docs.ErrAnchorAmbiguous", "two places", `{"Candidates":[{"From":1},{"From":9}]}`),
			other: refusedAs("*docs.ErrAnchorAmbiguous", "two places", `{"Candidates":[{"From":1},{"From":7}]}`),
			want:  refusalDiffers,
		},
		{
			name:  "a refusal that lists its blocks by new ids",
			one:   refusedAs("*docs.ErrInvalidPrecondition", "blocks must include tokens for resolved blocks: 1c9d2f60-0000-4000-8000-000000000001, b57", `{}`),
			other: refusedAs("*docs.ErrInvalidPrecondition", "blocks must include tokens for resolved blocks: b57, e41b7a90-0000-4000-8000-000000000002", `{}`),
		},
		{
			name:  "a refusal that lists another block beside a new id",
			one:   refusedAs("*docs.ErrInvalidPrecondition", "blocks must include tokens for resolved blocks: 1c9d2f60-0000-4000-8000-000000000001, b57", `{}`),
			other: refusedAs("*docs.ErrInvalidPrecondition", "blocks must include tokens for resolved blocks: b58, e41b7a90-0000-4000-8000-000000000002", `{}`),
			want:  refusalDiffers,
		},
		{
			name:  "a refusal for size with other counts",
			one:   refusedAs("*docs.renderingRefusal", docs.ErrDocumentTooLarge.Error()+": 65540 elements, past the 65536 one document may hold", `null`),
			other: refusedAs("*docs.renderingRefusal", docs.ErrDocumentTooLarge.Error()+": 65541 elements, past the 65536 one document may hold", `null`),
		},
		{
			name:  "a refusal for size with another limit",
			one:   refusedAs("*docs.renderingRefusal", docs.ErrDocumentTooLarge.Error()+": 65540 elements, past the 65536 one document may hold", `null`),
			other: refusedAs("*docs.renderingRefusal", docs.ErrDocumentTooLarge.Error()+": 65540 elements, past the 65530 one document may hold", `null`),
			want:  refusalDiffers,
		},
		{name: "another unguarded block", one: answerOf(t, "One.\n", facts(`{"unguarded":[{"id":"b1"}]}`)), other: answerOf(t, "One.\n", facts(`{"unguarded":[{"id":"b2"}]}`)), want: factsDiffer},
		{
			name:  "a block at another place",
			one:   answerOf(t, "One.\n\nTwo.\n", places(pmdoc.BlockOffset{ID: "b1", From: 0, To: 5})),
			other: answerOf(t, "One.\n\nTwo.\n", places(pmdoc.BlockOffset{ID: "b1", From: 6, To: 11})),
			want:  factsDiffer,
		},
		{
			name: "new text that the two copies read in two ways", ops: []model.EditOp{{Op: "insert", Markdown: "==new==", After: "end"}},
			one: answerOf(t, "==new==\n"), other: answerOf(t, "new\n"), second: &otherCopy{reads: map[string]string{"==new==": "a mark"}}, want: readerDiffers,
		},
		{
			name: "a text that one side counts wrongly",
			one:  answerOf(t, "One.\n"), other: answerOf(t, "One.\n", func(answer *docs.EditAnswerForTest) { answer.Miscount = "5 elements, and 4" }),
			second: &otherCopy{}, want: factsDiffer,
		},
		{name: "a refusal of a text that one side cannot write", one: answerOf(t, "One.\n"), other: misread, second: &otherCopy{writesNone: &writesNone}, want: textDiffers},
		{name: "a refusal of a text that both sides can write", one: answerOf(t, "One.\n"), other: misread, second: &otherCopy{}, want: refusalDiffers},
		{name: "the wrong row deleted", one: answerOf(t, table+"| three | four |\n"), other: answerOf(t, table+"| five | six |\n"), want: blocksDiffer},
		{name: "a reference against a backslash", one: answerOf(t, "a\\_b\n"), other: answerOf(t, "a&#95;b\n"), want: spellingDiffers, form: "a backslash against a character reference"},
		{name: "a backslash against none", one: answerOf(t, "a \\& b\n"), other: answerOf(t, "a & b\n"), want: spellingDiffers, form: "'&' against a backslash"},
		{
			name: "a text that reads otherwise", one: answerOf(t, "**Which here?**&#67;areful.\n"),
			other: answerOf(t, "**Which here?**&#67;areful.\n", written("**Which here?**Careful.\n")), want: textDiffers,
		},
		{name: "a link definition in one text alone", one: answerOf(t, "One.\n", written("One.\n\n[unused]: https://example.com\n")), other: answerOf(t, "One.\n"), want: textDiffers},
		{
			name:   "one text that the two copies read in two ways",
			one:    answerOf(t, "One.\n"),
			other:  answerOf(t, "One.\n"),
			second: &otherCopy{reads: map[string]string{"One.\n": "a heading"}},
			want:   textDiffers,
		},
		{
			name:  "answers that quote one text in two spellings",
			one:   answerOf(t, "a\\_b\n", places(pmdoc.BlockOffset{ID: "b1", From: 0, To: 5}), facts(`{"shows":["b1"]}`)),
			other: answerOf(t, "a&#95;b\n", places(pmdoc.BlockOffset{ID: "b1", From: 0, To: 8}), facts(`{"shows":["b1"]}`)),
			want:  spellingDiffers, form: "a backslash against a character reference",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			second := test.second
			if second == nil {
				second = goCopy{}
			}
			asked := edit{Document: document, Ops: test.ops}
			for _, sides := range [][2]side{
				{{test.one, goCopy{}}, {test.other, second}},
				{{test.other, second}, {test.one, goCopy{}}},
			} {
				if got := judge(asked, sides[0], sides[1]); got.kind != test.want || got.form != test.form {
					t.Errorf("the judge says %q (%s), want %q (%s): %s", got.kind, got.form, test.want, test.form, got.detail)
				}
			}
		})
	}
}
