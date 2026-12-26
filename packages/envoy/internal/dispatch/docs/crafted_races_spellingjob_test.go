//go:build spellingjob

package docs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"runtime"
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
// transaction's end, its first read before the lock, its tries before the lock, and when it wrote
// a version; and, for the read its transaction went on with (afterSettleTreeRead), the last
// keystroke that read holds and the document's head version under its lock (head -1 where no
// read went on, or the head's query failed).
type steadyRun struct {
	start, read, end, versioned time.Time
	tries, readKey, head        int
	goroutine                   uint64
}

// keystroke is a keystroke the steady-edit row types, " k<n>.", whose n counts up from 1.
var keystroke = regexp.MustCompile(` k(\d+)\.`)

// lastKeystroke is the highest n of the keystrokes text holds, 0 where it holds none.
func lastKeystroke(text string) int {
	last := 0
	for _, match := range keystroke.FindAllStringSubmatch(text, -1) {
		if n, _ := strconv.Atoi(match[1]); n > last {
			last = n
		}
	}
	return last
}

// treeText is the text of tree's nodes, joined with nothing between them.
func treeText(tree *pmdoc.Node) string {
	var text strings.Builder
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		text.WriteString(node.Text)
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(tree)
	return text.String()
}

// goroutineID is the id of the calling goroutine, the number its stack's first line names.
func goroutineID() uint64 {
	var buf [64]byte
	line := string(buf[:runtime.Stack(buf[:], false)])
	id, _ := strconv.ParseUint(strings.Fields(strings.TrimPrefix(line, "goroutine "))[0], 10, 64)
	return id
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

// At least a minute of bursts of keystrokes in the room of a document of the larger real
// document's size and candidate count, built here: after the first burst, each burst lands as a
// settlement has read and spelled the room before its lock (afterSettleReadBeforeLock), so it lands
// while that settlement spells, and the burst after it waits for the next settlement's read. Its
// first settlement must repair an HTML value no markdown spells, and each of that settlement's
// first two tries works past half the budget, so a second try needs a budget of its own. The
// bursts go on until the first settlement to read has spelled its first try and one more burst has
// landed after it, which starts that settlement again, however long the spelling takes; then one
// pause lasts twice the settle delay plus the document's spelling, and the bursts resume once no
// settlement runs or is armed, until a minute (30 s at the reduced size) has passed since the row
// began or one more settlement has versioned, whichever is later. Every edit is kept, no settlement
// versions before that pause, the settlement the bursts outdated versions during it and started
// again at least once, every settlement that read the room after the repair committed versions the
// tree it read, none of them defers, and no line logs cause=work-bound. An API edit of another
// block, made inside the first burst after the long pause, with no settlement started until it is
// stored, types before each of its tries, spells under the lock, is stored, and logs a spelling
// under 2 s; before the long pause it would version the repaired room itself.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowSteadyEditsForAMinute(t *testing.T) {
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

	// Two settlements of the room can overlap: a timer armed by a keystroke starts the next while
	// the last still runs. Each runs its hooks on its own goroutine, so each hook names its run by
	// the calling goroutine (goroutineID).
	var mu sync.Mutex
	var runs []*steadyRun
	active := map[uint64]*steadyRun{}
	runOf := func() *steadyRun {
		if run := active[goroutineID()]; run != nil {
			return run
		}
		return &steadyRun{}
	}
	// settledSince reports whether a settlement has written a version since since and ended its
	// transaction: one whose transaction is still open can version keystrokes typed after its
	// read, which it reads again after its repairs.
	settledSince := func(since time.Time) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.ContainsFunc(runs, func(run *steadyRun) bool {
			return run.versioned.After(since) && run.end.After(run.versioned)
		})
	}
	var typing *typist
	var typed []string
	var keys atomic.Int32
	key := func() error {
		token := " k" + strconv.Itoa(int(keys.Add(1))) + "."
		mu.Lock()
		typed = append(typed, token)
		mu.Unlock()
		return typing.key(service, artifactID, token)
	}
	var bursting atomic.Bool
	var bursts atomic.Int32
	var lastBurst atomic.Int64
	burst := func() {
		for range 10 {
			if err := key(); err != nil {
				t.Errorf("type: %v", err)
				return
			}
		}
		bursts.Add(1)
		lastBurst.Store(time.Now().UnixNano())
	}
	// While the API edit runs, a settlement that arms waits to start until the edit is stored: the
	// edit's commits would outdate that settlement's read, and it would start again and defer.
	var apiGate atomic.Pointer[chan struct{}]
	service.beforeSettleStart = func(string) {
		if gate := apiGate.Load(); gate != nil {
			<-*gate
		}
		mu.Lock()
		run := &steadyRun{start: time.Now(), head: -1, goroutine: goroutineID()}
		runs = append(runs, run)
		active[run.goroutine] = run
		mu.Unlock()
	}
	service.afterSettleReadBeforeLock = func(string) {
		mu.Lock()
		run := runOf()
		run.tries++
		if run.read.IsZero() {
			run.read = time.Now()
		}
		mu.Unlock()
		if bursting.Load() {
			burst()
		}
	}
	// It runs under the document's owner lock, where no other write can version the document.
	service.afterSettleTreeRead = func(_ string, read *pmdoc.Node) {
		head := -1
		if err := service.store.Pool.QueryRow(context.Background(), `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, artifactID).Scan(&head); err != nil {
			head = -1
		}
		mu.Lock()
		run := runOf()
		run.readKey, run.head = lastKeystroke(treeText(read)), head
		mu.Unlock()
	}
	service.afterSettleVersionWrite = func(string) error {
		mu.Lock()
		runOf().versioned = time.Now()
		mu.Unlock()
		return nil
	}
	service.afterSettleTransaction = func(string) {
		mu.Lock()
		runOf().end = time.Now()
		mu.Unlock()
	}
	service.settle = DefaultSettle
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return doc })
	waitForLandedAppends(t, service, artifactID)
	record.take()

	typing = newTypist(t, service, artifactID, len(doc.Children)-1)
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
	minute := jobSize(60*time.Second, 30*time.Second)
	began := time.Now()
	bursting.Store(true)
	burst()
	// The first settlement to read the room is the one that repairs it: the bursts go on until its
	// first try has spelled and one more burst has landed after it, which outdates that try on any
	// node.
	var outdated *steadyRun
	testwait.Until(t, "the bursts until the first settlement to read has spelled its first try and one more burst has landed after it", func() (int32, bool) {
		landed := time.Unix(0, lastBurst.Load())
		mu.Lock()
		defer mu.Unlock()
		for _, run := range runs {
			if !run.read.IsZero() && (outdated == nil || run.read.Before(outdated.read)) {
				outdated = run
			}
		}
		return bursts.Load(), outdated != nil && landed.After(outdated.read)
	})
	bursting.Store(false)
	longStart := time.Now()
	pause := 2*service.settle + spelling
	testwait.Until(t, "the long pause, twice the settle delay plus the document's spelling", func() (time.Duration, bool) {
		return time.Since(longStart), time.Since(longStart) >= pause
	})
	// The bursts and the API edit resume once no settlement that overlapped the one versioning in
	// the pause is still running.
	testwait.Until(t, "no settlement running or armed after the long pause", func() (string, bool) {
		err := service.IdleForTest(context.Background())
		return fmt.Sprint(err), err == nil
	})
	longEnd := time.Now()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	apiGate.Store(&gate)
	bursting.Store(true)
	burst()
	apiStarted := time.Now()
	go func() {
		tries, err := editRequestOf(service, artifactID, []model.EditOp{{Op: "replace", Find: "API target.", With: "API edited."}})
		api <- apiOutcome{tries, time.Since(apiStarted), err}
	}()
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
	// A burst after the edit's version gives the settlement it held off a tree to version.
	burst()
	release()
	testwait.Until(t, "the bursts until a minute has passed and one more settlement has versioned", func() (int32, bool) {
		return bursts.Load(), time.Since(began) >= minute && settledSince(longEnd)
	})
	bursting.Store(false)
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
	// A settlement whose arming a later keystroke replaced stops before its read and settles
	// nothing; the row's settlements are those that read the room.
	runs = slices.DeleteFunc(runs, func(run *steadyRun) bool { return run.tries == 0 })
	repair := -1
	for index, run := range runs {
		if !run.versioned.IsZero() {
			repair = index
			break
		}
	}
	defer func() {
		within := func(run *steadyRun, end time.Time) ([]jobHold, []jobSpelling) {
			var inHolds []jobHold
			var inSpellings []jobSpelling
			for _, hold := range holds {
				if !hold.start.Before(run.start) && !hold.end.After(end) {
					inHolds = append(inHolds, hold)
				}
			}
			for _, s := range spellings {
				if s.path == pathSettlement && s.goroutine == run.goroutine {
					inSpellings = append(inSpellings, s)
				}
			}
			return inHolds, inSpellings
		}
		sinceBegan := func(at time.Time) int64 {
			if at.IsZero() {
				return -1
			}
			return at.Sub(began).Milliseconds()
		}
		for index, run := range runs {
			end := run.end
			if end.IsZero() {
				end = time.Now()
			}
			runHolds, runSpellings := within(run, end)
			printRow("steady-edits", jobWrite{path: "room", took: end.Sub(run.start), holds: runHolds, spellings: runSpellings},
				fmt.Sprintf("run=%d tries=%d versioned=%t repair=%t ended=%t at_ms=%d read_ms=%d read_key=%d head=%d first_choice=%d half_budget=%d", index, run.tries, !run.versioned.IsZero(), index == repair, !run.end.IsZero(), run.start.Sub(began).Milliseconds(), sinceBegan(run.read), run.readKey, run.head, first, half))
		}
		var apiSpellings []jobSpelling
		for _, s := range spellings {
			if s.path == pathEdit {
				apiSpellings = append(apiSpellings, s)
			}
		}
		repairCommit := time.Time{}
		if repair >= 0 {
			repairCommit = runs[repair].end
		}
		printRow("steady-edits", jobWrite{path: "edit", took: edit.took, spellings: apiSpellings},
			fmt.Sprintf("tries=%d under_lock_ms=%d long_pause_ms=%d own_spelling_ms=%d long_pause_at_ms=%d repair_commit_ms=%d", edit.tries, duration, longEnd.Sub(longStart).Milliseconds(), spelling.Milliseconds(), longStart.Sub(began).Milliseconds(), sinceBegan(repairCommit)), countsField(counts))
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
	if repair < 0 || runs[repair].versioned.Before(longStart) || runs[repair].versioned.After(longStart.Add(pause)) {
		t.Fatalf("the first settlement to version is run %d of %d, want one versioning during the long pause, %v to %v", repair, len(runs), longStart, longStart.Add(pause))
	}
	if runs[repair] != outdated {
		t.Fatalf("the first settlement to version is run %d, not the first to read the room, whose try the bursts outdated", repair)
	}
	if runs[repair].tries < 2 {
		t.Fatalf("the repairing settlement made %d tries, want it to start again at least once", runs[repair].tries)
	}
	// The settlements after the repair are those whose read before the lock came after the
	// repairing settlement's commit: one that read the room before it holds the unrepaired value,
	// repairs it again, and is the repairing settlement's own overlap. Each of them versions the
	// tree it read: the version it writes, the one after its head, holds the keystrokes it read and
	// no later one, and one that writes none read nothing its head version lacks. None defers.
	repairCommit := runs[repair].end
	timeline := func() string {
		var lines []string
		for index, run := range runs {
			lines = append(lines, fmt.Sprintf("run %d: start %s read %s versioned %s end %s tries %d read_key %d head %d", index, run.start.Format(time.StampMilli),
				run.read.Format(time.StampMilli), run.versioned.Format(time.StampMilli), run.end.Format(time.StampMilli), run.tries, run.readKey, run.head))
		}
		return fmt.Sprintf("the repair committed at %s\n%s", repairCommit.Format(time.StampMilli), strings.Join(lines, "\n"))
	}
	keystrokesOf := func(number int) int {
		var markdown string
		if err := service.store.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&markdown); err != nil {
			t.Fatalf("read version %d: %v\n%s", number, err, timeline())
		}
		return lastKeystroke(markdown)
	}
	for index, run := range runs[repair+1:] {
		if !run.read.After(repairCommit) {
			continue
		}
		if run.head < 0 {
			t.Fatalf("settlement %d read the room after the repair committed, and its head version is unknown\n%s", repair+1+index, timeline())
		}
		if !run.versioned.IsZero() {
			if held := keystrokesOf(run.head + 1); held != run.readKey {
				t.Fatalf("settlement %d read the room holding keystrokes to k%d and wrote version %d, which holds them to k%d: it did not version the tree it read\n%s",
					repair+1+index, run.readKey, run.head+1, held, timeline())
			}
			continue
		}
		if held := keystrokesOf(run.head); held < run.readKey {
			t.Fatalf("settlement %d read the room after the repair committed, holding keystrokes to k%d, and versioned nothing over its head version %d, which holds them to k%d: it did not version the tree it read\n%s",
				repair+1+index, run.readKey, run.head, held, timeline())
		}
	}
	for _, line := range strings.SplitAfter(linesHolding(logs.String(), "a settlement deferred its version"), "\n") {
		if line == "" || !timeField(t, line).After(runs[repair].versioned) {
			continue
		}
		// A settlement logs its deferral once its last transaction has ended: the deferring one
		// is the unversioned settlement whose last transaction ended last before the line. The
		// line's time is cut to the millisecond, so a run that ended within that millisecond
		// counts as before it.
		at, deferring := timeField(t, line).Add(time.Millisecond), -1
		for index, run := range runs {
			if run.versioned.IsZero() && !run.end.IsZero() && !run.end.After(at) && (deferring < 0 || run.end.After(runs[deferring].end)) {
				deferring = index
			}
		}
		if deferring < 0 || runs[deferring].read.After(repairCommit) {
			t.Fatalf("a settlement deferred after the repair, run %d: %s\n%s", deferring, line, timeline())
		}
	}
	// A settlement that overlaps the repairing one keeps spellings of its own between the repairing
	// settlement's tries, so its tries are the spellings kept on its goroutine.
	var tries []uint64
	for _, s := range spellings {
		if s.path == pathSettlement && s.goroutine == runs[repair].goroutine {
			tries = append(tries, s.spelling.Work)
		}
	}
	if len(tries) < 2 || tries[0] <= half || tries[1] <= half {
		t.Fatalf("the repairing settlement's tries worked %v, want its first two each past half the budget, %d", tries, half)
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
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowAnEditLandingWhileASettlementSpells(t *testing.T) {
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
// a spelling takes over 2 s. SPELLINGJOB_UNDER_LOCK_COPIES sets another count for a node type whose
// cores run faster or slower.
func underLockCopies() int {
	return jobInt("SPELLINGJOB_UNDER_LOCK_COPIES", jobSize(47, 20))
}

// A request whose tree its tries find changed under the lock three times (ForgetSpellingsForTest):
// on a crafted document in a room that has not settled it, under the raised H (workBoundService),
// since two spellings that the work bound stops take most of H and the hold path would take the
// rest, it spells once under the lock a full spelling, with no hold path, that lasts over 2 s from
// its hold's start, is stored and never refused, counts three retries and one spelling under the
// lock, and logs that spelling; on a near-bound crafted document slowed past H it holds its owner
// lock, summed over every hold, at most H and the hold path's bound scaled by the machine factor
// (machineFactor), timed against the real H. Each line prints the H its places ran under.
//
//nolint:paralleltest // it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
func TestJobRowARequestForcedToSpellUnderItsLock(t *testing.T) {
	record := recordJob(t)
	run := func(t *testing.T, row string, doc *pmdoc.Node, slowed, raised bool, extra ...string) (jobWrite, map[string]int, string) {
		t.Helper()
		newService := craftedService
		if raised {
			newService = workBoundService
		}
		service, artifactID, logs, registry := newService(t)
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
		printRow(row, w, append([]string{"under_lock_ms=" + lossField(strings.TrimSpace(under), "duration_ms"), fmt.Sprintf("h_ms=%d", service.places.hold.Milliseconds()), countsField(counts)}, extra...)...)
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
		w, _, under := run(t, "under-lock/crafted", pmdoctest.CopiesDocument(underLockCopies()), false, true)
		last := w.holds[len(w.holds)-1]
		var spelled []jobSpelling
		for _, s := range w.spellings {
			if !s.at.Before(last.start) && !s.at.After(last.end) {
				spelled = append(spelled, s)
			}
		}
		if len(spelled) != 1 {
			t.Fatalf("%d spellings ended in the request's last hold, want the one under the lock", len(spelled))
		}
		if held := spelled[0].spelling.Held; held != nil {
			t.Fatalf("the spelling under the lock took the hold path (%d blocks held), want a full spelling", len(held.Blocks))
		}
		if took := spelled[0].at.Sub(last.start); took <= 2*time.Second {
			t.Fatalf("the spelling under the lock ended %s after its hold's start, want over 2 s", took)
		}
		if duration, err := strconv.Atoi(lossField(strings.TrimSpace(under), "duration_ms")); err != nil || duration <= 2000 {
			t.Fatalf("the spelling under the lock lasted %s ms, want over 2000", lossField(strings.TrimSpace(under), "duration_ms"))
		}
	})
	t.Run("a near-bound document slowed past H", func(t *testing.T) {
		reference, f := machineFactor(t)
		bound := holdBound + scaledHoldPath(f)
		doc := nearBoundAt(t, jobSize(pmdoc.MaxDocumentBytes-6<<10, 192<<10), jobSize(25, 4))
		w, _, _ := run(t, "under-lock/near-bound-slowed", doc, true, false, factorFields(reference, f, bound))
		if held := summed(w.holds); held > bound {
			t.Fatalf("the request held its owner lock %s in all, past H and the hold path's bound scaled by f=%.3f, %s", held, f, bound)
		}
	})
}

// A settlement whose read another write's commit outdates three times while it spells starts again
// twice, counting each retry, defers its version, loses no edit, and versions every write's text at
// its next run. Its room holds the 300-node document as its upload reads it, whose spelling
// searches and which an edit can write: an edit of a room holding the crafted tree itself is
// refused, its markdown reading back otherwise.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowASettlementOutdatedThreeTimesDefers(t *testing.T) {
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
