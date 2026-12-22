package docs

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	// tries is the spellings made before the lock; underLock says the request's try running now
	// started once tries reached maxSpellingTries (startTry), so a tree its lock finds unspelled
	// is spelled under it. A settlement's run (settlement) starts no request's try, so it never
	// spells under its lock: it defers instead (settleRoomWithin); and it judges nothing
	// (spellMissed).
	tries      int
	underLock  bool
	settlement bool
	// wanted is the tree the try running now found unspelled under its lock, nil while it found
	// none; refused is a tree whose spelling before the lock failed, whose failure the next try
	// answers under its lock as that spelling would have. answered is, by document, the release
	// before's refusal the hold path took (pmdoc.HeldRefusal) that the try running now answered
	// (answer), which the run logs once its last try ends (logAnswered).
	wanted   *wantedSpelling
	refused  *refusedSpelling
	answered map[string]answeredRefusal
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
	// measured is, by rendering, the size the run measured of it (spellRun.measure), so the try
	// under the lock weighs what the build before it weighed without measuring it again.
	measuredMu sync.Mutex
	measured   map[string]pmdoc.DocumentSize

	// locked says a lock is held for the run: a request's try, from its start to its end, and a
	// settlement's transaction from its owner lock on. It is read by searches on other
	// goroutines, and so is what the path-wide check keeps of the run (spellGuard).
	locked atomic.Bool
	spellGuard
	// holds is each owner-lock take of the try running now, in the order it began them
	// (withSpellRun).
	holds []ownerLockHold
}

// runSpelling is one tree a run spelled (spellRun.spelled): its document and path, and the tree,
// in a memo of its own (pmdoc.Spellings) that compares a tree with it node for node, block ids,
// seeds and form included. Where the spelling is the release before's outcome, which the hold
// path took where it found no rendering the reader takes (heldAsBase), the memo holds nothing of
// it. issue is the document's issue as the last try that took the spelling read it (use).
type runSpelling struct {
	artifactID, path, issue string
	form                    pmdoc.Form
	tree                    *pmdoc.Node
	memo                    pmdoc.Spellings
	spelling                pmdoc.DocumentSpelling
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

// answeredRefusal is the release before's refusal of a write that the hold path took, which a try
// answered (spellRun.answered): the document's issue as the try read it, the write path and the
// refusal.
type answeredRefusal struct {
	issue, path string
	err         error
}

// ownerLockHold is one owner-lock take of a try (spellRun.holds): from before its statement to
// where it let go of what it took, at its statement's failure, at a rollback to a savepoint begun
// before it or at its transaction's end; end is zero while it holds.
type ownerLockHold struct{ start, end time.Time }

type spellRunKey struct{}

// withSpellRun is ctx carrying run, which observes every owner lock a take on ctx makes and every
// rollback to a savepoint begun on ctx (store.WithOwnerLockObserver), whichever package makes it.
func withSpellRun(ctx context.Context, run *spellRun) context.Context {
	return store.WithOwnerLockObserver(context.WithValue(ctx, spellRunKey{}, run), run)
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
// spelling's own refusal is the next try's to answer, and the release before's outcome that the
// hold path took, which the last try answered, is logged once when that try ends where no commit
// logged it: that release's refusal, or its bytes the write was refused after (logAnswered).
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
		if !run.missed() {
			run.logAnswered()
			return nil
		}
		if err := run.spellMissed(ctx); err != nil {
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
	form = heldForm(path, form)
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
	} else {
		s.logHeldRefusal(issueOf(ctx, artifactID), artifactID, path, err)
	}
	return spelling, err
}

// spellWithin is form's spelling of tree, written on path, within place. Past place's deadline,
// where the hold path finds no rendering the reader takes, the write takes what the release
// before stores for it (pmdoc.HeldSpelling.Base), which counts as no spelling: those bytes unread
// where its form settles (heldForm).
func (s *Service) spellWithin(place *spellPlace, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	spelling, err := form.In(place).Spell(tree)
	if err == nil && spelling.Rendered && !heldAsBase(spelling) {
		countDocumentSpelling(spelling.Markdown)
	}
	return spelling, err
}

// heldForm is form as a write on path spells it: past H, where the hold path finds no rendering
// the reader takes, the write takes the release before's bytes with no read-back
// (pmdoc.Form.Settling), as that release stored them, and the write's own judgements of what it
// stores, that release's too, then judge them: an edit's, an ask block's, a suggestion's, the
// decisions step's, a read's and a room's version's. An upload, a seed and a rebuild from
// markdown are the writes whose parse read the caller's markdown back whole in that release and
// refused what it misread: those take that read-back (pmdoc.BaseOutcome) and answer its refusal as
// that release did (asWrittenRefusal). A rebuild from the latest version spells in
// rebuildLatestForm.
func heldForm(path string, form pmdoc.Form) pmdoc.Form {
	switch path {
	case pathReplace, pathSeed, pathRebuild:
		return form
	}
	return form.Settling()
}

// rebuildLatestForm is the form a rebuild from the latest version spells in. It shares pathRebuild
// with a rebuild from markdown, which heldForm leaves unsettled, but it restores the server's own
// text, as the release before rendered it, so past H it takes that release's bytes unread
// (pmdoc.Form.Settling), as a room's version does.
var rebuildLatestForm = pmdoc.Form{}.Settling()

// asWrittenRefusal is err, the refusal of a write's spelling of the tree its parse made of the
// caller's markdown, where it is the release before's refusal that the hold path took
// (pmdoc.HeldRefusal), as that release answered its own parse of markdown, which read the
// rendering back whole (writtenInput): the caller's markdown to fix, in that refusal's words, or
// the ask rule's refusal instead. Any other err is itself.
func asWrittenRefusal(markdown string, err error) error {
	var refusal *pmdoc.HeldRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	_, err = writtenInput(markdown, nil, refusal)
	return err
}

// heldAsBase reports whether spelling is the release before's outcome, which the hold path took
// where it found no rendering the reader takes (pmdoc.HeldSpelling.Base).
func heldAsBase(spelling pmdoc.DocumentSpelling) bool {
	return spelling.Held != nil && spelling.Held.Base
}

// spell is spellInRun under r (spellInRun).
func (r *spellRun) spell(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.document, r.path = artifactID, path
	if spelling, index, ok := r.lookup(form, tree); ok {
		r.use(ctx, index)
		return spelling, nil
	}
	if refused := r.refused; refused != nil && refused.form.In(nil) == form.In(nil) && refused.tree.EqualWithBlockIDs(tree) {
		r.answer(ctx, artifactID, path, refused.err)
		return pmdoc.DocumentSpelling{}, refused.err
	}
	switch {
	case !r.locked.Load():
		spelling, index, err := r.spellBefore(ctx, wantedSpelling{artifactID: artifactID, path: path, form: form, tree: tree})
		if err == nil {
			r.use(ctx, index)
		}
		return spelling, err
	case r.underLock:
		r.service.countSpellingEvent(spellingEventRetry)
		r.spellsUnderLock(true)
		started := time.Now()
		spelling, index, err := r.spellLocked(ctx, artifactID, path, form, tree)
		r.spellsUnderLock(false)
		r.service.countSpellingEvent(spellingEventUnderLock)
		logUnderLock(r.service.log(), artifactID, issueOf(ctx, artifactID), alertPath(path), time.Since(started))
		if err == nil {
			r.use(ctx, index)
		} else {
			r.answer(ctx, artifactID, path, err)
		}
		return spelling, err
	}
	r.wanted = &wantedSpelling{artifactID: artifactID, path: path, form: form, tree: tree}
	return pmdoc.DocumentSpelling{}, errSpellBeforeLock
}

// use records that the try running now takes the spelling r keeps at index (used), with its
// document's issue as the try read it under its owner lock, which the bound lines of a try that
// commits nothing name (logAnswered). Its caller holds r.mu.
func (r *spellRun) use(ctx context.Context, index int) {
	r.used = append(r.used, index)
	r.spelled[index].issue = issueOf(ctx, r.spelled[index].artifactID)
}

// measure is pmdoc.MeasureDocument of markdown, made once in r: a measure made under the lock
// takes the build's before it where the rendering is the same.
func (r *spellRun) measure(markdown string) pmdoc.DocumentSize {
	r.measuredMu.Lock()
	size, ok := r.measured[markdown]
	r.measuredMu.Unlock()
	if ok {
		return size
	}
	size = pmdoc.MeasureDocument(markdown)
	r.measuredMu.Lock()
	if r.measured == nil {
		r.measured = make(map[string]pmdoc.DocumentSize)
	}
	r.measured[markdown] = size
	r.measuredMu.Unlock()
	return size
}

// lookup is the spelling r made of tree in form, and its index in r.spelled. A tree that differs
// from a spelled one only in the ids of blocks the write minted, which each build of the write
// mints afresh, is given that spelling with its ids (carriedSpelling). A tree whose spelling is the
// release before's outcome (heldAsBase) is given it again where it is that very tree.
func (r *spellRun) lookup(form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, int, bool) {
	for index := range r.spelled {
		spelled := &r.spelled[index]
		if heldAsBase(spelled.spelling) {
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
		if heldAsBase(spelled.spelling) || spelled.form.In(nil) != form.In(nil) || !spelled.tree.Equal(tree) {
			continue
		}
		if spelling, ok := carriedSpelling(spelled, form, tree); ok {
			return spelling, index, true
		}
	}
	return pmdoc.DocumentSpelling{}, 0, false
}

// made is the spelling r made of tree in form as a write on path spells it (heldForm), where it
// made one (lookup): it spells nothing and leaves no tree wanted.
func (r *spellRun) made(path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, bool) {
	if r == nil {
		return pmdoc.DocumentSpelling{}, false
	}
	form = heldForm(path, form)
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
	if spelled.spelling, err = spelled.memo.Spell(form.In(r.place), tree); err != nil {
		return pmdoc.DocumentSpelling{}, 0, err
	}
	if heldAsBase(spelled.spelling) {
		spelled.memo = pmdoc.Spellings{}
	} else if spelled.spelling.Rendered {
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
		r.spellsUnderLock(true)
		defer r.spellsUnderLock(false)
	}
	return fn(&r.memo, pmdoc.Form{}.In(r.place))
}

// spellMissed makes, between two tries and holding no lock, what the try before found missing
// under its lock, as one try of r's: the tree it found unspelled (spellBefore) and each search its
// memo lacked, within r's place. A request's loop calls it after a try that found either missing
// (missed), and a settlement's after each try that starts again (startAgain), whatever that try
// found; either way the try after it is a retry where r has spelled before its lock, which is
// counted and logged here, as nowhere else but in the spelling a request makes under its lock
// (spell). A spelling or search that ctx ended ends the write; any other failure is the next
// try's to meet.
func (r *spellRun) spellMissed(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	wanted, needs := r.wanted, r.needs
	r.wanted, r.needs = nil, nil
	if wanted != nil {
		r.document, r.path = wanted.artifactID, wanted.path
	}
	if r.tries > 0 {
		r.service.countSpellingEvent(spellingEventRetry)
		r.service.log().Info("dispatch: a write let go of its lock to spell again",
			"artifact", r.document, "path", alertPath(r.path), "try", r.tries+1)
	}
	if wanted == nil && len(needs) == 0 {
		return nil
	}
	if wanted != nil {
		spelling, _, err := r.spellBefore(ctx, *wanted)
		if err != nil && ctx.Err() != nil {
			return err
		}
		// A request's spelling with losses is the one an edit's judgement of its stored text
		// reads in the release before's bytes under the lock (judgedTexts), so that read is made
		// with it; a settlement judges nothing.
		if err == nil && len(spelling.Losses) > 0 && !r.settlement {
			if _, err := r.memo.LossyAsBaseBytes(pmdoc.Form{}.In(r.place), boundedAsStored(wanted.form.Tree(wanted.tree), spelling)); err != nil && ctx.Err() != nil {
				return err
			}
		}
	} else {
		r.counted()
	}
	if err := r.takePlace(ctx); err != nil {
		return err
	}
	for _, need := range needs {
		if err := r.memo.Fill(need, pmdoc.Form{}.In(r.place)); err != nil && ctx.Err() != nil {
			return err
		}
	}
	return nil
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

// counted counts a try of r's made before the lock, which a request's next try starts under
// once there are maxSpellingTries of them (startTry). Its caller holds r.mu.
func (r *spellRun) counted() {
	r.tries++
}

// startTry marks a request's try begun: from here to its end a lock may be held for it, and once
// r has made maxSpellingTries tries before the lock, the try spells and searches under it.
func (r *spellRun) startTry() {
	r.mu.Lock()
	r.resetLocked()
	r.underLock = r.tries >= maxSpellingTries
	r.mu.Unlock()
	r.locked.Store(true)
}

// endTry marks the try ended, its transaction committed or rolled back, and records the spans in
// which it held an owner lock (noteOwnerLockHold): the union of its takes' holds, a take still
// holding ending where its transaction ended (transactionEnded), else now.
func (r *spellRun) endTry() {
	r.locked.Store(false)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.letGo(0, len(r.holds), time.Now())
	var span ownerLockHold
	for _, hold := range r.holds {
		switch {
		case span.start.IsZero():
			span = hold
		case hold.start.After(span.end):
			r.service.noteOwnerLockHold(span.start, span.end)
			span = hold
		case hold.end.After(span.end):
			span.end = hold.end
		}
	}
	if !span.start.IsZero() {
		r.service.noteOwnerLockHold(span.start, span.end)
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
	r.letGo(0, len(r.holds), time.Now())
}

// resetTry readies r for a settlement's next try, which holds no lock until its owner lock.
func (r *spellRun) resetTry() {
	r.mu.Lock()
	r.resetLocked()
	r.mu.Unlock()
}

// resetLocked forgets what the try before found missing, took, stamped and answered, and when it
// held a lock, for the try that starts now (startTry, resetTry). Its caller holds r.mu.
func (r *spellRun) resetLocked() {
	r.wanted, r.needs, r.used, r.holds, r.freshStamps = nil, nil, nil, r.holds[:0], 0
	r.answered = nil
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

// OwnerLockTaking records that the write running on r begins a take of an owner lock
// (withSpellRun): a lock may be held for r from now on.
func (r *spellRun) OwnerLockTaking() int {
	r.locked.Store(true)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds = append(r.holds, ownerLockHold{start: time.Now()})
	return len(r.holds) - 1
}

// OwnerLockTaken ends take's hold now where its statement returned holding no lock: a statement
// that failed held what it took while it waited until then, and a try that took none is counted
// for its statement's time, an upper bound.
func (r *spellRun) OwnerLockTaken(take int, held bool) {
	if held {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.letGo(take, take+1, time.Now())
}

// OwnerLockSavepoint answers the mark of a savepoint that begins now: the first take after it.
func (r *spellRun) OwnerLockSavepoint() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.holds)
}

// OwnerLocksRolledBack ends now the hold of each take made since the savepoint marked began.
func (r *spellRun) OwnerLocksRolledBack(mark int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.letGo(mark, len(r.holds), time.Now())
}

// letGo ends at at the hold of each take from first to before last that still holds. Its caller
// holds r.mu.
func (r *spellRun) letGo(first, last int, at time.Time) {
	for take := max(first, 0); take < min(last, len(r.holds)); take++ {
		if r.holds[take].end.IsZero() {
			r.holds[take].end = at
		}
	}
}

// ownerLockHolds is the record a test installs over each span in which a try of a write run
// under a spelling run (SpellingTries) held an owner lock (OwnerLockHoldsForTest).
var ownerLockHolds atomic.Pointer[func(start, end time.Time)]

// OwnerLockHoldsForTest records, through record, each span in which a try of a write under a
// spelling run held an owner lock: the union of its takes, each from before its statement to its
// statement's failure, the rollback to a savepoint begun before it or its transaction's end. One
// try's spans do not overlap, so a test sums a write's holds; restore puts the record back.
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
		r.logSpelling(index, issue(r.spelled[index].artifactID))
	}
}

// logSpelling writes the bound lines of the spelling r keeps at index (logBounds), once, issue
// naming its document's issue. Its caller holds r.mu.
func (r *spellRun) logSpelling(index int, issue string) {
	if r.logged[index] {
		return
	}
	if r.logged == nil {
		r.logged = make(map[int]bool)
	}
	r.logged[index] = true
	spelled := r.spelled[index]
	r.service.logBounds(issue, spelled.artifactID, spelled.path, spelled.spelling)
}

// logBounds writes what a spelling a write stored stopped at: at the work bound, a line for each
// node the stop cut (pmdoc.Loss.Cut), whatever cause the byte fit then gave it, or one line naming
// no node where the stop came at the final whole reading and cut none, since the alert reads the
// lines, and one count; at H, one line naming each top-level block whose stored parse differs from
// the written block, and one count.
func (s *Service) logBounds(issue, artifactID, path string, spelling pmdoc.DocumentSpelling) {
	if spelling.Stopped {
		logged := false
		for _, loss := range spelling.Losses {
			if loss.Cut {
				logWorkBoundStop(s.log(), artifactID, issue, alertPath(path), loss.Writer, loss.Shape, loss.BlockID)
				logged = true
			}
		}
		if !logged {
			logWorkBoundStop(s.log(), artifactID, issue, alertPath(path), "", "", "")
		}
		s.countSpellingEvent(spellingEventWorkBound)
	}
	if held := spelling.Held; held != nil {
		logHoldBoundStop(s.log(), artifactID, issue, alertPath(path), held.Blocks, held.Passes)
		s.countSpellingEvent(spellingEventHoldBound)
	}
}

// logHeldRefusal writes the hold-bound line and count of err where it is the release before's
// refusal that the hold path took (pmdoc.HeldRefusal), naming every top-level block, as logBounds
// writes them for a spelling a write stored at H.
func (s *Service) logHeldRefusal(issue, artifactID, path string, err error) {
	var refusal *pmdoc.HeldRefusal
	if errors.As(err, &refusal) {
		s.logBounds(issue, artifactID, path, pmdoc.DocumentSpelling{Held: refusal.Held})
	}
}

// answer records err, the answer a try gave for artifactID's tree on path, where it is the release
// before's refusal that the hold path took (pmdoc.HeldRefusal), one for each document however
// often the try asks for it. A spelling before the lock answers no try: the try that meets its
// refusal does. Its caller holds r.mu.
func (r *spellRun) answer(ctx context.Context, artifactID, path string, err error) {
	var refusal *pmdoc.HeldRefusal
	if !r.locked.Load() || !errors.As(err, &refusal) {
		return
	}
	if r.answered == nil {
		r.answered = make(map[string]answeredRefusal)
	}
	r.answered[artifactID] = answeredRefusal{issue: issueOf(ctx, artifactID), path: path, err: err}
}

// logAnswered logs, once, each outcome of the release before that the hold path took and the run's
// last try answered: each refusal of that release's (answer), and each spelling the try took that
// is that release's outcome (heldAsBase) where no commit logged it (logUsed), the write refused
// after it, its own judgement of those bytes among the refusals. That try ended the write, which
// runs no try after it, whether its transaction committed or rolled back.
func (r *spellRun) logAnswered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for artifactID, answered := range r.answered {
		r.service.logHeldRefusal(answered.issue, artifactID, answered.path, answered.err)
	}
	r.answered = nil
	for _, index := range r.used {
		if spelled := r.spelled[index]; heldAsBase(spelled.spelling) {
			r.logSpelling(index, spelled.issue)
		}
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
