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

// The near-bound crafted documents of 25 and 40 paragraphs, each with a blank empty code block,
// slowed past H through an upload and a room edit, once on the normal path and once with both of
// the hold path's passes forced. Each document is first written unslowed into a room under the
// raised H (referenceRoomWrite), and each slowed write of it is stored after H with at most its
// document's ratio (slowedRatios) times that reference write's time after H, logs cause=hold-bound,
// and is counted. Both passes run where the first choice and the first pass's rendering are
// refused: the 300-node paragraph's first choice is, and a planted unreadable block
// (plantZeroSizedTask) keeps every rendering refused, so a document holding one forces both. The
// documents are near the byte bound at any size, so the row runs at its full size in the pod too.
func TestJobRowTheNearBoundDocumentsSlowedPastH(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
	record := recordJob(t)
	// held runs setUp's write slowed past H and holds its work after H to ratio times reference.
	// before is the write's work before its place.
	held := func(t *testing.T, name, path string, ratio float64, reference, before time.Duration, setUp func() (artifactID string, logs *storetest.LockedLog, registry *metrics.Registry, write func() time.Duration)) {
		t.Helper()
		if reference == 0 {
			t.Fatal("the document has no reference write to judge the slowed write by")
		}
		artifactID, logs, registry, write := setUp()
		record.take()
		took, counts := heldWrite(t, write, registry)
		holds, spellings := record.take()
		_, passes := heldLine(t, logs, artifactID)
		afterH, bound := took-before-holdBound, time.Duration(ratio*float64(reference))
		printRow("hold-path/near-bound", jobWrite{path: path, took: took, holds: holds, spellings: spellings}, name,
			fmt.Sprintf("before_ms=%d passes=%s %s after_h_ms=%d ratio=%.3f ratio_bound=%.3f bound_ms=%d", before.Milliseconds(), passes,
				referenceFields(reference), afterH.Milliseconds(), float64(afterH)/float64(reference), ratio, bound.Milliseconds()), countsField(counts))
		requireHeld(t, took, before, bound, counts)
	}
	for _, crafted := range []int{25, 40} {
		doc := pmdoctest.NearBoundDocument(t, crafted)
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
				held(t, name, "room", ratio, reference, 0, func() (string, *storetest.LockedLog, *metrics.Registry, func() time.Duration) {
					service, artifactID, logs, registry := craftedService(t)
					seedRoom(t, service, artifactID, "Start.\n", doc)
					if forced {
						plantZeroSizedTask(t, service, artifactID)
					}
					return artifactID, logs, registry, func() time.Duration {
						started := time.Now()
						settleBrowserWrite(t, service, artifactID)
						return time.Since(started)
					}
				})
			})
			if forced {
				continue
			}
			t.Run(name+"/upload", func(t *testing.T) {
				markdown := seedlessUpload(t, doc)
				held(t, name, "upload", ratio, reference, parseTime(t, markdown), func() (string, *storetest.LockedLog, *metrics.Registry, func() time.Duration) {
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
