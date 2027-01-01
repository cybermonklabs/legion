package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Ledger is what one transaction of a caller has written into documents and not published yet.
// Its write queue is the platform's (writequeue.Writes): Commit ends it with the documents'
// rooms locked, and publishes what it wrote. Asks holds the asks that the queue still holds.
type Ledger struct {
	Asks            *asks.Unsent
	writes          *writequeue.Writes
	service         *Service
	tx              pgx.Tx
	ownTx           bool
	schema          pmdoc.Schema
	schemas         map[string]pmdoc.Schema
	pinned          bool
	stepping        bool
	staged          stagedWrites
	events          []model.Event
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
	referenced      map[refs.Target][]refs.Target
	blockIndexes    map[string]refs.BlockIndex
	owedAuthors     map[string]map[string]model.Actor
	owedRows        map[string]queuedOwedRow
	askAuthors      map[string]map[string]model.Actor
	goneAsks        map[string]map[string]struct{}
	closing         []preparedClose
	owners          map[string]artifactOwner
	lockedOwners    map[string]lockedOwner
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

func (l *Ledger) Now(ctx context.Context) (time.Time, error) { return l.writes.Now(ctx) }

func (l *Ledger) SeedNow(now time.Time) { l.writes.SeedNow(now) }

func (l *Ledger) changedDocuments() []string {
	if l == nil {
		return nil
	}
	return slices.AppendSeq(slices.Collect(maps.Keys(l.live)), maps.Keys(l.owedRows))
}

func (l *Ledger) versionedDocuments() []string {
	if l == nil {
		return nil
	}
	return slices.AppendSeq(slices.Collect(maps.Keys(l.latest)), maps.Keys(l.reviews))
}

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

func (l *Ledger) NextVersion(ctx context.Context, artifactID string) (int, time.Time, error) {
	if l.writes == nil {
		return 0, time.Time{}, errUnjoined
	}
	number, numbered := l.numbers[artifactID]
	if !numbered {
		latest, now, err := latestStoredVersion(ctx, l.writes.Tx(), artifactID)
		if err != nil {
			return 0, time.Time{}, err
		}
		number = latest
		l.SeedNow(now)
	}
	number++
	if l.numbers == nil {
		l.numbers = make(map[string]int)
	}
	l.numbers[artifactID] = number
	now, err := l.Now(ctx)
	return number, now, err
}

func (l *Ledger) PendingVersionMarkdown(artifactID string, number int) (string, bool) {
	if l.writes.Sealed() {
		return "", false
	}
	pending, queued := l.latest[artifactID]
	if !queued || pending.Number != number {
		return "", false
	}
	return pending.markdown, true
}

func QueuedVersionMarkdown(ctx context.Context, tx pgx.Tx, artifactID string, number int) (string, bool) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return "", false
	}
	return ledger.PendingVersionMarkdown(artifactID, number)
}

// QueuedVersionAuthors returns the authors of a version that the carry gate can judge
// before the transaction's write phase inserts it. The caller must not modify the slice.
func QueuedVersionAuthors(ctx context.Context, tx pgx.Tx, artifactID string, number int) ([]model.Actor, bool) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, ok := ledger.latest[artifactID]; ok && pending.Number == number {
			return pending.Authors, true
		}
	}
	return nil, false
}

func (l *Ledger) queuedVersion(artifactID string, pending latestVersionRow) {
	if l.latest == nil {
		l.latest = make(map[string]latestVersionRow)
	}
	l.latest[artifactID] = pending
}

func (l *Ledger) queuedAuthors(artifactID string, authors []pendingAuthor) {
	if l.owedAuthors == nil {
		l.owedAuthors = make(map[string]map[string]model.Actor, 1)
	}
	owed := l.owedAuthors[artifactID]
	if owed == nil {
		owed = make(map[string]model.Actor, len(authors))
		l.owedAuthors[artifactID] = owed
	}
	for _, author := range authors {
		mergeAuthor(owed, author.actor)
	}
}

func (l *Ledger) queuedOwedRows(rooms []string, lastActor *model.Actor, setLastActor bool, person *model.Actor, setPerson bool) {
	if l.owedRows == nil {
		l.owedRows = make(map[string]queuedOwedRow, len(rooms))
	}
	for _, room := range rooms {
		row := l.owedRows[room]
		if setLastActor {
			row.sourceSet, row.source = true, lastActor
		}
		if setPerson {
			row.personSet, row.person = true, person
		}
		l.owedRows[room] = row
	}
}

func (l *Ledger) queuedAskAuthors(artifactID string, authors map[string]model.Actor) {
	if l.askAuthors == nil {
		l.askAuthors = make(map[string]map[string]model.Actor, 1)
	}
	queued := l.askAuthors[artifactID]
	if queued == nil {
		queued = make(map[string]model.Actor, len(authors))
		l.askAuthors[artifactID] = queued
	}
	for block, actor := range authors {
		if _, recorded := queued[block]; !recorded {
			queued[block] = actor
		}
	}
}

func (l *Ledger) queuedGoneAskAuthors(artifactID string, gone []string) {
	if l.goneAsks == nil {
		l.goneAsks = make(map[string]map[string]struct{}, 1)
	}
	if l.goneAsks[artifactID] == nil {
		l.goneAsks[artifactID] = make(map[string]struct{}, len(gone))
	}
	for _, block := range gone {
		delete(l.askAuthors[artifactID], block)
		l.goneAsks[artifactID][block] = struct{}{}
	}
}

func (l *Ledger) QueueVersion(ctx context.Context, artifactID string, stored Stored, authors []model.Actor, summary *string) (model.Version, error) {
	if err := l.writes.Refusal(); err != nil {
		return model.Version{}, err
	}
	prepared, held := l.wholeTexts[artifactID]
	if !held || prepared.markdown != stored.Markdown {
		return model.Version{}, fmt.Errorf("queue document %s version: no prepared metadata for the written text", artifactID)
	}
	return queueVersionInsert(withLedger(ctx, l), l.writes.Tx(), artifactID, stored.Markdown, authors, summary != nil, summary, nil, prepared.stamp, prepared.schemaVersion, prepared.taskRuns)
}

type pendingRoom struct {
	head       int64
	generation int64
	deletes    int64
	recovered  *int64
	rebuilt    bool
	appended   int64
	changed    bool
}

func (pending *pendingRoom) historyHead() historyHead {
	return historyHead{head: pending.head, generation: pending.generation}
}

func pendingRoomOf(ctx context.Context, tx pgx.Tx, room string) *pendingRoom {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.rooms[room]
	}
	return nil
}

type PendingAnchor struct {
	ID     string
	Kind   MarkKind
	Anchor model.Anchor
	Open   bool
	Writes RefreshWrites
	Event  func(ctx context.Context, tx pgx.Tx) (func(refreshed model.AnchorRefresh) (model.Event, error), error)
}

func (l *Ledger) RegisterPendingAnchor(row PendingAnchor) {
	artifactID := row.Anchor.ArtifactID
	if l.anchors == nil {
		l.anchors = make(map[string][]*PendingAnchor)
	}
	for index, registered := range l.anchors[artifactID] {
		if registered.ID == row.ID {
			l.anchors[artifactID][index] = &row
			return
		}
	}
	l.anchors[artifactID] = append(l.anchors[artifactID], &row)
}

func (l *Ledger) RefreshedAnchor(artifactID, id string) (model.Anchor, bool) {
	for _, registered := range l.anchors[artifactID] {
		if registered.ID == id {
			return registered.Anchor, true
		}
	}
	return model.Anchor{}, false
}

func pendingAnchorsOf(ctx context.Context, artifactID string) []*PendingAnchor {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.writes.Sealed() {
		return nil
	}
	unsent := ledger.Asks.Anchors(artifactID)
	pending := slices.DeleteFunc(slices.Clone(ledger.anchors[artifactID]), func(row *PendingAnchor) bool {
		return slices.ContainsFunc(unsent, func(ask asks.UnsentAnchor) bool { return ask.ID == row.ID })
	})
	for _, ask := range unsent {
		pending = append(pending, &PendingAnchor{ID: ask.ID, Kind: MarkAsk, Anchor: ask.Anchor, Open: ask.Open})
	}
	return pending
}

func (l *Ledger) RegisterPendingArtifact(artifactID string, address refs.DocumentAddress) {
	if l.artifacts == nil {
		l.artifacts = make(map[string]refs.DocumentAddress)
	}
	l.artifacts[artifactID] = address
}

type ArtifactOwnerRow struct {
	IssueKey   *string
	Project    string
	Slug, Name string
	Primary    bool
}

func (l *Ledger) RegisterArtifactOwner(artifactID string, row ArtifactOwnerRow) {
	if l.owners == nil {
		l.owners = make(map[string]artifactOwner, 1)
	}
	l.owners[artifactID] = artifactOwner{IssueKey: row.IssueKey, Project: row.Project, Slug: row.Slug, Name: row.Name, Primary: row.Primary}
}

func (l *Ledger) registeredOwner(artifactID string) (artifactOwner, bool) {
	if l == nil {
		return artifactOwner{}, false
	}
	owner, registered := l.owners[artifactID]
	return owner, registered
}

type lockedOwner struct {
	owner artifactOwner
	open  bool
}

func (l *Ledger) heldOwner(artifactID string) (lockedOwner, bool) {
	if l == nil {
		return lockedOwner{}, false
	}
	held, locked := l.lockedOwners[artifactID]
	return held, locked
}

func (l *Ledger) holdOwner(artifactID string, owner artifactOwner, open bool) {
	if l == nil {
		return
	}
	if l.lockedOwners == nil {
		l.lockedOwners = make(map[string]lockedOwner, 1)
	}
	l.lockedOwners[artifactID] = lockedOwner{owner: owner, open: open}
}

func (l *Ledger) forgetHeldOwner(artifactID string) {
	if l != nil {
		delete(l.lockedOwners, artifactID)
	}
}

func (l *Ledger) RegisterPendingIssue(key string) {
	if l.issues == nil {
		l.issues = make(map[string]struct{}, 1)
	}
	l.issues[key] = struct{}{}
}

func (l *Ledger) PendingIssue(key string) bool {
	if l == nil {
		return false
	}
	_, pending := l.issues[key]
	return pending
}

func (l *Ledger) createsIssueOf(artifactID string) bool {
	return l != nil && l.PendingIssue(l.artifacts[artifactID].IssueKey)
}

func (l *Ledger) PendingArtifact(refKey string) (string, string, bool) {
	if l == nil {
		return "", "", false
	}
	for id, address := range l.artifacts {
		if address.RefKey == refKey {
			return id, address.Ref, true
		}
	}
	return "", "", false
}

func (l *Ledger) PendingMarkdown(artifactID string) (string, bool) {
	if l == nil || l.writes.Sealed() {
		return "", false
	}
	pending, queued := l.latest[artifactID]
	return pending.markdown, queued
}

func (l *Ledger) PendingBlockAsks(artifactID string) []refs.PendingBlockAsk {
	if l == nil {
		return nil
	}
	return l.Asks.PendingBlockAsks(artifactID)
}

func (l *Ledger) PendingAsk(id string) (refs.PendingBlockAsk, bool) {
	if l == nil {
		return refs.PendingBlockAsk{}, false
	}
	return l.Asks.PendingAsk(id)
}

func pendingArtifact(ctx context.Context, artifactID string) (refs.DocumentAddress, bool) {
	ledger := ledgerFrom(ctx)
	if ledger == nil {
		return refs.DocumentAddress{}, false
	}
	address, pending := ledger.artifacts[artifactID]
	return address, pending
}

func recordPendingReview(ctx context.Context, tx pgx.Tx, artifactID string, review model.ArtifactReview) error {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil
	}
	createdAt, err := ledger.Now(ctx)
	if err != nil {
		return err
	}
	review.CreatedAt = createdAt
	if ledger.reviews == nil {
		ledger.reviews = make(map[string]model.ArtifactReview)
	}
	ledger.reviews[artifactID] = review
	return nil
}

func (l *Ledger) queuedReferences(source refs.Target) ([]refs.Target, bool) {
	if l == nil {
		return nil, false
	}
	held, queued := l.referenced[source]
	return held, queued
}

func (l *Ledger) keepReferences(source refs.Target, held []refs.Target) {
	if l.referenced == nil {
		l.referenced = make(map[refs.Target][]refs.Target)
	}
	l.referenced[source] = held
}

func (l *Ledger) PendingReview(artifactID string) (model.ArtifactReview, bool) {
	if l == nil || l.writes.Sealed() {
		return model.ArtifactReview{}, false
	}
	review, queued := l.reviews[artifactID]
	return review, queued
}

type ledgerAnnouncement struct {
	artifactID string
	head       persistence.Version
}

func (l *Ledger) deferAnnouncement(artifactID string, version persistence.Version) {
	for index := range l.announced {
		if l.announced[index].artifactID == artifactID {
			l.announced[index].head = version
			return
		}
	}
	l.announced = append(l.announced, ledgerAnnouncement{artifactID: artifactID, head: version})
}

func (l *Ledger) replacedHistory(tx pgx.Tx, artifactID string) {
	if l == nil || l.tx != tx {
		return
	}
	l.announced = slices.DeleteFunc(l.announced, func(announced ledgerAnnouncement) bool {
		return announced.artifactID == artifactID
	})
}

func (l *Ledger) announceAppends(ctx context.Context) error {
	if len(l.announced) == 0 {
		return nil
	}
	rooms := make([]string, 0, len(l.announced))
	heads := make([]int64, 0, len(l.announced))
	for _, announced := range l.announced {
		rooms = append(rooms, announced.artifactID)
		heads = append(heads, int64(announced.head))
	}
	l.announced = nil
	return write(ctx, l.tx, func(b *store.WriteBatch) error {
		b.Queue(writeRoomStateWhat+" of the documents the transaction appended to", announceAppendsStatement,
			rooms, heads).Query(func(rows pgx.Rows) error {
			var room string
			var generation, head int64
			_, err := pgx.ForEachRow(rows, []any{&room, &generation, &head}, func() error {
				l.signals = append(l.signals, headSignal(room, generation, head))
				return nil
			})
			return err
		})
		return nil
	})
}

const announceAppendsStatement = `
	with announced as (
		select room, head, position
		from unnest($1::text[], $2::bigint[]) with ordinality as appended(room, head, position)
	), state as (
		insert into doc_room_state (artifact_id, head)
		select room::uuid, head from announced
		on conflict (artifact_id) do update set head = excluded.head
		returning artifact_id, generation, head
	)
	select announced.room, state.generation, state.head
	from announced join state on state.artifact_id = announced.room::uuid
	order by announced.position`

type ledgerVersion struct {
	artifactID string
	version    model.Version
	capture    authorCapture
}

type ledgerSeed struct {
	actor     model.Actor
	rendered  renderedTree
	askBlocks map[string]struct{}
}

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
	ledger := &Ledger{service: s, tx: tx, schema: pmdoc.ServedSchema(), pinned: true}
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

// Commit runs the queue, commits with the written documents' rooms locked, and publishes the
// documents and the events. A write that fails rolls back the whole transaction and publishes
// nothing.
//
// The write then gives its owners back (store.LeaveOwners), and Commit reads each document again to
// tell whether the written text is still there (LostOps). It returns once it knows.
//
// A step that the transaction takes just before its COMMIT (store.BeforeCommit, the Legion fence's
// among them) can refuse the transaction. Then no COMMIT was sent, so the outcome is known: Commit
// returns the *store.BeforeCommitError that holds the step's error, the live writes are dropped, and
// no room fails. Where COMMIT itself fails without proof that nothing is stored
// (store.CommitStoredNothing), a room that went on without the write could contradict the stored
// history, so its rooms fail and load again. They fail before Commit lets go of their state: the
// rollback has already let go of the documents' locks, and a request that waited for one must not
// read a room that holds what was not stored.
func (l *Ledger) Commit(ctx context.Context) error {
	return l.CommitReading(ctx, nil)
}

// CommitReading is Commit with a last read of the written transaction before it commits.
func (l *Ledger) CommitReading(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	defer store.HoldTurn(l.tx)()
	if err := CheckTransactionSchema(ctx); err != nil {
		_ = l.writes.Tx().Rollback(ctx)
		l.Discard()
		return err
	}
	if err := l.writes.CommitReading(ctx, read); err != nil {
		return err
	}
	l.afterPublish = slices.Insert(l.afterPublish, 0, func() { events.ObserveCommitted(ctx, l.events...) })
	l.publish()
	return nil
}

// AfterPublish adds a step that Commit takes once the documents and the events of the ledger are
// published, while the write still has its turn. A write whose text is checked publishes its own events
// in a step: Commit gives the owner back before that check, so an event published after Commit could go
// out after those of the owner's next write.
func (l *Ledger) AfterPublish(step func()) {
	l.afterPublish = append(l.afterPublish, step)
}

func (l *Ledger) publishEvents() {
	for _, event := range l.events {
		l.service.events.Publish(event)
	}
}

func (l *Ledger) commitConsuming(ctx context.Context, commit func(context.Context) error) error {
	captures := make([]roomCapture, 0, len(l.versions)+len(l.flushes)+len(l.order))
	for _, written := range l.versions {
		captures = append(captures, roomCapture{room: written.artifactID, capture: written.capture})
	}
	for _, flush := range l.flushes {
		captures = append(captures, flushCapture(flush))
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		l.service.serviceSeams.runCheckRenderingAtCommit(write)
		if len(write.updates) > 0 {
			captures = append(captures, roomCapture{room: artifactID, capture: authorCapture{state: write.state}, shadow: write.newShadow()})
		}
	}
	for index := range l.closing {
		prepared := &l.closing[index]
		captures = append(captures, roomCapture{room: prepared.settlement.room, capture: authorCapture{state: prepared.settlement.state}, close: prepared})
	}
	defer func() {
		resolveInFlightRuns(l.inFlight, false)
		l.inFlight = nil
	}()
	l.takeRoomCursors()
	err := l.service.commitConsuming(ctx, commit, captures, func(err error) []roomFailure {
		if store.CommitStoredNothing(err) || errors.Is(err, pgx.ErrTxCommitRollback) || IsTransactionSchemaChanged(err) {
			l.forgetOwnerTakes()
		}
		l.ownerTakes = nil
		l.endRebuilds()
		return l.failures(err)
	})
	if err == nil {
		resolveInFlightRuns(l.inFlight, true)
		l.inFlight = nil
	}
	l.service.serviceSeams.runAfterLiveCommit(l.order, err)
	l.versions = nil
	if err != nil {
		switch {
		case IsTransactionSchemaChanged(err):
			_ = l.tx.Rollback(ctx)
			l.release()
		case store.CommitStoredNothing(err):
			l.release()
		default:
			l.finishLiveWrites()
		}
		l.flushes = nil
		return err
	}
	for _, flush := range l.flushes {
		if flush.storedContentChange() {
			l.service.scheduleSettleAfterAppend(flush.room)
		}
	}
	l.noteAppended()
	l.publishSignals()
	l.countLeftIndexes()
	l.flushes = nil
	l.creditRooms()
	l.logUploads()
	for _, prepared := range l.closing {
		prepared.settlement.reconciliation.logWritten(l.service, prepared.settlement.room)
	}
	return nil
}

func (l *Ledger) noteAppended() {
	for _, artifactID := range l.order {
		if versions := l.live[artifactID].versions; len(versions) > 0 {
			l.service.noteStoredUpdates(artifactID, int64(versions[len(versions)-1]))
		}
	}
	for _, flush := range l.flushes {
		if appended := flush.appended(nil); len(appended) > 0 {
			l.service.noteStoredUpdates(flush.room, int64(appended[len(appended)-1]))
		}
	}
}

func (l *Ledger) takeRoomCursors() {
	for _, flush := range l.flushes {
		l.inFlight = recordInFlightRun(l.inFlight, flush.cursor, flush.appended(nil), inFlightHeld)
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.point.cursor != nil && write.point.cursor.historyGeneration() == write.generation {
			l.inFlight = recordInFlightRun(l.inFlight, write.point.cursor, write.versions, inFlightUnpublished)
		}
		l.inFlight = append(l.inFlight, l.service.tookResidentVersions(artifactID, write.generation, write.versions)...)
	}
}

type roomCapture struct {
	room    string
	capture authorCapture
	flush   *RoomFlush
	shadow  *roomShadow
	close   *preparedClose
}

func flushCapture(flush *RoomFlush) roomCapture {
	return roomCapture{room: flush.room, capture: authorCapture{state: flush.state}, flush: flush}
}

type roomFailure struct {
	room  string
	state *roomState
	cause error
}

func (s *Service) commitConsuming(ctx context.Context, commit func(context.Context) error, captures []roomCapture, ended func(error) []roomFailure) error {
	sorted := slices.Clone(captures)
	slices.SortStableFunc(sorted, func(a, b roomCapture) int { return strings.Compare(a.room, b.room) })
	locked := make([]roomCapture, 0, len(sorted))
	holds := func(state *roomState) bool {
		return slices.ContainsFunc(locked, func(held roomCapture) bool { return held.capture.state == state })
	}
	for _, written := range sorted {
		if state := written.capture.state; state != nil && !holds(state) {
			state.mu.Lock()
			locked = append(locked, written)
		}
	}
	err := commit(ctx)
	var unlanded []*UpdateCredit
	var dropped []*roomShadow
	if err == nil {
		for _, written := range captures {
			written.capture.consumeLocked()
			if written.flush != nil {
				unlanded = append(unlanded, written.flush.markStored(holds)...)
				if state := written.capture.state; state != nil {
					dropped = append(dropped, state.dropDrainedShadowLocked())
				}
			}
			if written.shadow != nil {
				s.installShadowLocked(written.room, written.capture.state, written.shadow)
			}
			if written.close != nil {
				written.close.consumeLocked()
			}
		}
	}
	var replaced []roomFailure
	if ended != nil {
		for _, failure := range ended(err) {
			if !holds(failure.state) || failure.state.released {
				replaced = append(replaced, failure)
				continue
			}
			s.failRoomLocked(failure.room, failure.state, failure.cause)
		}
	}
	for _, held := range locked {
		s.unlockState(held.room, held.capture.state)
	}
	if err != nil {
		for _, held := range locked {
			s.runAfterCommitFailed(held.room)
		}
	}
	for _, failure := range replaced {
		s.failRoom(failure.room, failure.cause)
	}
	for _, shadow := range dropped {
		shadow.release()
	}
	for _, credit := range unlanded {
		credit.landed()
	}
	return err
}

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
	l.goneAsks = nil
	l.anchors = nil
	l.reviews = nil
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

func (l *Ledger) recordVersion(artifactID string, version model.Version, capture authorCapture) {
	l.versions = append(l.versions, ledgerVersion{artifactID: artifactID, version: version, capture: capture})
	if write := l.liveWriteFor(artifactID); write != nil {
		for _, author := range version.Authors {
			delete(write.credits, actorKey(author))
			delete(write.creditedBy, actorKey(author))
		}
	}
}

func (l *Ledger) WroteVersion(artifactID string, version model.Version) {
	write := l.liveWriteFor(artifactID)
	if write == nil || len(write.updates) == 0 {
		return
	}
	l.recordVersion(artifactID, version, uploadCapture(write))
}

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

func (l *Ledger) commitWrites(ctx context.Context) error {
	if err := l.recordSettlementCredit(ctx); err != nil {
		return err
	}
	return l.announceAppends(ctx)
}

func (l *Ledger) recordSettlementCredit(ctx context.Context) error {
	for _, written := range l.versions {
		if err := deleteCapturedPendingAuthors(ctx, l.tx, written.artifactID, written.capture); err != nil {
			return err
		}
	}
	released := l.releasedAuthors()
	for artifactID, seed := range l.seeds {
		if err := recordAskAuthors(ctx, l.tx, artifactID, seededAskAuthors(seed)); err != nil {
			return err
		}
		if _, listed := released[artifactID][actorKey(seed.actor)]; listed {
			continue
		}
		if err := recordLatestEditSource(ctx, l.tx, artifactID, &seed.actor); err != nil {
			return err
		}
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.actor == nil {
			continue
		}
		pending := pendingAuthorsOf(write.credits, func(key string) persistence.Version { return write.creditedBy[key] })
		if err := upsertPendingAuthors(ctx, l.tx, artifactID, pending); err != nil {
			return err
		}
		if err := recordLatestEditSource(ctx, l.tx, artifactID, write.actor); err != nil {
			return err
		}
		if err := l.carryStoredAskAuthors(ctx, write); err != nil {
			return err
		}
		var plan appendPlan
		queueGoneAskAuthors(ctx, l.tx, &plan, artifactID, slices.Collect(maps.Keys(write.goneAskBlockIDs)))
		if err := queueAskAuthors(ctx, l.tx, &plan, askAuthorsStatement, artifactID, writtenAskAuthors(write)); err != nil {
			return err
		}
		if err := plan.send(ctx, l.tx); err != nil {
			return err
		}
	}
	return nil
}

func seededAskAuthors(seed ledgerSeed) map[string]model.Actor {
	ids := seed.askBlocks
	authors := make(map[string]model.Actor, len(ids))
	for id := range ids {
		authors[id] = seed.actor
	}
	return authors
}

func writtenAskAuthors(write *liveWrite) map[string]model.Actor {
	authors := make(map[string]model.Actor, len(write.addedAskBlockIDs)+len(write.carriedAskAuthors))
	for id := range write.addedAskBlockIDs {
		authors[id] = *write.actor
	}
	maps.Copy(authors, write.carriedAskAuthors)
	return authors
}

func (l *Ledger) carryStoredAskAuthors(ctx context.Context, write *liveWrite) error {
	var recorded map[string]model.Actor
	for minted, previous := range write.renamedAskBlockIDs {
		if _, named := write.carriedAskAuthors[minted]; named || !storableID(previous) {
			continue
		}
		if recorded == nil {
			var err error
			if recorded, err = transactionRecordedAskAuthors(ctx, l.tx, write.artifactID); err != nil {
				return err
			}
		}
		if author, stored := recorded[previous]; stored {
			mergeInto(&write.carriedAskAuthors, map[string]model.Actor{minted: author})
		}
	}
	return nil
}

func (l *Ledger) releasedAuthors() map[string]map[string]struct{} {
	released := make(map[string]map[string]struct{}, len(l.versions))
	for _, written := range l.versions {
		keys := released[written.artifactID]
		if keys == nil {
			keys = make(map[string]struct{}, len(written.version.Authors))
			released[written.artifactID] = keys
		}
		for _, actor := range written.version.Authors {
			keys[actorKey(actor)] = struct{}{}
		}
	}
	return released
}

func (l *Ledger) creditRooms() {
	for artifactID, seed := range l.seeds {
		state := l.service.lockState(artifactID)
		state.creditSeq.Add(1)
		state.registerAskAuthors(seed.askBlocks, seed.actor)
		l.service.unlockState(artifactID, state)
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.actor == nil {
			continue
		}
		state := l.service.lockState(artifactID)
		state.creditSeq.Add(1)
		if write.actor != nil {
			state.registerCarriedAskAuthors(write.carriedAskAuthors)
			state.registerAskAuthors(write.addedAskBlockIDs, *write.actor)
		}
		l.service.unlockState(artifactID, state)
	}
}

func (l *Ledger) seeded(artifactID string, rendered renderedTree, askBlocks map[string]struct{}, actor model.Actor) {
	if l.seeds == nil {
		l.seeds = make(map[string]ledgerSeed)
	}
	l.seeds[artifactID] = ledgerSeed{actor: actor, rendered: rendered, askBlocks: askBlocks}
}

func (l *Ledger) writtenRendering(artifactID string) renderedTree {
	if l == nil {
		return renderedTree{}
	}
	if write := l.liveWriteFor(artifactID); write != nil && write.renderingStored {
		return write.storedRendering()
	}
	return l.seeds[artifactID].rendered
}

func (l *Ledger) wroteReadBack(artifactID string, read pmdoc.WrittenReadBack) {
	if l == nil || read.Tree == nil {
		return
	}
	if l.readBacks == nil {
		l.readBacks = make(map[string]pmdoc.WrittenReadBack)
	}
	l.readBacks[artifactID] = read
}

func (l *Ledger) ReadBackOf(artifactID, markdown string) *pmdoc.Node {
	if l == nil {
		return nil
	}
	read, held := l.readBacks[artifactID]
	if !held || read.Markdown != markdown {
		return nil
	}
	return read.Tree
}

type versionTaskRuns struct {
	number int
	starts map[string]int
}

type wholeText struct {
	markdown      string
	schemaVersion int
	stamp         RenderStamp
	repaired      bool
	taskRuns      versionTaskRuns
}

func planTaskIDs(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); node.Type == versions.PlanTaskBlockType && id != "" {
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

func (l *Ledger) wroteWholeText(ctx context.Context, tx pgx.Tx, artifactID string, written wholeText, tree *pmdoc.Node) error {
	if l == nil {
		return nil
	}
	runs, err := prepareVersionTaskRuns(ctx, tx, artifactID, planTaskIDs(tree))
	if err != nil {
		return err
	}
	if l.wholeTexts == nil {
		l.wholeTexts = make(map[string]wholeText, 1)
	}
	written.taskRuns = runs
	l.wholeTexts[artifactID] = written
	return nil
}

type uploadOrphans struct {
	artifactID string
	orphans    int
}

func (l *Ledger) uploaded(artifactID string, orphans int) {
	if l == nil {
		return
	}
	l.uploads = append(l.uploads, uploadOrphans{artifactID: artifactID, orphans: orphans})
}

func (l *Ledger) logUploads() {
	uploads := l.uploads
	l.uploads = nil
	for _, upload := range uploads {
		l.service.log().Info("dispatch: an upload orphaned the open anchors of blocks its comparisons' bounds left undecided",
			"artifact", upload.artifactID, "orphans", upload.orphans)
	}
}

func (l *Ledger) repairedOf(artifactID, markdown string) bool {
	if l == nil {
		return false
	}
	written, held := l.wholeTexts[artifactID]
	return held && written.markdown == markdown && written.repaired
}

func (l *Ledger) publish() {
	var published []publishedWrite
	defer func() {
		for _, write := range published {
			if !write.finished {
				l.service.finishPublished(write)
			}
		}
	}()
	for _, artifactID := range l.order {
		if write := l.live[artifactID]; !write.finished {
			if shown, ok := l.service.publishLiveWrite(write); ok {
				published = append(published, shown)
			}
		}
	}
	l.publishEvents()
	for _, room := range l.owedSettlements {
		l.service.scheduleSettle(room)
	}
	for _, step := range l.afterPublish {
		step()
	}
	store.LeaveOwners(l.tx)
	for _, write := range published {
		l.service.checkPublished(write)
	}
}

func (l *Ledger) failures(cause error) []roomFailure {
	if cause == nil || store.CommitStoredNothing(cause) {
		return nil
	}
	var failures []roomFailure
	for _, flush := range l.flushes {
		if write := l.live[flush.room]; len(flush.versions) > 0 && (write == nil || len(write.updates) == 0) {
			failures = append(failures, roomFailure{room: flush.room, state: flush.state, cause: fmt.Errorf("commit flushed document updates: %w", cause)})
		}
	}
	for _, artifactID := range l.order {
		if write := l.live[artifactID]; len(write.updates) > 0 {
			failures = append(failures, roomFailure{room: artifactID, state: write.state, cause: fmt.Errorf("commit live document write: %w", cause)})
		}
	}
	return failures
}

func (l *Ledger) finishLiveWrites() {
	for _, artifactID := range l.order {
		l.service.finishLiveWrite(l.live[artifactID])
	}
}
