//go:build spellingjob

package docs

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The crafted writes of c-round-trip's Job rows: the paragraph of 300 nodes whose spellings
// conflict, the near-bound document holding as many of them as it takes for the work to reach the
// bound, the 47 copies, the 1,000 titled links, and the near-bound document past the byte bound.
// Each is written once as an upload of its markdown with its candidates in spellings that seed
// nothing (seedlessUpload) and once into the room, whose settlement is timed from its start to its
// commit, the settle delay not counted.
//
// The upload halves of the crafted paragraph's rows do not assert the stop at the work bound. A
// parse cannot carry the shapes that make the work: measured at the head in the issue pod
// (GOMAXPROCS=2), the 300-node document spelled with no bound reads back with 61 of its 96 HTML
// values as text, since no markdown spells them, and its upload, every title in single quotes,
// which seeds nothing, spells from its first choice to a work of 134,961 against a bound of 761,520
// in 84 ms, unstopped. The same titles in single quotes with raw line feeds break the paragraph
// (119 titles read as 7). So those upload halves record their work and bound, and the room halves,
// whose trees hold those shapes, assert the stop. The writes whose work stays within the bound
// assert no stop.

// craftedService is a service whose lines go to its log, its spelling events counted, no
// settlement armed but the ones a row runs, and its rooms resident for the row's run, as a typing
// browser's connection keeps them (holdRoomsResident): the rows' typists write into rooms with no
// connection.
func craftedService(t *testing.T) (*Service, string, *storetest.LockedLog, *metrics.Registry) {
	t.Helper()
	service, artifactID, logs := roundTripService(t)
	holdRoomsResident(t, service)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	return service, artifactID, logs, registry
}

// workBoundService is craftedService whose places' deadline is raisedH: a work-bound row's write is
// judged against H itself, and a build whose work bound does not stop the write runs on past H
// until that deadline rather than taking the hold path at H.
func workBoundService(t *testing.T) (*Service, string, *storetest.LockedLog, *metrics.Registry) {
	t.Helper()
	service, artifactID, logs, registry := craftedService(t)
	service.places = newSpellPlaces(spellPlaceCapacity(), raisedH, time.Now)
	return service, artifactID, logs, registry
}

// uploadWrite uploads markdown over a document holding "Start.", as the upload route does, and
// answers the write, timed from the request's start to its commit, and its answer. The settlement
// after it versions the upload's rendering.
func uploadWrite(t *testing.T, service *Service, record *jobRecord, artifactID, markdown string) (jobWrite, string) {
	t.Helper()
	seedRoom(t, service, artifactID, "Start.\n", nil)
	record.take()
	started := time.Now()
	answer := uploadRequest(t, service, artifactID, markdown)
	took := time.Since(started)
	holds, spellings := record.take()
	settleBrowserWrite(t, service, artifactID)
	return jobWrite{path: "upload", took: took, holds: holds, spellings: spellings}, answer
}

// roomWrite writes tree into the room of a document holding "Start." as a browser does, and
// answers its settlement, timed from its start to the commit of the version holding the write,
// every spelling made included. A settlement that versions nothing is followed by the next, up to
// three, so the line records how many it took (requireOneSettlement).
func roomWrite(t *testing.T, service *Service, record *jobRecord, artifactID string, tree *pmdoc.Node) jobWrite {
	t.Helper()
	seedRoom(t, service, artifactID, "Start.\n", tree)
	before := latestVersionNumber(t, service, artifactID)
	record.take()
	started := time.Now()
	settlements := 0
	for settlements < 3 && latestVersionNumber(t, service, artifactID) == before {
		settleBrowserWrite(t, service, artifactID)
		settlements++
	}
	took := time.Since(started)
	holds, spellings := record.take()
	return jobWrite{path: "room", took: took, holds: holds, spellings: spellings, settlements: settlements}
}

// requireOneSettlement fails unless the room write's first settlement versioned it: R4 defers a
// settlement after its repair only where an edit landed after that repair, and none did.
func requireOneSettlement(t *testing.T, w jobWrite) {
	t.Helper()
	if w.settlements != 1 {
		t.Fatalf("the room write took %d settlements to version, want its first to version the repaired read", w.settlements)
	}
}

// workStop is what a row asserts of the work bound's stop on one write, beyond what every write
// holds (requireCraftedWrite): nothing (anyStop), that the bound stopped the write's spelling
// (mustStop), or that it stopped none of the write's spellings (noStop).
type workStop int

const (
	anyStop workStop = iota
	mustStop
	noStop
)

// craftedCheck is what requireCraftedWrite holds of one write.
type craftedCheck struct {
	// written is the tree the write wrote: the room's, or the write's parse of the upload.
	written *pmdoc.Node
	// answer is the upload's answer, "" for a room write.
	answer string
	// stop is what the row asserts of the work bound's stop.
	stop workStop
	// named is the stored markdown the test's own spelling of written gives, "" for none.
	named string
}

// requireCraftedWrite holds a crafted write: stored, under the raised H (workBoundService), by no
// hold, within the byte bound and never in the base's spelling, its answer the stored bytes, the
// room's tree the parse of the stored bytes, each work-bound line naming a node one of the write's
// spellings reports the stop cut (pmdoc.Loss.Cut), by its writer, shape and block, whatever cause
// the byte fit gave it, or no node where none of the write's spellings cut one (a stop at the final
// whole reading), the series counting each stop, each spelling the bound did not stop within its
// bound, the stop or its absence where the row asserts one (craftedCheck.stop), each top-level
// block no line names reading back as written, and where named is given the stored bytes the
// test's own spelling. It prints the write's line, its time and node among its fields, extra too,
// whether or not the write holds.
func requireCraftedWrite(t *testing.T, service *Service, artifactID string, logs *storetest.LockedLog, registry *metrics.Registry, w jobWrite, check craftedCheck, row string, extra ...string) {
	t.Helper()
	stored := latestVersionMarkdown(t, service, artifactID)
	path := map[string]string{"upload": "upload", "room": pathSettlement}[w.path]
	var stops []string
	for _, line := range jobLines(logs, workBoundStopMessage, artifactID) {
		if strings.Contains(line, " path="+path+" ") {
			stops = append(stops, line)
		}
	}
	counts := eventCountsOf(t, registry)
	defer printRow(row, w, append([]string{fmt.Sprintf("stored_bytes=%d work_bound_lines=%d h_ms=%d", len(stored), len(stops), service.places.hold.Milliseconds()), countsField(counts), lossCauses(w)}, extra...)...)
	if w.held() {
		t.Fatalf("the %s took %s and the hold bound stored it, want it stored by the work bound or unstopped under the raised H (%s)", w.path, w.took, service.places.hold)
	}
	if len(stored) > pmdoc.MaxDocumentBytes {
		t.Fatalf("the %s stored %d bytes, past the byte bound", w.path, len(stored))
	}
	if base, err := pmdoc.BaseBytes(check.written); err == nil && base == stored {
		t.Fatalf("the %s stored the base's spelling", w.path)
	}
	if check.answer != "" && check.answer != stored {
		t.Fatalf("the upload answered %d bytes, want the %d it stored", len(check.answer), len(stored))
	}
	back, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatalf("the stored bytes do not read: %v", err)
	}
	room := pmdoc.StripAnchorMarks(liveTree(t, service, artifactID))
	if !room.Equal(back) {
		lines := strings.Split(linesHolding(logs.String(), artifactID), "\n")
		t.Fatalf("the room holds another tree than the parse of the stored bytes: %s\nthe document's last lines:\n%s", treeDifference(room, back), strings.Join(lines[max(0, len(lines)-12):], "\n"))
	}
	cut := map[string]bool{}
	for _, s := range w.spellings {
		for _, loss := range s.spelling.Losses {
			if loss.Cut {
				cut[loss.Writer+" "+loss.Shape+" "+loss.BlockID] = true
			}
		}
	}
	named := map[string]bool{}
	for _, line := range stops {
		writer, shape, block := lossField(line, "writer"), lossField(line, "shape"), lossField(line, "block")
		if len(cut) == 0 && writer == "" && shape == "" && block == "" {
			continue
		}
		if !cut[writer+" "+shape+" "+block] {
			t.Fatalf("a work-bound line names no node the stop cut: %s", line)
		}
		named[block] = true
	}
	for _, line := range jobLines(logs, roundTripLossLine, artifactID) {
		named[lossField(line, "block")] = true
	}
	if w.stopped() != (len(stops) > 0) || w.stopped() != (counts[spellingEventWorkBound] > 0) {
		t.Fatalf("the %s stopped %t, with %d work-bound lines and the series counting %v", w.path, w.stopped(), len(stops), counts)
	}
	switch {
	case check.stop == mustStop && !w.stopped():
		t.Fatalf("the work bound did not stop the %s's spelling", w.path)
	case check.stop == noStop && w.stopped():
		t.Fatalf("the work bound stopped the %s's spelling, want no stop", w.path)
	}
	for _, s := range w.spellings {
		if !s.spelling.Stopped && s.spelling.Work > s.spelling.Bound {
			t.Fatalf("a spelling of the %s worked %d past its bound %d and did not stop", w.path, s.spelling.Work, s.spelling.Bound)
		}
	}
	if len(room.Children) != len(check.written.Children) {
		t.Fatalf("the room holds %d blocks, want the %d written", len(room.Children), len(check.written.Children))
	}
	for index, block := range room.Children {
		if !named[block.ID()] && !block.Equal(check.written.Children[index]) {
			t.Fatalf("block %d, which no line names, reads otherwise than written", index)
		}
	}
	if check.named != "" && stored != check.named {
		t.Fatalf("the %s stored %d bytes, want the %d the test's own spelling of the tree names", w.path, len(stored), len(check.named))
	}
}

// treeDifference names the first top-level block where got and want differ, with both blocks'
// JSON around the first byte that differs.
func treeDifference(got, want *pmdoc.Node) string {
	if len(got.Children) != len(want.Children) {
		return fmt.Sprintf("%d blocks against %d", len(got.Children), len(want.Children))
	}
	for index := range got.Children {
		if got.Children[index].Equal(want.Children[index]) {
			continue
		}
		left, _ := (&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{withoutBlockIDs(withBlockIDs(got.Children[index], nil))}}).JSON()
		right, _ := (&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{withoutBlockIDs(withBlockIDs(want.Children[index], nil))}}).JSON()
		at := 0
		for at < len(left) && at < len(right) && left[at] == right[at] {
			at++
		}
		around := func(text []byte) string { return string(text[max(0, at-200):min(len(text), at+200)]) }
		return fmt.Sprintf("block %d differs at byte %d: %s\nagainst %s", index, at, around(left), around(right))
	}
	return "no block differs"
}

// lossCauses is the count of the write's spellings' losses by cause, as a row's field.
func lossCauses(w jobWrite) string {
	causes := map[string]int{}
	for _, s := range w.spellings {
		for _, loss := range s.spelling.Losses {
			causes[loss.Cause]++
		}
	}
	var fields []string
	for cause, count := range causes {
		fields = append(fields, fmt.Sprintf("%s=%d", cause, count))
	}
	sort.Strings(fields)
	if len(fields) == 0 {
		return "losses=-"
	}
	return "losses=" + strings.Join(fields, ",")
}

// namedSpelling is the test's own spelling of tree as a settlement of a document holding "Start."
// spells it, the bytes it stores.
func namedSpelling(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	spelling, err := settlementForm.Spell(tree)
	if err != nil {
		t.Fatalf("the test's own spelling: %v", err)
	}
	return spelling.Markdown
}

// writeBoth writes doc as an upload of its seedless markdown and into the room, each on a service
// of its own, and holds each write: upload is what it asserts of the work bound's stop on the
// upload, and room on the room write.
func writeBoth(t *testing.T, row string, doc *pmdoc.Node, upload, room workStop, extra ...string) {
	t.Helper()
	record := recordJob(t)
	markdown := seedlessUpload(t, doc)
	t.Run("upload", func(t *testing.T) {
		service, artifactID, logs, registry := workBoundService(t)
		written, err := pmdoc.ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		w, answer := uploadWrite(t, service, record, artifactID, markdown)
		requireCraftedWrite(t, service, artifactID, logs, registry, w, craftedCheck{written: written, answer: answer, stop: upload}, row, append([]string{fmt.Sprintf("upload_bytes=%d", len(markdown))}, extra...)...)
	})
	t.Run("room", func(t *testing.T) { writeRoom(t, record, row, doc, room, extra...) })
}

// writeRoom writes doc into the room of a service of its own and holds the write, stop being what
// it asserts of the work bound's stop.
func writeRoom(t *testing.T, record *jobRecord, row string, doc *pmdoc.Node, stop workStop, extra ...string) {
	t.Helper()
	service, artifactID, logs, registry := workBoundService(t)
	named := namedSpelling(t, doc)
	w := roomWrite(t, service, record, artifactID, doc)
	requireCraftedWrite(t, service, artifactID, logs, registry, w, craftedCheck{written: doc, stop: stop, named: named}, row, extra...)
	requireOneSettlement(t, w)
}

// pastTheBound is the 300-node document padded with plain paragraphs to a first choice of
// pmdoc.MaxDocumentBytes and one byte: a write's spelling is limited by the byte bound alone, so
// this is the one way a write spells the paragraph with its limit one byte below its first choice.
func pastTheBound(t *testing.T) *pmdoc.Node {
	t.Helper()
	crafted := pmdoctest.CraftedDocument()
	blocks := append([]*pmdoc.Node(nil), crafted.Children...)
	plain := len(pmdoctest.PlainParagraph().Children[0].Text) + len("\n\n")
	left := pmdoc.MaxDocumentBytes + 1 - len(pmdoctest.FirstChoice(t, crafted))
	for left > 2*plain {
		blocks = append(blocks, pmdoctest.PlainParagraph())
		left -= plain
	}
	blocks = append(blocks, plainParagraph(strings.Repeat("y", left-len("\n\n"))))
	doc := &pmdoc.Node{Type: "doc", Children: blocks}
	pmdoc.EnsureBlockIDs(doc)
	if first := len(pmdoctest.FirstChoice(t, doc)); first != pmdoc.MaxDocumentBytes+1 {
		t.Fatalf("the padded document's first choice is %d bytes, want %d", first, pmdoc.MaxDocumentBytes+1)
	}
	return doc
}

// The 300-node paragraph, with no limit on its spelling's bytes and with that limit one byte below
// its first choice. The second is padded to a first choice of MaxDocumentBytes and one byte
// (pastTheBound), whose bound is then 117,457,008: measured at the head in the issue pod, its
// spelling within the byte bound works 20,301,775 in 2.9 s and does not stop, so that half records
// its work and bound and asserts no stop. It has no upload: the seedless markdown of a tree whose
// first choice passes the byte bound passes it too, which the upload route refuses as too large
// before it parses the body, and which the store refused in the issue pod (a rendering of
// 1,048,631 bytes).
//
//nolint:paralleltest // its writes record every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowTheThreeHundredNodeParagraph(t *testing.T) {
	t.Run("no limit", func(t *testing.T) {
		writeBoth(t, "three-hundred-nodes/no-limit", pmdoctest.CraftedDocument(), anyStop, mustStop)
	})
	t.Run("the limit one byte below its first choice", func(t *testing.T) {
		writeRoom(t, recordJob(t), "three-hundred-nodes/limit", pastTheBound(t), noStop)
	})
}

// nearBoundAt is pmdoctest.NearBoundDocument's composition at a first choice of about target
// bytes: a blank empty code block, then crafted crafted paragraphs, each after plain paragraphs.
func nearBoundAt(t *testing.T, target, crafted int) *pmdoc.Node {
	t.Helper()
	alone := func(block *pmdoc.Node) int {
		doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}}
		pmdoc.EnsureBlockIDs(doc)
		return len(pmdoctest.FirstChoice(t, doc)) - len("\n")
	}
	blank, one, plain := alone(pmdoctest.BlankEmptyCode()), alone(pmdoctest.CraftedParagraph()), alone(pmdoctest.PlainParagraph())
	plains := max((target-blank-1-crafted*(one+2))/(plain+2), 0)
	blocks := []*pmdoc.Node{pmdoctest.BlankEmptyCode()}
	for index := range crafted {
		for range plains / crafted {
			blocks = append(blocks, pmdoctest.PlainParagraph())
		}
		if index < plains%crafted {
			blocks = append(blocks, pmdoctest.PlainParagraph())
		}
		blocks = append(blocks, pmdoctest.CraftedParagraph())
	}
	doc := &pmdoc.Node{Type: "doc", Children: blocks}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// reachingCount is the fewest crafted paragraphs, from start, whose document build gives a spelling
// within the byte bound that the work bound stops: the slowest write the bound allows.
func reachingCount(t *testing.T, build func(crafted int) *pmdoc.Node, start int) int {
	t.Helper()
	stops := func(crafted int) bool {
		spelling, err := settlementForm.Spell(build(crafted))
		if err != nil {
			t.Fatalf("the test's own spelling of %d crafted paragraphs: %v", crafted, err)
		}
		return spelling.Stopped
	}
	crafted := start
	if stops(crafted) {
		for crafted > 1 && stops(crafted-1) {
			crafted--
		}
		return crafted
	}
	for crafted++; !stops(crafted); crafted++ {
		if crafted > 4*start {
			t.Fatalf("no document of up to %d crafted paragraphs reaches the work bound", crafted)
		}
	}
	return crafted
}

// The near-bound document holding as many crafted paragraphs as it takes for the work to reach the
// bound, and the largest document of copies of the paragraph that fits the element bound. At the
// reduced size the near-bound composition stands at a first choice of 192 KiB and the copies are 8.
//
//nolint:paralleltest // its writes record every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowTheNearBoundAndCopiesDocuments(t *testing.T) {
	t.Run("near the bound", func(t *testing.T) {
		build := func(crafted int) *pmdoc.Node {
			if jobFull() {
				return pmdoctest.NearBoundDocument(t, crafted)
			}
			return nearBoundAt(t, 192<<10, crafted)
		}
		crafted := reachingCount(t, build, jobSize(25, 4))
		doc := build(crafted)
		writeBoth(t, "near-bound", doc, anyStop, mustStop, fmt.Sprintf("crafted=%d first_choice=%d", crafted, len(pmdoctest.FirstChoice(t, doc))))
	})
	t.Run("copies", func(t *testing.T) {
		copies := jobSize(47, 8)
		doc := pmdoctest.CopiesDocument(copies)
		writeBoth(t, "copies", doc, anyStop, mustStop, fmt.Sprintf("copies=%d first_choice=%d", copies, len(pmdoctest.FirstChoice(t, doc))))
	})
}

// The synthetic document dominated by parsing: one paragraph of 1,000 titled links among plain
// paragraphs near the byte bound. Its work stays within the work bound, so neither write may stop
// at it. It runs at its full size in the pod too.
//
//nolint:paralleltest // its writes record every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowTheTitledLinksDocument(t *testing.T) {
	doc := pmdoctest.TitledLinksDocument(t)
	writeBoth(t, "titled-links", doc, noStop, noStop, fmt.Sprintf("first_choice=%d", len(pmdoctest.FirstChoice(t, doc))))
}

// toFirstChoice is doc with a paragraph of y after its blocks that brings its first choice to
// target bytes, where it stands short of it by more than a paragraph's separator.
func toFirstChoice(t *testing.T, doc *pmdoc.Node, target int) *pmdoc.Node {
	t.Helper()
	if short := target - len(pmdoctest.FirstChoice(t, doc)) - len("\n\n"); short > 0 {
		doc.Children = append(doc.Children, plainParagraph(strings.Repeat("y", short)))
		pmdoc.EnsureBlockIDs(doc)
	}
	if first := len(pmdoctest.FirstChoice(t, doc)); first != target {
		t.Fatalf("the document's first choice is %d bytes, want %d", first, target)
	}
	return doc
}

// A room write of a crafted near-bound document whose first choice passes the byte bound by a few
// KiB and whose base's spelling fits within it, holding as many crafted paragraphs as it takes for
// the work to reach the bound (pmdoctest.PastBoundDocument): the work bound stops the search and
// the byte bound's fit takes its fallbacks, stored within the byte bound, nothing refused, with the
// near-bound rows' assertions (requireCraftedWrite), and the fit makes no search after the stop
// (pmdoc.FitSearchesAfterStopForTest, which pmdoc's own test holds too). The document is past the
// byte bound at any size, so the row runs at its full size in the pod too.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowANearBoundDocumentPastTheByteBound(t *testing.T) {
	record := recordJob(t)
	at := func(target int) func(int) *pmdoc.Node {
		return func(crafted int) *pmdoc.Node {
			return toFirstChoice(t, pmdoctest.PastBoundDocument(t, crafted, target-pmdoc.MaxDocumentBytes-1<<10), target)
		}
	}
	crafted := reachingCount(t, at(pmdoc.MaxDocumentBytes), 25)
	probe := at(pmdoc.MaxDocumentBytes)(crafted)
	probeBase, err := pmdoc.BaseBytes(probe)
	if err != nil {
		t.Fatal(err)
	}
	spare := pmdoc.MaxDocumentBytes - len(probeBase)
	if spare < 2 {
		t.Fatalf("the base writes the document in %d bytes, no fewer than its first choice: no document of this composition passes the bound with its base's spelling within it", len(probeBase))
	}
	target := pmdoc.MaxDocumentBytes + min(3<<10, spare/2)
	crafted = reachingCount(t, at(target), crafted)
	doc := at(target)(crafted)
	base, err := pmdoc.BaseBytes(doc)
	if err != nil || len(base) > pmdoc.MaxDocumentBytes {
		t.Fatalf("the base's spelling of the document is %d bytes, %v: want it within the byte bound", len(base), err)
	}
	service, artifactID, logs, registry := workBoundService(t)
	named := namedSpelling(t, doc)
	fitSearches := pmdoc.FitSearchesAfterStopForTest()
	w := roomWrite(t, service, record, artifactID, doc)
	afterStop := pmdoc.FitSearchesAfterStopForTest() - fitSearches
	requireCraftedWrite(t, service, artifactID, logs, registry, w, craftedCheck{written: doc, stop: mustStop, named: named},
		"near-bound-past-the-byte-bound", fmt.Sprintf("crafted=%d first_choice=%d base_bytes=%d fit_searches_after_stop=%d", crafted, target, len(base), afterStop))
	if afterStop != 0 {
		t.Fatalf("the fit made %d searches after the work bound stopped the spelling, want none", afterStop)
	}
	fitted := false
	for _, s := range w.spellings {
		for _, loss := range s.spelling.Losses {
			fitted = fitted || loss.Cause != pmdoc.CauseWorkBound && strings.Contains(loss.Cause, "bound")
		}
	}
	if !fitted {
		t.Fatalf("no node took the byte bound's fallback: %s", lossCauses(w))
	}
	requireOneSettlement(t, w)
}
