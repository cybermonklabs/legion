//go:build spellingjob

package docs

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The decode-cap rows run again with each spelling slowed by 1 s, and the hold path's rows, each
// slowed past the real H (holdBound), which the Verification times them against. Each slows every
// spelling of the process (pmdoc.SlowSpellingsForTest), so none runs beside another test.

// The two decode-cap rows of c-round-trip, an insert into a document whose live history is within
// a few items of the decode cap, with no room open and with one open, run as an edit request, each
// spelling slowed by 1 s: the write is stored as those rows hold it, and its owner lock, summed over
// every hold, is held at most 250 ms longer than main holds it for the same write
// (SPELLINGJOB_MAIN_HOLDS' decode-cap/closed and decode-cap/open), which the row prints beside it.
func TestJobRowTheDecodeCapRowsSlowed(t *testing.T) {
	// Not parallel: it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records
	// every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
	record := recordJob(t)
	htmlLosses := slices.Repeat([]string{"writer=html shape=not-one-construct"}, nearCapHTML)
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("room open=%t", open), func(t *testing.T) {
			mainHeld := mainHold(t, map[bool]string{false: "decode-cap/closed", true: "decode-cap/open"}[open])
			service, artifactID, logs, registry := craftedService(t)
			inserted := parsed(t, "Inserted.\n").Children[0]
			written := nearCapHistory(t, service, artifactID, insertRoom(t, inserted))
			if open {
				liveTree(t, service, artifactID)
			}
			head := historyHeadOf(t, service, artifactID)
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(time.Second))
			defer restore()
			record.take()
			started := time.Now()
			tries := editRequest(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted.\n"}}, nil)
			took := time.Since(started)
			restore()
			holds, spellings := record.take()
			var spans []string
			for _, hold := range holds {
				spans = append(spans, strconv.FormatInt(hold.end.Sub(hold.start).Milliseconds(), 10))
			}
			printRow("decode-cap-slowed", jobWrite{path: "edit", took: took, holds: holds, spellings: spellings},
				fmt.Sprintf("room_open=%t tries=%d hold_ms_each=%s main_hold_ms=%.1f", open, tries, strings.Join(spans, ","), float64(mainHeld.Microseconds())/1000),
				countsField(spellingEventCounts(t, registry)))
			written.Children = append(written.Children, inserted)
			want, err := pmdoc.Render(written)
			if err != nil {
				t.Fatal(err)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); stored != want {
				t.Fatalf("the version stores %d bytes, want the written tree's rendering, %d", len(stored), len(want))
			}
			if !holdsHTML(liveTree(t, service, artifactID), "~~~") || !holdsHTML(nearCapStoredTree(t, service, artifactID), "~~~") {
				t.Fatal("the room or the history lost the written HTML value")
			}
			requireLossLines(t, logs, "edit", "decode-cap", htmlLosses...)
			requireHistoryKept(t, service, artifactID, head)
			if held := summed(holds); held > mainHeld+250*time.Millisecond {
				t.Fatalf("the insert held its owner lock %s in all, past main's %s for the same write and 250 ms", held, mainHeld)
			}
		})
	}
}

// linkedText is the text text linking to https://u.test under title.
func linkedText(text, title string) *pmdoc.Node {
	return &pmdoc.Node{Type: "text", Text: text, Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}}}
}

// heldDocument is a document whose first choice the reader takes: a title whose first choice reads
// back, a blank empty code block, a title holding a line feed, and a code span whose raw second line
// opens a tilde fence at its first choice, so that block's stored parse differs from the block
// written.
func heldDocument() *pmdoc.Node {
	fenced := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "x "}, {Type: "text", Text: "a\n~~~", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}, {Type: "text", Text: " y"},
	}}
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "see "}, linkedText("x", "a\n# b")}},
		pmdoctest.BlankEmptyCode(),
		{Type: "paragraph", Children: []*pmdoc.Node{linkedText("y", "a\nb")}},
		fenced,
	}}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// heldLine is the one hold-bound line logged for artifactID, its blocks and its passes.
func heldLine(t *testing.T, logs *storetest.LockedLog, artifactID string) (blocks []string, passes string) {
	t.Helper()
	lines := jobLines(logs, holdBoundStopMessage, artifactID)
	if len(lines) != 1 || lossField(lines[0], "cause") != spellingEventHoldBound {
		t.Fatalf("the hold-bound lines of the document are %q, want one with cause=hold-bound", lines)
	}
	named := strings.Trim(lossField(lines[0], "blocks"), `"`)
	if named != "" {
		blocks = strings.Split(named, ",")
	}
	sort.Strings(blocks)
	return blocks, lossField(lines[0], "passes")
}

// differingBlocks is the id of each top-level block of written whose block in stored's parse
// differs from it, sorted.
func differingBlocks(t *testing.T, stored string, written *pmdoc.Node) []string {
	t.Helper()
	back, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatalf("the stored bytes do not read: %v", err)
	}
	if len(back.Children) != len(written.Children) {
		t.Fatalf("the stored bytes read as %d blocks, want %d", len(back.Children), len(written.Children))
	}
	var blocks []string
	for index, block := range written.Children {
		if !back.Children[index].Equal(block) {
			blocks = append(blocks, block.ID())
		}
	}
	sort.Strings(blocks)
	return blocks
}

// heldWrite runs write, a room's settlement or an upload, slowed past the real H, and answers how
// long it took and the series' counts.
func heldWrite(t *testing.T, write func() time.Duration, registry *metrics.Registry) (time.Duration, map[string]int) {
	t.Helper()
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(holdBound + 2*time.Second))
	defer restore()
	took := write()
	restore()
	return took, spellingEventCounts(t, registry)
}

// requireHeld fails unless a write slowed past H that took took was stored after H and within
// afterH after it, its hold counted once with no retry and no deferral; a refused write already
// failed in its write. before is what the write does before it takes its place, which H does not
// count: an upload's parse of its body (parseTime).
func requireHeld(t *testing.T, took, before, afterH time.Duration, counts map[string]int) {
	t.Helper()
	if took < holdBound || took > before+holdBound+afterH {
		t.Fatalf("the write took %s, %s of it before its place, want it stored within %s after H (%s)", took, before, afterH, holdBound)
	}
	if counts[spellingEventHoldBound] != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
		t.Fatalf("the series counts %v, want one stop at the hold bound, no retry and no deferral", counts)
	}
}

// parseTime is how long the write's parse of markdown takes, which an upload makes before it takes
// its place.
func parseTime(t *testing.T, markdown string) time.Duration {
	t.Helper()
	started := time.Now()
	if _, err := pmdoc.ParseForWrite(markdown, nil); err != nil {
		t.Fatal(err)
	}
	return time.Since(started)
}

// A write whose first choice the reader takes, slowed past H, on the upload path and through the
// room: stored within 5 s after H in its first choice, never refused, logged once with
// cause=hold-bound naming each top-level block whose stored parse differs from the written block,
// and counted. Through the room, the room keeps the written tree and the document owes no
// settlement; on the upload path, the answer is the stored bytes and the room holds their parse.
// Its document holds a blank empty code block.
func TestJobRowTheHoldPathTakesTheFirstChoice(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
	record := recordJob(t)
	t.Run("room", func(t *testing.T) {
		service, artifactID, logs, registry := craftedService(t)
		doc := heldDocument()
		seedRoom(t, service, artifactID, "Start.\n", doc)
		record.take()
		took, counts := heldWrite(t, func() time.Duration {
			started := time.Now()
			settleBrowserWrite(t, service, artifactID)
			return time.Since(started)
		}, registry)
		requireHeld(t, took, 0, holdPathBound, counts)
		holds, spellings := record.take()
		stored := latestVersionMarkdown(t, service, artifactID)
		if first := pmdoctest.FirstChoice(t, doc); stored != first {
			t.Fatalf("the settlement versioned %d bytes, want the first choice, %d", len(stored), len(first))
		}
		blocks, passes := heldLine(t, logs, artifactID)
		if want := []string{doc.Children[len(doc.Children)-1].ID()}; !slices.Equal(blocks, want) {
			t.Fatalf("the hold-bound line names %v, want the code span's block alone, %v, whose first choice opens a fence", blocks, want)
		}
		if room := liveTree(t, service, artifactID); !room.EqualWithBlockIDs(doc) {
			t.Fatal("the settlement changed the room's tree, want it kept as written")
		}
		if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owed {
			t.Fatalf("the document owes a settlement: %t (%v), want none", owed, err)
		}
		printRow("hold-path/first-choice", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
			fmt.Sprintf("after_h_ms=%d passes=%s held_blocks=%d", (took-holdBound).Milliseconds(), passes, len(blocks)), countsField(counts))
	})
	t.Run("upload", func(t *testing.T) {
		service, artifactID, logs, registry := craftedService(t)
		markdown := seedlessUpload(t, heldDocument())
		written, err := pmdoc.ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		seedRoom(t, service, artifactID, "Start.\n", nil)
		record.take()
		var answer string
		before := parseTime(t, markdown)
		took, counts := heldWrite(t, func() time.Duration {
			started := time.Now()
			answer = uploadRequest(t, service, artifactID, markdown)
			return time.Since(started)
		}, registry)
		requireHeld(t, took, before, holdPathBound, counts)
		holds, spellings := record.take()
		if first := pmdoctest.FirstChoice(t, written); answer != first {
			t.Fatalf("the upload answered %d bytes, want its tree's first choice, %d", len(answer), len(first))
		}
		back, err := pmdoc.ParseRendering(answer)
		if err != nil {
			t.Fatal(err)
		}
		if room := liveTree(t, service, artifactID); !pmdoc.StripAnchorMarks(room).Equal(back) {
			t.Fatal("the room holds another tree than the parse of the upload's answer")
		}
		blocks, passes := heldLine(t, logs, artifactID)
		if want := differingBlocks(t, answer, written); len(blocks) != len(want) {
			t.Fatalf("the hold-bound line names %v, want each block whose stored parse differs, %v", blocks, want)
		}
		printRow("hold-path/first-choice", jobWrite{path: "upload", took: took, holds: holds, spellings: spellings},
			fmt.Sprintf("after_h_ms=%d passes=%s held_blocks=%d", (took-holdBound).Milliseconds(), passes, len(blocks)), countsField(counts))
	})
}

// A slowed write whose first choice the reader refuses, the 300-node document's, through the room:
// within 5 s after H its stored bytes read, and its line names the paragraph whose candidates took
// their last rungs, after one pass at least.
func TestJobRowTheHoldPathTakesARefusedBlockToItsLastRungs(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
	record := recordJob(t)
	service, artifactID, logs, registry := craftedService(t)
	doc := pmdoctest.CraftedDocument()
	if _, err := pmdoc.ParseForWrite(pmdoctest.FirstChoice(t, doc), nil); err == nil {
		t.Fatal("the reader takes the crafted document's first choice, so it plants no refusal")
	}
	seedRoom(t, service, artifactID, "Start.\n", doc)
	record.take()
	took, counts := heldWrite(t, func() time.Duration {
		started := time.Now()
		settleBrowserWrite(t, service, artifactID)
		return time.Since(started)
	}, registry)
	requireHeld(t, took, 0, holdPathBound, counts)
	holds, spellings := record.take()
	if _, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID)); err != nil {
		t.Fatalf("the stored bytes do not read: %v", err)
	}
	blocks, passes := heldLine(t, logs, artifactID)
	if !slices.Contains(blocks, doc.Children[0].ID()) || passes == "0" {
		t.Fatalf("the hold-bound line names %v after %s passes, want the crafted paragraph after a pass", blocks, passes)
	}
	printRow("hold-path/refused-first-choice", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
		fmt.Sprintf("after_h_ms=%d passes=%s held_blocks=%d", (took-holdBound).Milliseconds(), passes, len(blocks)), countsField(counts))
}

// plantZeroSizedTask appends to artifactID's room a plan task whose size is 0 minutes, written into
// the room's document as a crafted client writes it (pmdoc.Update refuses it): a count a stored
// document may keep but no write may set, which the hold path's parse, judging the stored bytes
// against no document, refuses on every pass.
func plantZeroSizedTask(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), "zero-sized", 0) })
	})
	if err != nil {
		t.Fatalf("plant the zero-sized task: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
}

// A slowed write holding a block that no rendering of the hold path lets the reader take
// (plantZeroSizedTask): the room's settlement stores what the release before versions for the tree
// (pmdoc.BaseBytes), names every top-level block held, and is counted.
func TestJobRowTheHoldPathAnswersAsTheReleaseBeforeForAnUnreadableBlock(t *testing.T) {
	// Not parallel: it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records
	// every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
	record := recordJob(t)
	service, artifactID, logs, registry := craftedService(t)
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "see "}, linkedText("x", "a\nb")}},
	}}
	pmdoc.EnsureBlockIDs(doc)
	seedRoom(t, service, artifactID, "Start.\n", doc)
	plantZeroSizedTask(t, service, artifactID)
	written := liveTree(t, service, artifactID)
	record.take()
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(holdBound + 2*time.Second))
	defer restore()
	started := time.Now()
	settleBrowserWrite(t, service, artifactID)
	took := time.Since(started)
	restore()
	holds, spellings := record.take()
	var held []string
	for _, s := range spellings {
		if s.spelling.Held != nil {
			held = append(held, fmt.Sprintf("%d/%d", len(s.spelling.Held.Blocks), s.spelling.Held.Passes))
		}
	}
	counts := spellingEventCounts(t, registry)
	printRow("hold-path/unreadable", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
		fmt.Sprintf("after_h_ms=%d held_blocks_and_passes=%s versions=%d", (took-holdBound).Milliseconds(), strings.Join(held, ","), latestVersionNumber(t, service, artifactID)), countsField(counts))
	if took < holdBound || took > holdBound+holdPathBound || counts[spellingEventHoldBound] != 1 {
		t.Fatalf("the write took %s and the series counts %v, want it stored within %s after H with one stop at the hold bound", took, counts, holdPathBound)
	}
	blocks, _ := heldLine(t, logs, artifactID)
	base, err := pmdoc.BaseBytes(written)
	if err != nil {
		t.Fatal(err)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
		t.Fatalf("the settlement versioned %q, want the release before's bytes %q", stored, base)
	}
	if len(blocks) != len(written.Children) {
		t.Fatalf("the hold-bound line names %v, want every top-level block, as the release before's outcome does", blocks)
	}
}

// plantedText is the text of the planted paragraph a near-bound row's document holds
// (plantedNearBound), whose readings pmdoc.PlantHoldRefusalForTest refuses.
const plantedText = "Planted."

// plantedNearBound is the near-bound crafted document of crafted paragraphs
// (pmdoctest.NearBoundDocument) with the planted paragraph after its last block, its block ids
// stamped: a plain paragraph, which no write's spelling reads otherwise until a test plants its
// refusal.
func plantedNearBound(t *testing.T, crafted int) *pmdoc.Node {
	t.Helper()
	doc := pmdoctest.NearBoundDocument(t, crafted)
	doc.Children = append(doc.Children, plainParagraph(plantedText))
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// plantedUpload is doc's seedless upload (seedlessUpload), holding its planted paragraph.
func plantedUpload(t *testing.T, doc *pmdoc.Node) string {
	t.Helper()
	markdown := seedlessUpload(t, doc)
	if !strings.HasSuffix(markdown, "\n\n"+plantedText+"\n") {
		t.Fatal("the upload leaves out the planted paragraph")
	}
	return markdown
}

// withPlantedRefusal is write with the hold path's readings of a document holding the planted
// paragraph refused (pmdoc.PlantHoldRefusalForTest): its first readings, or every one where
// readings is negative, at that paragraph's line where namesLine says, and at none otherwise.
func withPlantedRefusal(write func() time.Duration, readings int, namesLine bool) func() time.Duration {
	return func() time.Duration {
		defer pmdoc.PlantHoldRefusalForTest(plantedText, readings, namesLine)()
		return write()
	}
}

// The near-bound crafted documents of 25 and 40 paragraphs, each with a blank empty code block,
// slowed past H through an upload and a room edit, once on the normal path and once with both of
// the hold path's passes forced. Each document is first written unslowed into a room under the
// raised H (referenceRoomWrite), and each slowed write of it is stored after H with at most its
// document's ratio (slowedRatios) times that reference write's time after H, logs cause=hold-bound,
// and is counted. Both passes run where the first choice and the first pass's rendering are
// refused: each document holds a planted paragraph (plantedNearBound), and the forced write's
// first two readings are refused at its line (withPlantedRefusal), on the upload path as through
// the room, so the first pass takes the nearest block before it that holds a candidate, the second
// every candidate, and the third reading stores. The documents are near the byte bound at any
// size, so the row runs at its full size in the pod too.
func TestJobRowTheNearBoundDocumentsSlowedPastH(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to, and
	// plants a refusal of the process's hold path (pmdoc.PlantHoldRefusalForTest).
	record := recordJob(t)
	// held runs setUp's write slowed past H, its passes forced where forced says, and holds its work
	// after H to ratio times reference. before is the write's work before its place.
	held := func(t *testing.T, name, path string, forced bool, ratio float64, reference, before time.Duration, setUp func() (artifactID string, logs *storetest.LockedLog, registry *metrics.Registry, write func() time.Duration)) {
		t.Helper()
		if reference == 0 {
			t.Fatal("the document has no reference write to judge the slowed write by")
		}
		artifactID, logs, registry, write := setUp()
		if forced {
			write = withPlantedRefusal(write, 2, true)
		}
		record.take()
		took, counts := heldWrite(t, write, registry)
		holds, spellings := record.take()
		_, passes := heldLine(t, logs, artifactID)
		afterH, bound := took-before-holdBound, time.Duration(ratio*float64(reference))
		printRow("hold-path/near-bound", jobWrite{path: path, took: took, holds: holds, spellings: spellings}, name,
			fmt.Sprintf("before_ms=%d passes=%s %s after_h_ms=%d ratio=%.3f ratio_bound=%.3f bound_ms=%d", before.Milliseconds(), passes,
				referenceFields(reference), afterH.Milliseconds(), float64(afterH)/float64(reference), ratio, bound.Milliseconds()), countsField(counts))
		requireHeld(t, took, before, bound, counts)
		if forced && passes != "2" {
			t.Fatalf("the forced write took %s passes, want both", passes)
		}
	}
	for _, crafted := range []int{25, 40} {
		doc := plantedNearBound(t, crafted)
		ratio := slowedRatios[crafted]
		var reference time.Duration
		t.Run(fmt.Sprintf("crafted=%d reference", crafted), func(t *testing.T) {
			record.take()
			took := referenceRoomWrite(t, doc)
			holds, spellings := record.take()
			printRow("hold-path/near-bound-reference", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
				fmt.Sprintf("crafted=%d %s", crafted, referenceFields(took)))
			reference = took
		})
		for _, forced := range []bool{false, true} {
			name := fmt.Sprintf("crafted=%d forced=%t", crafted, forced)
			t.Run(name+"/room", func(t *testing.T) {
				held(t, name, "room", forced, ratio, reference, 0, func() (string, *storetest.LockedLog, *metrics.Registry, func() time.Duration) {
					service, artifactID, logs, registry := craftedService(t)
					seedRoom(t, service, artifactID, "Start.\n", doc)
					return artifactID, logs, registry, func() time.Duration {
						started := time.Now()
						settleBrowserWrite(t, service, artifactID)
						return time.Since(started)
					}
				})
			})
			t.Run(name+"/upload", func(t *testing.T) {
				markdown := plantedUpload(t, doc)
				held(t, name, "upload", forced, ratio, reference, parseTime(t, markdown), func() (string, *storetest.LockedLog, *metrics.Registry, func() time.Duration) {
					service, artifactID, logs, registry := craftedService(t)
					seedRoom(t, service, artifactID, "Start.\n", nil)
					return artifactID, logs, registry, func() time.Duration {
						started := time.Now()
						uploadRequest(t, service, artifactID, markdown)
						return time.Since(started)
					}
				})
			})
		}
	}
}

// uploadAnswer is uploadRequest's upload of markdown, answering the refusal its last try met
// rather than failing on it.
func uploadAnswer(t *testing.T, service *Service, artifactID, markdown string) (string, error) {
	t.Helper()
	var answer string
	var tryErr error
	err := service.SpellingTries(context.Background(), func(ctx context.Context) {
		service.SpellUploadBeforeLock(ctx, artifactID, markdown, false)
	}, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if answer, err = service.ReplaceText(joined, artifactID, markdown, spellRunAuthor, nil); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}()
	})
	if err != nil {
		t.Fatalf("the upload request ended with %v, want its tries run", err)
	}
	return answer, tryErr
}

// The near-bound crafted documents of 25 and 40 paragraphs, each holding a planted paragraph that
// no rendering of the hold path lets the reader take (every reading refused, withPlantedRefusal),
// slowed past H through a room edit and an upload: once on the normal path, the refusal naming no
// line, as the refusal of an id two blocks name does, so one pass takes every candidate before the
// hold path ends, and once with both passes forced, the refusal naming the paragraph's line. The
// hold path ends in the release before's outcome (pmdoc.HeldSpelling.Base), and each line prints
// its work after H, the same Job's unslowed reference room write of the document under the raised
// H (referenceRoomWrite), their ratio, and the document's ratio (slowedRatios) it is judged by.
// The room's settlement stores the release before's bytes with no read-back (pmdoc.BaseBytes),
// names every top-level block held, logs cause=hold-bound once and is counted. The upload is
// answered as the release before answers it (pmdoc.BaseOutcome): stored in its bytes, named and
// counted as the room's, or refused in its words, which stores, logs and counts nothing.
func TestJobRowTheNearBoundDocumentsWithAnUnreadableBlockSlowedPastH(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), slows every spelling of it and plants a refusal of
	// its hold path (pmdoc.PlantHoldRefusalForTest).
	record := recordJob(t)
	// fields are the line's fields of a write that took took, before of it before its place,
	// judged by ratio times reference.
	fields := func(outcome string, took, before, reference time.Duration, ratio float64, blocks int) string {
		afterH, bound := took-before-holdBound, time.Duration(ratio*float64(reference))
		return fmt.Sprintf("outcome=%s before_ms=%d %s after_h_ms=%d ratio=%.3f ratio_bound=%.3f bound_ms=%d held_blocks=%d", outcome, before.Milliseconds(),
			referenceFields(reference), afterH.Milliseconds(), float64(afterH)/float64(reference), ratio, bound.Milliseconds(), blocks)
	}
	// requireAsBase fails unless each spelling the hold path held of the write's kept spellings is
	// the release before's outcome, and one is.
	requireAsBase := func(t *testing.T, spellings []jobSpelling) {
		t.Helper()
		based := 0
		for _, s := range spellings {
			switch held := s.spelling.Held; {
			case held != nil && !held.Base:
				t.Fatalf("the write kept a spelling held as %+v, want the release before's outcome", held)
			case held != nil:
				based++
			}
		}
		if based == 0 {
			t.Fatal("the write kept no spelling the hold path held as the release before's outcome")
		}
	}
	for _, crafted := range []int{25, 40} {
		doc := plantedNearBound(t, crafted)
		ratio := slowedRatios[crafted]
		var reference time.Duration
		t.Run(fmt.Sprintf("crafted=%d reference", crafted), func(t *testing.T) {
			record.take()
			took := referenceRoomWrite(t, doc)
			holds, spellings := record.take()
			printRow("hold-path/unreadable-near-bound-reference", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
				fmt.Sprintf("crafted=%d %s", crafted, referenceFields(took)))
			reference = took
		})
		for _, forced := range []bool{false, true} {
			name := fmt.Sprintf("crafted=%d forced=%t", crafted, forced)
			t.Run(name+"/room", func(t *testing.T) {
				if reference == 0 {
					t.Fatal("the document has no reference write to judge the slowed write by")
				}
				service, artifactID, logs, registry := craftedService(t)
				seedRoom(t, service, artifactID, "Start.\n", doc)
				written := liveTree(t, service, artifactID)
				base, err := pmdoc.BaseBytes(written)
				if err != nil {
					t.Fatal(err)
				}
				record.take()
				took, counts := heldWrite(t, withPlantedRefusal(func() time.Duration {
					started := time.Now()
					settleBrowserWrite(t, service, artifactID)
					return time.Since(started)
				}, -1, forced), registry)
				holds, spellings := record.take()
				blocks, _ := heldLine(t, logs, artifactID)
				printRow("hold-path/unreadable-near-bound", jobWrite{path: "room", took: took, holds: holds, spellings: spellings}, name,
					fields("base-bytes", took, 0, reference, ratio, len(blocks)), countsField(counts))
				requireHeld(t, took, 0, time.Duration(ratio*float64(reference)), counts)
				requireAsBase(t, spellings)
				if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
					t.Fatalf("the settlement versioned %d bytes, want the release before's bytes, %d", len(stored), len(base))
				}
				if len(blocks) != len(written.Children) {
					t.Fatalf("the hold-bound line names %d blocks, want every top-level block, %d", len(blocks), len(written.Children))
				}
			})
			t.Run(name+"/upload", func(t *testing.T) {
				if reference == 0 {
					t.Fatal("the document has no reference write to judge the slowed write by")
				}
				markdown := plantedUpload(t, doc)
				written, err := pmdoc.ParseForWrite(markdown, nil)
				if err != nil {
					t.Fatal(err)
				}
				base, baseErr := pmdoc.BaseOutcome(written)
				before := parseTime(t, markdown)
				service, artifactID, logs, registry := craftedService(t)
				seedRoom(t, service, artifactID, "Start.\n", nil)
				number := latestVersionNumber(t, service, artifactID)
				record.take()
				var answer string
				var refusal error
				took, counts := heldWrite(t, withPlantedRefusal(func() time.Duration {
					started := time.Now()
					answer, refusal = uploadAnswer(t, service, artifactID, markdown)
					return time.Since(started)
				}, -1, forced), registry)
				holds, spellings := record.take()
				bound := time.Duration(ratio * float64(reference))
				if baseErr != nil {
					printRow("hold-path/unreadable-near-bound", jobWrite{path: "upload", took: took, holds: holds, spellings: spellings}, name,
						fields("base-refusal", took, before, reference, ratio, 0), countsField(counts))
					// The upload's answer is the release before's refusal in its words after the
					// write's own refusal (renderTreeError), which keeps no kind of it.
					if refusal == nil || !strings.HasSuffix(refusal.Error(), baseErr.Error()) {
						t.Fatalf("the upload answered %v, want the release before's refusal %v", refusal, baseErr)
					}
					if refusal == nil || took < holdBound || took > before+holdBound+bound {
						t.Fatalf("the upload took %s, %s of it before its place, and answered %v, want the release before's refusal within %s after H (%s)", took, before, refusal, bound, holdBound)
					}
					if lines := jobLines(logs, holdBoundStopMessage, artifactID); len(lines) != 0 || counts[spellingEventHoldBound] != 0 || latestVersionNumber(t, service, artifactID) != number {
						t.Fatalf("the refused upload logged %q, counted %v and left version %d, want nothing stored, logged or counted", lines, counts, latestVersionNumber(t, service, artifactID))
					}
					return
				}
				blocks, _ := heldLine(t, logs, artifactID)
				printRow("hold-path/unreadable-near-bound", jobWrite{path: "upload", took: took, holds: holds, spellings: spellings}, name,
					fields("base-bytes", took, before, reference, ratio, len(blocks)), countsField(counts))
				if refusal != nil {
					t.Fatalf("the upload answered %v, want the release before's bytes stored", refusal)
				}
				requireHeld(t, took, before, bound, counts)
				requireAsBase(t, spellings)
				if answer != base {
					t.Fatalf("the upload answered %d bytes, want the release before's bytes, %d", len(answer), len(base))
				}
				if len(blocks) != len(written.Children) {
					t.Fatalf("the hold-bound line names %d blocks, want every top-level block, %d", len(blocks), len(written.Children))
				}
			})
		}
	}
}
