//go:build corpus

package docs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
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
	uniqueIDs, uniquePlaces, repeatedIDs, certainPlaces int
	repeatedPlaces, changedPlaces, baseMovedCertain     int
	unread, comments, empty                             int
	real                                                uploadCorpusReal
}

type uploadCorpusReal struct {
	one, oneWithheld, several, severalWithheld, none int
}

func (c *uploadCorpusCounts) add(other uploadCorpusCounts) {
	c.uniqueIDs += other.uniqueIDs
	c.uniquePlaces += other.uniquePlaces
	c.repeatedIDs += other.repeatedIDs
	c.certainPlaces += other.certainPlaces
	c.baseMovedCertain += other.baseMovedCertain
	c.repeatedPlaces += other.repeatedPlaces
	c.changedPlaces += other.changedPlaces
	c.unread += other.unread
	c.comments += other.comments
	c.empty += other.empty
	c.real.one += other.real.one
	c.real.oneWithheld += other.real.oneWithheld
	c.real.several += other.real.several
	c.real.severalWithheld += other.real.severalWithheld
	c.real.none += other.real.none
}

type uploadCorpusComment struct {
	CreatedAt  time.Time  `json:"created_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
	DeletedAt  *time.Time `json:"deleted_at"`
	Anchor     *struct {
		Quote string `json:"quote"`
	} `json:"anchor"`
}

func uploadCorpusComments(t *testing.T, doc string) (comments []uploadCorpusComment, times map[string]time.Time) {
	t.Helper()
	dir := os.Getenv("UPLOAD_CORPUS_COMMENTS")
	if dir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, doc+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || json.Unmarshal(raw, &comments) != nil {
		t.Fatalf("cannot read the comments of %s", doc)
	}
	var all map[string]map[string]time.Time
	raw, err = os.ReadFile(os.Getenv("UPLOAD_CORPUS_VERSION_TIMES"))
	if err != nil || json.Unmarshal(raw, &all) != nil {
		t.Fatal("UPLOAD_CORPUS_VERSION_TIMES must name a JSON file of each document's version times")
	}
	return comments, all[doc]
}

func uploadCorpusOpenQuotes(comments []uploadCorpusComment, at time.Time) []string {
	var quotes []string
	for _, comment := range comments {
		end := comment.ResolvedAt
		if comment.DeletedAt != nil && (end == nil || comment.DeletedAt.Before(*end)) {
			end = comment.DeletedAt
		}
		if comment.Anchor == nil || !comment.CreatedAt.Before(at) || end != nil && !end.After(at) {
			continue
		}
		quotes = append(quotes, comment.Anchor.Quote)
	}
	return quotes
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
			comments, times := uploadCorpusComments(t, doc)
			earlierText := uploadCorpusText(t, versions[0])
			for index := 1; index < len(versions); index++ {
				earlier, later := versions[index-1], versions[index]
				laterText := uploadCorpusText(t, later)
				name := fmt.Sprintf("%s v%d over v%d", doc, later.number, earlier.number)
				var quotes []string
				if len(comments) > 0 {
					at, timed := times[strconv.Itoa(later.number)]
					if !timed {
						t.Fatalf("%s: UPLOAD_CORPUS_VERSION_TIMES holds no time for the version", name)
					}
					quotes = uploadCorpusOpenQuotes(comments, at)
				}
				counts, past := uploadCorpusCompare(t, name, earlierText, laterText, quotes, nil)
				uploads++
				total.add(counts)
				if past {
					pastUploads++
					docPast++
					t.Logf("past the bound: %s; unread_blocks=%d base_kept_head_withheld_repeated=%d base_kept_head_withheld_changed=%d", name, counts.unread, counts.repeatedPlaces, counts.changedPlaces)
				}
				if counts.uniqueIDs+counts.uniquePlaces+counts.repeatedIDs+counts.certainPlaces > 0 {
					failedUploads++
					docFailed++
					t.Errorf("corpus regression: %s; unique_id_losses=%d written_unique_comment_losses=%d repeated_id_deficit=%d certain_comment_losses=%d",
						name, counts.uniqueIDs, counts.uniquePlaces, counts.repeatedIDs, counts.certainPlaces)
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
	t.Logf("corpus failures: uploads=%d documents=%d unique_id_losses=%d written_unique_comment_losses=%d repeated_id_deficit=%d certain_comment_losses=%d",
		failedUploads, failedDocs, total.uniqueIDs, total.uniquePlaces, total.repeatedIDs, total.certainPlaces)
	t.Logf("live comments: %d; empty or atom-only textblocks: %d", total.comments, total.empty)
	t.Logf("certain comment places the base moves onto another copy: %d", total.baseMovedCertain)
	located := total.real
	t.Logf("real comment places: one textblock holds the quote %d, %d of them withheld; several hold it %d, %d of them withheld; no textblock holds it %d",
		located.one, located.oneWithheld, located.several, located.severalWithheld, located.none)
	if places, withheld := located.one+located.several, located.oneWithheld+located.severalWithheld; places > 0 {
		t.Logf("real comment places among the withheld places: %d of %d, more than 1 in 1,000: %t", withheld, places, withheld*1000 > places)
	}
}

func TestTheCorpusMeasureReadsFallbackAndDegradedUploads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, next         string
		quotes                   []string
		comments, repeatedPlaces int
		real                     uploadCorpusReal
	}{
		{"fallback",
			"Start.\n\n" + strings.Repeat("Same.\n\n", 3000) + "Middle.\n\n" + strings.Repeat("Same.\n\n", 3000) + "End.\n\nOutside.\n",
			"End.\n\n" + strings.Repeat("Same.\n\n", 2999) + "Middle.\n\n" + strings.Repeat("Same.\n\n", 3000) + "Start.\n\nOutside.\n",
			[]string{"Same.", "Outside.", "Absent."}, 6004, 3000, uploadCorpusReal{one: 1, several: 1, severalWithheld: 1, none: 1}},
		{"degraded",
			"Alpha.\n\n" + strings.Repeat("| A | B |\n| --- | --- |\n| 0 | 0 |\n\n", 9) + "Omega.\n\nOutside.\n",
			"Omega.\n\n| A | B |\n| --- | --- |\n| 0 | 0 |\n\n" + strings.Repeat("| A | B |\n| --- | --- |\n| 0 | 1 |\n\n", 8) + "Alpha.\n\nOutside.\n",
			nil, 39, 36, uploadCorpusReal{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			counts, past := uploadCorpusCompare(t, row.name, row.live, row.next, row.quotes, nil)
			if counts.comments != row.comments {
				t.Fatalf("marked %d textblocks, want %d", counts.comments, row.comments)
			}
			if !past {
				t.Fatal("the upload has no unread blocks")
			}
			if counts.uniqueIDs+counts.uniquePlaces+counts.repeatedIDs+counts.certainPlaces != 0 {
				t.Fatalf("unique_id_losses=%d written_unique_comment_losses=%d repeated_id_deficit=%d certain_comment_losses=%d",
					counts.uniqueIDs, counts.uniquePlaces, counts.repeatedIDs, counts.certainPlaces)
			}
			if counts.repeatedPlaces != row.repeatedPlaces || counts.changedPlaces != 0 {
				t.Fatalf("withheld repeated=%d changed=%d, want repeated=%d changed=0",
					counts.repeatedPlaces, counts.changedPlaces, row.repeatedPlaces)
			}
			if counts.real != row.real {
				t.Errorf("real comment places %+v, want %+v", counts.real, row.real)
			}
			t.Logf("unread_blocks=%d repeated_places_withheld=%d changed_places_withheld=%d",
				counts.unread, counts.repeatedPlaces, counts.changedPlaces)
		})
	}
}

func TestTheCorpusComparisonFailsOnlyACertainPlaceTheHeadWithholds(t *testing.T) {
	t.Parallel()
	const reordered, reorderedNext = "Kept.\n\nAlpha.\n\nBeta.\n", "Kept.\n\nBeta.\n\nAlpha.\n"
	const copies = "Same.\n\nOther.\n\nSame.\n\nTail.\n"
	for _, row := range []struct {
		name, live, next, withhold string
		moveCopy                   bool
		losses                     int
	}{
		{"every place kept", reordered, reorderedNext, "", false, 0},
		{"the place of the unchanged first paragraph withheld", reordered, reorderedNext, "Kept.", false, 1},
		{"the place of a moved paragraph withheld", reordered, reorderedNext, "Alpha.", false, 0},
		{"the comment of a certain copy moved onto the other copy", copies, copies + "\nAdded.\n", "", true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			misplace := func(liveMarks map[pmdoc.MarkRef]pmdoc.MarkFound, headPlaces map[pmdoc.MarkRef]pmdoc.Range) {
				var same []pmdoc.MarkRef
				for ref, found := range liveMarks {
					switch {
					case found.Quote == row.withhold:
						delete(headPlaces, ref)
					case row.moveCopy && found.Quote == "Same.":
						same = append(same, ref)
					}
				}
				if row.moveCopy {
					if len(same) != 2 {
						t.Fatalf("the live text marks %d comments quoting Same., want 2", len(same))
					}
					headPlaces[same[0]] = headPlaces[same[1]]
				}
			}
			counts, _ := uploadCorpusCompare(t, row.name, row.live, row.next, nil, misplace)
			if counts.certainPlaces != row.losses {
				t.Errorf("certain_comment_losses=%d, want %d", counts.certainPlaces, row.losses)
			}
		})
	}
}

func TestTheCorpusComparisonRejectsACommentOnAnotherUniqueBlockWithTheSameQuote(t *testing.T) {
	t.Parallel()
	const quote, tail = "The quote ", "Outside.\n\nThe quote *red*\n\nThe quote *blue*\n"
	live := "Alpha.\n\n" + strings.Repeat("| A | B |\n| --- | --- |\n| 0 | 0 |\n\n", 9) + "Omega.\n\n" + tail
	next := "Omega.\n\n| A | B |\n| --- | --- |\n| 0 | 0 |\n\n" + strings.Repeat("| A | B |\n| --- | --- |\n| 0 | 1 |\n\n", 8) + "Alpha.\n\n" + tail
	for _, row := range []struct {
		name   string
		swap   bool
		losses int
	}{
		{"each comment on its own block", false, 0},
		{"each comment on the other unique block holding the same quote", true, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			var misplace func(map[pmdoc.MarkRef]pmdoc.MarkFound, map[pmdoc.MarkRef]pmdoc.Range)
			if row.swap {
				misplace = func(liveMarks map[pmdoc.MarkRef]pmdoc.MarkFound, headPlaces map[pmdoc.MarkRef]pmdoc.Range) {
					var quoted []pmdoc.MarkRef
					for ref, found := range liveMarks {
						if _, decided := headPlaces[ref]; decided && found.Quote == quote {
							quoted = append(quoted, ref)
						}
					}
					if len(quoted) != 2 {
						t.Fatalf("the upload decides %d comments quoting %q, want the two of the twin blocks", len(quoted), quote)
					}
					headPlaces[quoted[0]], headPlaces[quoted[1]] = headPlaces[quoted[1]], headPlaces[quoted[0]]
				}
			}
			counts, past := uploadCorpusCompare(t, "wrong-block control", live, next, nil, misplace)
			if !past {
				t.Fatal("the control upload has no unread blocks, so the comparison of comment places never runs")
			}
			if counts.uniquePlaces != row.losses {
				t.Errorf("written_unique_comment_losses=%d, want %d", counts.uniquePlaces, row.losses)
			}
		})
	}
}

func uploadCorpusCompare(t *testing.T, name, earlier, later string, quotes []string,
	misplace func(liveMarks map[pmdoc.MarkRef]pmdoc.MarkFound, headPlaces map[pmdoc.MarkRef]pmdoc.Range),
) (uploadCorpusCounts, bool) {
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
		liveQuotes: pmdoc.NewQuoteFinder(live), uploaded: pmdoc.NewQuoteFinder(head), unchanged: (&Service{codec: doctext.Go()}).unchangedInUpload(t.Context())}
	chosen, err := upload.choose(rows)
	if err != nil {
		t.Fatalf("%s: HEAD choice of places refused (%s)", name, pmdoc.RefusalClass(err))
	}
	placed, _, _, err := upload.decide(rows, chosen)
	if err != nil {
		t.Fatalf("%s: HEAD anchor step refused (%s)", name, pmdoc.RefusalClass(err))
	}
	headPlaces := make(map[pmdoc.MarkRef]pmdoc.Range, len(placed))
	for ref, places := range placed {
		headPlaces[ref] = places[0]
	}
	if misplace != nil {
		misplace(marks, headPlaces)
	}
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if pmdoctest.Block(node) && aligned.Unread(node) {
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
		} else if pmdoctest.Block(node) && node.ID() != "" {
			named[node.ID()] = true
		}
		return true
	})
	compared := pmdoc.StripAnchorMarks(live)
	liveTwin, err := pmdoctest.Twins(compared, live)
	if err != nil {
		t.Fatalf("%s: upload %v", name, err)
	}
	headTwin, err := pmdoctest.Twins(base, head)
	if err != nil {
		t.Fatalf("%s: upload %v", name, err)
	}
	whole := pmdoctest.NewWrittenClasses(named, false)
	written := pmdoctest.NewWrittenClasses(named, true)
	whole.Read(compared)
	whole.Read(base)
	written.Read(compared)
	written.Read(base)
	liveCounts, nextCounts := whole.Count(compared), whole.Count(base)
	liveWritten, nextWritten := written.Count(compared), written.Count(base)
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
	past := counts.unread > 0
	liveByID := map[string]*pmdoc.Node{}
	liveClass := map[*pmdoc.Node]int{}
	writtenClass := map[*pmdoc.Node]int{}
	pmdoc.Walk(compared, func(node *pmdoc.Node) bool {
		if pmdoctest.Block(node) {
			held := liveTwin[node]
			liveByID[held.ID()] = held
			liveClass[held], writtenClass[held] = whole.Class(node), written.Class(node)
		}
		return true
	})
	if past {
		baseKept, headKept := map[int]int{}, map[int]int{}
		pmdoc.Walk(base, func(node *pmdoc.Node) bool {
			if !pmdoctest.Block(node) {
				return true
			}
			class := whole.Class(node)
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
	certainAt := map[*pmdoc.Node]*pmdoc.Node{}
	certain, err := pmdoctest.CertainPlaces(compared, base, written)
	if err != nil {
		t.Fatalf("%s: upload %v", name, err)
	}
	for block, counterpart := range certain {
		if held := liveTwin[block]; held != nil {
			certainAt[held] = counterpart
		}
	}
	withheld := map[*pmdoc.Node]string{}
	for index, ref := range refs {
		held := commented[index]
		place, kept := baseMarks[ref]
		if !kept || place.Quote != marks[ref].Quote || len(baseBlocks[index]) != 1 {
			continue
		}
		class := writtenClass[held]
		counterpart, certain := certainAt[held]
		onCounterpart := certain && baseBlocks[index][0].Node == counterpart
		if certain && !onCounterpart && written.Class(baseBlocks[index][0].Node) == class {
			counts.baseMovedCertain++
		}
		headMark, placed := headMarks[ref]
		if uploadCorpusKeepsCommentPlace(place, headMark, placed, baseBlocks[index], headBlocks[index], headBase) {
			continue
		}
		if onCounterpart {
			counts.certainPlaces++
		}
		if !past {
			continue
		}
		landed := written.Class(baseBlocks[index][0].Node)
		if landed == class && liveWritten[class] == 1 && nextWritten[class] == 1 {
			counts.uniquePlaces++
		}
		if placed && headMark.Quote == marks[ref].Quote {
			continue
		}
		if aligned.Unread(held) {
			if landed == class {
				counts.repeatedPlaces++
				withheld[held] = "repeated"
			} else {
				counts.changedPlaces++
				withheld[held] = "changed"
			}
		}
	}
	counts.real = uploadCorpusRealPlaces(t, name, live, quotes, withheld, func(held *pmdoc.Node) (int, int) {
		return liveWritten[writtenClass[held]], nextWritten[writtenClass[held]]
	})
	return counts, past
}

func uploadCorpusRealPlaces(t *testing.T, name string, live *pmdoc.Node, quotes []string,
	withheld map[*pmdoc.Node]string, copies func(held *pmdoc.Node) (live, next int),
) (counted uploadCorpusReal) {
	t.Helper()
	type place struct {
		block           *pmdoc.Node
		path            string
		index, siblings int
	}
	var places []place
	var read func(parent *pmdoc.Node, path string)
	read = func(parent *pmdoc.Node, path string) {
		for index, child := range parent.Children {
			switch child.Type {
			case "paragraph", "heading", "code_block":
				places = append(places, place{child, path, index, len(parent.Children)})
			}
			read(child, path+"/"+child.Type)
		}
	}
	if len(quotes) > 0 {
		read(live, "doc")
	}
	for _, quote := range quotes {
		var holders, among []place
		for _, candidate := range places {
			if quote != "" && strings.Contains(pmdoc.TextContent(candidate.block), quote) {
				holders = append(holders, candidate)
				if withheld[candidate.block] != "" {
					among = append(among, candidate)
				}
			}
		}
		switch {
		case len(holders) == 0:
			counted.none++
		case len(holders) == 1:
			counted.one++
			if len(among) > 0 {
				counted.oneWithheld++
			}
		default:
			counted.several++
			if len(among) > 0 {
				counted.severalWithheld++
			}
		}
		if len(among) > 0 {
			held := among[0]
			liveCopies, nextCopies := copies(held.block)
			t.Logf("real comment place withheld: %s; holders=%d withheld_holders=%d kind=%s type=%s path=%s index=%d siblings=%d runes=%d written_copies_live=%d written_copies_next=%d",
				name, len(holders), len(among), withheld[held.block], held.block.Type, held.path, held.index, held.siblings,
				utf8.RuneCountInString(pmdoc.TextContent(held.block)), liveCopies, nextCopies)
		}
	}
	return counted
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
				occurrences, err = pmdoctest.NearestFirst(finder, row.anchor.Quote, liveMarks[ref].Range.From)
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
