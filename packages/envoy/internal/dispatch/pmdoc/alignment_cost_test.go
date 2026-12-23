package pmdoc

import (
	"fmt"
	"hash/fnv"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

// alignCostWall bounds the alignment of the timed shapes: a map or a search that grows with the
// square of the blocks takes many seconds to minutes there, and a linear one well under a second
// even on a shared machine.
const alignCostWall = 2 * time.Second

// The upload's alignment pairs each live block of each cost shape, keeps the id of every block
// whose content no other block of either text has on the uploaded block of that content, and
// takes linear time, whatever the document holds: a long table uploaded unchanged, many equal
// paragraphs between two unique ends it swaps, many blocks of one text that only an attribute
// tells apart - code blocks of distinct languages, callouts of distinct names, and paragraphs
// each holding an object-valued attribute of its own, which the upload drops, so each stands in
// and takes a fresh id - many paragraphs of equal-length texts that share one hash under an
// unkeyed FNV-1a, and many paragraphs reversed, unique or each text written twice. Many paragraphs
// of two texts with a copy of one inserted keep every id without falling back, and so does each
// TBD. of the second half of the half-reversed TBD. upload, which a cut at their common end decides
// (cut). The test is not parallel, so the timed shapes run alone.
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
	keptTable, editedTable := "| A | B |\n| --- | --- |\n| 0 | 0 |\n\n", "| A | B |\n| --- | --- |\n| 0 | 1 |\n\n"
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
	for _, shape := range []struct {
		name         string
		live, upload string
		// liveObjects gives each top-level paragraph of the live document the object-valued
		// attribute zz = {"n": liveObjects(index)} (alignCostTree); nil gives none.
		liveObjects func(int) float64
		timed       bool
		// someUnpaired says the shape leaves live blocks without a pair: a reversal of texts
		// written twice passes the readings' budget, so its blocks pair with nothing, and an edit
		// of a count into a count the upload holds no free copy of leaves its block none.
		someUnpaired bool
		// fresh says each live block stands in and takes a fresh id, as one whose value no markdown
		// writes the upload drops does.
		fresh bool
		// keeps says which top-level live blocks must carry their id, by index and text; nil
		// asks it of none beyond the unique ones.
		keeps func(index int, text string) bool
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
		{name: "6,000 paragraphs of two texts, with a copy of one inserted in the middle",
			live: repeated(6_000, text(2), ""), upload: repeated(6_000, text(2), text(2)(0)), timed: true,
			keeps: func(int, string) bool { return true }},
		{name: "as many short unique paragraphs as one upload may hold, reversed",
			live: repeated(most, short, ""), upload: repeated(most, shortReversed, ""), timed: true},
		{name: "as many short paragraphs as one upload may hold, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed",
			live: repeated(most, tbd, ""), upload: repeated(most, func(index int) string { return halfReversed[index] }, ""), timed: true, someUnpaired: true,
			keeps: func(index int, text string) bool { return index >= most/2 && text == "TBD." }},
		{name: "count tables whose rows repeat, edited past their counts' surplus, a row both a copy and an edit", live: "Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 2 | 2 |\n| 2 | 0 | 1 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n| 1 | 0 |\n\nUnique words 5 stand here.\n", upload: "Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 2 | 1 |\n| 0 | 0 | 2 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 1 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n| 1 | 0 |\n\n2\n\nUnique words 5 stand here.\n",
			keeps: func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "count tables and count lists edited past their counts' surplus, with copies of two counts pasted at the top", live: "Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n| 0 | 0 | 2 |\n| 0 | 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n\n- 2\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 0 |\n| 2 | 0 | 0 |\n| 2 | 2 | 2 |\n\nUnique words 9 stand here.\n", upload: "0\n\nUnique words 7 stand here.\n\n0\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n| 0 | 0 | 2 |\n| 0 | 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 2 |\n\n- 2\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 2 |\n| 2 | 0 | 0 |\n| 2 | 1 | 2 |\n\nUnique words 9 stand here.\n",
			someUnpaired: true,
			keeps:        func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "eight copies of a table before 1,000 unique paragraphs reversed, one copy kept and seven edited alike, the unique ends swapped",
			live:   "Alpha unique.\n\n" + strings.Repeat(keptTable, 8) + repeated(1_000, text(1_000), "") + "Omega unique.\n",
			upload: "Omega unique.\n\n" + keptTable + strings.Repeat(editedTable, 7) + repeated(1_000, reversed(text(1_000)), "") + "Alpha unique.\n", timed: true},
		{name: "nine copies of a table, one kept and eight edited alike, which spend the readings' whole budget",
			live:   "Alpha unique.\n\n" + strings.Repeat(keptTable, 9) + "Omega unique.\n",
			upload: "Omega unique.\n\n" + keptTable + strings.Repeat(editedTable, 8) + "Alpha unique.\n", timed: true, someUnpaired: true},
		{name: "nine copies of a table before 12,000 unique paragraphs reversed, one copy kept and eight edited alike, which pass the coupled blocks one place's loose readings read",
			live:   "Alpha unique.\n\n" + strings.Repeat(keptTable, 9) + repeated(12_000, text(12_000), "") + "Omega unique.\n",
			upload: "Omega unique.\n\n" + keptTable + strings.Repeat(editedTable, 8) + repeated(12_000, func(index int) string { return text(12_000)(12_000 - 1 - index) }, "") + "Alpha unique.\n",
			timed:  true, someUnpaired: true},
		{name: "count lists and count tables edited, two copies of a count pasted at the top", live: "Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 0\n\n  Unique words 5 stand here.\n\n- 2\n\n  Unique words 6 stand here.\n\n- 2\n\n  Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 0 |\n| 2 | 0 | 2 |\n| 1 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n| 0 | 0 | 1 |\n| 1 | 2 | 1 |\n\nUnique words 8 stand here.\n", upload: "Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 0\n\n  Unique words 5 stand here.\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 0 |\n| 0 | 0 | 2 |\n| 1 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n| 0 | 0 | 1 |\n| 0 | 2 | 1 |\n\n2\n\nUnique words 8 stand here.\n\n2\n",
			someUnpaired: true,
			keeps:        func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "4,000 paragraphs of one text, each holding an object-valued attribute of its own that the upload drops",
			live: repeated(4_000, same, ""), upload: repeated(4_000, same, ""), liveObjects: byIndex, timed: true, fresh: true},
		{name: "256 paragraphs of equal-length texts of one unkeyed FNV-1a hash, with one paragraph inserted",
			live: repeated(256, collision, ""), upload: repeated(256, collision, "Inserted paragraph."), timed: true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			live := alignCostTree(t, shape.live, shape.liveObjects)
			next, err := parseUnstamped(shape.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			written := writtenBlockIDs(next)
			started := time.Now()
			alignment := alignForTest(live, next, written, alignBudget)
			took := time.Since(started)
			blocks := len(blockPaths(live))
			t.Logf("%d live blocks, %d paired: readings charged %d of %d, fell back %t, %v",
				blocks, len(alignment.pairs), alignment.charged, alignBudget, alignment.fellBack, took)
			if !shape.someUnpaired && len(alignment.pairs) != blocks {
				t.Errorf("the alignment pairs %d of the %d live blocks, want each", len(alignment.pairs), blocks)
			}
			requireUniqueBlocksKeepTheirIDs(t, live, next, alignment)
			if shape.keeps != nil {
				if alignment.fellBack {
					t.Errorf("the alignment fell back, having charged %d", alignment.charged)
				}
				lost, kept := 0, 0
				for index, block := range live.Children {
					if !shape.keeps(index, TextContent(block)) {
						continue
					}
					if pair, paired := alignment.pairs[block]; paired && pair.carry != nil {
						kept++
					} else if lost++; lost <= 3 {
						t.Errorf("live block %d %q does not carry its id", index, TextContent(block))
					}
				}
				if lost > 0 || kept == 0 {
					t.Errorf("%d of the %d blocks the shape names lose their id", lost, lost+kept)
				}
			}
			if shape.fresh {
				kept, away := 0, 0
				for _, pair := range alignment.pairs {
					if pair.carry != nil {
						kept++
					}
					if !pair.standsIn {
						away++
					}
				}
				if kept > 0 || away > 0 {
					t.Errorf("%d of the %d live blocks carry their id and %d do not stand in, want none of either", kept, blocks, away)
				}
			}
			if shape.timed && took > alignCostWall {
				t.Errorf("the alignment took %v, want at most %v", took, alignCostWall)
			}
		})
	}
}

// An upload's readings hold what its document holds, not what its ties number: in a document of
// 10,000 unique paragraphs, a part whose search finds 1,680 equally best readings - eight equal
// paragraphs uploaded as four after two headings changed past them, so any four of the eight, in
// any order, may be the ones kept - allocates at most twice what the part of two such paragraphs
// does. The test is not parallel, so no other test allocates while it measures.
func TestAnUploadOfManyTiedReadingsAllocatesAtMostTwiceWhatOneOfTwoDoes(t *testing.T) {
	var quoted strings.Builder
	for index := range 10_000 {
		fmt.Fprintf(&quoted, "> Unique paragraph %d.\n>\n", index)
	}
	allocated := func(copies int) uint64 {
		t.Helper()
		same := strings.Repeat("Same.\n\n", copies)
		kept := strings.Repeat("Same.\n\n", copies/2)
		live := alignCostTree(t, quoted.String()+"\nStart unique.\n\n## Alpha x\n\n## Beta y\n\n"+same+"End unique.\n", nil)
		next, err := parseUnstamped(quoted.String()+"\nStart unique.\n\n"+kept+"## Gamma u\n\n## Delta v\n\nEnd unique.\n", NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		written := writtenBlockIDs(next)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		alignment := alignForTest(live, next, written, alignBudget)
		runtime.ReadMemStats(&after)
		if alignment.fellBack {
			t.Fatalf("the upload of %d equal paragraphs as %d fell back, having charged %d", copies, copies/2, alignment.charged)
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	few, many := allocated(2), allocated(8)
	t.Logf("two equal paragraphs: %d bytes; eight: %d bytes", few, many)
	if many > 2*few {
		t.Errorf("the upload of eight equal paragraphs as four allocated %d bytes, more than twice the %d of two as one", many, few)
	}
}

// An upload whose moves path would read more links than the budget allows allocates none of
// them: 3,000 equal paragraphs on each side of a unique one, between two unique ends, with the
// three unique blocks reversed, give the one content 6,000 live and 6,000 uploaded copies, 36M
// links, which the path refuses from the counts. The upload allocates at most twice what the
// same document reuploaded unchanged does. The test is not parallel, so no other test allocates
// while it measures.
func TestAnUploadWhoseLinksPassTheBudgetAllocatesNoneOfThem(t *testing.T) {
	equal := strings.Repeat("Same.\n\n", 3_000)
	document := func(first, middle, last string) string {
		return first + "\n\n" + equal + middle + "\n\n" + equal + last + "\n"
	}
	live := alignCostTree(t, document("Start unique.", "Middle unique.", "End unique."), nil)
	allocated := func(markdown string) uint64 {
		t.Helper()
		next, err := parseUnstamped(markdown, NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		written := writtenBlockIDs(next)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		alignForTest(live, next, written, alignBudget)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	unchanged := allocated(document("Start unique.", "Middle unique.", "End unique."))
	reversed := allocated(document("End unique.", "Middle unique.", "Start unique."))
	t.Logf("reuploaded unchanged: %d bytes; with the unique blocks reversed: %d bytes", unchanged, reversed)
	if reversed > 2*unchanged {
		t.Errorf("the upload with the unique blocks reversed allocated %d bytes, more than twice the %d of the unchanged reupload", reversed, unchanged)
	}
}

// requireUniqueBlocksKeepTheirIDs holds each live block whose content no other block of either
// tree has (alignCostContent) to a pair with the uploaded block of that content that carries its
// id, as R5 keeps the id of a block an upload leaves unchanged where its content is unique,
// moved or not.
func requireUniqueBlocksKeepTheirIDs(t *testing.T, live, next *Node, alignment *alignedUpload) {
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
		if pair, paired := alignment.pairs[block]; !paired || pair.carry != uploaded[content] {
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

// fnvCollidingTexts is the first count of crafted.FNVCollidingTexts, failing t unless they hash
// alike as a text node's hash does under an unkeyed FNV-1a.
func fnvCollidingTexts(t *testing.T, count int) []string {
	t.Helper()
	texts := crafted.FNVCollidingTexts()
	if count > len(texts) {
		t.Fatalf("the fixture holds %d texts, not %d", len(texts), count)
	}
	texts = texts[:count]
	var want uint64
	for index := range texts {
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
