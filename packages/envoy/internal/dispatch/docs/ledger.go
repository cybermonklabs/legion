package docs

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Ledger is what one transaction of a caller has written into documents and not published yet.
// Its write queue is the platform's (writequeue.Writes): Commit ends it with the documents'
// rooms locked, and publishes what it wrote. Asks holds the asks that the queue still holds.
type Ledger struct {
	Asks            *asks.Unsent
	writes          *writequeue.Writes
	service         *Service
	attempt         *store.Attempt
	tx              pgx.Tx
	ownTx           bool
	schema          pmdoc.Schema
	schemas         map[string]pmdoc.Schema
	pinned          bool
	stepping        bool
	staged          stagedWrites
	events          []model.Event
	committedAt     time.Time
	afterPublish    []func()
	live            map[string]*liveWrite
	order           []string
	versions        []ledgerVersion
	seeds           map[string]ledgerSeed
	rebuilds        []string
	ownerTakes      []roomowner.Held
	readBacks       map[string]pmdoc.WrittenReadBack
	wholeTexts      map[string]wholeText
	uploads         []uploadOrphans
	owedSettlements []string
	announced       []ledgerAnnouncement
	signals         []roombus.Signal
	leftIndexes     []leftIndexSeries
	flushes         []*RoomFlush
	inFlight        []inFlightRun
	removals        map[string]map[string]heldRemoval
	artifacts       map[string]refs.DocumentAddress
	issues          map[string]struct{}
	rooms           map[string]*pendingRoom
	lockedRooms     map[string]*appendGateRead
	numbers         map[string]int
	latest          map[string]latestVersionRow
	anchors         map[string][]*PendingAnchor
	reviews         map[string]model.ArtifactReview
	storedReviews   map[string]*model.ArtifactReview
	referenced      map[refs.Target][]refs.Target
	blockIndexes    map[string]refs.BlockIndex
	owedAuthors     map[string]map[string]model.Actor
	owedRows        map[string]queuedOwedRow
	askAuthors      map[string]map[string]queuedAskAuthor
	closing         []preparedClose
	owners          map[string]artifactOwner
	lockedOwners    map[string]lockedOwner
	repairsUnder    ownerrule.Rule
}

func (l *Ledger) logger() *slog.Logger {
	if l == nil || l.service == nil {
		return nil
	}
	return l.service.logger
}

func (l *Ledger) openQueue(tx pgx.Tx) {
	l.openQueueWith(writequeue.New(tx, writequeue.Hooks{Reads: l.ReadContext, Discarded: l.release}))
}

func (l *Ledger) openQueueWith(writes *writequeue.Writes) {
	var origins text.Origins
	if l.service != nil {
		origins = l.service.origins
	}
	l.writes, l.Asks = writes, asks.NewUnsent(writes, origins)
}

func (l *Ledger) Queue(step writequeue.Step) error { return l.writes.Queue(step) }

func (l *Ledger) AfterWrites(step writequeue.Step) error { return l.writes.AfterWrites(step) }

// QueueAsOwner runs queue, whose writes run as the tables' owner under rule (writequeue.Writes.AsOwner).
func (l *Ledger) QueueAsOwner(rule ownerrule.Rule, queue func() error) error {
	return l.writes.AsOwner(rule, queue)
}

// RepairAsOwner is QueueAsOwner for a repair that may change documents which the caller does not see. Behind the queue Commit
// writes the credit of the authors and the head of the room of every changed document. Those writes cover several documents
// in one statement, so after a repair all of them run under rule too.
func (l *Ledger) RepairAsOwner(rule ownerrule.Rule, repair func() error) error {
	l.repairsUnder = rule
	return l.writes.AsOwner(rule, repair)
}

func (l *Ledger) Now(ctx context.Context) (time.Time, error) { return l.writes.Now(ctx) }

func (l *Ledger) SeedNow(now time.Time) { l.writes.SeedNow(now) }

func (l *Ledger) changedDocuments() []string {
	if l == nil {
		return nil
	}
	return slices.AppendSeq(slices.Collect(maps.Keys(l.live)), maps.Keys(l.owedRows))
}

//carry:part ledger_versions.go

func queueFor(ctx context.Context, tx pgx.Tx) *Ledger {
	if ledger := ledgerFrom(ctx); ledger != nil && ledger.writes.Holds(tx) {
		return ledger
	}
	return nil
}

func unsentAsks(ctx context.Context, tx pgx.Tx) *asks.Unsent {
	if ledger := ledgerFrom(ctx); ledger != nil && ledger.writes != nil && ledger.writes.Tx() == tx {
		return ledger.Asks
	}
	return nil
}

func write(ctx context.Context, tx pgx.Tx, step writequeue.Step) error {
	if ledger := ledgerFrom(ctx); ledger != nil && ledger.writes != nil && ledger.writes.Tx() == tx {
		return ledger.writes.Write(ctx, step)
	}
	return store.RunWrite(ctx, tx, step)
}

func execStep(what, sql string, args ...any) writequeue.Step {
	return func(b *store.WriteBatch) error {
		b.Queue(what, sql, args...)
		return nil
	}
}

func writeExec(ctx context.Context, tx pgx.Tx, what, sql string, args ...any) error {
	return write(ctx, tx, execStep(what, sql, args...))
}

func queueWrites(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger) {
	ledger := &Ledger{}
	ledger.openQueue(tx)
	return withLedger(ctx, ledger), ledger
}

func eventSink(ctx context.Context) func(model.Event) {
	ledger := ledgerFrom(ctx)
	return func(event model.Event) {
		if ledger != nil {
			ledger.events = append(ledger.events, event)
		}
	}
}

func transactionNow(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.Now(ctx)
	}
	return writequeue.ReadNow(ctx, tx)
}

//carry:part ledger_versions.go

//carry:part ledger_credit.go

//carry:part ledger_versions.go

//carry:part ledger_pending.go

//carry:part ledger_commit.go

//carry:part ledger_versions.go

//carry:part ledger_texts.go

type ledgerContextKey struct{}

var errUnjoined = errors.New("docs: the operation needs a transaction joined with Service.Join")

// Join opens a request's write on tx, under the block schema served now. Each schema-dependent
// step of the write stages everything it decides and changes nothing shared before its check
// (UnderWriteSchema); where the served schema is no longer the one the step's document was last
// written under, the whole step runs again under the served schema, as often as an install
// overtakes it, and only its last run is kept, so no step stores what it read or decided under
// two schemas. Across steps, the write stores its rows in the order its steps made them, each
// spelled whole under the one schema its step ran under, and the commit refuses no install on its
// own: a row made before an install keeps its spelling, and the next writer that meets it runs
// whole. A read inside the write runs under its own schema (underOneSchema).
func (s *Service) Join(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger) {
	ledger := &Ledger{service: s, tx: tx, attempt: store.RoomAttemptFrom(ctx), schema: pmdoc.ServedSchema(), pinned: true}
	ledger.openQueueWith(writequeue.New(tx, writequeue.Hooks{
		Reads:        ledger.ReadContext,
		LastWrites:   ledger.commitWrites,
		AroundCommit: ledger.commitConsuming,
		Discarded:    ledger.release,
	}))
	return withLedger(ctx, ledger), ledger
}

func (l *Ledger) inTransaction() bool {
	return l != nil && (l.tx != nil || l.ownTx)
}

func withLedger(ctx context.Context, ledger *Ledger) context.Context {
	return refs.WithPending(context.WithValue(ctx, ledgerContextKey{}, ledger), ledger)
}

func (l *Ledger) ReadContext(ctx context.Context) context.Context {
	if ledgerFrom(ctx) == l {
		return ctx
	}
	return withLedger(ctx, l)
}

func ledgerFrom(ctx context.Context) *Ledger {
	ledger, _ := ctx.Value(ledgerContextKey{}).(*Ledger)
	return ledger
}

func txFromContext(ctx context.Context) (pgx.Tx, bool) {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.tx == nil {
		return nil, false
	}
	return ledger.tx, true
}

//carry:part ledger_commit.go

// Discard gives up the writes the queue still holds and the documents not published yet. A
// caller defers it, since after Commit it only releases what the ledger holds.
func (l *Ledger) Discard() {
	if l.writes == nil {
		l.release()
		return
	}
	l.writes.Discard()
}

func (l *Ledger) release() {
	l.finishLiveWrites()
	l.versions = nil
	l.flushes = nil
	l.readBacks = nil
	l.wholeTexts = nil
	l.uploads = nil
	l.latest = nil
	l.blockIndexes = nil
	l.referenced = nil
	l.owedAuthors = nil
	l.owedRows = nil
	l.askAuthors = nil
	l.anchors = nil
	l.reviews = nil
	l.storedReviews = nil
	l.closing = nil
	l.seeds = nil
	l.rooms = nil
	l.lockedRooms = nil
	l.owners = nil
	l.lockedOwners = nil
	l.events = nil
	l.afterPublish = nil
	l.signals = nil
	l.forgetOwnerTakes()
	l.endRebuilds()
}

func (l *Ledger) holdRebuild(artifactID string) {
	l.rebuilds = append(l.rebuilds, artifactID)
}

func (l *Ledger) endRebuilds() {
	for _, artifactID := range l.rebuilds {
		l.service.rebuilding.Delete(artifactID)
	}
	l.rebuilds = nil
}

func (l *Ledger) tookOwnership(tx pgx.Tx, held roomowner.Held) {
	if l == nil || l.tx != tx {
		return
	}
	l.ownerTakes = append(l.ownerTakes, held)
}

func (l *Ledger) forgetOwnerTakes() {
	for _, held := range l.ownerTakes {
		l.service.roomOwners.ForgetTake(held)
	}
	l.ownerTakes = nil
}

//carry:part ledger_versions.go

func (l *Ledger) liveWriteFor(artifactID string) *liveWrite {
	if l == nil {
		return nil
	}
	return l.live[artifactID]
}

func (l *Ledger) LostOps(artifactID string) ([]int, bool) {
	write := l.liveWriteFor(artifactID)
	if write == nil || !write.lostVerdict {
		return nil, false
	}
	return write.lost, true
}

func (l *Ledger) addLiveWrite(write *liveWrite) {
	if l.live == nil {
		l.live = make(map[string]*liveWrite)
	}
	l.live[write.artifactID] = write
	l.order = append(l.order, write.artifactID)
	write.flushed = l.flushFor(write.artifactID)
}

//carry:part ledger_commit.go

//carry:part ledger_credit.go

//carry:part ledger_texts.go

//carry:part ledger_commit.go
