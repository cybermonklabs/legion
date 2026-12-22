//go:build spellingjob

package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// placeWatch polls a service's places every millisecond: the most held at once, and how long the
// write that first waited for one waited.
type placeWatch struct {
	stop    chan struct{}
	done    chan struct{}
	most    int
	waited  time.Duration
	waiting time.Time
}

// watchPlaces watches places until stop.
func watchPlaces(places *spellPlaces) *placeWatch {
	watch := &placeWatch{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(watch.done)
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			places.mu.Lock()
			held, writes := places.held, len(places.writes)
			places.mu.Unlock()
			watch.most = max(watch.most, held)
			now := time.Now()
			switch {
			case writes > 0 && watch.waiting.IsZero() && watch.waited == 0:
				watch.waiting = now
			case writes == 0 && !watch.waiting.IsZero():
				watch.waited, watch.waiting = now.Sub(watch.waiting), time.Time{}
			}
			select {
			case <-watch.stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return watch
}

// end stops the watch and answers the most places held at once.
func (w *placeWatch) end() int {
	close(w.stop)
	<-w.done
	return w.most
}

// craftedRooms makes count documents of the service's database whose rooms hold tree(), each a
// browser's write over "Start.", unsettled, the first artifactID.
func craftedRooms(t *testing.T, service *Service, artifactID string, count int, tree func() *pmdoc.Node) []string {
	t.Helper()
	ids := []string{artifactID}
	for number := 2; len(ids) < count; number++ {
		ids = append(ids, createIssueDocument(t, service.store, number, "# Doc"))
	}
	for _, id := range ids {
		seedRoom(t, service, id, "Start.\n", tree())
	}
	return ids
}

// commentParagraph is a paragraph of count inline HTML comments, which reads back at its first
// reading and whose reading pmdoc's parse counts (pmdoc.ParseWork, the walks to `-->`).
func commentParagraph(count int) *pmdoc.Node {
	var inline []*pmdoc.Node
	for range count {
		inline = append(inline, &pmdoc.Node{Type: "text", Text: "x "}, htmlNode("<!-- c -->"))
	}
	return &pmdoc.Node{Type: "paragraph", Children: inline}
}

// readSpelling is artifactID's room spelled as a read spells it (spellRead): the room's tree,
// seeded from the document's latest stored version, spelled with no room within place, nil for
// none.
func readSpelling(t *testing.T, service *Service, artifactID string, place pmdoc.Place) pmdoc.DocumentSpelling {
	t.Helper()
	tree := liveTree(t, service, artifactID)
	seeds := seedsOf(latestVersionMarkdown(t, service, artifactID))
	if err := seeds.seed(tree); err != nil {
		t.Fatalf("seed the room of %s from its latest version: %v", artifactID, err)
	}
	spelling, err := pmdoc.Form{}.In(place).Spell(tree)
	if err != nil {
		t.Fatalf("spell the room of %s as a read does: %v", artifactID, err)
	}
	return spelling
}

// requireReadsAsRoomOrItsStop fails unless text, a read of artifactID's room, reads back as the
// room's tree, or, where the work bound stopped the read's spelling, which its line names, as the
// tree that spelling parses to (readSpelling). It reports whether the read took the second.
func requireReadsAsRoomOrItsStop(t *testing.T, service *Service, logs interface{ String() string }, artifactID, text string) bool {
	t.Helper()
	back, err := pmdoc.ParseRendering(text)
	if err != nil {
		t.Fatalf("the read's text does not read: %v", err)
	}
	if back.Equal(pmdoc.StripAnchorMarks(liveTree(t, service, artifactID))) {
		return false
	}
	read := linesHolding(linesHolding(logs.String(), "artifact="+artifactID+" "), " path=read ")
	if !strings.Contains(read, workBoundStopMessage) {
		t.Fatalf("the read of %s reads as another tree than its room's, and no line names its spelling's stop at the work bound", artifactID)
	}
	own := readSpelling(t, service, artifactID, nil)
	nearest, err := pmdoc.ParseRendering(own.Markdown)
	if err != nil {
		t.Fatalf("the read's own spelling of %s does not read: %v", artifactID, err)
	}
	if !own.Stopped || !back.Equal(nearest) {
		t.Fatalf("the read of %s reads as another tree than its room's and than its own nearest spelling's (the work bound stopped that spelling: %t): %s", artifactID, own.Stopped, treeDifference(back, nearest))
	}
	return true
}

// Twice as many rooms as the places, each holding the 300-node paragraph, an unchanged paragraph of
// HTML comments and a plain paragraph, take crafted keystrokes into the crafted paragraph and are
// read after each: no moment holds more places than there are, no load, admission or commit note
// searches (the spellguard build's path-wide check records none), a keystroke's note reads back no
// block but the one it changed (pmdoc.ParseWork, which counts the comments' reading, does not
// grow by it), and each room's read reads back as its tree, or as the tree its own nearest
// spelling parses to where the work bound stopped that spelling. Run with
// -tags spellingjob,spellguard.
//
//nolint:paralleltest // it reads and empties the path-wide check's record of every search of the process (pmdoc.SearchViolations), which a search of a test beside it would add to.
func TestJobRowKeystrokesInCraftedRooms(t *testing.T) {
	if !spellguardBuild {
		t.Fatal("the row reads the path-wide check's record: run it with -tags spellingjob,spellguard")
	}
	pmdoc.SearchViolations()
	ctx := context.Background()
	service, first, logs, _ := craftedService(t)
	capacity := service.places.capacity
	ids := craftedRooms(t, service, first, 2*capacity, func() *pmdoc.Node {
		doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{pmdoctest.CraftedParagraph(), commentParagraph(200), plainParagraph("after")}}
		pmdoc.EnsureBlockIDs(doc)
		return doc
	})
	typists := make([]*typist, len(ids))
	for index, id := range ids {
		typists[index] = newTypist(t, service, id, 0)
	}
	keys := jobSize(40, 6)
	watch := watchPlaces(service.places)
	errs := make(chan error, len(ids))
	reads := make([]time.Duration, len(ids))
	var wait sync.WaitGroup
	for index, id := range ids {
		wait.Go(func() {
			for range keys {
				if err := typists[index].key(service, id, "z"); err != nil {
					errs <- err
					return
				}
				started := time.Now()
				if _, err := service.Text(ctx, id); err != nil {
					errs <- fmt.Errorf("read %s: %w", id, err)
					return
				}
				reads[index] = max(reads[index], time.Since(started))
			}
		})
	}
	wait.Wait()
	most := watch.end()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if most > capacity {
		t.Fatalf("%d places were held at once, want at most the %d places", most, capacity)
	}
	if violations := pmdoc.SearchViolations(); len(violations) > 0 {
		t.Fatalf("searches ran outside a place or under a lock:\n%s", strings.Join(violations, "\n\n"))
	}
	stopped := 0
	for _, id := range ids {
		text, err := service.Text(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if requireReadsAsRoomOrItsStop(t, service, logs, id, text) {
			stopped++
		}
	}

	marker, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{commentParagraph(200)}})
	if err != nil {
		t.Fatal(err)
	}
	before := pmdoc.ParseWork()
	if _, err := pmdoc.ParseRendering(marker); err != nil {
		t.Fatal(err)
	}
	reading := pmdoc.ParseWork() - before
	if reading == 0 {
		t.Fatal("a reading of the comments' paragraph counts no parse work: the note's check proves nothing")
	}
	waitForLandedAppends(t, service, ids[0])
	before = pmdoc.ParseWork()
	if err := typists[0].key(service, ids[0], "z"); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, service, ids[0])
	if noted := pmdoc.ParseWork() - before; noted >= reading {
		t.Fatalf("a keystroke's note parsed %d, as much as a reading of the unchanged comments' paragraph, %d", noted, reading)
	}
	var slowest time.Duration
	for _, read := range reads {
		slowest = max(slowest, read)
	}
	printRow("keystroke-rooms", jobWrite{path: "read", took: slowest},
		fmt.Sprintf("rooms=%d places=%d most_held=%d keys=%d stopped_reads=%d comment_reading=%d", len(ids), capacity, most, keys, stopped, reading))
}

// realShaped is a document of the real documents' shape, built here with no production text, at
// about target bytes of first choice: plain paragraphs and candidates paragraphs holding a title
// that does not read back at its first reading, which markdown spells.
func realShaped(t *testing.T, target, candidates int) *pmdoc.Node {
	t.Helper()
	plain := len(pmdoctest.PlainParagraph().Children[0].Text) + len("\n\n")
	plains := max(target/plain, candidates)
	var blocks []*pmdoc.Node
	for index := range plains {
		blocks = append(blocks, pmdoctest.PlainParagraph())
		if index%(plains/candidates) == 0 && len(blocks) < plains+candidates {
			blocks = append(blocks, misreadingParagraph())
		}
	}
	doc := &pmdoc.Node{Type: "doc", Children: blocks}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// realShapedRoom is a room of the service holding realShaped's document over "Start.", which keeps
// no rendering, and the time of the test's own spelling of it.
func realShapedRoom(t *testing.T, service *Service, artifactID string) time.Duration {
	t.Helper()
	doc := realShaped(t, jobSize(914903, 128<<10), 13)
	seedRoom(t, service, artifactID, "Start.\n", doc)
	if roomKeepsRendering(t, service, artifactID) {
		t.Fatal("the room of a document whose blocks misread at their first reading keeps a rendering")
	}
	started := time.Now()
	if _, err := (pmdoc.Form{}).Spell(withBlockIDs(doc, nil)); err != nil {
		t.Fatal(err)
	}
	return time.Since(started)
}

// Ten reads at once of a real-shaped room that keeps no rendering: one spelling runs, each read
// answers within the time of one spelling and 1 s, and the room then keeps a rendering. With one
// place, held, a crafted write waiting for it and then a read of a room that keeps none: the
// released place goes to the read.
//
//nolint:paralleltest // it holds ten reads to one spelling's own time on this machine and 1 s, which the spellings of tests beside it would slow.
func TestJobRowTenReadsOfARealShapedRoom(t *testing.T) {
	ctx := context.Background()
	service, artifactID, _, _ := craftedService(t)
	spelling := realShapedRoom(t, service, artifactID)
	spelled := service.renderPaths.readSpellings.Load()
	texts := make([]string, 10)
	took := make([]time.Duration, 10)
	errs := make([]error, 10)
	var reads sync.WaitGroup
	for index := range texts {
		reads.Go(func() {
			started := time.Now()
			texts[index], errs[index] = service.Text(ctx, artifactID)
			took[index] = time.Since(started)
		})
	}
	reads.Wait()
	var slowest time.Duration
	for index := range texts {
		if errs[index] != nil || texts[index] != texts[0] {
			t.Fatalf("read %d answered %v, or another text than the first read's", index, errs[index])
		}
		slowest = max(slowest, took[index])
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 1 {
		t.Fatalf("ten reads of one room version ran %d spellings, want 1", got)
	}
	if slowest > spelling+time.Second {
		t.Fatalf("the slowest read took %s, past one spelling (%s) and 1 s", slowest, spelling)
	}
	requireReadsAsRoom(t, service, artifactID, texts[0])
	printRow("ten-reads", jobWrite{path: "read", took: slowest}, fmt.Sprintf("reads=10 own_spelling_ms=%d", spelling.Milliseconds()))
	if again, err := service.Text(ctx, artifactID); err != nil || again != texts[0] || service.renderPaths.readSpellings.Load()-spelled != 1 {
		t.Fatalf("the next read of the version spelled again or answered otherwise (%v)", err)
	}
	plain := newTypist(t, service, artifactID, 0)
	if err := plain.key(service, artifactID, "z"); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, service, artifactID)
	if !roomKeepsRendering(t, service, artifactID) {
		t.Fatal("a commit of a plain block after the reads kept no rendering: the room did not keep the reads' spelling to splice into")
	}

	t.Run("a read takes a free place before a waiting crafted write", func(t *testing.T) {
		service.places = newSpellPlaces(1, holdBound, time.Now)
		typing := newTypist(t, service, artifactID, 1)
		if err := typing.key(service, artifactID, "z"); err != nil {
			t.Fatal(err)
		}
		waitForLandedAppends(t, service, artifactID)
		if roomKeepsRendering(t, service, artifactID) {
			t.Fatal("a keystroke into a block that misreads at its first reading left the room a rendering")
		}
		crafted := createIssueDocument(t, service.store, 2, "# Doc")
		seedRoom(t, service, crafted, "Start.\n", pmdoctest.CraftedDocument())
		held, err := service.places.take(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		queued := func(reads, writes int) func() (string, bool) {
			return func() (string, bool) {
				service.places.mu.Lock()
				defer service.places.mu.Unlock()
				return fmt.Sprintf("%d reads and %d writes waiting", len(service.places.reads), len(service.places.writes)),
					len(service.places.reads) == reads && len(service.places.writes) == writes
			}
		}
		write := make(chan error, 1)
		go func() {
			_, err := editRequestOf(service, crafted, insertOneBlock)
			write <- err
		}()
		testwait.Until(t, "the crafted write to wait for the place", queued(0, 1))
		read := make(chan error, 1)
		go func() {
			_, err := service.Text(ctx, artifactID)
			read <- err
		}()
		testwait.Until(t, "the read to wait for the place", queued(1, 1))
		held.release()
		if state, ok := queued(0, 1)(); !ok {
			t.Fatalf("the released place left %s, want it the read's and the write still waiting", state)
		}
		if err := <-read; err != nil {
			t.Fatal(err)
		}
		if err := <-write; err != nil {
			t.Fatal(err)
		}
	})
}

// Beside a stream of keystrokes and reads in twice as many crafted rooms as the places, every
// spelling slowed past the real H, a real write whose tree holds a candidate waits for a place at
// most 2 × H and the hold path's bound scaled by the machine factor (machineFactor). A crafted
// room's read that reaches H answers the hold path's rendering of the room's tree, the test's own
// spelling of it within a place past its deadline, logged with cause=hold-bound, the next read of
// that version spells nothing, and a write in that room spells its text before the write within a
// place: its run holds a place before its first try, and that try finds every search made, so it
// makes one try, counting no retry and no spelling under the lock.
//
//nolint:paralleltest // it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
func TestJobRowARealWriteBesideAStreamOfReads(t *testing.T) {
	record := recordJob(t)
	reference, f := machineFactor(t)
	waitBound := 2*holdBound + scaledHoldPath(f)
	ctx := context.Background()
	service, real, logs, registry := craftedService(t)
	capacity := service.places.capacity
	realShapedRoom(t, service, real)
	rooms := make([]string, 2*capacity)
	for index := range rooms {
		rooms[index] = createIssueDocument(t, service.store, index+2, "# Doc")
		seedRoom(t, service, rooms[index], "Start.\n", pmdoctest.CraftedDocument())
	}
	typists := make([]*typist, len(rooms))
	for index, id := range rooms {
		typists[index] = newTypist(t, service, id, 0)
	}
	restore := pmdoc.SlowSpellingsForTest(holdBound + time.Second)
	defer restore()
	watch := watchPlaces(service.places)
	var stop atomic.Bool
	errs := make(chan error, len(rooms)+1)
	lastRead := make([]string, len(rooms))
	var stream sync.WaitGroup
	for index, id := range rooms {
		stream.Go(func() {
			for !stop.Load() {
				if err := typists[index].key(service, id, "z"); err != nil {
					errs <- err
					return
				}
				text, err := service.Text(ctx, id)
				if err != nil {
					errs <- err
					return
				}
				lastRead[index] = text
			}
		})
	}
	testwait.Until(t, "the stream to hold every place", func() (string, bool) {
		service.places.mu.Lock()
		defer service.places.mu.Unlock()
		return fmt.Sprintf("%d of %d places held, %d reads waiting", service.places.held, capacity, len(service.places.reads)),
			service.places.held == capacity && len(service.places.reads) > 0
	})
	record.take()
	started := time.Now()
	type realWrite struct {
		tries int
		err   error
	}
	written := make(chan realWrite, 1)
	go func() {
		tries, err := editRequestOf(service, real, []model.EditOp{{Op: "insert", After: "end", Markdown: "Real write."}})
		written <- realWrite{tries, err}
	}()
	// The write waits for its place at most waitBound, and then spells within H and the hold path's
	// bound: past both and a margin, it is still waiting for its place, which the stream would keep
	// from it for as long as the stream runs.
	var wrote realWrite
	select {
	case wrote = <-written:
	case <-time.After(3*holdBound + 2*holdPathBound + 10*time.Second):
		watch.end()
		waited := watch.waited
		if !watch.waiting.IsZero() {
			waited = time.Since(watch.waiting)
		}
		stop.Store(true)
		stream.Wait()
		t.Fatalf("the real write was not stored within %s, having waited %s for a place, want it placed within 2 × H and the hold path's bound scaled by f=%.3f, %s",
			time.Since(started), waited, f, waitBound)
	}
	took := time.Since(started)
	stop.Store(true)
	stream.Wait()
	most := watch.end()
	restore()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if wrote.err != nil {
		t.Fatalf("the real write ended with %v, want it stored", wrote.err)
	}
	holds, spellings := record.take()
	if watch.waited == 0 || watch.waited > waitBound {
		t.Fatalf("the real write waited %s for a place, want at most 2 × H and the hold path's bound scaled by f=%.3f, %s", watch.waited, f, waitBound)
	}
	if most > capacity {
		t.Fatalf("%d places were held at once, want at most %d", most, capacity)
	}
	printRow("reads-first-stream", jobWrite{path: "edit", took: took, holds: holds, spellings: spellings},
		fmt.Sprintf("place_wait_ms=%d tries=%d places=%d rooms=%d", watch.waited.Milliseconds(), wrote.tries, capacity, len(rooms)), factorFields(reference, f, waitBound))

	heldRoom := -1
	for index, id := range rooms {
		if lines := jobLines(logs, holdBoundStopMessage, id); len(lines) > 0 && strings.Contains(lines[0], " path=read ") {
			heldRoom = index
			break
		}
	}
	if heldRoom < 0 {
		t.Fatal("no crafted room's read reached H and logged cause=hold-bound")
	}
	id := rooms[heldRoom]
	past, err := newSpellPlaces(1, 0, time.Now).take(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	held := readSpelling(t, service, id, past)
	past.release()
	if held.Held == nil {
		t.Fatal("the test's own spelling of the room within a place past its deadline took no hold path")
	}
	if read := lastRead[heldRoom]; read != held.Markdown {
		same := 0
		for same < min(len(read), len(held.Markdown)) && read[same] == held.Markdown[same] {
			same++
		}
		t.Fatalf("the read that reached H answered %d bytes, not the hold path's rendering of the room's tree, %d bytes, the first %d of them the same", len(read), len(held.Markdown), same)
	}
	spelled := service.renderPaths.readSpellings.Load()
	again, err := service.Text(ctx, id)
	if err != nil || again != lastRead[heldRoom] {
		t.Fatalf("the next read of the version answered another text (%v)", err)
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 0 {
		t.Fatalf("the next read of the version spelled %d times, want none", got)
	}
	before := spellingEventCounts(t, registry)
	placed := false
	heldTries := editRequest(t, service, id, insertOneBlock, func(try int, run *spellRun) {
		if try == 1 {
			placed = run.place != nil
		}
	})
	after := spellingEventCounts(t, registry)
	if !placed {
		t.Fatal("the write in the held room held no place before its first try: it did not spell its text before the write")
	}
	if heldTries != 1 || after[spellingEventRetry] != before[spellingEventRetry] || after[spellingEventUnderLock] != before[spellingEventUnderLock] {
		t.Fatalf("the write in the held room made %d tries and the series counts %v after %v: want one try, its text spelled before its lock", heldTries, after, before)
	}
}
