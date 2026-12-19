package pmdoc

import (
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
)

// alignCostWall bounds the alignment of the timed shapes: a map or subsequence walk that grows
// with the square of the blocks takes many seconds to minutes there, and a linear one well under
// a second even on a shared machine.
const alignCostWall = 2 * time.Second

// The upload's alignment pairs each live block of each cost shape, keeps the id of every block
// whose content no other block of either text has on the uploaded block of that content, and
// takes linear time, whatever the document holds: a long table uploaded unchanged, many equal
// paragraphs between two unique ends it swaps, many blocks of one text that only an attribute
// tells apart - code blocks of distinct languages, callouts of distinct names, and paragraphs
// each holding an object-valued attribute of its own, which the upload drops, or keeps with the
// first and the last swapped - many paragraphs of equal-length texts that share one hash under an
// unkeyed FNV-1a, and many paragraphs reversed, unique or each text written twice, where the
// distance a walk covers is the whole document, so the walk reaches the budget (alignBudget) and
// the alignment pairs without it. The test is not parallel, so the timed shapes run alone.
func TestEachCostShapeAlignsWithinTheBoundAndKeepsTheIDsOfItsUniqueBlocks(t *testing.T) {
	var table strings.Builder
	table.WriteString("| Name | Value |\n| --- | --- |\n")
	for row := range 2_000 {
		fmt.Fprintf(&table, "| row %d | value %d |\n", row, row)
	}
	repeated := func(count int, block func(int) string, inserted string) string {
		var markdown strings.Builder
		for index := range count {
			if index == count/2 && inserted != "" {
				markdown.WriteString(inserted + "\n\n")
			}
			markdown.WriteString(block(index) + "\n\n")
		}
		return markdown.String()
	}
	paragraphs := func(first, last string) string {
		return first + "\n\n" + repeated(6_000, func(int) string { return "Same paragraph." }, "") + last + "\n"
	}
	code := func(index int) string { return fmt.Sprintf("```lang%d\nsame()\n```", index) }
	callout := func(index int) string { return fmt.Sprintf(":::callout{#c%d}\nOne body.\n:::", index) }
	text := func(texts int) func(int) string {
		return func(index int) string { return fmt.Sprintf("P paragraph %d with words of its own.", index%texts) }
	}
	reversed := func(block func(int) string) func(int) string {
		return func(index int) string { return block(6_000 - 1 - index) }
	}
	same := func(int) string { return "Same paragraph." }
	colliding := fnvCollidingTexts(t, 256)
	collision := func(index int) string { return colliding[index] }
	most := mostShortParagraphs(t)
	short := func(index int) string { return fmt.Sprintf("Short-%05d.", index) }
	shortReversed := func(index int) string { return short(most - 1 - index) }
	tbd := func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return short(index)
	}
	halfReversed := firstHalfReversed(most, tbd, "TBD.")
	byIndex := func(at int) float64 { return float64(at) }
	endsSwapped := func(count int) func(int) int {
		return func(at int) int {
			switch at {
			case 0:
				return count - 1
			case count - 1:
				return 0
			}
			return at
		}
	}
	for _, shape := range []struct {
		name         string
		live, upload string
		// liveObjects gives each top-level paragraph of the live document the object-valued
		// attribute zz = {"n": liveObjects(index)} (alignCostTree), and uploadObjects each uploaded
		// paragraph a copy of the zz of the live paragraph it names (alignCostUpload); nil gives
		// none.
		liveObjects   func(int) float64
		uploadObjects func(int) int
		timed         bool
		// someUnpaired says the shape leaves live blocks without a pair: a reversal of texts
		// written twice falls back to the common ends of one sub-gap, which hold none.
		someUnpaired bool
	}{
		{name: "a table of 2,000 rows uploaded unchanged", live: table.String(), upload: table.String()},
		{name: "6,000 equal paragraphs whose two unique ends swap", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique.")},
		{name: "6,000 code blocks of one text in distinct languages, with one paragraph inserted",
			live: repeated(6_000, code, ""), upload: repeated(6_000, code, "Inserted paragraph."), timed: true},
		{name: "6,000 code blocks of one text in distinct languages, the first and the last swapped",
			live: repeated(6_000, code, ""), upload: repeated(6_000, func(index int) string {
				switch index {
				case 0:
					return code(6_000 - 1)
				case 6_000 - 1:
					return code(0)
				}
				return code(index)
			}, ""), timed: true},
		{name: "4,000 named callouts of one body, with one paragraph inserted",
			live: repeated(4_000, callout, ""), upload: repeated(4_000, callout, "Inserted paragraph.")},
		{name: "6,000 unique paragraphs reversed",
			live: repeated(6_000, text(6_000), ""), upload: repeated(6_000, reversed(text(6_000)), ""), timed: true},
		{name: "6,000 paragraphs of 3,000 texts, each written twice, reversed",
			live: repeated(6_000, text(3_000), ""), upload: repeated(6_000, reversed(text(3_000)), ""), timed: true, someUnpaired: true},
		{name: "as many short unique paragraphs as one upload may hold, reversed",
			live: repeated(most, short, ""), upload: repeated(most, shortReversed, ""), timed: true},
		{name: "as many short paragraphs as one upload may hold, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed",
			live: repeated(most, tbd, ""), upload: repeated(most, func(index int) string { return halfReversed[index] }, ""), timed: true, someUnpaired: true},
		{name: "4,000 paragraphs of one text, each holding an object-valued attribute of its own that the upload drops",
			live: repeated(4_000, same, ""), upload: repeated(4_000, same, ""), liveObjects: byIndex, timed: true},
		{name: "4,000 paragraphs of one text that differ only in an object-valued attribute, which the upload keeps with the first and the last swapped",
			live: repeated(4_000, same, ""), upload: repeated(4_000, same, ""), liveObjects: byIndex, uploadObjects: endsSwapped(4_000), timed: true},
		{name: "256 paragraphs of equal-length texts of one unkeyed FNV-1a hash, with one paragraph inserted",
			live: repeated(256, collision, ""), upload: repeated(256, collision, "Inserted paragraph."), timed: true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			live := alignCostTree(t, shape.live, shape.liveObjects)
			next := alignCostUpload(t, shape.upload, live, shape.uploadObjects)
			written := writtenBlockIDs(next)
			started := time.Now()
			alignment := alignUpload(live, next, written, alignBudget)
			took := time.Since(started)
			blocks := len(blockPaths(live))
			t.Logf("%d live blocks, %d paired: walks charged %d of %d, fell back %t, %v",
				blocks, len(alignment.pairs), alignment.charged, alignBudget, alignment.fellBack, took)
			if !shape.someUnpaired && len(alignment.pairs) != blocks {
				t.Errorf("the alignment pairs %d of the %d live blocks, want each", len(alignment.pairs), blocks)
			}
			requireUniqueBlocksKeepTheirIDs(t, live, next, alignment)
			if shape.timed && took > alignCostWall {
				t.Errorf("the alignment took %v, want at most %v", took, alignCostWall)
			}
		})
	}
}

// requireUniqueBlocksKeepTheirIDs holds each live block whose content no other block of either
// tree has (alignCostContent) to a pair with the uploaded block of that content that carries its
// id, as R5 keeps the id of a block an upload leaves unchanged where its content is unique,
// moved or not.
func requireUniqueBlocksKeepTheirIDs(t *testing.T, live, next *Node, alignment *blockAlignment) {
	t.Helper()
	counts := map[string][2]int{}
	uploaded := map[string]*Node{}
	contents := map[*Node]string{}
	for side, tree := range []*Node{live, next} {
		for block := range blockPaths(tree) {
			content := alignCostContent(t, block)
			contents[block] = content
			count := counts[content]
			count[side]++
			counts[content] = count
			if side == 1 {
				uploaded[content] = block
			}
		}
	}
	unique, lost := 0, 0
	for block := range blockPaths(live) {
		content := contents[block]
		if counts[content] != [2]int{1, 1} {
			continue
		}
		unique++
		if pair, paired := alignment.pairs[block]; !paired || pair.next != uploaded[content] || !pair.carries {
			if lost++; lost <= 3 {
				t.Errorf("the live %s %q of unique content does not carry its id to the uploaded block of that content (paired %t)",
					block.Type, TextContent(block), paired)
			}
		}
	}
	if lost > 0 {
		t.Errorf("%d of the %d live blocks of unique content lose their id", lost, unique)
	}
}

// alignCostContent is a block's content as the test reads it apart from the alignment's own key:
// its JSON with every id under it set to one value.
func alignCostContent(t *testing.T, block *Node) string {
	t.Helper()
	clone := cloneNode(block)
	Walk(clone, func(node *Node) bool {
		node.SetID("id")
		return true
	})
	encoded, err := clone.JSON()
	if err != nil {
		t.Fatalf("encode a %s: %v", block.Type, err)
	}
	return string(encoded)
}

// mostShortParagraphs is how many paragraphs of Short-NNNNN. one upload may hold: as many as both
// caps of a document, MaxDocumentBytes of markdown and MaxDocumentElements, accept, measured as an
// upload's parse counts them (MeasureDocument).
func mostShortParagraphs(t *testing.T) int {
	t.Helper()
	measure := func(count int) DocumentSize {
		var markdown strings.Builder
		for index := range count {
			fmt.Fprintf(&markdown, "Short-%05d.\n\n", index)
		}
		return MeasureDocument(markdown.String())
	}
	one, two := measure(1), measure(2)
	elements, bytes := two.Elements-one.Elements, two.Bytes-one.Bytes
	most := min((MaxDocumentElements-(one.Elements-elements))/elements, (MaxDocumentBytes-(one.Bytes-bytes))/bytes)
	if size := measure(most); size.TooLong() || size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, past what one upload may send", most, size)
	}
	return most
}

// firstHalfReversed is the texts of count blocks, text(index) each, with the first half's texts
// other than repeated in reverse order among the places they hold, the first written as repeated
// and the last one changed: the second half's repeated texts then stand at neither end of the
// list, nor in the same places among the repeated texts alone.
func firstHalfReversed(count int, text func(int) string, repeated string) []string {
	texts := make([]string, count)
	for index := range texts {
		texts[index] = text(index)
	}
	upload := slices.Clone(texts)
	var places []int
	for index, text := range texts[:count/2] {
		if text != repeated {
			places = append(places, index)
		}
	}
	for at, place := range places {
		upload[place] = texts[places[len(places)-1-at]]
	}
	upload[0], upload[count-1] = repeated, texts[count-1]+"Changed."
	return upload
}

// alignCostTree is markdown as a room holds it, read from the document's stored update and
// validated as the store reads it. With object each top-level paragraph holds the attribute
// zz = {"n": object(its index)}, which a browser's edit can write and no markdown does.
func alignCostTree(t *testing.T, markdown string, object func(int) float64) *Node {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if object == nil {
		return StripAnchorMarks(parsed)
	}
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, frag, parsed)
	doc.Transact(func(txn *crdt.Transaction) {
		for index, child := range frag.Children() {
			if paragraph, ok := child.(*crdt.YXmlElement); ok && paragraph.NodeName == "paragraph" {
				paragraph.SetAttributeValue(txn, "zz", map[string]any{"n": object(index)})
			}
		}
	})
	stored := crdt.New()
	if err := crdt.ApplyUpdateV1(stored, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	live, err := Read(stored.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateReadDocument(live); err != nil {
		t.Fatalf("the document whose paragraphs hold object-valued attributes is refused: %v", err)
	}
	held := 0
	for _, paragraph := range live.Children {
		if _, object := paragraph.Attrs.carried["zz"].(map[string]any); object {
			held++
		}
	}
	if held != len(live.Children) {
		t.Fatalf("%d of the %d paragraphs read back hold an object-valued zz", held, len(live.Children))
	}
	return StripAnchorMarks(live)
}

// alignCostUpload is markdown as an upload's parse takes it, before any id is carried or minted.
// With from each top-level paragraph also holds a copy of the zz of live's paragraph from(its
// index), set on the parsed tree since no markdown writes it, so the object's value, read back as
// the live document holds it, is all that tells the paragraphs apart.
func alignCostUpload(t *testing.T, markdown string, live *Node, from func(int) int) *Node {
	t.Helper()
	next, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	if from != nil {
		for index, paragraph := range next.Children {
			object, held := live.Children[from(index)].Attrs.carried["zz"].(map[string]any)
			if paragraph.Type != "paragraph" || !held {
				t.Fatalf("block %d of the upload is a %s, and live's block %d holds zz %t; want paragraphs holding it", index, paragraph.Type, from(index), held)
			}
			if paragraph.Attrs.carried == nil {
				paragraph.Attrs.carried = carriedAttrs{}
			}
			paragraph.Attrs.carried["zz"] = maps.Clone(object)
		}
	}
	return next
}

// fnvCollidingPairs are pairs of strings of 11 letters and digits whose two strings take an
// unkeyed FNV-1a (64-bit) hash from one state to one state: the first pair from the state a
// text node's hash reaches before its text under such a hash ("text", 0xff, 0), and each later
// pair from the state the pair before it leaves.
var fnvCollidingPairs = [...][2]string{
	{"iKGYddlOTga", "vEyWy1Dc9hb"},
	{"x7KIHn9NDhA", "XNWmLMUipk3"},
	{"xs4Y9PtMOhp", "OMCLGnTIde9"},
	{"rJPlTxepAca", "g4ueLBDYscr"},
	{"TkjkzTrTtea", "89MZIDiH2a5"},
	{"cLI4xnDHPbf", "SunxpQ1Sga9"},
	{"ORVYxNlrjep", "2P8yEPUKMa7"},
	{"HRS9EXLmica", "cJwRKM5bdgK"},
}

// fnvCollidingTexts is count distinct texts of one length that a text node hashes alike under an
// unkeyed FNV-1a: each takes one string of each pair of fnvCollidingPairs, in order, which is a
// multicollision (https://www.iacr.org/archive/crypto2004/31520306/multicollisions.pdf).
func fnvCollidingTexts(t *testing.T, count int) []string {
	t.Helper()
	if count > 1<<len(fnvCollidingPairs) {
		t.Fatalf("%d pairs make at most %d texts, not %d", len(fnvCollidingPairs), 1<<len(fnvCollidingPairs), count)
	}
	texts := make([]string, count)
	var want uint64
	for index := range texts {
		var text strings.Builder
		for at, pair := range fnvCollidingPairs {
			text.WriteString(pair[index>>at&1])
		}
		texts[index] = text.String()
		hash := fnv.New64a()
		hash.Write([]byte("text\xff\x00" + texts[index]))
		if index == 0 {
			want = hash.Sum64()
		} else if got := hash.Sum64(); got != want {
			t.Fatalf("text %d %q hashes to %x, text 0 %q to %x", index, texts[index], got, texts[0], want)
		}
	}
	return texts
}
