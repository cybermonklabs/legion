package pmdoc

import (
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
)

// alignCostReads is the bound c of the reads of nodes the alignment makes to class them, at most
// c·(N+d) for N nodes in both trees and d edited blocks: each node's class is read once, by its
// content key, and nothing else reads a node, so 2 leaves room and fails on a read per pair of
// blocks.
const alignCostReads = 2

// alignCostWall bounds the alignment of the timed shapes, which the count of reads does not
// cover: a map or subsequence walk that grows with the square of the blocks takes many seconds
// to minutes there, and a linear one well under a second even on a shared machine.
const alignCostWall = 2 * time.Second

// The upload's alignment reads each node a bounded number of times, whatever the document holds:
// a long table uploaded unchanged, many equal paragraphs between two unique ends it swaps, many
// blocks of one text that only an attribute tells apart - code blocks of distinct languages,
// callouts of distinct names, and paragraphs each holding an object-valued attribute of its own,
// which no markdown writes and so the upload drops - many paragraphs of equal-length texts that
// share one hash under an unkeyed FNV-1a, and many paragraphs reversed, unique or each text
// written twice, where the distance a walk covers is the whole document, so the walk reaches the
// budget (alignBudget) and the alignment pairs without it. The test is not parallel, so the timed
// shapes run alone.
func TestTheUploadAlignmentReadsEachNodeABoundedNumberOfTimes(t *testing.T) {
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
	for _, shape := range []struct {
		name         string
		live, upload string
		// objects gives each top-level paragraph of the live document an object-valued attribute
		// of its own (alignCostLive).
		objects bool
		edited  int
		timed   bool
		// someUnpaired says the shape leaves live blocks without a pair: a reversal of texts
		// written twice falls back to the common ends of one sub-gap, which hold none.
		someUnpaired bool
	}{
		{name: "a table of 2,000 rows uploaded unchanged", live: table.String(), upload: table.String()},
		{name: "6,000 equal paragraphs whose two unique ends swap", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique."), edited: 2},
		{name: "6,000 code blocks of one text in distinct languages, with one paragraph inserted",
			live: repeated(6_000, code, ""), upload: repeated(6_000, code, "Inserted paragraph."), edited: 1, timed: true},
		{name: "6,000 code blocks of one text in distinct languages, the first and the last swapped",
			live: repeated(6_000, code, ""), upload: repeated(6_000, func(index int) string {
				switch index {
				case 0:
					return code(6_000 - 1)
				case 6_000 - 1:
					return code(0)
				}
				return code(index)
			}, ""), edited: 2, timed: true},
		{name: "4,000 named callouts of one body, with one paragraph inserted",
			live: repeated(4_000, callout, ""), upload: repeated(4_000, callout, "Inserted paragraph."), edited: 1},
		{name: "6,000 unique paragraphs reversed",
			live: repeated(6_000, text(6_000), ""), upload: repeated(6_000, reversed(text(6_000)), ""), timed: true},
		{name: "6,000 paragraphs of 3,000 texts, each written twice, reversed",
			live: repeated(6_000, text(3_000), ""), upload: repeated(6_000, reversed(text(3_000)), ""), timed: true, someUnpaired: true},
		{name: "as many short unique paragraphs as one upload may hold, reversed",
			live: repeated(most, short, ""), upload: repeated(most, shortReversed, ""), timed: true},
		{name: "as many short paragraphs as one upload may hold, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed",
			live: repeated(most, tbd, ""), upload: repeated(most, func(index int) string { return halfReversed[index] }, ""), edited: 2, timed: true, someUnpaired: true},
		{name: "4,000 paragraphs of one text, each holding an object-valued attribute of its own that the upload drops",
			live: repeated(4_000, same, ""), upload: repeated(4_000, same, ""), objects: true, edited: 4_000},
		{name: "256 paragraphs of equal-length texts of one unkeyed FNV-1a hash, with one paragraph inserted",
			live: repeated(256, collision, ""), upload: repeated(256, collision, "Inserted paragraph."), edited: 1},
	} {
		t.Run(shape.name, func(t *testing.T) {
			live := alignCostLive(t, shape.live, shape.objects)
			next, err := parseUnstamped(shape.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			written := writtenBlockIDs(next)
			started := time.Now()
			alignment := alignUpload(live, next, written, alignBudget)
			took := time.Since(started)
			nodes := 0
			for _, tree := range []*Node{live, next} {
				alignRefWalk(tree, func(*Node) { nodes++ })
			}
			bound := alignCostReads * (nodes + shape.edited)
			t.Logf("%d nodes, %d edited blocks: %d reads of a node (at most %d), walks charged %d of %d, fell back %t, %v",
				nodes, shape.edited, alignment.reads, bound, alignment.charged, alignBudget, alignment.fellBack, took)
			if alignment.reads > bound {
				t.Errorf("the alignment read nodes %d times over %d nodes and %d edited blocks, want at most %d", alignment.reads, nodes, shape.edited, bound)
			}
			// Every live block keeps a pair, so the bound is not met by pairing less.
			if blocks := len(blockPaths(live)); !shape.someUnpaired && len(alignment.pairs) != blocks {
				t.Errorf("the alignment pairs %d of the %d live blocks, want each", len(alignment.pairs), blocks)
			}
			if shape.timed && took > alignCostWall {
				t.Errorf("the alignment took %v, want at most %v", took, alignCostWall)
			}
		})
	}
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

// alignCostLive is markdown as a room holds it, read from the document's stored update and
// validated as the store reads it. With objects each top-level paragraph holds the attribute
// zz = {"n": its index}, which a browser's edit can write and no markdown does.
func alignCostLive(t *testing.T, markdown string, objects bool) *Node {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !objects {
		return StripAnchorMarks(parsed)
	}
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, frag, parsed)
	doc.Transact(func(txn *crdt.Transaction) {
		for index, child := range frag.Children() {
			if paragraph, ok := child.(*crdt.YXmlElement); ok && paragraph.NodeName == "paragraph" {
				paragraph.SetAttributeValue(txn, "zz", map[string]any{"n": float64(index)})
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
