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
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Ledger struct {
	service         *Service
	tx              pgx.Tx
	writer          pgx.Tx
	ownTx           bool
	events          []model.Event
	live            map[string]*liveWrite
	order           []string
	versions        []ledgerVersion
	seeds           map[string]ledgerSeed
	rebuilds        []string
	readBacks       map[string]pmdoc.WrittenReadBack
	wholeTexts      map[string]wholeText
	owedSettlements []string
	announced       []ledgerAnnouncement
	flushes         []*RoomFlush
	removals        map[string]map[string]heldRemoval
	// kept for one release: decisions-step
	stepRebuilt    []RebuiltDocument
	queue          []WriteStep
	sealed         bool
	batch          *store.WriteBatch
	afterWrites    []WriteStep
	repair         ownerRepair
	ownerDocuments map[string]ownerRepair
	artifacts      map[string]refs.DocumentAddress
	issues         map[string]struct{}
	rooms          map[string]*pendingRoom
	lockedRooms    map[string]*appendGateRead
	numbers        map[string]int
	latest         map[string]latestVersionRow
	now            *time.Time
	anchors        map[string][]*PendingAnchor
	approvals      map[string]*model.Ask
	reviews        map[string]model.ArtifactReview
	referenced     map[refs.Target][]refs.Target
	blockIndexes   map[string]refs.BlockIndex
	askParts       map[string]refs.ItemIndex
	askBlocks      map[string]map[string]model.Ask
	owedAuthors    map[string]map[string]model.Actor
	owedRows       map[string]queuedOwedRow
	askAuthors     map[string]map[string]model.Actor
	restored       []string
	settledAsks    map[string]asks.Settled
	settleReads    map[string]*asks.HeldAnswerRead
	partReads      map[string]*refs.ItemIndexRead
	owners         map[string]artifactOwner
	lockedOwners   map[string]lockedOwner
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	liveAhead    *[]processes.Process
	membersAhead map[string]roomMembersRead
}

func (l *Ledger) logger() *slog.Logger {
	if l == nil || l.service == nil {
		return nil
	}
	return l.service.logger
}

type WriteStep func(b *store.WriteBatch) error

var ErrQueueSealed = errors.New("docs: the transaction's write queue is sealed: Commit has begun or the ledger was discarded")

func (l *Ledger) Queue(step WriteStep) error {
	if l.tx == nil {
		return errUnjoined
	}
	if l.sealed {
		return ErrQueueSealed
	}
	l.queue = append(l.queue, l.ownerStep(step))
	return nil
}

func (l *Ledger) AfterWrites(step WriteStep) error {
	if l.tx == nil {
		return errUnjoined
	}
	if l.sealed {
		return ErrQueueSealed
	}
	l.afterWrites = append(l.afterWrites, l.ownerStep(step))
	return nil
}

type ownerRepair struct {
	rule   store.OwnerRule
	hidden bool
}

// AsOwner keeps deferred writes under the rule of a repair. Its caller runs immediate
// statements through store.AsOwner and must not return hidden repair data. seen is whether the
// request's caller reads the repaired issue: the commit names the repair's events to it only then.
func (l *Ledger) AsOwner(rule store.OwnerRule, seen bool, repair func() error) error {
	if l.tx == nil {
		return errUnjoined
	}
	if l.sealed {
		return ErrQueueSealed
	}
	before := l.repair
	l.repair = ownerRepair{rule: rule, hidden: !seen}
	defer func() { l.repair = before }()
	return repair()
}

func (l *Ledger) ownerStep(step WriteStep) WriteStep {
	rule := l.repair.rule
	if rule == "" {
		return step
	}
	return func(b *store.WriteBatch) (err error) {
		store.QueueAsOwner(b, rule, func(b *store.WriteBatch) { err = step(b) })
		return err
	}
}

func (l *Ledger) ownerDocument(artifactID string) {
	if l.repair.rule == "" {
		return
	}
	if l.ownerDocuments == nil {
		l.ownerDocuments = make(map[string]ownerRepair)
	}
	l.ownerDocuments[artifactID] = l.repair
}

func (l *Ledger) withDocumentOwner(artifactID string, write func() error) error {
	before := l.repair
	l.repair = l.ownerDocuments[artifactID]
	defer func() { l.repair = before }()
	return write()
}

func queueFor(ctx context.Context, tx pgx.Tx) *Ledger {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.writer == nil || ledger.sealed || ledger.writer != tx {
		return nil
	}
	return ledger
}

func batchFor(ctx context.Context, tx pgx.Tx) *store.WriteBatch {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.writer != tx {
		return nil
	}
	return ledger.batch
}

func write(ctx context.Context, tx pgx.Tx, step WriteStep) error {
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.queue = append(ledger.queue, ledger.ownerStep(step))
		return nil
	}
	if batch := batchFor(ctx, tx); batch != nil {
		return ledgerFrom(ctx).ownerStep(step)(batch)
	}
	return store.RunWrite(ctx, tx, step)
}

func execStep(what, sql string, args ...any) WriteStep {
	return func(b *store.WriteBatch) error {
		b.Queue(what, sql, args...)
		return nil
	}
}

func writeExec(ctx context.Context, tx pgx.Tx, what, sql string, args ...any) error {
	return write(ctx, tx, execStep(what, sql, args...))
}

func queueWrites(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger) {
	ledger := &Ledger{writer: tx}
	return withLedger(ctx, ledger), ledger
}

func (l *Ledger) runQueue(ctx context.Context, after func(context.Context) error) error {
	l.sealed = true
	l.lockedRooms = nil
	l.settleReads = nil
	l.partReads = nil
	l.liveAhead = nil
	l.membersAhead = nil
	queue := l.queue
	l.queue = nil
	batch := store.NewWriteBatch(ctx)
	for _, step := range queue {
		if err := step(&batch); err != nil {
			return batch.SendFailed(ctx, l.writer, err)
		}
	}
	if after != nil {
		l.batch = &batch
		err := after(withLedger(ctx, l))
		l.batch = nil
		if err != nil {
			return batch.SendFailed(ctx, l.writer, err)
		}
	}
	return batch.Send(ctx, l.writer)
}

func eventSink(ctx context.Context) func(model.Event) {
	ledger := ledgerFrom(ctx)
	hidden := ledger != nil && ledger.repair.hidden
	return func(event model.Event) {
		if ledger != nil && !hidden {
			ledger.events = append(ledger.events, event)
		}
	}
}

func (l *Ledger) Now(ctx context.Context) (time.Time, error) {
	if l.writer == nil {
		return time.Time{}, errUnjoined
	}
	if l.now == nil {
		now, err := readNow(ctx, l.writer)
		if err != nil {
			return time.Time{}, err
		}
		l.now = &now
	}
	return *l.now, nil
}

func (l *Ledger) SeedNow(now time.Time) {
	if l.now == nil {
		l.now = &now
	}
}

func transactionNow(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.Now(ctx)
	}
	return readNow(ctx, tx)
}

func readNow(ctx context.Context, q store.Queryer) (time.Time, error) {
	var now time.Time
	if err := q.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read the transaction's time: %w", err)
	}
	return now, nil
}

func (l *Ledger) NextVersion(ctx context.Context, artifactID string) (int, time.Time, error) {
	if l.writer == nil {
		return 0, time.Time{}, errUnjoined
	}
	number, numbered := l.numbers[artifactID]
	if !numbered {
		latest, now, err := latestStoredVersion(ctx, l.writer, artifactID)
		if err != nil {
			return 0, time.Time{}, err
		}
		number = latest
		if l.now == nil {
			l.now = &now
		}
	}
	number++
	if l.numbers == nil {
		l.numbers = make(map[string]int)
	}
	l.numbers[artifactID] = number
	return number, *l.now, nil
}

func (l *Ledger) PendingVersionMarkdown(artifactID string, number int) (string, bool) {
	if l.sealed {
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
	if ledger := queueFor(ctx, tx); ledger != nil && !ledger.sealed {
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

func (l *Ledger) QueueVersion(ctx context.Context, artifactID, markdown string, authors []model.Actor, summary *string, schemaVersion int) (model.Version, error) {
	if l.writer == nil {
		return model.Version{}, errUnjoined
	}
	if l.sealed {
		return model.Version{}, ErrQueueSealed
	}
	return queueVersionInsert(withLedger(ctx, l), l.writer, artifactID, markdown, authors, summary != nil, summary, nil, l.RenderStampOf(artifactID, markdown), schemaVersion)
}

type pendingRoom struct {
	head      int64
	deletes   int64
	recovered *int64
	rebuilt   bool
	appended  int64
	changed   bool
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
	Event  func(ctx context.Context, tx pgx.Tx) (func(refreshed model.Anchor) (model.Event, error), error)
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

func pendingAnchorsOf(ctx context.Context, artifactID string) []*PendingAnchor {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.sealed {
		return nil
	}
	return ledger.anchors[artifactID]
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
	if l == nil || l.sealed {
		return "", false
	}
	pending, queued := l.latest[artifactID]
	return pending.markdown, queued
}

func (l *Ledger) PendingBlockAsks(artifactID string) []refs.PendingBlockAsk {
	if l == nil {
		return nil
	}
	asks := l.askBlocks[artifactID]
	if len(asks) == 0 {
		return nil
	}
	pending := make([]refs.PendingBlockAsk, 0, len(asks))
	for blockID, ask := range asks {
		pending = append(pending, pendingBlockAsk(blockID, ask))
	}
	return pending
}

func (l *Ledger) PendingAsk(id string) (refs.PendingBlockAsk, bool) {
	if l == nil {
		return refs.PendingBlockAsk{}, false
	}
	for _, asks := range l.askBlocks {
		for blockID, ask := range asks {
			if ask.ID == id {
				return pendingBlockAsk(blockID, ask), true
			}
		}
	}
	return refs.PendingBlockAsk{}, false
}

func pendingBlockAsk(blockID string, ask model.Ask) refs.PendingBlockAsk {
	return refs.PendingBlockAsk{BlockID: blockID, ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID}
}

func (l *Ledger) QueueAskParts(
	ctx context.Context,
	ask model.Ask,
	indexed refs.AskText,
	origins text.Origins,
	document *refs.PendingDocument,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, error) {
	if l.writer == nil {
		return model.ReferenceChanges{}, errUnjoined
	}
	if l.sealed {
		return model.ReferenceChanges{}, ErrQueueSealed
	}
	ctx = l.ReadContext(ctx)
	reader := refs.NewReaderInScope(ctx, l.writer, ask.Author, "ask", ask.ID, origins, document)
	changes, parts, err := planAskPartsCounted(ctx, l.writer, reader, ask, indexed, at, questionReconciled, beside)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := l.Queue(parts); err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, nil
}

func pendingArtifact(ctx context.Context, artifactID string) (refs.DocumentAddress, bool) {
	ledger := ledgerFrom(ctx)
	if ledger == nil {
		return refs.DocumentAddress{}, false
	}
	address, pending := ledger.artifacts[artifactID]
	return address, pending
}

func recordPendingApproval(ctx context.Context, tx pgx.Tx, artifactID string, ask *model.Ask) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return
	}
	if ledger.approvals == nil {
		ledger.approvals = make(map[string]*model.Ask)
	}
	ledger.approvals[artifactID] = ask
	if ask.Approval != nil {
		for _, document := range ask.Approval.Documents {
			ledger.approvals[document.ArtifactID] = ask
		}
	}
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

func (l *Ledger) PlanSettle(ctx context.Context, askID string, change asks.Change) (asks.Settled, error) {
	if l.writer == nil {
		return asks.Settled{}, errUnjoined
	}
	if l.sealed {
		return asks.Settled{}, ErrQueueSealed
	}
	var settled asks.Settled
	var err error
	if earlier, planned := l.settledAsks[askID]; planned {
		settled, err = asks.PlanSettleAfter(earlier, change)
	} else if read, ahead := l.settleReads[askID]; ahead {
		delete(l.settleReads, askID)
		settled, err = read.PlanSettle(change)
	} else {
		settled, err = asks.PlanSettle(l.ReadContext(ctx), l.writer, askID, change)
	}
	if err != nil {
		return asks.Settled{}, err
	}
	if l.settledAsks == nil {
		l.settledAsks = make(map[string]asks.Settled, 1)
	}
	l.settledAsks[askID] = settled
	return settled, nil
}

func planSettle(ctx context.Context, tx pgx.Tx, askID string, change asks.Change) (asks.Settled, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.PlanSettle(ctx, askID, change)
	}
	return asks.PlanSettle(ctx, tx, askID, change)
}

func (l *Ledger) QueueAskReads(b *pgx.Batch, askID string) error {
	if l.writer == nil {
		return errUnjoined
	}
	if l.sealed {
		return ErrQueueSealed
	}
	held := asks.QueueHeldAnswer(b, askID)
	parts, err := refs.QueueWholeItemIndex(b, refs.ItemAsk, askID)
	if err != nil {
		return err
	}
	if l.settleReads == nil {
		l.settleReads = make(map[string]*asks.HeldAnswerRead, 1)
		l.partReads = make(map[string]*refs.ItemIndexRead, 1)
	}
	l.settleReads[askID], l.partReads[askID] = held, parts
	return nil
}

func (l *Ledger) PendingReview(artifactID string) (model.ArtifactReview, bool) {
	if l == nil || l.sealed {
		return model.ArtifactReview{}, false
	}
	review, queued := l.reviews[artifactID]
	return review, queued
}

func (l *Ledger) PendingApproval(artifactID string) (model.Ask, bool) {
	if l == nil || l.sealed {
		return model.Ask{}, false
	}
	ask, queued := l.approvals[artifactID]
	if !queued || ask == nil {
		return model.Ask{}, false
	}
	return *ask, true
}

type ledgerAnnouncement struct {
	artifactID string
	head       persistence.Version
}

func (l *Ledger) deferAnnouncement(artifactID string, version persistence.Version) {
	l.ownerDocument(artifactID)
	for index := range l.announced {
		if l.announced[index].artifactID == artifactID {
			l.announced[index].head = version
			return
		}
	}
	l.announced = append(l.announced, ledgerAnnouncement{artifactID: artifactID, head: version})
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
	return writeExec(ctx, l.tx, "announce the documents the transaction appended to", `
		select `+announceDocumentHead("announced.room", "announced.head", "$3::text")+`
		from unnest($1::text[], $2::bigint[]) with ordinality as announced(room, head, position)
		order by announced.position
	`, rooms, heads, l.service.processID)
}

type ledgerVersion struct {
	artifactID string
	version    model.Version
	capture    authorCapture
}

type ledgerSeed struct {
	actor       model.Actor
	rendered    renderedTree
	owesNothing bool
}

type ledgerContextKey struct{}

var errUnjoined = errors.New("docs: the operation needs a transaction joined with Service.Join")

func (s *Service) Join(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger) {
	ledger := &Ledger{service: s, tx: tx, writer: tx}
	return withLedger(ctx, ledger), ledger
}

// kept for one release: decisions-step
func (s *Service) joinAtOnce(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger) {
	ledger := &Ledger{service: s, tx: tx}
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

// A step that the transaction takes just before its COMMIT (store.BeforeCommit, the Legion fence's
// among them) can refuse the transaction. Then no COMMIT was sent, so the outcome is known: Commit
// returns the *store.BeforeCommitError that holds the step's error, the live writes are
// dropped, and nothing reaches a room but one whose load had already taken in the transaction's
// versions, which is failed and reloads the durable document. When the commit itself returns any
// other error its outcome is taken as unknown, so the rooms the transaction wrote are failed and
// reload the durable document.
func (l *Ledger) Commit(ctx context.Context) error {
	return l.CommitReading(ctx, nil)
}

func (l *Ledger) CommitReading(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	if err := l.commitReading(ctx, read); err != nil {
		return err
	}
	l.publish()
	l.publishEvents()
	events.ObserveCommitted(ctx, l.events...)
	for _, room := range l.owedSettlements {
		l.service.scheduleSettle(room)
	}
	return nil
}

func (l *Ledger) publishEvents() {
	for _, event := range l.events {
		l.service.events.Publish(event)
	}
}

func (l *Ledger) commit(ctx context.Context) error {
	return l.commitReading(ctx, nil)
}

func (l *Ledger) commitReading(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	err := l.runQueue(ctx, l.commitWrites)
	if err == nil {
		err = l.runAfterWrites(ctx)
	}
	if err == nil && read != nil {
		err = read(ctx, l.tx)
	}
	if err != nil {
		_ = l.tx.Rollback(ctx)
		l.Discard()
		return err
	}
	captures := make([]roomCapture, 0, len(l.versions)+len(l.flushes)+len(l.order))
	for _, written := range l.versions {
		captures = append(captures, roomCapture{room: written.artifactID, capture: written.capture})
	}
	for _, flush := range l.flushes {
		captures = append(captures, flushCapture(flush))
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if l.service.checkRendering != nil && !write.finished {
			l.service.checkRendering("commit", write)
		}
		if shadow := write.newShadow(); shadow != nil {
			captures = append(captures, roomCapture{room: artifactID, capture: authorCapture{state: write.state}, shadow: shadow})
		}
	}
	marks := l.takeRoomCursors()
	err = l.service.commitConsuming(marks.commitContext(ctx), l.tx, captures, func(error) {
		l.endRebuilds()
	})
	if err == nil && l.service.afterLiveCommit != nil {
		for _, artifactID := range l.order {
			l.service.afterLiveCommit(artifactID)
		}
	}
	l.versions = nil
	if err != nil {
		if errors.As(err, new(*store.BeforeCommitError)) {
			if l.service.afterRefusedCommit != nil {
				for _, artifactID := range l.order {
					l.service.afterRefusedCommit(artifactID)
				}
			}
			marks.failStarted(l.service, err)
			l.Discard()
			return err
		}
		l.fail(err)
		l.flushes = nil
		return err
	}
	for _, flush := range l.flushes {
		if flush.storedContentChange() {
			l.service.scheduleSettleAfterAppend(flush.room)
		}
	}
	l.noteAppended()
	l.flushes = nil
	l.creditRooms()
	return nil
}

func (l *Ledger) runAfterWrites(ctx context.Context) error {
	steps := l.afterWrites
	l.afterWrites = nil
	for _, step := range steps {
		if err := store.RunWrite(ctx, l.writer, step); err != nil {
			return err
		}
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

func (l *Ledger) takeRoomCursors() roomCursorMarks {
	var marks roomCursorMarks
	taken := make(map[*RoomFlush]bool, len(l.flushes))
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if flush := l.flushOf(artifactID, write.point.cursor); flush != nil {
			taken[flush] = true
			marks.advance(flush.cursor, flush.appended(write.versions))
		} else {
			marks.advance(write.point.cursor, write.versions)
		}
		l.service.takeResidentVersions(&marks, artifactID, write.versions)
	}
	for _, flush := range l.flushes {
		if !taken[flush] {
			marks.advance(flush.cursor, flush.appended(nil))
		}
	}
	return marks
}

type roomCursorMarks struct {
	cursors []roomCursorMark
	loads   []roomLoadMark
	started []string
}

type roomCursorMark struct {
	cursor  *roomCursor
	through int64
	above   []int64
}

type roomLoadMark struct {
	room     string
	load     *roomLoad
	appended int
}

func (marks *roomCursorMarks) advance(cursor *roomCursor, versions []persistence.Version) {
	if len(versions) > 0 {
		marks.mark(cursor)
	}
	advanceRoomCursorThrough(cursor, versions)
}

func (marks *roomCursorMarks) mark(cursor *roomCursor) {
	if cursor == nil || slices.ContainsFunc(marks.cursors, func(marked roomCursorMark) bool { return marked.cursor == cursor }) {
		return
	}
	through, above := cursor.held()
	marks.cursors = append(marks.cursors, roomCursorMark{cursor: cursor, through: through, above: above})
}

func (marks *roomCursorMarks) moved() bool {
	return len(marks.cursors) > 0 || len(marks.loads) > 0
}

func (marks *roomCursorMarks) commitContext(ctx context.Context) context.Context {
	if !marks.moved() {
		return ctx
	}
	return store.WithStepRefused(ctx, func(error) { marks.setBack() })
}

func (marks *roomCursorMarks) setBack() {
	for _, marked := range marks.cursors {
		marked.cursor.mu.Lock()
		marked.cursor.through, marked.cursor.above = marked.through, marked.above
		marked.cursor.mu.Unlock()
	}
	for _, marked := range marks.loads {
		marked.load.mu.Lock()
		started := marked.load.instance != nil
		if !started {
			marked.load.appended = marked.load.appended[:marked.appended]
		}
		marked.load.mu.Unlock()
		if started {
			marks.started = append(marks.started, marked.room)
		}
	}
}

func (marks *roomCursorMarks) failStarted(s *Service, cause error) {
	for _, room := range marks.started {
		s.failRoom(room, fmt.Errorf("a room started holding versions of a commit that rolled back: %w", cause))
	}
}

type roomCapture struct {
	room    string
	capture authorCapture
	flush   *RoomFlush
	shadow  *roomShadow
}

func flushCapture(flush *RoomFlush) roomCapture {
	return roomCapture{room: flush.room, capture: authorCapture{state: flush.state}, flush: flush}
}

func (s *Service) commitConsuming(ctx context.Context, tx pgx.Tx, captures []roomCapture, ended func(error)) error {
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
	err := tx.Commit(ctx)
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
		}
	}
	if ended != nil {
		ended(err)
	}
	for _, held := range locked {
		s.unlockState(held.room, held.capture.state)
	}
	for _, shadow := range dropped {
		shadow.release()
	}
	for _, credit := range unlanded {
		credit.landed()
	}
	return err
}

func (l *Ledger) Discard() {
	l.sealed = true
	l.queue = nil
	l.afterWrites = nil
	for _, artifactID := range l.order {
		l.service.finishLiveWrite(l.live[artifactID])
	}
	l.versions = nil
	l.flushes = nil
	l.readBacks = nil
	l.wholeTexts = nil
	l.latest = nil
	l.blockIndexes = nil
	l.referenced = nil
	l.askParts = nil
	l.askBlocks = nil
	l.owedAuthors = nil
	l.owedRows = nil
	l.askAuthors = nil
	l.anchors = nil
	l.approvals = nil
	l.reviews = nil
	l.settledAsks = nil
	l.seeds = nil
	l.rooms = nil
	l.lockedRooms = nil
	l.settleReads = nil
	l.partReads = nil
	l.owners = nil
	l.lockedOwners = nil
	l.liveAhead = nil
	l.membersAhead = nil
	l.events = nil
	l.restored = nil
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

func (l *Ledger) recordVersion(artifactID string, version model.Version, capture authorCapture) {
	l.ownerDocument(artifactID)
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
	l.ownerDocument(artifactID)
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
	l.ownerDocument(write.artifactID)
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
		if err := l.withDocumentOwner(written.artifactID, func() error {
			return deleteCapturedPendingAuthors(ctx, l.tx, written.artifactID, written.capture)
		}); err != nil {
			return err
		}
	}
	released := l.releasedAuthors()
	for artifactID, seed := range l.seeds {
		if err := l.withDocumentOwner(artifactID, func() error {
			if err := recordAskAuthors(ctx, l.tx, artifactID, seededAskAuthors(seed)); err != nil {
				return err
			}
			if seed.owesNothing {
				return nil
			}
			if _, listed := released[artifactID][actorKey(seed.actor)]; listed {
				return nil
			}
			return recordLatestEditSource(ctx, l.tx, artifactID, &seed.actor)
		}); err != nil {
			return err
		}
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.actor == nil {
			continue
		}
		if err := l.withDocumentOwner(artifactID, func() error {
			pending := pendingAuthorsOf(write.credits, func(key string) persistence.Version { return write.creditedBy[key] })
			if err := upsertPendingAuthors(ctx, l.tx, artifactID, pending); err != nil {
				return err
			}
			if err := recordLatestEditSource(ctx, l.tx, artifactID, write.actor); err != nil {
				return err
			}
			return recordAskAuthors(ctx, l.tx, artifactID, writtenAskAuthors(write))
		}); err != nil {
			return err
		}
	}
	return nil
}

func seededAskAuthors(seed ledgerSeed) map[string]model.Actor {
	ids := askBlockIDs(seed.rendered.tree)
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
		if seed.owesNothing {
			continue
		}
		state := l.service.lockState(artifactID)
		state.creditSeq.Add(1)
		state.lastActor = new(seed.actor)
		state.unsettled = true
		state.registerAskAuthors(askBlockIDs(seed.rendered.tree), seed.actor)
		l.service.unlockState(artifactID, state)
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.actor == nil {
			continue
		}
		state := l.service.lockState(artifactID)
		state.creditSeq.Add(1)
		state.lastActor = write.actor
		state.unsettled = true
		if write.actor != nil {
			state.registerCarriedAskAuthors(write.carriedAskAuthors)
			state.registerAskAuthors(write.addedAskBlockIDs, *write.actor)
		}
		l.service.unlockState(artifactID, state)
	}
}

func (l *Ledger) seeded(artifactID string, rendered renderedTree, actor model.Actor, owes bool) {
	l.ownerDocument(artifactID)
	if l.seeds == nil {
		l.seeds = make(map[string]ledgerSeed)
	}
	l.seeds[artifactID] = ledgerSeed{actor: actor, rendered: rendered, owesNothing: !owes}
}

func (l *Ledger) seedOwes(artifactID string) bool {
	return !l.seeds[artifactID].owesNothing
}

func (l *Ledger) writtenRendering(artifactID string) renderedTree {
	if l == nil {
		return renderedTree{}
	}
	if write := l.liveWriteFor(artifactID); write != nil && write.tree != nil {
		return renderedTree{tree: write.tree, markdown: write.markdown, offsets: write.offsets}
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

type wholeText struct {
	markdown      string
	schemaVersion int
	repaired      bool
}

func (l *Ledger) wroteWholeText(artifactID, markdown string, tree *pmdoc.Node, repaired bool) {
	if l == nil {
		return
	}
	if l.wholeTexts == nil {
		l.wholeTexts = make(map[string]wholeText, 1)
	}
	l.wholeTexts[artifactID] = wholeText{markdown: markdown, schemaVersion: pmdoc.DocumentSince(tree), repaired: repaired}
}

func (l *Ledger) SchemaVersionOf(artifactID, markdown string) int {
	if l == nil {
		return 0
	}
	written, held := l.wholeTexts[artifactID]
	if !held || written.markdown != markdown {
		return 0
	}
	return written.schemaVersion
}

func (l *Ledger) repairedOf(artifactID, markdown string) bool {
	if l == nil {
		return false
	}
	written, held := l.wholeTexts[artifactID]
	return held && written.markdown == markdown && written.repaired
}

func (l *Ledger) publish() {
	for _, artifactID := range l.order {
		if write := l.live[artifactID]; !write.finished {
			l.service.publishLiveWrite(write)
		}
	}
}

func (l *Ledger) fail(cause error) {
	for _, flush := range l.flushes {
		if write := l.live[flush.room]; len(flush.versions) > 0 && (write == nil || len(write.updates) == 0) {
			l.service.failRoom(flush.room, fmt.Errorf("commit flushed document updates: %w", cause))
		}
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.finished {
			continue
		}
		if len(write.updates) > 0 {
			l.service.failRoom(artifactID, fmt.Errorf("commit live document write: %w", cause))
		}
		l.service.finishLiveWrite(write)
	}
}
