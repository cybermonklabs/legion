package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type roomShadow struct {
	cursor  *roomCursor
	load    *roomLoad
	from    uint64
	until   uint64
	repairs []shadowRepair
	logger  *slog.Logger

	// service and room name the document whose stored rows a measure reads the write's prefix
	// from, and count what that read cost (rebuilt). readBound bounds that read (readPrefix):
	// shadowReadBound, which newShadow gives it. rebuild stands in for the read where a test gives
	// the shadow a state of its own; nil reads the rows.
	service   *Service
	room      string
	readBound time.Duration
	rebuild   func() (*crdt.Doc, error)
	renders   pmdoc.WholeRenderCount

	mu       sync.Mutex
	released bool
	// The write's prefix, what a measure rebuilds the state the write was made on from, in
	// proportion to the change and not to the document (rebuilt). prefix is the version the
	// document stood at just before the write's first append, so the rows at or below it hold
	// everything the write was made on - the room's updates through its read point, which the
	// write's own flush stored ahead of its appends (Ledger.flushThrough) - and none of the
	// write's own, whose replay as a remote update would drain a delete parked against it
	// (fold.go). parked is what the room held parked at that read point, which those rows do
	// not carry (liveWrite.parked). updates are the write's own, split at its last abandon
	// boundary so applyWriteUpdates preserves local pending work and retries replayed work.
	// measured are the window's classes this shadow has been
	// asked to measure, in seq order with the update each carried: the rows stop at the prefix
	// and hold none of them, so each measure applies the ones before its own class itself.
	prefix   persistence.Version
	parked   []byte
	updates  [][]byte
	replayed int
	measured []shadowRepair
}

// shadowRepair is one update the measures after it run on, at the commit position the room took
// it: a repair the instance took inside the window (recordRepairLocked), or a window class this
// shadow has been asked to measure (keepMeasuredLocked).
type shadowRepair struct {
	seq    uint64
	update []byte
}

// newShadow is the shadow write leaves its room at its commit, and nil where it leaves none: a
// write that appended nothing, a write that wrote the marks map alone, and a warm write whose
// read point stands behind no room instance. A write of the marks map alone measures every class
// of its window the same with the write as without it - a rendering reads the fragment, never
// the marks map - so the room's own measures stand, and no measure decodes the document's rows
// for it. It keeps the write's prefix, which the measures of its window rebuild the write's state
// from (roomShadow) and which the last of them lets go of (release). A write whose transaction
// replaced the document's stored history keeps the empty prefix that rebuild left behind and the
// updates from its seed on, as the write's own speculations take them (reseatRebuilt,
// liveWrite.priors): the rows the seed replaced are gone from the store.
func (w *liveWrite) newShadow(service *Service) *roomShadow {
	if w.finished || len(w.updates) == 0 || !w.writesFragment || (!w.cold && w.point.cursor == nil) {
		return nil
	}
	prefix, updates, replayed := w.versions[0]-1, w.updates, w.replayed
	if w.rebuilt {
		prefix, updates, replayed = 0, w.updates[w.rebuiltAt:], max(0, w.replayed-w.rebuiltAt)
	}
	w.shadow = &roomShadow{
		cursor: w.point.cursor, from: w.point.seq, service: service, room: w.artifactID, readBound: shadowReadBound,
		prefix: prefix, parked: w.parked, updates: updates, replayed: replayed, renders: w.shadowRenders(),
	}
	return w.shadow
}

func (s *Service) installShadowLocked(room string, state *roomState, shadow *roomShadow) {
	// This shadow is not installed yet and is shared with no one, so these writes need no shadow.mu.
	if state.released || state.failed != nil {
		shadow.released = true
		shadow.prefix, shadow.parked, shadow.updates, shadow.measured = 0, nil, nil, nil
		return
	}
	if shadow.cursor == nil {
		if live := s.srv.GetDoc(room); live != nil {
			shadow.cursor = s.cursorOf(live)
		} else if loading, ok := s.roomLoads.Load(room); ok {
			shadow.load = loading.(*roomLoad)
		}
		if shadow.cursor == nil && shadow.load == nil {
			shadow.released = true
			shadow.prefix, shadow.parked, shadow.updates, shadow.measured = 0, nil, nil, nil
			return
		}
	}
	shadow.logger = s.logger
	state.shadow = shadow
}

func (sh *roomShadow) cursorLocked() *roomCursor {
	if sh.cursor == nil && sh.load != nil {
		sh.load.mu.Lock()
		if instance := sh.load.instance; instance != nil {
			sh.cursor = &instance.cursor
		}
		sh.load.mu.Unlock()
		if sh.cursor != nil {
			sh.load = nil
		}
	}
	return sh.cursor
}

type shadowWindow struct {
	shadow  *roomShadow
	cursor  *roomCursor
	from    uint64
	until   uint64
	repairs []shadowRepair
}

func (state *roomState) shadowWindowLocked() shadowWindow {
	shadow := state.shadow
	if shadow == nil {
		return shadowWindow{}
	}
	return shadowWindow{shadow: shadow, cursor: shadow.cursorLocked(), from: shadow.from, until: shadow.until, repairs: shadow.repairs}
}

func (w shadowWindow) provisional(cursor *roomCursor, seq uint64) bool {
	return w.cursor != nil && cursor == w.cursor && seq > w.from && (w.until == 0 || seq < w.until)
}

func (state *roomState) recordRepairLocked(class documentUpdateClass) {
	if window := state.shadowWindowLocked(); window.provisional(class.cursor, class.seq) {
		window.shadow.repairs = append(window.shadow.repairs, shadowRepair{seq: class.seq, update: class.update})
	}
}

func (state *roomState) dropDrainedShadowLocked() *roomShadow {
	window := state.shadowWindowLocked()
	if window.shadow == nil || window.until == 0 {
		return nil
	}
	for _, class := range state.updateClasses {
		if class.durable && !class.stored.Load() && window.provisional(class.cursor, class.seq) {
			return nil
		}
	}
	state.shadow = nil
	return window.shadow
}

func (sh *roomShadow) release() {
	if sh == nil {
		return
	}
	sh.mu.Lock()
	sh.released = true
	sh.prefix, sh.parked, sh.updates, sh.measured = 0, nil, nil, nil
	sh.mu.Unlock()
}

func (s *Service) reachShadow(room string, shadow *roomShadow, cursor *roomCursor, seq uint64) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	var dropped *roomShadow
	defer func() { dropped.release() }()
	defer s.unlockState(room, state)
	if state.shadow != shadow {
		return
	}
	if shadow.cursorLocked() != cursor {
		state.shadow, dropped = nil, shadow
		return
	}
	shadow.until = seq
	dropped = state.dropDrainedShadowLocked()
}

func (s *Service) closeShadow(write *liveWrite) {
	shadow := write.shadow
	if shadow == nil {
		return
	}
	write.shadow = nil
	state := write.state
	state.mu.Lock()
	var dropped *roomShadow
	if state.shadow == shadow && shadow.until == 0 {
		state.shadow, dropped = nil, shadow
	}
	s.unlockState(write.artifactID, state)
	dropped.release()
}

// measureWindow measures every class of write's shadow window not measured yet, in seq order,
// once the publish has reached the room and before it returns (publishLiveWrite): the drain of
// the write's last published update closed the window (reachShadow), so no class enters it after
// this, and each measure is kept on its class for whichever flush stores it (measure). It is the
// last measure the write's prefix is read for - a flush that came first measured its own classes
// as it stored them - so the shadow lets go of the prefix here (release). A window the publish
// never closed is left to closeShadow, which drops the shadow: its room took nothing of the
// write, so nothing it committed was classified without it.
//
// It reads the room's queue under the state's mu and measures with that lock let go, as a flush
// does (flushRun), and runs the hook a test drops the shadow in between the two
// (Service.beforeFlushMeasure). It holds no connection, so its measure reads the write's prefix
// on the rooms pool (readPrefix).
func (s *Service) measureWindow(write *liveWrite) {
	shadow := write.shadow
	if shadow == nil {
		return
	}
	state := s.lockExistingState(write.artifactID)
	if state == nil {
		return
	}
	window := state.shadowWindowLocked()
	measuring := window.shadow == shadow && window.until != 0
	var taking []*queuedClass
	if measuring {
		// The queue is in the order the room's observer recorded it, which is seq order for
		// each instance, and provisional takes this instance's classes alone.
		for _, class := range state.updateClasses {
			if class.durable && !class.stored.Load() && window.provisional(class.cursor, class.seq) {
				taking = append(taking, class)
			}
		}
	}
	s.unlockState(write.artifactID, state)
	if !measuring {
		return
	}
	if len(taking) > 0 && s.beforeFlushMeasure != nil {
		s.beforeFlushMeasure(write.artifactID)
	}
	shadow.measureBatch(prefixRead{ctx: context.Background()}, write.artifactID, taking, window.repairs)
	shadow.release()
}

type storedClass struct {
	changed bool
	credit  *UpdateCredit
}

func storedClasses(read prefixRead, room string, window shadowWindow, classes []*queuedClass) []storedClass {
	var provisional []*queuedClass
	for _, class := range classes {
		if window.shadow != nil && window.provisional(class.cursor, class.seq) {
			provisional = append(provisional, class)
		}
	}
	var measured []bool
	if len(provisional) > 0 {
		measured = window.shadow.measureBatch(read, room, provisional, window.repairs)
	}
	stored := make([]storedClass, len(classes))
	next := 0
	for index, class := range classes {
		stored[index] = storedClass{changed: class.contentChanged, credit: class.credit}
		if window.shadow == nil || !window.provisional(class.cursor, class.seq) {
			continue
		}
		changed := measured[next]
		next++
		switch {
		case !changed:
			stored[index] = storedClass{}
		case !class.contentChanged:
			stored[index] = storedClass{changed: true, credit: class.roomCredit}
		}
	}
	return stored
}

func (sh *roomShadow) measure(read prefixRead, room string, class *queuedClass, repairs []shadowRepair) bool {
	return sh.measureBatch(read, room, []*queuedClass{class}, repairs)[0]
}

// measureBatch measures classes in sequence order, rebuilding the prefix at most once, where read
// says (readPrefix).
// The rebuilt document advances through repairs and measured classes and is dropped on return;
// only each class's verdict and update survive for a later flush that rolled back. A class that
// follows another with nothing applied between them reads that class's rendering as its own
// before, so the document is not rendered twice in the same state.
func (sh *roomShadow) measureBatch(read prefixRead, room string, classes []*queuedClass, repairs []shadowRepair) []bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	changed := make([]bool, len(classes))
	schema := pmdoc.CurrentSchemaContext()
	for _, class := range classes {
		if !sh.released {
			sh.keepMeasuredLocked(class)
		}
	}
	var doc *crdt.Doc
	var cause string
	repairAt, measuredAt := 0, 0
	applied := true
	var prevNow *string
	for index, class := range classes {
		if class.shadowed {
			changed[index] = class.shadowChanged
			continue
		}
		if sh.released {
			changed[index] = sh.departed(class, shadowCauseReleased)
			continue
		}
		if doc == nil && cause == "" {
			var err error
			doc, err = sh.rebuilt(read, room)
			switch {
			case errors.Is(err, errPrefixFolded):
				cause = shadowCausePrefixFolded
				logTo(sh.logger).Info("dispatch: a compaction folded the rows a live write's shadow measures a room update on; the update keeps the class its room recorded",
					"room", room, "prefix", int64(sh.prefix), "seq", class.seq)
			case err != nil:
				cause = shadowCauseRebuildFailed
				logTo(sh.logger).Error("dispatch: rebuild a live write's state to measure a room update on it; the update keeps the class its room recorded",
					"room", room, "error", err)
			}
		}
		if cause != "" {
			changed[index] = sh.departed(class, cause)
			continue
		}
		advanced := false
		for repairAt < len(repairs) || measuredAt < len(sh.measured) {
			repair := repairAt < len(repairs) && (measuredAt == len(sh.measured) || repairs[repairAt].seq <= sh.measured[measuredAt].seq)
			var next shadowRepair
			if repair {
				next = repairs[repairAt]
			} else {
				next = sh.measured[measuredAt]
			}
			if next.seq >= class.seq {
				break
			}
			if repair {
				repairAt++
			} else {
				measuredAt++
			}
			applied = applied && applyToShadow(sh.logger, room, doc, next.update)
			advanced = true
		}
		was := prevNow
		if advanced || prevNow == nil {
			was = sh.markdown(doc, applied, schema)
		}
		applied = applied && applyToShadow(sh.logger, room, doc, class.update)
		now := sh.markdown(doc, applied, schema)
		prevNow = now
		if measuredAt < len(sh.measured) && sh.measured[measuredAt].seq == class.seq {
			measuredAt++
		}
		changed[index] = was == nil || now == nil || *was != *now
		class.shadowed, class.shadowChanged = true, changed[index]
	}
	return changed
}

// keepMeasuredLocked keeps class among the window's classes this shadow has been asked to
// measure, in seq order with the update it carried: the rows a rebuild reads stop at the write's
// prefix and hold no class of the window, so each measure applies the ones before its own class
// itself. A class kept already - one whose flush rolled back and which another flush measures
// again - is kept once, and a repair, which is no durable class of its own, is kept nowhere but
// among the window's repairs, where the room recorded it (recordRepairLocked). The caller holds
// sh.mu.
func (sh *roomShadow) keepMeasuredLocked(class *queuedClass) {
	if !class.durable {
		return
	}
	at := len(sh.measured)
	for at > 0 && sh.measured[at-1].seq > class.seq {
		at--
	}
	if at > 0 && sh.measured[at-1].seq == class.seq {
		return
	}
	sh.measured = slices.Insert(sh.measured, at, shadowRepair{seq: class.seq, update: class.update})
}

// departed is the class its room's observer recorded, which a measure that could not measure
// takes, counted on the service under the cause it took that path for
// (ShadowMeasureCausesForTest). A shadow with no service of its own, which only a test builds,
// counts nothing. The caller holds sh.mu.
func (sh *roomShadow) departed(class *queuedClass, cause string) bool {
	if sh.service != nil {
		sh.service.shadowMeasures.took(cause)
	}
	return class.contentChanged
}

// errPrefixFolded says a compaction folded the rows a measure rebuilds the write's state from:
// the document's oldest standing row lies above the write's prefix, so no stored row is at or
// below it and that state is nowhere left to read. The measure then takes the class its room's
// observer recorded (measure). Compaction folds no row younger than its tail (compactTail,
// foldPointSQL) and the write's rows are stamped at its commit (Ledger.stampAppendedRows), so a
// window whose measures end at the publish meets this only where the publish is held past the
// tail, or where a build sharing the database folds by an older rule.
var errPrefixFolded = errors.New("a compaction folded the rows below a live write's prefix")

// rebuilt is the state the write that left this shadow was made on, built for one measure and
// dropped with it: the document's stored rows through the write's prefix, read where read says
// (readPrefix), which hold everything the write was made on and none of its own rows, decoded as
// a room's load decodes them (buildFork); then what the room held parked at the write's read point
// (liveWrite.parked); then the write's own updates, applied as the state the write stands on
// holds them, the boundary of its last abandon rebuild included (applyWriteUpdates), which is
// how the write's stored state applies them: pending deletes stay parked across local
// operations and are retried only by replay before an abandon boundary.
// It is counted as one decode of a stored history, tagged shadow (the recorder's `loaded`). The
// caller holds sh.mu.
func (sh *roomShadow) rebuilt(read prefixRead, room string) (*crdt.Doc, error) {
	if sh.rebuild != nil {
		return sh.rebuild()
	}
	if sh.service == nil {
		return nil, fmt.Errorf("the shadow of %s knows no service to read the document's rows with", room)
	}
	var stored []byte
	if sh.prefix > 0 {
		var err error
		if stored, err = sh.readPrefix(read); err != nil {
			return nil, fmt.Errorf("read the document's rows through version %d for a live write's shadow: %w", int64(sh.prefix), err)
		}
		// A prefix the document had rows at that answers no state at all is one a compaction
		// folded away: every standing row lies above it.
		if len(stored) == 0 {
			return nil, errPrefixFolded
		}
	}
	sh.service.blockWork().loadedState(blockWorkShadowState)
	doc, err := buildFork(crdt.NewClientID(), stored)
	if err != nil {
		return nil, fmt.Errorf("decode the document's rows for a live write's shadow: %w", err)
	}
	if len(sh.parked) > 0 {
		if err := crdt.ApplyUpdateV1(doc, sh.parked, nil); err != nil {
			return nil, fmt.Errorf("apply the read point's parked work to a live write's shadow: %w", err)
		}
	}
	if err := applyWriteUpdates(doc, sh.updates, sh.replayed); err != nil {
		return nil, fmt.Errorf("rebuild a live write's state for its shadow: %w", err)
	}
	return doc, nil
}

// shadowReadBound bounds a measure's read of the write's prefix (readPrefix). A flush reads it
// while its caller holds the document's lock - a transaction's flush, or a room's batch of browser
// updates - so every writer of the document waits for the read, and a measure that cannot read
// within the bound stores the class the room's observer recorded (shadowCauseRebuildFailed).
const shadowReadBound = 5 * time.Second

// shadowConn is a connection a measure's caller holds in an open transaction: a transaction of
// the shared pool (Ledger.flushThrough, Ledger.storeRepair, readCreditBound), or the connection a
// room's batch of browser updates holds with the document's lock (appendRoomTx).
type shadowConn interface {
	store.Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// prefixRead is where a measure reads the write's prefix (readPrefix): under ctx, the context of
// the caller that asked for the measure, on conn, the connection that caller holds, or on the rooms
// pool where conn is nil.
type prefixRead struct {
	ctx  context.Context
	conn shadowConn
}

// ledgerRead is the read of a caller whose transaction ctx's ledger holds: the one it joined
// (Service.Join, joinAtOnce), or the one its writes go to (a settlement's). Under a context with
// no ledger, or a ledger with no transaction, the read is the rooms pool's.
func ledgerRead(ctx context.Context) prefixRead {
	read := prefixRead{ctx: ctx}
	ledger := ledgerFrom(ctx)
	switch {
	case ledger == nil:
	case ledger.tx != nil:
		read.conn = ledger.tx
	case ledger.writer != nil:
		read.conn = ledger.writer
	}
	return read
}

// shadowSavepoint is the savepoint a measure reads the write's prefix inside on its caller's
// connection (readPrefix).
const shadowSavepoint = "shadow_prefix_read"

// readPrefix is the document's state through the write's prefix (PgVersioned.materializeAt), read
// where read says under sh.readBound, never on a second connection of the shared pool: a caller
// that holds one of its connections and the document's lock and asks for another can wait behind
// every holder of the pool, writers that wait on that lock among them.
//
// On the caller's connection it reads inside a savepoint and rolls back to the savepoint whatever
// the read answered. One deadline of the bound covers the whole read: each statement runs under a
// statement_timeout of what the deadline has left (budgetedRead), so the read holds the document's
// lock for the bound at most however many statements it makes. A read that fails or runs past the
// bound fails the measure alone, and the caller's transaction goes on as it was, under the
// statement_timeout it had. A context deadline would not bound it so: pgx closes a connection whose
// context ends mid-statement, and the caller's transaction with it.
//
// With no connection held it reads on the rooms pool (store.Pool.Rooms), in a read-only snapshot of
// its own under a context deadline of the bound, as a document load reads: a load takes no lock and
// always finishes, so the wait for one of its connections ends.
func (sh *roomShadow) readPrefix(read prefixRead) ([]byte, error) {
	versioned := sh.service.persistence.pgVersioned()
	if read.conn == nil {
		ctx, cancel := context.WithTimeout(read.ctx, sh.readBound)
		defer cancel()
		rooms, err := sh.service.store.Pool.Rooms()
		if err != nil {
			return nil, err
		}
		tx, err := rooms.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, fmt.Errorf("begin the read on the rooms pool: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		return versioned.materializeAt(ctx, tx, sh.room, sh.prefix)
	}
	budgeted := budgetedRead{conn: read.conn, deadline: time.Now().Add(sh.readBound)}
	if _, err := read.conn.Exec(read.ctx, "savepoint "+shadowSavepoint); err != nil {
		return nil, fmt.Errorf("open the read's savepoint: %w", err)
	}
	stored, err := versioned.materializeAt(read.ctx, budgeted, sh.room, sh.prefix)
	if _, undo := read.conn.Exec(read.ctx, "rollback to savepoint "+shadowSavepoint+"; release savepoint "+shadowSavepoint); undo != nil {
		return nil, errors.Join(err, fmt.Errorf("roll back the read's savepoint: %w", undo))
	}
	return stored, err
}

var errPrefixReadPastBound = errors.New("the read of the write's prefix ran past its bound")

type budgetedRead struct {
	conn     shadowConn
	deadline time.Time
}

func (b budgetedRead) budget(ctx context.Context) error {
	left := time.Until(b.deadline)
	if left <= 0 {
		return errPrefixReadPastBound
	}
	_, err := b.conn.Exec(ctx, store.StatementTimeoutSetting(left))
	return err
}

func (b budgetedRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := b.budget(ctx); err != nil {
		return nil, err
	}
	return b.conn.Query(ctx, sql, args...)
}

func (b budgetedRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := b.budget(ctx); err != nil {
		return refusedRow{err: err}
	}
	return b.conn.QueryRow(ctx, sql, args...)
}

type refusedRow struct{ err error }

func (r refusedRow) Scan(...any) error { return r.err }

// blockWorkShadowState tags the decode a shadow's measure makes of the document's rows
// (roomShadow.rebuilt), which the recorder holds in `loaded`.
const blockWorkShadowState = "shadow"

// The causes a measure stores a window class as its room's observer recorded it for
// (roomShadow.departed), which ShadowMeasureCausesForTest counts by name.
const (
	// shadowCausePrefixFolded: a compaction folded the rows the write's prefix is read from
	// (errPrefixFolded).
	shadowCausePrefixFolded = "prefix folded"
	// shadowCauseRebuildFailed: the rebuild of the write's state failed for another reason, a read
	// of its prefix past its bound among them (readPrefix).
	shadowCauseRebuildFailed = "rebuild failed"
	// shadowCauseReleased: the shadow was released before the measure ran (release).
	shadowCauseReleased = "shadow released"
)

// shadowMeasureCounts is how many window classes a service's measures stored as their rooms'
// observers recorded them, one counter for each cause they took that path for. A person reads
// them through ShadowMeasureCausesForTest.
type shadowMeasureCounts struct {
	prefixFolded  atomic.Uint64
	rebuildFailed atomic.Uint64
	released      atomic.Uint64
}

// took counts one window class stored through the departure path for cause.
func (c *shadowMeasureCounts) took(cause string) {
	switch cause {
	case shadowCausePrefixFolded:
		c.prefixFolded.Add(1)
	case shadowCauseRebuildFailed:
		c.rebuildFailed.Add(1)
	case shadowCauseReleased:
		c.released.Add(1)
	}
}

// byCause is how many window classes each cause stored, leaving out every cause no measure took.
func (c *shadowMeasureCounts) byCause() map[string]uint64 {
	counts := map[string]uint64{}
	count := func(cause string, took uint64) {
		if took > 0 {
			counts[cause] = took
		}
	}
	count(shadowCausePrefixFolded, c.prefixFolded.Load())
	count(shadowCauseRebuildFailed, c.rebuildFailed.Load())
	count(shadowCauseReleased, c.released.Load())
	return counts
}

// applyToShadow applies update to a measure's rebuilt document and reports whether it took. One
// that does not apply leaves the measure unable to say what the update changed, so every reading
// after it counts as a content change.
func applyToShadow(logger *slog.Logger, room string, doc *crdt.Doc, update []byte) bool {
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		logTo(logger).Error("dispatch: apply a room update to a live write's shadow; later updates it measures count as content changes", "room", room, "error", err)
		return false
	}
	return true
}

// markdown is the rendering of a measure's document, and nil where the applies before it failed
// or the document does not render.
func (sh *roomShadow) markdown(doc *crdt.Doc, applied bool, schema pmdoc.SchemaContext) *string {
	if !applied {
		return nil
	}
	tree, err := readFragmentForRendering(doc.GetXmlFragment(fragmentName), schema)
	if err != nil {
		return nil
	}
	if sh.renders != nil {
		sh.renders()
	}
	markdown, _, err := documentMarkdownForSchema(schema, tree)
	if err != nil {
		return nil
	}
	return &markdown
}
