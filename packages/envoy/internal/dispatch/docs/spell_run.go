package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const maxSpellingTries = 3

var errSpellBeforeLock = errors.New("docs: the write's tree is not the one it spelled before its lock")

var errSpellRunEnded = errors.New("docs: the request's spelling run has ended")

// UnwoundForSpelling reports whether err is a write's unwinding to spell its tree before its lock
// (errSpellBeforeLock): no refusal, which the try that meets it answers nothing for, since its
// request runs it again (SpellingTries).
func UnwoundForSpelling(err error) bool {
	return errors.Is(err, errSpellBeforeLock)
}

type spellRun struct {
	service *Service

	mu             sync.Mutex
	spelled        []runSpelling
	used           []int
	logged         map[int]bool
	place          *spellPlace
	tries          int
	documents      map[string]bool
	underLock      bool
	settlement     bool
	wanted         *wantedSpelling
	refused        *refusedSpelling
	answered       map[string]answeredRefusal
	memo           pmdoc.Spellings
	needs          []*pmdoc.NeedsSpelling
	needDocument   string
	needPath       string
	document, path string
	freshStamps    int
	foreseen       map[string]crdt.StateVector
	measuredMu     sync.Mutex
	measured       map[string]pmdoc.DocumentSize

	locked atomic.Bool
	ended  atomic.Bool
	spellGuard
	holds       []ownerLockHold
	searched    *lockedSearches
	observation OwnerLockRunForTest
}

type runSpelling struct {
	artifactID, path, issue string
	form                    pmdoc.Form
	tree                    *pmdoc.Node
	memo                    pmdoc.Spellings
	spelling                pmdoc.DocumentSpelling
}

type wantedSpelling struct {
	artifactID, path string
	form             pmdoc.Form
	asWritten        bool
	tree             *pmdoc.Node
}

type refusedSpelling struct {
	wantedSpelling
	err error
}

type answeredRefusal struct {
	issue, path string
	err         error
}

type ownerLockHold struct{ start, end time.Time }

type lockedSearches struct {
	artifactID, path, issue string
	took                    time.Duration
}

type spellRunKey struct{}

func withSpellRun(ctx context.Context, run *spellRun) context.Context {
	if ownerLockHolds.Load() != nil {
		run.observation = OwnerLockRunForTest{Context: ctx, ID: ownerLockRuns.Add(1)}
		if run.settlement {
			run.observation.SettlementArtifactID = run.document
		}
	}
	return store.WithOwnerLockObserver(context.WithValue(ctx, spellRunKey{}, run), run)
}

func spellRunFrom(ctx context.Context) *spellRun {
	run, _ := ctx.Value(spellRunKey{}).(*spellRun)
	if run == nil || run.ended.Load() {
		return nil
	}
	return run
}

// SpellingTries runs one request's write of documents: prelock, where given, builds each tree the
// write will store from what it can read in memory or on a connection it gives back, and spells
// it, holding no lock and no connection; then try runs the request's transaction from its begin
// to its commit or rollback, under the owner lock, where each spelling only reuses one made
// before (spellInRun) and each search only one its memo keeps (writeSearches). A try that finds a
// tree unspelled or a search missing under its lock unwinds before it commits (errSpellBeforeLock,
// Ledger.Commit refuses it too), and both are made before the next try. Each stop counts a try,
// except the first stop at each document after the first (stopsFree). After maxSpellingTries
// counted stops the next try spells and searches under its lock, once, so no write is refused for
// its tree changing under it. Its error is a wait for a place or a spelling that ctx ended; a
// spelling's own refusal is the next try's to answer, and the release before's outcome that the
// hold path took, which the last try answered, is logged once when that try ends where no commit
// logged it: that release's refusal, or its bytes the write was refused after (logAnswered).
func (s *Service) SpellingTries(ctx context.Context, prelock func(ctx context.Context), try func(ctx context.Context)) error {
	s.places.mayTake(ctx, false)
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

func (s *Service) spellInRun(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return s.spellInRunAs(ctx, artifactID, path, form, false, tree)
}

func (s *Service) spellInRunAs(ctx context.Context, artifactID, path string, form pmdoc.Form, asWritten bool, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	form = heldForm(path, form)
	var spelling pmdoc.DocumentSpelling
	var err error
	run := spellRunFrom(ctx)
	if run == nil {
		s.places.mayTake(ctx, false)
	}
	switch {
	case tree == nil || !pmdoc.HoldsCandidate(tree):
		spelling, err = form.Spell(tree)
	case run != nil:
		spelling, err = run.spell(ctx, artifactID, path, form, asWritten, tree)
	default:
		spelling, err = s.spellAlone(ctx, artifactID, path, form, tree)
	}
	if err != nil || !asWritten {
		return spelling, err
	}
	return asWrittenSpelling(form, tree, spelling), nil
}

func (s *Service) spellAlone(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	place, err := s.places.take(ctx, false)
	if err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	defer place.release()
	spelling, err := s.spellWithin(place, path, form, tree)
	if err == nil {
		noteSpelling(artifactID, path, spelling)
		s.logBounds(issueOf(ctx, artifactID), artifactID, path, spelling)
	} else {
		s.logHeldRefusal(issueOf(ctx, artifactID), artifactID, path, err)
	}
	return spelling, err
}

func (s *Service) spellWithin(place *spellPlace, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	spelling, err := form.In(place).Spell(tree)
	if err == nil && spelling.Rendered && !heldAsBase(spelling) {
		countDocumentSpelling(spelling.Markdown)
	}
	return spelling, err
}

func heldForm(path string, form pmdoc.Form) pmdoc.Form {
	switch path {
	case pathReplace, pathSeed, pathRebuild:
		return form
	}
	return form.Settling()
}

var rebuildLatestForm = pmdoc.Form{}.Settling()

func asWrittenRefusal(markdown string, err error) error {
	var refusal *pmdoc.HeldRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	_, err = writtenInput(markdown, nil, refusal)
	return err
}

func heldAsBase(spelling pmdoc.DocumentSpelling) bool {
	return spelling.Held != nil && spelling.Held.Base
}

const (
	causeDecodeCap         = "decode-cap"
	causeBoundAndDecodeCap = "bound+decode-cap"
)

func asWrittenSpelling(form pmdoc.Form, tree *pmdoc.Node, spelling pmdoc.DocumentSpelling) pmdoc.DocumentSpelling {
	if heldAsBase(spelling) {
		return spelling
	}
	spelling.Losses = slices.Clone(spelling.Losses)
	for index := range spelling.Losses {
		switch spelling.Losses[index].Cause {
		case pmdoc.CauseNearestSpelling:
			spelling.Losses[index].Cause = causeDecodeCap
		case pmdoc.CauseBound:
			spelling.Losses[index].Cause = causeBoundAndDecodeCap
		}
	}
	spelling.Tree = form.Tree(tree)
	return spelling
}

func (r *spellRun) spell(ctx context.Context, artifactID, path string, form pmdoc.Form, asWritten bool, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	r.mu.Lock()
	if r.ended.Load() {
		r.mu.Unlock()
		return r.service.spellAlone(ctx, artifactID, path, form, tree)
	}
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
		spelling, index, err := r.spellBefore(ctx, wantedSpelling{artifactID: artifactID, path: path, form: form, asWritten: asWritten, tree: tree})
		if err == nil {
			r.use(ctx, index)
		}
		return spelling, err
	case r.underLock:
		searched := r.searchesUnderLock(ctx)
		spelling, index, err := r.spellLocked(ctx, artifactID, path, form, tree)
		searched()
		if err == nil {
			r.use(ctx, index)
		} else {
			r.answer(ctx, artifactID, path, err)
		}
		return spelling, err
	}
	r.wanted = &wantedSpelling{artifactID: artifactID, path: path, form: form, asWritten: asWritten, tree: tree}
	return pmdoc.DocumentSpelling{}, errSpellBeforeLock
}

func (r *spellRun) writes(artifactID, path string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.document, r.path = artifactID, path
}

func (r *spellRun) searchesUnderLock(ctx context.Context) func() {
	r.spellsUnderLock(true)
	started := time.Now()
	return func() {
		r.spellsUnderLock(false)
		if r.searched == nil {
			r.searched = &lockedSearches{artifactID: r.document, path: r.path, issue: issueOf(ctx, r.document)}
		}
		r.searched.took += time.Since(started)
	}
}

func (r *spellRun) use(ctx context.Context, index int) {
	r.used = append(r.used, index)
	r.spelled[index].issue = issueOf(ctx, r.spelled[index].artifactID)
}

func (r *spellRun) measure(markdown string) pmdoc.DocumentSize {
	r.measuredMu.Lock()
	size, ok := r.measured[markdown]
	r.measuredMu.Unlock()
	if ok {
		return size
	}
	size = pmdoc.MeasureDocument(markdown)
	r.measuredMu.Lock()
	if !r.ended.Load() {
		if r.measured == nil {
			r.measured = make(map[string]pmdoc.DocumentSize)
		}
		r.measured[markdown] = size
	}
	r.measuredMu.Unlock()
	return size
}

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

func (r *spellRun) spellLocked(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, int, error) {
	if err := r.takePlace(ctx); err != nil {
		return pmdoc.DocumentSpelling{}, 0, err
	}
	spelled := runSpelling{artifactID: artifactID, path: path, form: form.In(nil), tree: tree}
	var err error
	if spelled.spelling, err = spelled.memo.SpellBeside(&r.memo, form.In(r.place), tree); err != nil {
		return pmdoc.DocumentSpelling{}, 0, err
	}
	if heldAsBase(spelled.spelling) {
		spelled.memo = pmdoc.Spellings{}
	} else if spelled.spelling.Rendered {
		countDocumentSpelling(spelled.spelling.Markdown)
	}
	return spelled.spelling, r.keep(spelled), nil
}

func (r *spellRun) foresee(artifactID string, vector crdt.StateVector) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.foreseen == nil {
		r.foreseen = map[string]crdt.StateVector{}
	}
	r.foreseen[artifactID] = vector
}

func (r *spellRun) foreseesAsWritten(artifactID string, vector crdt.StateVector) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	foreseen, ok := r.foreseen[artifactID]
	return ok && maps.Equal(foreseen, vector)
}

func (r *spellRun) keep(spelled runSpelling) int {
	noteSpelling(spelled.artifactID, spelled.path, spelled.spelling)
	r.spelled = append(r.spelled, spelled)
	return len(r.spelled) - 1
}

func (r *spellRun) takePlace(ctx context.Context) error {
	if r.place != nil {
		return nil
	}
	if r.ended.Load() {
		return errSpellRunEnded
	}
	place, err := r.service.places.take(ctx, false)
	if err != nil {
		return err
	}
	place.run = r
	r.place = place
	return nil
}

func (r *spellRun) search(ctx context.Context, fn func(memo *pmdoc.Spellings, form pmdoc.Form) error) error {
	r.mu.Lock()
	if r.ended.Load() {
		r.mu.Unlock()
		return r.service.searchesOf(ctx).search(fn)
	}
	defer r.mu.Unlock()
	need, err := searchNeeded(&r.memo, fn)
	if need == nil {
		return err
	}
	if r.locked.Load() && !r.underLock {
		if len(r.needs) == 0 {
			r.needDocument, r.needPath = r.document, r.path
		}
		r.needs = append(r.needs, need)
		return errSpellBeforeLock
	}
	if err := r.takePlace(ctx); err != nil {
		return err
	}
	if r.locked.Load() {
		defer r.searchesUnderLock(ctx)()
	}
	return fn(&r.memo, pmdoc.Form{}.In(r.place))
}

func searchNeeded(memo *pmdoc.Spellings, fn func(memo *pmdoc.Spellings, form pmdoc.Form) error) (*pmdoc.NeedsSpelling, error) {
	err := fn(memo.LookupOnly(), pmdoc.Form{})
	var need *pmdoc.NeedsSpelling
	if errors.As(err, &need) {
		return need, err
	}
	return nil, err
}

func (r *spellRun) spellMissed(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	wanted, needs, needDoc, needPath := r.wanted, r.needs, r.needDocument, r.needPath
	r.wanted, r.needs, r.needDocument, r.needPath = nil, nil, "", ""
	if wanted != nil {
		r.document, r.path = wanted.artifactID, wanted.path
	} else if len(needs) > 0 {
		r.document, r.path = needDoc, needPath
	}
	if r.tries > 0 && !r.stopsFree() {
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
		if err == nil && wanted.asWritten {
			spelling = asWrittenSpelling(wanted.form, wanted.tree, spelling)
		}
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

func (r *spellRun) spellBefore(ctx context.Context, wanted wantedSpelling) (pmdoc.DocumentSpelling, int, error) {
	spelling, index, err := r.spellLocked(ctx, wanted.artifactID, wanted.path, wanted.form, wanted.tree)
	if err != nil && ctx.Err() == nil {
		r.refused = &refusedSpelling{wantedSpelling: wanted, err: err}
	}
	r.counted()
	return spelling, index, err
}

func (r *spellRun) stopsFree() bool {
	return !r.settlement && r.document != "" && len(r.documents) > 0 && !r.documents[r.document]
}

func (r *spellRun) counted() {
	if !r.stopsFree() {
		r.tries++
	}
	if !r.settlement && r.document != "" {
		if r.documents == nil {
			r.documents = make(map[string]bool)
		}
		r.documents[r.document] = true
	}
}

func (r *spellRun) startTry() {
	r.mu.Lock()
	r.resetLocked()
	r.underLock = r.tries >= maxSpellingTries
	r.mu.Unlock()
	r.locked.Store(true)
}

func (r *spellRun) endTry() {
	r.locked.Store(false)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.letGo(0, len(r.holds), time.Now())
	if searched := r.searched; searched != nil {
		r.searched = nil
		r.service.countSpellingEvent(spellingEventRetry)
		r.service.countSpellingEvent(spellingEventUnderLock)
		logUnderLock(r.service.log(), searched.artifactID, searched.issue, alertPath(searched.path), searched.took)
	}
	var span ownerLockHold
	for _, hold := range r.holds {
		switch {
		case span.start.IsZero():
			span = hold
		case hold.start.After(span.end):
			r.noteOwnerLockHold(span.start, span.end)
			span = hold
		case hold.end.After(span.end):
			span.end = hold.end
		}
	}
	if !span.start.IsZero() {
		r.noteOwnerLockHold(span.start, span.end)
	}
}

func (r *spellRun) transactionEnded() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.letGo(0, len(r.holds), time.Now())
}

func (r *spellRun) resetTry() {
	r.mu.Lock()
	r.resetLocked()
	r.mu.Unlock()
}

func (r *spellRun) resetLocked() {
	r.wanted, r.needs, r.needDocument, r.needPath, r.used, r.holds, r.freshStamps = nil, nil, "", "", nil, r.holds[:0], 0
	r.answered = nil
}

func (r *spellRun) missed() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wanted != nil || len(r.needs) > 0
}

func (r *spellRun) end() {
	r.ended.Store(true)
	r.mu.Lock()
	place := r.place
	r.place = nil
	r.spelled, r.used, r.logged, r.holds = nil, nil, nil, nil
	r.wanted, r.refused, r.answered, r.needs = nil, nil, nil, nil
	r.needDocument, r.needPath = "", ""
	r.documents = nil
	r.observation = OwnerLockRunForTest{}
	r.memo, r.foreseen = pmdoc.Spellings{}, nil
	r.mu.Unlock()
	r.measuredMu.Lock()
	r.measured = nil
	r.measuredMu.Unlock()
	place.release()
}

// OwnerLockTaking records that the write running on r begins a take of an owner lock
// (withSpellRun): a lock may be held for r from now on. An ended run records nothing, since a
// context it rode on can serve statements after its request (end).
func (r *spellRun) OwnerLockTaking() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended.Load() {
		return -1
	}
	r.locked.Store(true)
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

func (r *spellRun) letGo(first, last int, at time.Time) {
	for take := max(first, 0); take < min(last, len(r.holds)); take++ {
		if r.holds[take].end.IsZero() {
			r.holds[take].end = at
		}
	}
}

func (r *spellRun) noteOwnerLockHold(start, end time.Time) {
	if record := ownerLockHolds.Load(); record != nil {
		(*record)(r.observation, start, end)
	}
}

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

func (s *Service) logHeldRefusal(issue, artifactID, path string, err error) {
	var refusal *pmdoc.HeldRefusal
	if errors.As(err, &refusal) {
		s.logBounds(issue, artifactID, path, pmdoc.DocumentSpelling{Held: refusal.Held})
	}
}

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
