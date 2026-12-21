package docs

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// maxSpellingTries is how many spellings a write makes before its issue's owner lock: a request
// whose tree has changed under the lock after that many spells once under it (spellRun), and a
// settlement defers its version (settleRoomWithin).
const maxSpellingTries = 3

// errSpellBeforeLock unwinds a write that found, under its lock, a tree its run has not spelled:
// the run's loop lets go of the lock, spells that tree within its place and runs the write again
// (Service.SpellingTries). It is no refusal and reaches no caller.
var errSpellBeforeLock = errors.New("docs: the write's tree is not the one it spelled before its lock")

// UnwoundForSpelling reports whether err is a write's unwinding to spell its tree before its lock
// (errSpellBeforeLock): no refusal, which the try that meets it answers nothing for, since its
// request runs it again (SpellingTries).
func UnwoundForSpelling(err error) bool {
	return errors.Is(err, errSpellBeforeLock)
}

// spellRun is one request's or one settlement's spellings, carried by its context: each tree it
// spelled with its form, seeds and document, the place it spells within, which it takes at its
// first spelling and holds to its end so that H bounds every try together, and how many spellings
// it made before the lock. A write spells before it takes its issue's owner lock and only reuses
// that spelling under the lock (spell): where the tree under the lock is another, the write lets
// go and spells again, and after maxSpellingTries a request spells once under the lock.
type spellRun struct {
	service *Service

	// mu is held for the whole of a spelling, which one write makes at a time.
	mu sync.Mutex
	// spelled is each tree this run spelled, in the order it spelled them; used is the index of
	// each the try running now took, which its commit logs (logBounds), and logged each whose
	// bound lines were written.
	spelled []runSpelling
	used    []int
	logged  map[int]bool
	place   *spellPlace
	// tries is the spellings made before the lock; underLock is set once it reaches
	// maxSpellingTries, after which a tree the lock finds unspelled is spelled under it. A
	// settlement's run (settlement) never spells under its lock: it defers instead.
	tries      int
	underLock  bool
	settlement bool
	// wanted is the tree the try running now found unspelled under its lock, nil while it found
	// none; refused is a tree whose spelling before the lock failed, whose failure the next try
	// answers under its lock as that spelling would have.
	wanted  *wantedSpelling
	refused *refusedSpelling
	// memo is the run's renders, read-backs, parses and stamps of block ids beside its spellings
	// (writeSearches), and needs each search the try running now found missing from it under its
	// lock, which the run makes before its next try (spellMissed). document and path are the
	// document and write path the run last spelled, which a retry that only makes searches names.
	// freshStamps is how many blocks the try running now gave fresh ids (writeSearches.stampFresh).
	memo           pmdoc.Spellings
	needs          []*pmdoc.NeedsSpelling
	document, path string
	freshStamps    int
	// foreseen is, by document, the form a request's write takes from the live state whose state
	// vector it holds, where the build before its lock found that the write's update in this
	// build's own form would pass the decode cap there (Service.foreseeDecodeCap).
	foreseen map[string]foreseenForm

	// locked says a lock is held for the run: a request's try, from its start to its end, and a
	// settlement's transaction from its owner lock on. spellingUnderLock says the spelling
	// running now is the one a request makes under its lock after its tries, which the path-wide
	// check allows (spellPlace.Searching). Both are read by searches on other goroutines.
	locked            atomic.Bool
	spellingUnderLock atomic.Bool
	// lockTaken is when the try running now first took an owner lock, zero before it does, and
	// lockEnded when its transaction ended, which let go of it (transactionEnded).
	lockTaken, lockEnded time.Time
}

// runSpelling is one tree a run spelled (spellRun.spelled): its document and path, and the tree,
// in a memo of its own (pmdoc.Spellings) that compares a tree with it node for node, block ids,
// seeds and form included.
type runSpelling struct {
	artifactID, path string
	form             pmdoc.Form
	tree             *pmdoc.Node
	memo             pmdoc.Spellings
	spelling         pmdoc.DocumentSpelling
	// base says the spelling is the release before's outcome for tree, taken where the hold path
	// found no rendering the reader takes (baseOutcomeSpelling): memo holds nothing of it.
	base bool
}

// wantedSpelling is a tree a try found unspelled under its lock (spellRun.wanted).
type wantedSpelling struct {
	artifactID, path string
	form             pmdoc.Form
	tree             *pmdoc.Node
}

// refusedSpelling is a tree whose spelling failed before the lock (spellRun.refused).
type refusedSpelling struct {
	wantedSpelling
	err error
}

type spellRunKey struct{}

func withSpellRun(ctx context.Context, run *spellRun) context.Context {
	return context.WithValue(ctx, spellRunKey{}, run)
}

func spellRunFrom(ctx context.Context) *spellRun {
	run, _ := ctx.Value(spellRunKey{}).(*spellRun)
	return run
}

// SpellingTries runs one request's write of documents: prelock, where given, builds each tree the
// write will store from what it can read in memory or on a connection it gives back, and spells
// it, holding no lock and no connection; then try runs the request's transaction from its begin
// to its commit or rollback, under the owner lock, where each spelling only reuses one made
// before (spellInRun) and each search only one its memo keeps (writeSearches). A try that finds a
// tree unspelled or a search missing under its lock unwinds before it commits (errSpellBeforeLock,
// Ledger.Commit refuses it too), and both are made before the next try; after maxSpellingTries
// spellings the next try spells and searches under its lock, once, so no write is refused for its
// tree changing under it. Its error is a wait for a place or a spelling that ctx ended; a
// spelling's own refusal is the next try's to answer.
func (s *Service) SpellingTries(ctx context.Context, prelock func(ctx context.Context), try func(ctx context.Context)) error {
	run := &spellRun{service: s}
	defer run.end()
	ctx = withSpellRun(ctx, run)
	if prelock != nil {
		prelock(ctx)
	}
	for number := 1; ; number++ {
		if s.beforeSpellingTry != nil {
			s.beforeSpellingTry(number, run)
		}
		run.startTry()
		try(ctx)
		run.endTry()
		missed, err := run.spellMissed(ctx)
		if err != nil || !missed {
			return err
		}
	}
}

// spellInRun is form's spelling of tree, the whole of the document artifactID that the write path
// names stores. Under a run (SpellingTries, a settlement's): a tree the run spelled is given that
// spelling again; one it has not is spelled within the run's place where no lock is held for the
// run, unwinds the write where one is (errSpellBeforeLock), and is spelled under the lock on a
// request's try after its tries. With no run, the spelling takes a write place of its own. A tree
// holding no candidate spells nothing and needs no place.
func (s *Service) spellInRun(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	if tree == nil || !pmdoc.HoldsCandidate(tree) {
		return form.Spell(tree)
	}
	if run := spellRunFrom(ctx); run != nil {
		return run.spell(ctx, artifactID, path, form, tree)
	}
	place, err := s.places.take(ctx, false)
	if err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	defer place.release()
	spelling, err := s.spellWithin(place, path, form, tree)
	if err == nil {
		s.logBounds(issueOf(ctx, artifactID), artifactID, path, spelling)
	}
	return spelling, err
}

// spellWithin is form's spelling of tree, written on path, within place. Where the hold path finds
// no rendering the reader takes (pmdoc.ErrHoldUnreadable), the write takes what the release before
// stores for it (baseOutcomeSpelling), as a spelling the hold path held.
func (s *Service) spellWithin(place *spellPlace, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	spelling, err := form.In(place).Spell(tree)
	if errors.Is(err, pmdoc.ErrHoldUnreadable) {
		return baseOutcomeSpelling(path, tree)
	}
	if err == nil && spelling.Rendered {
		countDocumentSpelling(spelling.Markdown)
	}
	return spelling, err
}

// baseOutcomeSpelling is the spelling a write on path takes where the hold path found no rendering
// the reader takes: what the release before stores for tree. That release versioned a settlement's
// room in its bytes, reading nothing back (pmdoc.BaseBytesWithOffsets), so a settlement is never
// refused for them and reads nothing more past H; it stored another write's bytes or refused them
// (pmdoc.BaseOutcome). Its tree is the tree as written, which that release keeps, and every
// top-level block is named held, since past H no reading tells which of them reads otherwise.
func baseOutcomeSpelling(path string, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	var markdown string
	var offsets []pmdoc.BlockOffset
	var err error
	if path == pathSettlement && !jobrowsPlant("c12d") {
		markdown, offsets, err = pmdoc.BaseBytesWithOffsets(tree)
	} else if markdown, err = pmdoc.BaseOutcome(tree); err == nil {
		if rendered, unsearched, renderErr := pmdoc.RenderUnsearched(tree); renderErr == nil && rendered == markdown {
			offsets = unsearched
		}
	}
	if err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	spelling := pmdoc.DocumentSpelling{Tree: tree, Markdown: markdown, Offsets: offsets, Rendered: true, Fits: true, Held: &pmdoc.HeldSpelling{}}
	for index, block := range tree.Children {
		id := block.ID()
		if id == "" {
			id = strconv.Itoa(index)
		}
		spelling.Held.Blocks = append(spelling.Held.Blocks, id)
	}
	return spelling, nil
}

// spell is spellInRun under r (spellInRun).
func (r *spellRun) spell(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.document, r.path = artifactID, path
	if spelling, index, ok := r.lookup(form, tree); ok {
		r.used = append(r.used, index)
		return spelling, nil
	}
	if refused := r.refused; refused != nil && refused.form.In(nil) == form.In(nil) && refused.tree.EqualWithBlockIDs(tree) {
		return pmdoc.DocumentSpelling{}, refused.err
	}
	switch {
	case !r.locked.Load():
		spelling, index, err := r.spellBefore(ctx, wantedSpelling{artifactID: artifactID, path: path, form: form, tree: tree})
		if err == nil {
			r.used = append(r.used, index)
		}
		return spelling, err
	case r.underLock:
		if jobrowsPlant("c16") && r.place != nil {
			r.place.deadline = time.Now().Add(24 * time.Hour)
		}
		r.service.countSpellingEvent(spellingEventRetry)
		r.spellingUnderLock.Store(true)
		started := time.Now()
		spelling, index, err := r.spellLocked(ctx, artifactID, path, form, tree)
		r.spellingUnderLock.Store(false)
		r.service.countSpellingEvent(spellingEventUnderLock)
		logUnderLock(r.service.log(), artifactID, issueOf(ctx, artifactID), alertPath(path), time.Since(started))
		if err == nil {
			r.used = append(r.used, index)
		}
		return spelling, err
	}
	r.wanted = &wantedSpelling{artifactID: artifactID, path: path, form: form, tree: tree}
	return pmdoc.DocumentSpelling{}, errSpellBeforeLock
}

// lookup is the spelling r made of tree in form, and its index in r.spelled. A tree that differs
// from a spelled one only in the ids of blocks the write minted, which each build of the write
// mints afresh, is given that spelling with its ids (carriedSpelling). A tree whose spelling is the
// release before's outcome (runSpelling.base) is given it again where it is that very tree.
func (r *spellRun) lookup(form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, int, bool) {
	for index := range r.spelled {
		spelled := &r.spelled[index]
		if spelled.base {
			if spelled.form.In(nil) == form.In(nil) && spelled.tree.EqualWithBlockIDs(tree) {
				spelling := spelled.spelling
				spelling.Tree = tree
				return spelling, index, true
			}
			continue
		}
		if spelling, ok := spelled.memo.Lookup(form, tree); ok {
			return spelling, index, true
		}
	}
	for index := range r.spelled {
		spelled := &r.spelled[index]
		if spelled.base || spelled.form.In(nil) != form.In(nil) || !spelled.tree.Equal(tree) {
			continue
		}
		if spelling, ok := carriedSpelling(spelled, form, tree); ok {
			return spelling, index, true
		}
	}
	return pmdoc.DocumentSpelling{}, 0, false
}

// made is the spelling r made of tree in form, where it made one (lookup): it spells nothing and
// leaves no tree wanted.
func (r *spellRun) made(form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, bool) {
	if r == nil {
		return pmdoc.DocumentSpelling{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	spelling, _, ok := r.lookup(form, tree)
	return spelling, ok
}

// spellLocked spells tree in form within r's place, which it takes at r's first spelling, and
// keeps the spelling. Its caller holds r.mu.
func (r *spellRun) spellLocked(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, int, error) {
	if err := r.takePlace(ctx); err != nil {
		return pmdoc.DocumentSpelling{}, 0, err
	}
	spelled := runSpelling{artifactID: artifactID, path: path, form: form.In(nil), tree: tree}
	var err error
	if spelled.spelling, err = spelled.memo.Spell(form.In(r.place), tree); errors.Is(err, pmdoc.ErrHoldUnreadable) {
		if spelled.spelling, err = baseOutcomeSpelling(path, tree); err != nil {
			return pmdoc.DocumentSpelling{}, 0, err
		}
		spelled.memo, spelled.base = pmdoc.Spellings{}, true
		return spelled.spelling, r.keep(spelled), nil
	}
	if err != nil {
		return pmdoc.DocumentSpelling{}, 0, err
	}
	if spelled.spelling.Rendered {
		countDocumentSpelling(spelled.spelling.Markdown)
	}
	return spelled.spelling, r.keep(spelled), nil
}

// foreseenForm is the form a write takes from the live state of vector (spellRun.foreseen).
type foreseenForm struct {
	vector crdt.StateVector
	form   pmdoc.Form
}

// foresee records that a write of artifactID starts in form from the live state of vector.
func (r *spellRun) foresee(artifactID string, vector crdt.StateVector, form pmdoc.Form) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.foreseen == nil {
		r.foreseen = map[string]foreseenForm{}
	}
	r.foreseen[artifactID] = foreseenForm{vector: vector, form: form}
}

// foreseenForm is the form a write of artifactID takes from the live state of vector, where the
// build before its lock foresaw it from that very state, and whether it did.
func (r *spellRun) foreseenForm(artifactID string, vector crdt.StateVector) (pmdoc.Form, bool) {
	if r == nil {
		return pmdoc.Form{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	foreseen, ok := r.foreseen[artifactID]
	if !ok || !maps.Equal(foreseen.vector, vector) {
		return pmdoc.Form{}, false
	}
	return foreseen.form, true
}

// keep records spelled on r and answers its index.
func (r *spellRun) keep(spelled runSpelling) int {
	noteRunSpelling(spelled)
	r.spelled = append(r.spelled, spelled)
	return len(r.spelled) - 1
}

// takePlace takes r's place at its first spelling or search; r holds it to its end. Its caller
// holds r.mu.
func (r *spellRun) takePlace(ctx context.Context) error {
	if r.place != nil {
		return nil
	}
	place, err := r.service.places.take(ctx, false)
	if err != nil {
		return err
	}
	place.run = r
	r.place = place
	return nil
}

// search runs fn on r's memo (writeSearches): within r's place where no lock is held for r, and on
// a request's try under its lock after its tries; otherwise on the memo's lookup-only view, whose
// answer to a search the memo lacks r records, to make before its next try (spellMissed), and
// answers as errSpellBeforeLock, so the write unwinds.
func (r *spellRun) search(ctx context.Context, fn func(memo *pmdoc.Spellings, form pmdoc.Form) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locked.Load() && !r.underLock {
		err := fn(r.memo.LookupOnly(), pmdoc.Form{})
		var need *pmdoc.NeedsSpelling
		if errors.As(err, &need) {
			r.needs = append(r.needs, need)
			return errSpellBeforeLock
		}
		return err
	}
	if err := r.takePlace(ctx); err != nil {
		return err
	}
	if r.locked.Load() {
		if jobrowsPlant("c16") {
			r.place.deadline = time.Now().Add(24 * time.Hour)
		}
		r.spellingUnderLock.Store(true)
		defer r.spellingUnderLock.Store(false)
	}
	return fn(&r.memo, pmdoc.Form{}.In(r.place))
}

// spellMissed makes, between two tries and holding no lock, what the try before found missing
// under its lock, as one try of r's: the tree it found unspelled (spellBefore) and each search its
// memo lacked, within r's place. A try after the run's first spelling counts a retry, and a
// settlement's loop counts its own (settleRoomWithin). It answers false where the try found
// nothing missing. A spelling or search that ctx ended ends the request; any other failure is the
// next try's to meet.
func (r *spellRun) spellMissed(ctx context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	wanted, needs := r.wanted, r.needs
	r.wanted, r.needs = nil, nil
	if wanted == nil && len(needs) == 0 {
		return false, nil
	}
	if wanted != nil {
		r.document, r.path = wanted.artifactID, wanted.path
	}
	if r.tries > 0 && !r.settlement {
		r.service.countSpellingEvent(spellingEventRetry)
		r.service.log().Info("dispatch: a write let go of its lock to spell again",
			"artifact", r.document, "path", alertPath(r.path), "try", r.tries+1)
	}
	if wanted != nil {
		spelling, _, err := r.spellBefore(ctx, *wanted)
		if err != nil && ctx.Err() != nil {
			return true, err
		}
		// A request's spelling with losses is the one an edit's judgement of its stored text
		// reads in the release before's bytes under the lock (judgedTexts), so that read is made
		// with it; a settlement judges nothing.
		if err == nil && len(spelling.Losses) > 0 && !r.settlement {
			if _, err := r.memo.LossyAsBaseBytes(pmdoc.Form{}.In(r.place), boundedAsStored(wanted.form.Tree(wanted.tree), spelling)); err != nil && ctx.Err() != nil {
				return true, err
			}
		}
	} else {
		r.counted()
	}
	if err := r.takePlace(ctx); err != nil {
		return true, err
	}
	for _, need := range needs {
		if err := r.memo.Fill(need, pmdoc.Form{}.In(r.place)); err != nil && ctx.Err() != nil {
			return true, err
		}
	}
	return true, nil
}

// spellBefore spells wanted holding no lock, a try of r's: a spelling that fails is the refusal a
// later try answers for the same tree under its lock (refused). Its caller holds r.mu.
func (r *spellRun) spellBefore(ctx context.Context, wanted wantedSpelling) (pmdoc.DocumentSpelling, int, error) {
	spelling, index, err := r.spellLocked(ctx, wanted.artifactID, wanted.path, wanted.form, wanted.tree)
	if err != nil && ctx.Err() == nil {
		r.refused = &refusedSpelling{wantedSpelling: wanted, err: err}
	}
	r.counted()
	return spelling, index, err
}

// counted counts a try of r's made before the lock; once r has made maxSpellingTries, a request's
// next try spells and searches under its lock. Its caller holds r.mu.
func (r *spellRun) counted() {
	r.tries++
	if r.tries >= maxSpellingTries && !r.settlement && !jobrowsPlant("c33b") {
		r.underLock = true
	}
}

// startTry marks a request's try begun: from here to its end a lock may be held for it.
func (r *spellRun) startTry() {
	r.mu.Lock()
	r.wanted, r.needs, r.used, r.lockTaken, r.lockEnded, r.freshStamps = nil, nil, nil, time.Time{}, time.Time{}, 0
	r.mu.Unlock()
	r.locked.Store(true)
}

// endTry marks the try ended, its transaction committed or rolled back, and records its owner
// lock's hold (noteOwnerLockHold), to where its transaction ended (transactionEnded) where the
// try ended one.
func (r *spellRun) endTry() {
	r.locked.Store(false)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.lockTaken.IsZero() {
		end := r.lockEnded
		if end.IsZero() {
			end = time.Now()
		}
		r.service.noteOwnerLockHold(r.lockTaken, end)
	}
}

// transactionEnded records that the transaction of the try running now ended, committed or
// rolled back, which lets go of every owner lock it took: what the try does after it, such as
// publishing what it committed, holds none.
func (r *spellRun) transactionEnded() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.lockTaken.IsZero() && r.lockEnded.IsZero() {
		r.lockEnded = time.Now()
	}
}

// resetTry readies r for a settlement's next try, which holds no lock until its owner lock.
func (r *spellRun) resetTry() {
	r.mu.Lock()
	r.wanted, r.needs, r.used, r.lockTaken, r.lockEnded, r.freshStamps = nil, nil, nil, time.Time{}, time.Time{}, 0
	r.mu.Unlock()
}

// missed reports whether the try running now found a tree unspelled or a search missing under its
// lock, which its commit refuses (Ledger.Commit).
func (r *spellRun) missed() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wanted != nil || len(r.needs) > 0
}

// end gives the run's place back.
func (r *spellRun) end() {
	r.mu.Lock()
	place := r.place
	r.place = nil
	r.mu.Unlock()
	place.release()
}

// lockHeldForSearch reports whether a search started under r runs while a lock is held for it,
// other than the spelling a request makes under its lock after its tries (spellPlace.Searching).
func (r *spellRun) lockHeldForSearch() bool {
	return r != nil && r.locked.Load() && !r.spellingUnderLock.Load()
}

// noteOwnerLock records that the write running in ctx took an owner lock: its run counts a lock
// held from then on, and the hold is recorded from its first take to the end of its try
// (noteOwnerLockHold).
func noteOwnerLock(ctx context.Context) {
	run := spellRunFrom(ctx)
	if run == nil {
		return
	}
	run.locked.Store(true)
	run.mu.Lock()
	if run.lockTaken.IsZero() {
		run.lockTaken = time.Now()
	}
	run.mu.Unlock()
}

// NoteOwnerLock is noteOwnerLock for an owner lock a caller of the service takes itself (api's
// requireOpenOwnerStatus and its other takes of store.LockOwner).
func NoteOwnerLock(ctx context.Context) { noteOwnerLock(ctx) }

// ownerLockHolds is the record a test installs over each owner-lock hold of a write run under a
// spelling run (SpellingTries), from its first take to its try's end (OwnerLockHoldsForTest).
var ownerLockHolds atomic.Pointer[func(start, end time.Time)]

// OwnerLockHoldsForTest records, through record, each owner-lock hold of a write under a spelling
// run, from its first take to its commit or rollback, so a test sums a write's holds; restore puts
// the record back.
func OwnerLockHoldsForTest(record func(start, end time.Time)) (restore func()) {
	previous := ownerLockHolds.Swap(&record)
	return func() { ownerLockHolds.Store(previous) }
}

func (s *Service) noteOwnerLockHold(start, end time.Time) {
	if record := ownerLockHolds.Load(); record != nil {
		(*record)(start, end)
	}
}

// SetSpellPlacesForTest replaces the service's places with capacity places whose spellings search
// for at most hold (H), so a test brings a spelling past H without waiting 21.1 s.
func (s *Service) SetSpellPlacesForTest(capacity int, hold time.Duration) {
	s.places = newSpellPlaces(capacity, hold, time.Now)
}

// SpellPlacesHeldForTest is how many of the service's places spellings hold now, and how many it
// has, so a test whose requests must run while writes spell waits for those writes to hold their
// places.
func (s *Service) SpellPlacesHeldForTest() (held, capacity int) {
	s.places.mu.Lock()
	defer s.places.mu.Unlock()
	return s.places.held, s.places.capacity
}

// ForgetSpellingsForTest makes the first tries tries of each request find their trees unspelled
// under their locks, as tries whose spellings before the lock went stale do, so a test brings a
// request to run again; forgotten answers how many tries it has made forget.
func (s *Service) ForgetSpellingsForTest(tries int) (forgotten func() int) {
	var count atomic.Int32
	s.beforeSpellingTry = func(number int, run *spellRun) {
		if number > tries {
			return
		}
		run.mu.Lock()
		run.spelled = nil
		run.mu.Unlock()
		count.Add(1)
	}
	return func() int { return int(count.Load()) }
}

// logUsed writes the bound lines of each spelling the try that committed took (logBounds), once
// for each spelling, issue naming each document's issue as the committed transaction read it
// under its owner lock.
func (r *spellRun) logUsed(issue func(artifactID string) string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, index := range r.used {
		if r.logged[index] {
			continue
		}
		if r.logged == nil {
			r.logged = make(map[int]bool)
		}
		r.logged[index] = true
		spelled := r.spelled[index]
		r.service.logBounds(issue(spelled.artifactID), spelled.artifactID, spelled.path, spelled.spelling)
	}
}

// logBounds writes what a spelling a write stored stopped at: at the work bound, a line for each
// node it left lossy unread, whatever else its loss's cause combines, and one count; at H, one line
// naming each top-level block whose stored parse differs from the written block, and one count.
func (s *Service) logBounds(issue, artifactID, path string, spelling pmdoc.DocumentSpelling) {
	if spelling.Stopped {
		for _, loss := range spelling.Losses {
			if strings.Contains(loss.Cause, pmdoc.CauseWorkBound) {
				logWorkBoundStop(s.log(), artifactID, issue, alertPath(path), loss.Writer, loss.Shape, loss.BlockID)
			}
		}
		s.countSpellingEvent(spellingEventWorkBound)
	}
	if held := spelling.Held; held != nil {
		logHoldBoundStop(s.log(), artifactID, issue, alertPath(path), held.Blocks, held.Passes)
		s.countSpellingEvent(spellingEventHoldBound)
	}
}

// issueOf is the issue of the document artifactID as the transaction ctx joined read it under its
// owner lock, "" where it has not, and for a project document with no issue.
func issueOf(ctx context.Context, artifactID string) string {
	return ledgerIssue(ledgerFrom(ctx), artifactID)
}

func ledgerIssue(ledger *Ledger, artifactID string) string {
	held, locked := ledger.heldOwner(artifactID)
	if !locked || held.owner.IssueKey == nil {
		return ""
	}
	return *held.owner.IssueKey
}

// alertPath is the write path a spelling's bound and lock lines name, in the words the alert's
// filter reads.
func alertPath(path string) string {
	switch path {
	case pathReplace:
		return "upload"
	case pathAskBlock:
		return "ask"
	case pathSettlementRepair:
		return pathSettlement
	}
	return path
}
