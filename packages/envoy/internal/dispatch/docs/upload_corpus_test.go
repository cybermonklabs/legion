//go:build corpus

package docs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type uploadCorpusVersion struct {
	number int
	path   string
}

func uploadCorpusVersions(t *testing.T, dir string) []uploadCorpusVersion {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal("cannot read corpus version directory")
	}
	var versions []uploadCorpusVersion
	for _, entry := range entries {
		name, markdown := strings.CutSuffix(entry.Name(), ".md")
		number, err := strconv.Atoi(name)
		if entry.IsDir() || !markdown || err != nil {
			continue
		}
		versions = append(versions, uploadCorpusVersion{number, filepath.Join(dir, entry.Name())})
	}
	slices.SortFunc(versions, func(a, b uploadCorpusVersion) int { return a.number - b.number })
	return versions
}

func uploadCorpusText(t *testing.T, version uploadCorpusVersion) string {
	t.Helper()
	text, err := os.ReadFile(version.path)
	if err != nil {
		t.Fatalf("cannot read corpus version %d", version.number)
	}
	return string(text)
}

type uploadCorpusCounts struct {
	uniqueIDs, uniquePlaces, repeatedIDs int
	repeatedPlaces, changedPlaces        int
	unread, comments, empty              int
}

func (c *uploadCorpusCounts) add(other uploadCorpusCounts) {
	c.uniqueIDs += other.uniqueIDs
	c.uniquePlaces += other.uniquePlaces
	c.repeatedIDs += other.repeatedIDs
	c.repeatedPlaces += other.repeatedPlaces
	c.changedPlaces += other.changedPlaces
	c.unread += other.unread
	c.comments += other.comments
	c.empty += other.empty
}

func TestWholeDocumentUploadsOfACorpusKeepTheBaseIDsAndCommentPlaces(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("UPLOAD_CORPUS_DIR")
	if dir == "" {
		t.Fatal("UPLOAD_CORPUS_DIR must name a directory holding <doc>/<n>.md")
	}
	documents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal("cannot read corpus directory")
	}
	only := strings.Split(os.Getenv("UPLOAD_CORPUS_ONLY"), ",")
	started := time.Now()
	var total uploadCorpusCounts
	uploads, docs, pastUploads, pastDocs, failedUploads, failedDocs := 0, 0, 0, 0, 0, 0
	for _, document := range documents {
		if !document.IsDir() || only[0] != "" && !slices.Contains(only, document.Name()) {
			continue
		}
		doc := document.Name()
		t.Run(doc, func(t *testing.T) {
			versions := uploadCorpusVersions(t, filepath.Join(dir, doc))
			if len(versions) < 2 {
				return
			}
			docs++
			docPast, docFailed := 0, 0
			earlierText := uploadCorpusText(t, versions[0])
			for index := 1; index < len(versions); index++ {
				earlier, later := versions[index-1], versions[index]
				laterText := uploadCorpusText(t, later)
				name := fmt.Sprintf("%s v%d over v%d", doc, later.number, earlier.number)
				counts, past := uploadCorpusCompare(t, name, earlierText, laterText)
				uploads++
				total.add(counts)
				if past {
					pastUploads++
					docPast++
					t.Logf("past the bound: %s; unread_blocks=%d base_kept_head_withheld_repeated=%d base_kept_head_withheld_changed=%d", name, counts.unread, counts.repeatedPlaces, counts.changedPlaces)
				}
				if counts.uniqueIDs+counts.uniquePlaces+counts.repeatedIDs > 0 {
					failedUploads++
					docFailed++
					t.Errorf("corpus regression: %s; unique_id_losses=%d written_unique_comment_losses=%d repeated_id_deficit=%d", name, counts.uniqueIDs, counts.uniquePlaces, counts.repeatedIDs)
				}
				earlierText = laterText
			}
			if docPast > 0 {
				pastDocs++
			}
			if docFailed > 0 {
				failedDocs++
			}
			t.Logf("document %s: versions=%d uploads=%d past_bound_uploads=%d failing_uploads=%d", doc, len(versions), len(versions)-1, docPast, docFailed)
		})
	}
	if uploads == 0 {
		t.Fatal("corpus selection holds no document with at least two versions")
	}
	t.Logf("corpus measure: uploads=%d documents=%d elapsed=%s", uploads, docs, time.Since(started).Round(time.Millisecond))
	t.Logf("past the bound: uploads=%d documents=%d unread_blocks=%d", pastUploads, pastDocs, total.unread)
	t.Logf("base-kept comment places head withholds in unread parts: repeated=%d changed=%d", total.repeatedPlaces, total.changedPlaces)
	t.Logf("corpus failures: uploads=%d documents=%d unique_id_losses=%d written_unique_comment_losses=%d repeated_id_deficit=%d", failedUploads, failedDocs, total.uniqueIDs, total.uniquePlaces, total.repeatedIDs)
	t.Logf("live comments: %d; empty or atom-only textblocks: %d", total.comments, total.empty)
}

func TestTheCorpusMeasureReadsFallbackAndDegradedUploads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, next         string
		comments, repeatedPlaces int
	}{
		{"fallback",
			"Start.\n\n" + strings.Repeat("Same.\n\n", 3000) + "Middle.\n\n" + strings.Repeat("Same.\n\n", 3000) + "End.\n\nOutside.\n",
			"End.\n\n" + strings.Repeat("Same.\n\n", 3000) + "Middle.\n\n" + strings.Repeat("Same.\n\n", 3000) + "Start.\n\nOutside.\n", 6004, 6000},
		{"degraded",
			"Alpha.\n\n" + strings.Repeat("| A | B |\n| --- | --- |\n| 0 | 0 |\n\n", 9) + "Omega.\n\nOutside.\n",
			"Omega.\n\n| A | B |\n| --- | --- |\n| 0 | 0 |\n\n" + strings.Repeat("| A | B |\n| --- | --- |\n| 0 | 1 |\n\n", 8) + "Alpha.\n\nOutside.\n", 39, 36},
	} {
		t.Run(row.name, func(t *testing.T) {
			counts, past := uploadCorpusCompare(t, row.name, row.live, row.next)
			if counts.comments != row.comments {
				t.Fatalf("marked %d textblocks, want %d", counts.comments, row.comments)
			}
			if !past {
				t.Fatal("the upload has no unread blocks")
			}
			if counts.uniqueIDs+counts.uniquePlaces+counts.repeatedIDs != 0 {
				t.Fatalf("unique_id_losses=%d written_unique_comment_losses=%d repeated_id_deficit=%d",
					counts.uniqueIDs, counts.uniquePlaces, counts.repeatedIDs)
			}
			if counts.repeatedPlaces != row.repeatedPlaces || counts.changedPlaces != 0 {
				t.Fatalf("withheld repeated=%d changed=%d, want repeated=%d changed=0",
					counts.repeatedPlaces, counts.changedPlaces, row.repeatedPlaces)
			}
			t.Logf("unread_blocks=%d repeated_places_withheld=%d changed_places_withheld=%d",
				counts.unread, counts.repeatedPlaces, counts.changedPlaces)
		})
	}
}

func TestTheCorpusComparisonRejectsACommentOnAnotherUniqueBlockWithTheSameQuote(t *testing.T) {
	t.Parallel()
	const markdown = "red Q\n\nblue Q\n"
	base, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	head, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	written := newUploadCorpusClasses(nil, true)
	written.read(base)
	counts := written.count(base)
	first, second := written.class[base.Children[0]], written.class[base.Children[1]]
	if first == second || counts[first] != 1 || counts[second] != 1 {
		t.Fatal("the control needs two different written-unique blocks")
	}
	headBase := uploadCorpusTwins(t, "wrong-block control", head, base)
	ref := pmdoc.MarkRef{Type: "proofComment", ID: "wrong-block-control"}
	attrs := pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(ref.ID)}}
	var places [2]pmdoc.Range
	for index := range places {
		places[index], err = pmdoc.FindQuote(base, "Q", &index, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	rows := []anchoredMark{{id: ref.ID, markType: ref.Type, anchor: model.Anchor{MarkID: ref.ID, Quote: "Q"}}}
	liveMarks := map[pmdoc.MarkRef]pmdoc.MarkFound{ref: {Range: places[0], Quote: "Q", Attrs: attrs}}
	baseMark := uploadCorpusRemark(t, "wrong-block control", base, rows, liveMarks, nil)[ref]
	baseBlocks := pmdoc.TextblocksForRanges(base, []pmdoc.Range{baseMark.Range})[0]
	if baseMark.Quote != "Q" || len(baseBlocks) != 1 || baseBlocks[0].Node != base.Children[0] {
		t.Fatal("the base must keep the comment on the first unique block")
	}
	for _, row := range []struct {
		name string
		at   int
		kept bool
	}{
		{"its own block", 0, true},
		{"another unique block holding the same quote", 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			headMarks := uploadCorpusRemark(t, "wrong-block control", head, rows, liveMarks,
				map[pmdoc.MarkRef]pmdoc.Range{ref: places[row.at]})
			headMark, placed := headMarks[ref]
			if !placed || headMark.Quote != "Q" {
				t.Fatalf("the control mark covers %q, placed=%t, want Q", headMark.Quote, placed)
			}
			headBlocks := pmdoc.TextblocksForRanges(head, []pmdoc.Range{headMark.Range})[0]
			if kept := uploadCorpusKeepsCommentPlace(baseMark, headMark, placed, baseBlocks, headBlocks, headBase); kept != row.kept {
				t.Errorf("the comparison keeps the comment place=%t, want %t", kept, row.kept)
			}
		})
	}
}

func uploadCorpusCompare(t *testing.T, name, earlier, later string) (uploadCorpusCounts, bool) {
	t.Helper()
	var counts uploadCorpusCounts
	live, err := pmdoc.Parse(earlier)
	if err != nil {
		t.Fatalf("%s: live parse refused (%s)", name, pmdoc.RefusalClass(err))
	}
	room := newDocumentCopy()
	fragment := room.GetXmlFragment(fragmentName)
	if err := room.TransactE(func(txn *crdt.Transaction) error {
		return writeJudged(txn, fragment, live)
	}); err != nil {
		t.Fatalf("%s: live write refused (%s)", name, pmdoc.RefusalClass(err))
	}
	live, err = pmdoc.Read(fragment)
	if err != nil {
		t.Fatalf("%s: live read refused (%s)", name, pmdoc.RefusalClass(err))
	}
	live = pmdoc.StripAnchorMarks(live)
	var rows []anchoredMark
	var refs []pmdoc.MarkRef
	var commented []*pmdoc.Node
	pmdoc.Walk(live, func(block *pmdoc.Node) bool {
		if block.Type != "paragraph" && block.Type != "heading" && block.Type != "code_block" {
			return true
		}
		var first *pmdoc.Node
		for _, child := range block.Children {
			if child.Type == "text" && child.Text != "" && (first == nil || len(child.Text) > len(first.Text)) {
				first = child
			}
		}
		if first == nil {
			counts.empty++
			return true
		}
		id := fmt.Sprintf("corpus-comment-%d", len(rows))
		attrs := pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(id)}}
		pmdoc.AddMarks(first, []pmdoc.Mark{{Type: "proofComment", Attrs: attrs}})
		blockID := block.ID()
		row := anchoredMark{id: id, markType: "proofComment", anchor: model.Anchor{MarkID: id, BlockID: &blockID}}
		rows, refs = append(rows, row), append(refs, row.markRef())
		commented = append(commented, block)
		return true
	})
	marks := pmdoc.FindMarks(live, refs)
	for index := range rows {
		found, ok := marks[refs[index]]
		if !ok {
			t.Fatalf("%s: live comment %d has no mark", name, index)
		}
		rows[index].anchor.Quote = found.Quote
	}
	counts.comments = len(rows)
	head, aligned, _, err := pmdoc.ParseWritten(later, live)
	if err != nil {
		t.Fatalf("%s: HEAD parse refused (%s)", name, pmdoc.RefusalClass(err))
	}
	stands, err := aligned.In(live, head)
	if err != nil {
		t.Fatalf("%s: HEAD stand-ins refused", name)
	}
	upload := uploadAnchors{live: live, target: head, stands: stands, aligned: aligned,
		liveQuotes: pmdoc.NewQuoteFinder(live), uploaded: pmdoc.NewQuoteFinder(head)}
	headPlaces, _, _, err := upload.decide(rows, marks)
	if err != nil {
		t.Fatalf("%s: HEAD anchor step refused (%s)", name, pmdoc.RefusalClass(err))
	}
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if corpusBlock(node) && aligned.Unread(node) {
			counts.unread++
		}
		return true
	})

	minted := map[string]bool{}
	base, err := pmdoc.ParseWithBlockIDs(pmdoc.LineFeeds(later), func() string {
		id := fmt.Sprintf("corpus-new-%d", len(minted))
		minted[id] = true
		return id
	})
	if err != nil {
		t.Fatalf("%s: BASE parse refused (%s)", name, pmdoc.RefusalClass(err))
	}
	named := map[string]bool{}
	pmdoc.Walk(base, func(node *pmdoc.Node) bool {
		if minted[node.ID()] {
			node.Attrs.BlockID = pmdoc.Attr[string]{}
		} else if corpusBlock(node) && node.ID() != "" {
			named[node.ID()] = true
		}
		return true
	})
	compared := pmdoc.StripAnchorMarks(live)
	liveTwin := uploadCorpusTwins(t, name, compared, live)
	headTwin := uploadCorpusTwins(t, name, base, head)
	whole := newUploadCorpusClasses(named, false)
	written := newUploadCorpusClasses(named, true)
	whole.read(compared)
	whole.read(base)
	written.read(compared)
	written.read(base)
	liveCounts, nextCounts := whole.count(compared), whole.count(base)
	liveWritten, nextWritten := written.count(compared), written.count(base)
	corpusBaseCarry(base, live)
	pmdoc.EnsureBlockIDs(base)
	baseMarks := uploadCorpusRemark(t, name, base, rows, marks, nil)
	headMarks := uploadCorpusRemark(t, name, head, rows, marks, headPlaces)
	for _, ref := range refs {
		if mark, placed := headMarks[ref]; placed {
			intended, decided := headPlaces[ref]
			if !decided || mark.Range != intended || mark.Quote != marks[ref].Quote {
				t.Fatalf("%s: HEAD mark %s has quote bytes %d (live %d, equal %t) at %v, want decided %v (decided %t)",
					name, ref.ID, len(mark.Quote), len(marks[ref].Quote), mark.Quote == marks[ref].Quote, mark.Range, intended, decided)
			}
		}
	}
	if counts.unread == 0 {
		return counts, false
	}
	liveByID := map[string]*pmdoc.Node{}
	liveClass := map[*pmdoc.Node]int{}
	writtenClass := map[*pmdoc.Node]int{}
	pmdoc.Walk(compared, func(node *pmdoc.Node) bool {
		if corpusBlock(node) {
			held := liveTwin[node]
			liveByID[held.ID()] = held
			liveClass[held], writtenClass[held] = whole.class[node], written.class[node]
		}
		return true
	})
	baseKept, headKept := map[int]int{}, map[int]int{}
	pmdoc.Walk(base, func(node *pmdoc.Node) bool {
		if !corpusBlock(node) {
			return true
		}
		class := whole.class[node]
		baseLive, headLive := liveByID[node.ID()], liveByID[headTwin[node].ID()]
		baseSame := baseLive != nil && liveClass[baseLive] == class
		headSame := headLive != nil && liveClass[headLive] == class
		if liveCounts[class] == 1 && nextCounts[class] == 1 {
			if baseSame && !headSame {
				counts.uniqueIDs++
			}
		} else {
			if baseSame {
				baseKept[class]++
			}
			if headSame {
				headKept[class]++
			}
		}
		return true
	})
	for class, kept := range baseKept {
		counts.repeatedIDs += max(0, kept-headKept[class])
	}
	baseRanges := make([]pmdoc.Range, len(rows))
	headRanges := make([]pmdoc.Range, len(rows))
	for index, ref := range refs {
		baseRanges[index] = baseMarks[ref].Range
		headRanges[index] = headMarks[ref].Range
	}
	baseBlocks := pmdoc.TextblocksForRanges(base, baseRanges)
	headBlocks := pmdoc.TextblocksForRanges(head, headRanges)
	headBase := make(map[*pmdoc.Node]*pmdoc.Node, len(headTwin))
	for baseBlock, headBlock := range headTwin {
		headBase[headBlock] = baseBlock
	}
	for index, ref := range refs {
		held := commented[index]
		place, kept := baseMarks[ref]
		if !kept || place.Quote != marks[ref].Quote || len(baseBlocks[index]) != 1 {
			continue
		}
		headMark, placed := headMarks[ref]
		if uploadCorpusKeepsCommentPlace(place, headMark, placed, baseBlocks[index], headBlocks[index], headBase) {
			continue
		}
		class := writtenClass[held]
		landed := written.class[baseBlocks[index][0].Node]
		if landed == class && liveWritten[class] == 1 && nextWritten[class] == 1 {
			counts.uniquePlaces++
		}
		if placed && headMark.Quote == marks[ref].Quote {
			continue
		}
		if aligned.Unread(held) {
			if landed == class {
				counts.repeatedPlaces++
			} else {
				counts.changedPlaces++
			}
		}
	}
	return counts, true
}

func uploadCorpusKeepsCommentPlace(base, head pmdoc.MarkFound, placed bool,
	baseBlocks, headBlocks []pmdoc.BlockSpan, headBase map[*pmdoc.Node]*pmdoc.Node,
) bool {
	if !placed || head.Quote != base.Quote || len(baseBlocks) != 1 || len(headBlocks) != 1 {
		return false
	}
	return headBase[headBlocks[0].Node] == baseBlocks[0].Node
}

func uploadCorpusRemark(t *testing.T, name string, target *pmdoc.Node, rows []anchoredMark,
	liveMarks map[pmdoc.MarkRef]pmdoc.MarkFound, places map[pmdoc.MarkRef]pmdoc.Range,
) map[pmdoc.MarkRef]pmdoc.MarkFound {
	t.Helper()
	doc := newDocumentCopy()
	fragment := doc.GetXmlFragment(fragmentName)
	finder := pmdoc.NewQuoteFinder(target)
	refs := make([]pmdoc.MarkRef, len(rows))
	var marked *pmdoc.Node
	err := doc.TransactE(func(txn *crdt.Transaction) error {
		if err := writeJudged(txn, fragment, target); err != nil {
			return err
		}
		writer := pmdoc.NewMarkWriter(fragment)
		for index, row := range rows {
			ref := row.markRef()
			refs[index] = ref
			var occurrences []pmdoc.Range
			if places != nil {
				if place, has := places[ref]; has {
					occurrences = []pmdoc.Range{place}
				}
			} else {
				var err error
				occurrences, err = finder.NearestFirst(row.anchor.Quote, liveMarks[ref].Range.From)
				if errors.Is(err, pmdoc.ErrTargetNotFound) {
					continue
				}
				if err != nil {
					return err
				}
			}
			var lastRefusal error
			for _, place := range occurrences {
				err := writer.Mark(txn, place, pmdoc.Mark{Type: row.markType, Attrs: liveMarks[ref].Attrs})
				if err == nil || errors.Is(err, pmdoc.ErrTargetNotFound) {
					lastRefusal = nil
					break
				}
				if !errors.Is(err, pmdoc.ErrMarkNotAllowed) || places != nil {
					return err
				}
				lastRefusal = err
			}
			if lastRefusal != nil {
				return lastRefusal
			}
		}
		var err error
		marked, err = pmdoc.ReadInTransaction(txn, fragment)
		return err
	})
	if err != nil {
		t.Fatalf("%s: writing anchor places refused (%s)", name, pmdoc.RefusalClass(err))
	}
	return pmdoc.FindMarks(marked, refs)
}

func uploadCorpusTwins(t *testing.T, name string, from, to *pmdoc.Node) map[*pmdoc.Node]*pmdoc.Node {
	t.Helper()
	twins := map[*pmdoc.Node]*pmdoc.Node{}
	var pair func(*pmdoc.Node, *pmdoc.Node)
	pair = func(a, b *pmdoc.Node) {
		kids := func(node *pmdoc.Node) []*pmdoc.Node {
			return slices.DeleteFunc(slices.Clone(node.Children), func(child *pmdoc.Node) bool { return !corpusBlock(child) })
		}
		aa, bb := kids(a), kids(b)
		if len(aa) != len(bb) {
			t.Fatalf("%s: upload block shapes differ", name)
		}
		for index, child := range aa {
			if child.Type != bb[index].Type {
				t.Fatalf("%s: upload block types differ", name)
			}
			twins[child] = bb[index]
			pair(child, bb[index])
		}
	}
	pair(from, to)
	return twins
}

type uploadCorpusSignature struct {
	kind, text, term, children string
}

type uploadCorpusClass struct {
	node   *pmdoc.Node
	number int
}

type uploadCorpusClasses struct {
	written bool
	named   map[string]bool
	buckets map[uploadCorpusSignature][]uploadCorpusClass
	class   map[*pmdoc.Node]int
	next    int
}

func newUploadCorpusClasses(named map[string]bool, written bool) *uploadCorpusClasses {
	return &uploadCorpusClasses{written: written, named: named,
		buckets: map[uploadCorpusSignature][]uploadCorpusClass{}, class: map[*pmdoc.Node]int{}}
}

func (c *uploadCorpusClasses) read(node *pmdoc.Node) {
	var children []byte
	for _, child := range node.Children {
		c.read(child)
		children = binary.AppendUvarint(children, uint64(c.class[child]))
	}
	term := ""
	if pmdoc.IsTypedBlock(node.Type) && c.named[node.ID()] {
		term = node.ID()
	}
	key := uploadCorpusSignature{node.Type, node.Text, term, string(children)}
	for _, old := range c.buckets[key] {
		if corpusSameOwn(node, old.node, true, c.written) {
			c.class[node] = old.number
			return
		}
	}
	c.next++
	c.class[node] = c.next
	c.buckets[key] = append(c.buckets[key], uploadCorpusClass{node, c.next})
}

func (c *uploadCorpusClasses) count(tree *pmdoc.Node) map[int]int {
	counts := map[int]int{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if corpusBlock(node) {
			counts[c.class[node]]++
		}
		return true
	})
	return counts
}
