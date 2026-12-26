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
	underLock      bool
	settlement     bool
	wanted         *wantedSpelling
	refused        *refusedSpelling
	answered       map[string]answeredRefusal
	memo           pmdoc.Spellings
	needs          []*pmdoc.NeedsSpelling
	document, path string
	freshStamps    int
	foreseen       map[string]crdt.StateVector
	measuredMu     sync.Mutex
	measured       map[string]pmdoc.DocumentSize

	locked atomic.Bool
	ended  atomic.Bool
	spellGuard
	holds       []ownerLockHold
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

// spellRunFrom is ctx's run while it runs. A context can outlive its request (spellRun.end), so an
// ended run is none.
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

func (s *Service) spellInRun(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return s.spellInRunAs(ctx, artifactID, path, form, false, tree)
}

// spellInRunAs is spellInRun's spelling of tree, kept as written where asWritten is set
// (asWrittenSpelling): the run keeps one spelling of tree in form for both.
func (s *Service) spellInRunAs(ctx context.Context, artifactID, path string, form pmdoc.Form, asWritten bool, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	form = heldForm(path, form)
	var spelling pmdoc.DocumentSpelling
	var err error
	switch run := spellRunFrom(ctx); {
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

// A rebuild from the latest version shares pathRebuild with a rebuild from markdown, which heldForm
// leaves unsettled, but it restores the server's own text, as the release before rendered it, so
// past H it takes that release's bytes unread (pmdoc.Form.Settling), as a room's version does.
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

// The causes of a spelling kept as written (asWrittenSpelling).
const (
	causeDecodeCap         = "decode-cap"
	causeBoundAndDecodeCap = "bound+decode-cap"
)

// asWrittenSpelling is spelling, form's spelling of tree, with tree as written in form for its tree:
// the store holds the rendering, while the room and the history keep each node as written, which
// the decode cap leaves them, so a loss of a shape no markdown spells names causeDecodeCap and one
// of a fallback causeBoundAndDecodeCap. A write whose spelled tree's update the decode cap refuses
// runs again so (liveForm). The release before's outcome the hold path took keeps the tree as
// written and loses nothing already (heldAsBase).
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
	r.wanted = &wantedSpelling{artifactID: artifactID, path: path, form: form, asWritten: asWritten, tree: tree}
	return pmdoc.DocumentSpelling{}, errSpellBeforeLock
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
	noteRunSpelling(spelled)
	r.spelled = append(r.spelled, spelled)
	return len(r.spelled) - 1
}

// takePlace takes the run's place, which the run holds until it ends. A run that ended takes none
// (errSpellRunEnded): end released the place the run held, and nothing after it releases another.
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

func (r *spellRun) counted() {
	r.tries++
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
	r.wanted, r.needs, r.used, r.holds, r.freshStamps = nil, nil, nil, r.holds[:0], 0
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

// end releases the run's place and lets go of every tree, spelling and measure it kept for its
// tries. A context it rode on can outlive the request: pgx keeps a connection's last pipeline
// context until the connection's next pipeline, so a pooled connection would otherwise keep a
// request's spellings alive while it sits idle.
func (r *spellRun) end() {
	r.ended.Store(true)
	r.mu.Lock()
	place := r.place
	r.place = nil
	r.spelled, r.used, r.logged, r.holds = nil, nil, nil, nil
	r.wanted, r.refused, r.answered, r.needs = nil, nil, nil, nil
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

// OwnerLockRunForTest identifies one request's or settlement's spelling run across every try,
// including runs that spell no candidate. Context is the run's parent context; a settlement's
// artifact is fixed when its run starts, independent of documents it later spells.
type OwnerLockRunForTest struct {
	Context              context.Context
	ID                   uint64
	SettlementArtifactID string
}

var ownerLockRuns atomic.Uint64
var ownerLockHolds atomic.Pointer[func(OwnerLockRunForTest, time.Time, time.Time)]

// OwnerLockHoldsForTest records, through record, each span in which a try of a write under a
// spelling run held an owner lock: the union of its takes, each from before its statement to its
// statement's failure, the rollback to a savepoint begun before it or its transaction's end. One
// try's spans do not overlap, so a test sums every try's holds for the same run. Run identities
// cover runs started while record is installed; restore puts the previous record back.
func OwnerLockHoldsForTest(record func(run OwnerLockRunForTest, start, end time.Time)) (restore func()) {
	previous := ownerLockHolds.Swap(&record)
	return func() { ownerLockHolds.Store(previous) }
}

func (r *spellRun) noteOwnerLockHold(start, end time.Time) {
	if record := ownerLockHolds.Load(); record != nil {
		(*record)(r.observation, start, end)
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

// SpellPlacesWaitingForTest reports requests waiting to take a spelling place.
func (s *Service) SpellPlacesWaitingForTest() int {
	s.places.mu.Lock()
	defer s.places.mu.Unlock()
	return len(s.places.reads) + len(s.places.writes)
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
