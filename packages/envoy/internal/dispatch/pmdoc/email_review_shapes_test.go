package pmdoc

// The email-address shapes of the round 6 deep review of PR #4369 (INFRA-4224, finding 1), drawn by
// reviewshapes at seed 4369 and bound 20,000. Main f9968659 stores 19,955 of the shapes;
// TestWriteStoresEveryReviewShapeMainStores holds the write to every one main stores.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes"
)

// writeReviewShapes writes each shape to path as one JSON object a line, the rows main's verdicts
// were taken on (reviewshapes.MainRefuses): i, container, markdown and main_stored.
func writeReviewShapes(t *testing.T, path string, shapes []reviewshapes.Shape, mainRefuses map[int]bool) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	out := json.NewEncoder(file)
	out.SetEscapeHTML(false)
	for index, shape := range shapes {
		row := struct {
			I          int    `json:"i"`
			Container  string `json:"container"`
			Markdown   string `json:"markdown"`
			MainStored bool   `json:"main_stored"`
		}{index, shape.Container, shape.Markdown, !mainRefuses[index]}
		if err := out.Encode(row); err != nil {
			file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// checkedReviewShapes is the shapes the deep review's generator draws (reviewshapes.Shapes), held
// to the digest of the shapes main's verdicts were taken on (reviewshapes.SHA256).
func checkedReviewShapes(t *testing.T) []reviewshapes.Shape {
	t.Helper()
	shapes := reviewshapes.Shapes()
	sum := sha256.New()
	for _, shape := range shapes {
		sum.Write([]byte(shape.Markdown))
		sum.Write([]byte{0})
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != reviewshapes.SHA256 {
		t.Fatalf("the generator draws shapes with sha256 %s, not %s: main's verdicts no longer name these shapes", got, reviewshapes.SHA256)
	}
	return shapes
}

// R4 (INFRA-4224) stores every text the base stores. The deep review's generator
// (reviewshapes.Shapes) draws 20,000 shapes, and for each of the 19,955 main f9968659 stores (all
// but reviewshapes.MainRefuses), a write of it (ParseWritten, through parseWritten, which also answers
// the tier of the fallback that gave the tree) is not refused, and the text it stores reads back
// as the tree it stores: under the rule, or, for a tree of the fallback's last tier
// (baseStoredTier), whose text the rule reads as another tree, under the base reader, as main
// reads it. The log counts the shapes each tier stored.
//
// With PMDOC_REVIEW_SHAPES_FULL=1 it also checks what the review checked of each stored shape: a
// second write of the stored text, over the stored tree, stores the same tree and text, and, in
// the subtest "engine", which exists in this mode alone, the browser editor's engine reads the
// stored text as Go's rule reads it, which is the stored tree but in the last tier; that subtest
// reads its answers from the file PMDOC_GENERATED_ENGINE_ANSWERS names and skips without it
// (generatedEngineReadings). A text of the last tier the rule reads as another tree may be stored
// as that tree by a second write, as TestTheFallbacksLastTierIsAFixedPoint holds: where it is,
// that tree reads back as itself without the fallback, a third write keeps its text, and the log
// names the shape. With
// PMDOC_REVIEW_SHAPES_OUT=<path> it writes every shape to path (writeReviewShapes), the file main's
// verdicts are taken on. Every failure is counted; the first few are shown.
func TestWriteStoresEveryReviewShapeMainStores(t *testing.T) {
	const shown = 40
	began := time.Now()
	shapes := checkedReviewShapes(t)
	mainRefuses := make(map[int]bool, len(reviewshapes.MainRefuses))
	for _, index := range reviewshapes.MainRefuses {
		mainRefuses[index] = true
	}
	if path := os.Getenv("PMDOC_REVIEW_SHAPES_OUT"); path != "" {
		writeReviewShapes(t, path, shapes, mainRefuses)
	}
	full := os.Getenv("PMDOC_REVIEW_SHAPES_FULL") != ""
	failures := 0
	fail := func(t *testing.T, format string, args ...any) {
		t.Helper()
		if failures++; failures <= shown {
			t.Errorf(format, args...)
		}
	}
	// A shape the write stored, in the full mode: where it was drawn, the tree stored, the text
	// stored and its read-back, and the tier that gave the tree.
	type stored struct {
		index int
		tree  *Node
		read  WrittenReadBack
		tier  fallbackTier
	}
	var kept []stored
	var mainStores, refused, misread int
	var tiers [baseStoredTier + 1]int
	for index, shape := range shapes {
		if mainRefuses[index] {
			continue
		}
		mainStores++
		tree, read, tier, err := parseWritten(shape.Markdown, nil)
		if err != nil {
			refused++
			fail(t, "shape %d in %s: main stores %q, and a write of it is refused: %v", index, shape.Container, shape.Markdown, err)
			continue
		}
		tiers[tier]++
		if tier == baseStoredTier {
			if base, err := parseRenderingAsBase(read.Markdown); err != nil || !readsBackAsWritten(tree, base) {
				misread++
				fail(t, "shape %d: a write of %q stores %q through the last tier, which the base reads back as %s (%v), not as the stored tree %s", index, shape.Markdown, read.Markdown, inlineSummaries(base), err, inlineSummaries(tree))
			}
		} else if !read.Tree.Equal(tree) {
			misread++
			fail(t, "shape %d: a write of %q stores %q through tier %d, which Go reads back as %s, not as the stored tree %s", index, shape.Markdown, read.Markdown, tier, inlineSummaries(read.Tree), inlineSummaries(tree))
		}
		if full {
			kept = append(kept, stored{index, tree, read, tier})
		}
	}
	headStores := mainStores - refused
	t.Logf("main stores %d of %d shapes; the write stores %d and refuses %d, %d stored as parsed, %d through the base's links, %d through the base's reading and %d through the base's stored text; %d read back otherwise; in %v",
		mainStores, len(shapes), headStores, refused, tiers[noFallback], tiers[baseLinksTier], tiers[baseReadingTier], tiers[baseStoredTier], misread, time.Since(began))
	if full {
		rewritten, settled := 0, 0
		texts := make([]string, len(kept))
		for at, shape := range kept {
			texts[at] = shape.read.Markdown
			again, readAgain, againTier, err := parseWritten(shape.read.Markdown, shape.tree)
			if err == nil && again.Equal(shape.tree) && readAgain.Markdown == shape.read.Markdown {
				continue
			}
			if err == nil && shape.tier == baseStoredTier && againTier == noFallback && readAgain.Tree.Equal(again) {
				if _, third, _, err := parseWritten(readAgain.Markdown, again); err == nil && third.Markdown == readAgain.Markdown {
					settled++
					t.Logf("shape %d: %q is stored as %q through the last tier, which a second write stores as %q, the rule's reading %s, and a third write keeps", shape.index, shapes[shape.index].Markdown, shape.read.Markdown, readAgain.Markdown, inlineSummaries(again))
					continue
				}
			}
			rewritten++
			fail(t, "shape %d: %q is stored as %q through tier %d, which a second write stores as %q through tier %d (%v)", shape.index, shapes[shape.index].Markdown, shape.read.Markdown, shape.tier, readAgain.Markdown, againTier, err)
		}
		t.Logf("of the %d stored, a second write stores %d otherwise, and %d through the last tier settle on a second write; in %v", len(kept), rewritten, settled, time.Since(began))
		t.Run("engine", func(t *testing.T) {
			engineDiffers := 0
			for at, engine := range generatedEngineReadings(t, texts) {
				shape := kept[at]
				want := shape.tree
				if shape.tier == baseStoredTier {
					want = shape.read.Tree
				}
				if engine == nil || !withoutBlockIDs(engine).Equal(withoutBlockIDs(want)) {
					engineDiffers++
					fail(t, "shape %d: the engine reads the stored %q as %s, and Go as %s", shape.index, shape.read.Markdown, inlineSummaries(engine), inlineSummaries(want))
				}
			}
			t.Logf("the engine reads %d of the %d stored texts otherwise than Go; in %v", engineDiffers, len(kept), time.Since(began))
		})
	}
	if failures > shown {
		t.Errorf("%d failures, the first %d shown", failures, shown)
	}
}

// The fallback changes nothing but links in a text the base refuses (R1). Of the 86 shapes main
// e4584fae refused, of which main f9968659 still refuses the 45 of reviewshapes.MainRefuses, most
// read back otherwise in a way the base reads the same: emphasis beside an address read back with
// its delimiters as text, or without its emphasis.
// The live path's second tier took the base's reading of the rendering for the tree, so the
// fallback of the rule's tree (FallBackEmailLinks of Parse) and an edit inserting the shape after
// a paragraph (FallBackMisreadWrite) stored 46 of the 62 Parse reads with text no one wrote,
// `_$}@e.co_` as `*$}@e.co*` among them, and one more, shape 2140, without the emphasis on its
// `*#*`, where main refuses the edit. For each shape Parse reads, the tree the live path answers,
// the tree an upload stores (ParseWritten) and the tree each edit stores (shapeEdits, with the base
// reader's reading of its markdown beside it), where it is not refused, is the rule's tree but for
// its links: the same blocks, text, marks and attributes (differsInLinksAlone). An edit of such a
// text stores what an upload of the edited document's text stores, so one an upload refuses is
// refused.
func TestTheFallbackChangesOnlyLinksOfAReviewShapeMainRefuses(t *testing.T) {
	shapes := reviewshapes.Shapes()
	read, uploads, refused := 0, 0, map[string]int{}
	for _, index := range reviewshapes.MainRefuses {
		markdown := shapes[index].Markdown
		doc, err := Parse(markdown)
		if err != nil {
			continue
		}
		read++
		live, _, err := FallBackEmailLinks(doc)
		if err != nil {
			t.Errorf("shape %d: FallBackEmailLinks(Parse(%q)): %v", index, markdown, err)
		} else if !differsInLinksAlone(doc, live) {
			t.Errorf("shape %d: the fallback of Parse(%q) = %s, which differs from %s in more than its links", index, markdown, inlineSummaries(live), inlineSummaries(doc))
		}
		if uploaded, err := ParseForWrite(markdown, nil); err == nil {
			uploads++
			if !differsInLinksAlone(doc, uploaded) {
				t.Errorf("shape %d: an upload of %q stores %s, which differs from %s in more than its links", index, markdown, inlineSummaries(uploaded), inlineSummaries(doc))
			}
		}
		for _, edit := range shapeEdits {
			edited, rejection, err := edit.of(markdown, false)
			if err != nil || rejection != "" {
				refused[edit.name]++
				continue
			}
			stored, err := FallBackMisreadWrite(edited.before, edited.after, edited.written)
			if err != nil {
				refused[edited.name]++
				continue
			}
			if !differsInLinksAlone(edited.after, stored) {
				t.Errorf("shape %d: %s of %q stores %s, which differs from %s in more than its links", index, edited.name, markdown, inlineSummaries(stored), inlineSummaries(edited.after))
			}
			_, uploaded, err := ParseWritten(edited.upload, nil)
			if rendering := mustRender(t, stored); err != nil || rendering != uploaded.Markdown {
				t.Errorf("shape %d: %s of %q stores %q, where an upload of the same text stores %q (%v)", index, edited.name, markdown, rendering, uploaded.Markdown, err)
			}
		}
	}
	t.Logf("Parse reads %d of the %d shapes main refuses; an upload stores %d, and the edits refuse %v", read, len(reviewshapes.MainRefuses), uploads, refused)
}
