//go:build spellingjob

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// typist is a browser's own document, synced from a room once, typing at the end of one top-level
// paragraph's text and sending each keystroke to the room as a peer's update.
type typist struct {
	mu     sync.Mutex
	peer   *crdt.Doc
	text   *crdt.YXmlText
	update []byte
}

// newTypist syncs a browser from artifactID's resident room, typing into its block-th top-level
// block, a paragraph.
func newTypist(t *testing.T, service *Service, artifactID string, block int) *typist {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document has no resident room")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	children := peer.GetXmlFragment(fragmentName).Children()
	paragraph, isElement := children[block].(*crdt.YXmlElement)
	if !isElement {
		t.Fatalf("block %d is no element", block)
	}
	text, isText := paragraph.Children()[0].(*crdt.YXmlText)
	if !isText {
		t.Fatalf("block %d holds no text first", block)
	}
	typing := &typist{peer: peer, text: text}
	testcleanup.Add(t, peer.OnUpdate(func(update []byte, _ any) { typing.update = slices.Clone(update) }))
	return typing
}

// key types keys at the end of the typist's text and applies the update to the room, as a peer's.
func (p *typist) key(service *Service, artifactID, keys string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.peer.Transact(func(txn *crdt.Transaction) { p.text.Insert(txn, p.text.Len(), keys, nil) })
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		return errors.New("the document's room is no longer resident")
	}
	return crdt.ApplyUpdateV1(room, p.update, "peer")
}

// editRequestOf is editRequest's request with its error answered, for a goroutine of a row's own.
func editRequestOf(service *Service, artifactID string, ops []model.EditOp) (tries int, err error) {
	var tryErr error
	err = service.SpellingTries(context.Background(), func(ctx context.Context) {
		service.SpellEditBeforeLock(ctx, artifactID, ops, nil)
	}, func(ctx context.Context) {
		tries++
		tryErr = editInTry(ctx, service, artifactID, ops)
	})
	return tries, errors.Join(err, tryErr)
}

// steadyDocument is the steady-edit row's document, built here with no production text at about
// the first choice of the larger real document (914,903 bytes; 128 KiB at the reduced size): plain
// paragraphs, crafted crafted paragraphs among them, a paragraph holding an HTML value no markdown
// spells, which the first settlement repairs (htmlAfterText), a paragraph an API edit changes, and
// a paragraph the bursts type into, last. Its candidate blocks are crafted and one, 13 at the full
// size as the larger real document's.
func steadyDocument(t *testing.T, target, crafted int) *pmdoc.Node {
	t.Helper()
	doc := nearBoundAt(t, target, crafted)
	doc.Children = append(doc.Children, htmlAfterText(), plainParagraph("API target."), plainParagraph("Typing here."))
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// steadyRun is one settlement run of the steady-edit row: from its start to its last
// transaction's end, its tries before the lock, and when it wrote a version.
type steadyRun struct {
	start, end, versioned time.Time
	tries                 int
}

// timeField is the time= field of a text log line.
func timeField(t *testing.T, line string) time.Time {
	t.Helper()
	_, rest, _ := strings.Cut(line, "time=")
	value, _, _ := strings.Cut(rest, " ")
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("read the time of %q: %v", line, err)
	}
	return at
}

// A minute of bursts of keystrokes in the room of a document of the larger real document's size
// and candidate count, built here: each burst is followed by a pause until a settlement reads the
// room, and the next burst lands while it spells. Its first settlement must repair an HTML value no
// markdown spells, and each of its first two tries works past half the budget, so a second try
// needs a budget of its own. After 20 s of bursts (8 s at the reduced size, whose minute is 30 s)
// one pause lasts until a settlement versions the room. Every edit is kept, no settlement versions
// before that pause and one versions during it, a settlement before it starts again at least once,
// every settlement after the pause versions, none defers after the first version, and no line logs
// cause=work-bound. An API edit of another block, made inside a burst after the long pause that
// types before each of its tries, spells under the lock, is stored, and logs a spelling under 2 s;
// before the long pause it would version the repaired room itself.
func TestJobRowSteadyEditsForAMinute(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
	record := recordJob(t)
	service, artifactID, logs, registry := craftedService(t)
	doc := steadyDocument(t, jobSize(914903, 128<<10), jobSize(12, 2))
	first := len(pmdoctest.FirstChoice(t, doc))
	half := uint64(56*first + 8<<10)
	ownStart := time.Now()
	own, err := settlementForm.Spell(doc)
	spelling := time.Since(ownStart)
	if err != nil || own.Stopped || own.Work <= half {
		t.Fatalf("the document's spelling works %d against half the budget %d, stopped %t (%v): want it past half and unstopped", own.Work, half, own.Stopped, err)
	}
	seedServiceText(t, service, artifactID, "Start.\n")
	settleBrowserWrite(t, service, artifactID)

	var mu sync.Mutex
	var runs []*steadyRun
	var reads atomic.Int32
	current := func() *steadyRun {
		if len(runs) == 0 {
			return &steadyRun{}
		}
		return runs[len(runs)-1]
	}
	// A settlement's last transaction can end after the next settlement has started, which only
	// opens a transaction after its read before the lock: a version write or a transaction's end
	// belongs to the latest run that has made that read.
	reading := func() *steadyRun {
		for index := len(runs) - 1; index >= 0; index-- {
			if runs[index].tries > 0 {
				return runs[index]
			}
		}
		return current()
	}
	versioned := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.ContainsFunc(runs, func(run *steadyRun) bool { return !run.versioned.IsZero() })
	}
	service.beforeSettleStart = func(string) {
		mu.Lock()
		runs = append(runs, &steadyRun{start: time.Now()})
		mu.Unlock()
	}
	service.afterSettleReadBeforeLock = func(string) {
		mu.Lock()
		current().tries++
		mu.Unlock()
		reads.Add(1)
	}
	service.afterSettleVersionWrite = func(string) error {
		mu.Lock()
		reading().versioned = time.Now()
		mu.Unlock()
		return nil
	}
	service.afterSettleTransaction = func(string) {
		mu.Lock()
		reading().end = time.Now()
		mu.Unlock()
	}
	service.settle = DefaultSettle
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return doc })
	waitForLandedAppends(t, service, artifactID)
	record.take()

	typing := newTypist(t, service, artifactID, len(doc.Children)-1)
	var typed []string
	var keys atomic.Int32
	key := func() error {
		token := " k" + strconv.Itoa(int(keys.Add(1))) + "."
		mu.Lock()
		typed = append(typed, token)
		mu.Unlock()
		return typing.key(service, artifactID, token)
	}
	var stopTyping atomic.Bool
	service.beforeSpellingTry = func(int, *spellRun) {
		if stopTyping.Load() {
			return
		}
		if err := key(); err != nil {
			t.Errorf("type before the API edit's try: %v", err)
		}
	}
	type apiOutcome struct {
		tries int
		took  time.Duration
		err   error
	}
	api := make(chan apiOutcome, 1)
	var apiStarted atomic.Bool
	minute, longAt := jobSize(60*time.Second, 30*time.Second), jobSize(20*time.Second, 8*time.Second)
	var longStart, longEnd time.Time
	began := time.Now()
	for burst := 0; time.Since(began) < minute; burst++ {
		for range 10 {
			if err := key(); err != nil {
				t.Fatalf("type: %v", err)
			}
			if !longEnd.IsZero() && time.Since(longEnd) > time.Second && apiStarted.CompareAndSwap(false, true) {
				go func() {
					started := time.Now()
					tries, err := editRequestOf(service, artifactID, []model.EditOp{{Op: "replace", Find: "API target.", With: "API edited."}})
					api <- apiOutcome{tries, time.Since(started), err}
				}()
			}
		}
		if longStart.IsZero() && time.Since(began) >= longAt {
			longStart = time.Now()
			testwait.Eventually(t, "a settlement versioning the room in the long pause", versioned)
			longEnd = time.Now()
			continue
		}
		read := reads.Load()
		testwait.Eventually(t, "a settlement reading the room after the burst", func() bool { return reads.Load() > read })
	}
	if !apiStarted.Load() {
		t.Fatal("no burst ran after the long pause to make the API edit in")
	}
	// Each of the API edit's tries finds the tree typed into, so after its tries before the lock it
	// spells under the lock; a request that never did would retry for as long as the typing ran.
	var edit apiOutcome
	select {
	case edit = <-api:
	case <-time.After(time.Duration(maxSpellingTries+1) * (holdBound + holdPathBound)):
		stopTyping.Store(true)
		t.Fatalf("the API edit was not stored within %d tries' bounds, %s: it never spelled under its lock",
			maxSpellingTries+1, time.Duration(maxSpellingTries+1)*(holdBound+holdPathBound))
	}
	if edit.err != nil {
		t.Fatalf("the API edit ended with %v, want it stored", edit.err)
	}
	waitFor(t, 0, "the last burst's settlement", func() bool {
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		return err == nil && !owed
	})
	service.beforeSpellingTry = nil
	holds, spellings := record.take()
	counts := spellingEventCounts(t, registry)
	under := linesHolding(logs.String(), underLockMessage)
	duration, durationErr := strconv.Atoi(lossField(strings.TrimSpace(under), "duration_ms"))
	mu.Lock()
	defer mu.Unlock()
	repair := -1
	for index, run := range runs {
		if !run.versioned.IsZero() {
			repair = index
			break
		}
	}
	defer func() {
		within := func(start, end time.Time) ([]jobHold, []jobSpelling) {
			var inHolds []jobHold
			var inSpellings []jobSpelling
			for _, hold := range holds {
				if !hold.start.Before(start) && !hold.end.After(end) {
					inHolds = append(inHolds, hold)
				}
			}
			for _, s := range spellings {
				if s.path == pathSettlement && !s.at.Before(start) && !s.at.After(end) {
					inSpellings = append(inSpellings, s)
				}
			}
			return inHolds, inSpellings
		}
		for index, run := range runs {
			end := run.end
			if end.IsZero() {
				end = time.Now()
			}
			runHolds, runSpellings := within(run.start, end)
			printRow("steady-edits", jobWrite{path: "room", took: end.Sub(run.start), holds: runHolds, spellings: runSpellings},
				fmt.Sprintf("run=%d tries=%d versioned=%t repair=%t ended=%t at_ms=%d first_choice=%d half_budget=%d", index, run.tries, !run.versioned.IsZero(), index == repair, !run.end.IsZero(), run.start.Sub(began).Milliseconds(), first, half))
		}
		var apiSpellings []jobSpelling
		for _, s := range spellings {
			if s.path == pathEdit {
				apiSpellings = append(apiSpellings, s)
			}
		}
		printRow("steady-edits", jobWrite{path: "edit", took: edit.took, spellings: apiSpellings},
			fmt.Sprintf("tries=%d under_lock_ms=%d long_pause_ms=%d own_spelling_ms=%d long_pause_at_ms=%d", edit.tries, duration, longEnd.Sub(longStart).Milliseconds(), spelling.Milliseconds(), longStart.Sub(began).Milliseconds()), countsField(counts))
	}()

	stored := latestVersionMarkdown(t, service, artifactID)
	for _, token := range append(slices.Clone(typed), "API edited.") {
		if !strings.Contains(stored, token) {
			t.Fatalf("the latest version lacks %q: an edit was lost", token)
		}
	}
	if lines := linesHolding(logs.String(), workBoundStopMessage); lines != "" {
		t.Fatalf("the row logged cause=work-bound:\n%s", lines)
	}
	if repair < 0 || runs[repair].versioned.Before(longStart) || runs[repair].versioned.After(longEnd) {
		t.Fatalf("the first settlement to version is run %d of %d, want one versioning during the long pause, %v to %v", repair, len(runs), longStart, longEnd)
	}
	again := 0
	for _, run := range runs[:repair+1] {
		if run.tries > 1 {
			again++
		}
	}
	if again == 0 {
		t.Fatal("no settlement started again before the first version")
	}
	// A settlement during the long pause after the first version finds no edit to version; every
	// one after it follows a burst.
	for index, run := range runs[repair+1:] {
		if run.start.After(longEnd) && run.versioned.IsZero() {
			t.Fatalf("settlement %d after the long pause made %d tries and versioned nothing, want it versioning", index, run.tries)
		}
	}
	for _, line := range strings.SplitAfter(linesHolding(logs.String(), "a settlement deferred its version"), "\n") {
		if line != "" && timeField(t, line).After(runs[repair].versioned) {
			t.Fatalf("a settlement deferred after the repair: %s", line)
		}
	}
	var settled []jobSpelling
	for _, s := range spellings {
		if s.path == pathSettlement {
			settled = append(settled, s)
		}
	}
	if len(settled) < 2 || settled[0].spelling.Work <= half || settled[1].spelling.Work <= half {
		var works []uint64
		for _, s := range settled {
			works = append(works, s.spelling.Work)
		}
		t.Fatalf("the first settlement tries worked %v, want the first two each past half the budget, %d", works, half)
	}
	if counts[spellingEventUnderLock] != 1 || strings.Count(under, "\n") != 1 || durationErr != nil || duration >= 2000 {
		t.Fatalf("the series counts %v and the under-lock lines are %q, want the API edit spelling once under the lock for under 2 s", counts, under)
	}
}

// One room edit lands while a settlement spells and none after it: the settlement versions the tree
// it read, and a later one versions the edit, in the same process and in one started after it
// ended without settling. The room holds the 300-node document as its upload reads it, whose
// spelling searches and whose read needs no repair, so the edit does not start the settlement
// again.
func TestJobRowAnEditLandingWhileASettlementSpells(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
	record := recordJob(t)
	written, err := pmdoc.ParseForWrite(seedlessUpload(t, pmdoctest.CraftedDocument()), nil)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(written)
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%v", restart), func(t *testing.T) {
			ctx := context.Background()
			service, artifactID, _, registry := craftedService(t)
			seedRoom(t, service, artifactID, "Start.\n", written)
			editAsPeer(t, service, artifactID, appendParagraph("Before."))
			waitForLandedAppends(t, service, artifactID)
			record.take()
			var landed atomic.Bool
			service.afterSettleReadBeforeLock = func(room string) {
				if landed.Swap(true) {
					return
				}
				editAsPeer(t, service, room, appendParagraph("During."))
				waitForLandedAppends(t, service, room)
			}
			started := time.Now()
			settleCurrentGeneration(t, service, artifactID)
			took := time.Since(started)
			holds, spellings := record.take()
			stored := latestVersionMarkdown(t, service, artifactID)
			if !strings.Contains(stored, "Before.") || strings.Contains(stored, "During.") {
				t.Fatal("the settlement did not version the tree it read: want Before. and not During.")
			}
			if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
				t.Fatalf("the document owes a settlement: %v (%v), want it owing the edit", owed, err)
			}
			printRow("edit-while-spelling", jobWrite{path: "room", took: took, holds: holds, spellings: spellings}, fmt.Sprintf("restarted=%t settlement=first", restart), countsField(spellingEventCounts(t, registry)))

			settler := service
			started = time.Now()
			if restart {
				settler = New(Deps{Store: service.store, Events: events.NewBroker(), Settle: 20 * time.Millisecond})
				testcleanup.Add(t, func() {
					if err := settler.Shutdown(context.Background()); err != nil {
						t.Errorf("shut the restarted service down: %v", err)
					}
				})
				if err := settler.resumeOwedSettlements(ctx, 0); err != nil {
					t.Fatalf("resume the document's settlement: %v", err)
				}
				waitFor(t, 0, "the resumed settlement to commit", func() bool {
					owed, err := settlementPending(ctx, service.store.Pool, artifactID)
					return err == nil && !owed
				})
			} else {
				settleCurrentGeneration(t, service, artifactID)
			}
			took = time.Since(started)
			holds, spellings = record.take()
			if stored := latestVersionMarkdown(t, settler, artifactID); !strings.Contains(stored, "During.") {
				t.Fatal("the later settlement did not version the edit that landed while the first spelled")
			}
			printRow("edit-while-spelling", jobWrite{path: "room", took: took, holds: holds, spellings: spellings}, fmt.Sprintf("restarted=%t settlement=later", restart))
		})
	}
}

// underLockCopies is how many crafted paragraphs the forced-race row's document holds: enough that
// a spelling takes over 2 s, few enough that its four spellings stay within H. SPELLINGJOB_UNDER_LOCK_COPIES
// sets another count for a node type whose cores run faster or slower.
func underLockCopies() int {
	return jobInt("SPELLINGJOB_UNDER_LOCK_COPIES", jobSize(47, 20))
}

// A request whose tree its tries find changed under the lock three times (ForgetSpellingsForTest):
// on a crafted document in a room that has not settled it, it spells once under the lock, is
// stored and never refused, counts three retries and one spelling under the lock, and logs that
// spelling, which lasts over 2 s; on a near-bound crafted document slowed past H it holds its owner
// lock, summed over every hold, at most H and the hold path's bound, 26.1 s, timed against the
// real H.
func TestJobRowARequestForcedToSpellUnderItsLock(t *testing.T) {
	// Not parallel: it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records
	// every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
	record := recordJob(t)
	run := func(t *testing.T, row string, doc *pmdoc.Node, slowed bool) (jobWrite, map[string]int, string) {
		t.Helper()
		service, artifactID, logs, registry := craftedService(t)
		seedRoom(t, service, artifactID, "Start.\n", doc)
		forgotten := service.ForgetSpellingsForTest(3)
		if slowed {
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(holdBound + time.Second))
			defer restore()
		}
		record.take()
		started := time.Now()
		tries := editRequest(t, service, artifactID, insertOneBlock, nil)
		took := time.Since(started)
		holds, spellings := record.take()
		counts := spellingEventCounts(t, registry)
		under := linesHolding(logs.String(), underLockMessage)
		w := jobWrite{path: "edit", took: took, holds: holds, spellings: spellings}
		printRow(row, w, "under_lock_ms="+lossField(strings.TrimSpace(under), "duration_ms"), countsField(counts))
		if forgotten() != 3 || tries != 3 {
			t.Fatalf("the request made %d tries, %d of them forced, want 3, each forced", tries, forgotten())
		}
		if stored := latestVersionMarkdown(t, service, artifactID); !strings.Contains(stored, "Inserted.") {
			t.Fatal("the request did not store its inserted block")
		}
		if counts[spellingEventRetry] != 3 || counts[spellingEventUnderLock] != 1 {
			t.Errorf("the series counts %v, want 3 retries and 1 spelling under the lock", counts)
		}
		if strings.Count(under, "\n") != 1 || !strings.Contains(under, " path=edit ") {
			t.Errorf("the under-lock lines are %q, want one naming the edit", under)
		}
		return w, counts, under
	}
	t.Run("a crafted document", func(t *testing.T) {
		_, _, under := run(t, "under-lock/crafted", pmdoctest.CopiesDocument(underLockCopies()), false)
		if duration, err := strconv.Atoi(lossField(strings.TrimSpace(under), "duration_ms")); err != nil || duration <= 2000 {
			t.Fatalf("the spelling under the lock lasted %s ms, want over 2000", lossField(strings.TrimSpace(under), "duration_ms"))
		}
	})
	t.Run("a near-bound document slowed past H", func(t *testing.T) {
		doc := nearBoundAt(t, jobSize(pmdoc.MaxDocumentBytes-6<<10, 192<<10), jobSize(25, 4))
		w, _, _ := run(t, "under-lock/near-bound-slowed", doc, true)
		if held := summed(w.holds); held > holdBound+holdPathBound {
			t.Fatalf("the request held its owner lock %s in all, past H and the hold path's bound, %s", held, holdBound+holdPathBound)
		}
	})
}

// A settlement whose read another write's commit outdates three times while it spells starts again
// twice, counting each retry, defers its version, loses no edit, and versions every write's text at
// its next run. Its room holds the 300-node document as its upload reads it, whose spelling
// searches and which an edit can write: an edit of a room holding the crafted tree itself is
// refused, its markdown reading back otherwise.
func TestJobRowASettlementOutdatedThreeTimesDefers(t *testing.T) {
	// Not parallel: it records every spelling and owner-lock hold of the process (recordJob:
	// SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
	record := recordJob(t)
	ctx := context.Background()
	service, artifactID, _, registry := craftedService(t)
	// The writes the hook makes spell within places of their own while the settlement holds one.
	service.SetSpellPlacesForTest(4, holdBound)
	written, err := pmdoc.ParseForWrite(seedlessUpload(t, pmdoctest.CraftedDocument()), nil)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(written)
	seedRoom(t, service, artifactID, "Start.\n", written)
	editAsPeer(t, service, artifactID, appendParagraph("Typed."))
	waitForLandedAppends(t, service, artifactID)
	var commits atomic.Int32
	service.afterSettleReadBeforeLock = func(room string) {
		number := commits.Add(1)
		if number > 3 {
			return
		}
		if err := joinedWrite(service, func(ctx context.Context) error {
			ops := []model.EditOp{{Op: "insert", After: "end", Markdown: fmt.Sprintf("Written %d.", number)}}
			if _, err := service.ApplyOps(ctx, room, ops, spellRunAuthor, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, room, spellRunAuthor)
			return err
		}); err != nil {
			t.Errorf("write the document while its settlement spells: %v", err)
		}
	}
	record.take()
	started := time.Now()
	settleCurrentGeneration(t, service, artifactID)
	took := time.Since(started)
	holds, spellings := record.take()
	counts := spellingEventCounts(t, registry)
	if counts[spellingEventDeferral] != 1 || counts[spellingEventRetry] != 2 {
		t.Fatalf("the series counts %v, want 2 retries and 1 deferral", counts)
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement: %v (%v), want it owing one after the deferral", owed, err)
	}
	printRow("settlement-deferral", jobWrite{path: "room", took: took, holds: holds, spellings: spellings}, "run=deferred", countsField(counts))
	service.afterSettleReadBeforeLock = nil
	started = time.Now()
	settleCurrentGeneration(t, service, artifactID)
	took = time.Since(started)
	holds, spellings = record.take()
	stored := latestVersionMarkdown(t, service, artifactID)
	for _, text := range []string{"Typed.", "Written 1.", "Written 2.", "Written 3."} {
		if !strings.Contains(stored, text) {
			t.Fatalf("the version lacks %q", text)
		}
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document owes a settlement: %v (%v), want none once its next run versioned it", owed, err)
	}
	printRow("settlement-deferral", jobWrite{path: "room", took: took, holds: holds, spellings: spellings}, "run=next", countsField(spellingEventCounts(t, registry)))
}
