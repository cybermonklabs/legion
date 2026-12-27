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
	stepRebuilt  []RebuiltDocument
	queue        []WriteStep
	sealed       bool
	batch        *store.WriteBatch
	afterWrites  []WriteStep
	artifacts    map[string]refs.DocumentAddress
	issues       map[string]struct{}
	rooms        map[string]*pendingRoom
	lockedRooms  map[string]*appendGateRead
	numbers      map[string]int
	latest       map[string]latestVersionRow
	now          *time.Time
	rereads      []ledgerReread
	anchors      map[string][]*PendingAnchor
	approvals    map[string]*model.Ask
	reviews      map[string]model.ArtifactReview
	referenced   map[refs.Target][]refs.Target
	blockIndexes map[string]refs.BlockIndex
	askParts     map[string]refs.ItemIndex
	askBlocks    map[string]map[string]model.Ask
	owedAuthors  map[string]map[string]model.Actor
	owedRows     map[string]queuedOwedRow
	askAuthors   map[string]map[string]model.Actor
	restored     []string
	settledAsks  map[string]asks.Settled
	settleReads  map[string]*asks.HeldAnswerRead
	partReads    map[string]*refs.ItemIndexRead
	owners       map[string]artifactOwner
	lockedOwners map[string]lockedOwner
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
	l.queue = append(l.queue, step)
	return nil
}

func (l *Ledger) AfterWrites(step WriteStep) error {
	if l.tx == nil {
		return errUnjoined
	}
	if l.sealed {
		return ErrQueueSealed
	}
	l.afterWrites = append(l.afterWrites, step)
	return nil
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
		ledger.queue = append(ledger.queue, step)
		return nil
	}
	if batch := batchFor(ctx, tx); batch != nil {
		return step(batch)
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
	return func(event model.Event) {
		if ledger != nil {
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

// ledgerReread is one re-read cache entry this transaction made for a version it queued and has
// not written: the document it is a version of, the entry, and the slot of that document's room
// it joins (rereadCache.keep).
type ledgerReread struct {
	artifactID string
	entry      *rereadEntry
	approved   bool
}

// keepReread records entry, which a compare of a version this transaction queued and has not
// written made (rereadKeep). It is answered to the compares of this transaction alone (reread)
// until the commit joins it to the document's room (joinRereads). A ledger that queues nothing
// keeps nothing: its writes run at once, so no version of it is queued and unwritten.
func (l *Ledger) keepReread(artifactID string, entry *rereadEntry, approved bool) {
	if l == nil {
		return
	}
	for _, kept := range l.rereads {
		if kept.artifactID == artifactID && kept.entry == entry && kept.approved == approved {
			return
		}
	}
	l.rereads = append(l.rereads, ledgerReread{artifactID: artifactID, entry: entry, approved: approved})
}

// reread is the entry this transaction made for version number of artifactID (keepReread), and
// nil where it made none. The last entry kept for a number is the one answered: a transaction
// that queued several versions of one document holds the newest.
func (l *Ledger) reread(artifactID string, number int) *rereadEntry {
	if l == nil {
		return nil
	}
	for index := len(l.rereads) - 1; index >= 0; index-- {
		kept := l.rereads[index]
		if kept.artifactID == artifactID && kept.entry.version == number {
			return kept.entry
		}
	}
	return nil
}

// rereadService is the service whose rooms this ledger's re-read compares reach, nil for a
// ledger of no service (queueWrites) and for no ledger: such a compare renders as a cold edit
// does and keeps nothing.
func (l *Ledger) rereadService() *Service {
	if l == nil {
		return nil
	}
	return l.service
}

// joinRereads advances the room's latest-version cache past every version this transaction made
// durable, then gives it each re-read entry made for a queued version (rereadCache.keep). It runs
// in the commit's after-commit step, beside the publish, and after a settlement's own commit
// (commitSettlement): a rollback neither invalidates the old latest version nor adds an entry for
// a version whose number another write may reuse.
func (l *Ledger) joinRereads() {
	for artifactID, version := range l.latest {
		if cache := l.rereadService().rereadRoom(artifactID); cache != nil {
			cache.advanceLatest(version.Number)
		}
	}
	kept := l.rereads
	l.rereads = nil
	for _, one := range kept {
		if cache := l.rereadService().rereadRoom(one.artifactID); cache != nil {
			cache.keep(one.entry, one.approved)
		}
	}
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
	schema := pmdoc.CurrentSchemaContext()
	ctx = withStoredTaskSchema(withLedger(ctx, l), schema)
	version, err := queueVersionInsert(ctx, l.writer, artifactID, markdown, schema.StoredTaskIDsFromText(markdown), authors, summary != nil, summary, nil, l.RenderStampOf(artifactID, markdown), schemaVersion)
	if err != nil {
		return model.Version{}, err
	}
	return version, l.queueVersionState(ctx, artifactID, version.Number, markdown)
}

func (l *Ledger) queueWrittenVersion(ctx context.Context, artifactID, markdown string, authors []model.Actor, summary *string, schemaVersion int) (model.Version, error) {
	if l.writer == nil {
		return model.Version{}, errUnjoined
	}
	if l.sealed {
		return model.Version{}, ErrQueueSealed
	}
	written, held := l.wholeTexts[artifactID]
	if !held || written.markdown != markdown {
		return model.Version{}, fmt.Errorf("%w: the queued text is not the transaction's final whole-text rendering", ErrDocSchema)
	}
	ctx = withStoredTaskSchema(withLedger(ctx, l), written.schema)
	version, err := queueVersionInsert(ctx, l.writer, artifactID, markdown, written.tasks, authors, summary != nil, summary, nil, l.RenderStampOf(artifactID, markdown), schemaVersion)
	if err != nil {
		return model.Version{}, err
	}
	return version, l.queueVersionState(ctx, artifactID, version.Number, markdown)
}

// queueVersionState records the state of version number of artifactID, whose text is markdown,
// that QueueVersion queued (storeVersionState): the state this transaction's whole-text write left
// and its rendering's layout, where markdown is that rendering - its live write's (ReplaceText),
// whose last operation read it in its speculation (liveWrite.versionState), or its seed's
// (SeedText). A layout the write's last operation recorded none of (a cold write's) is the render
// of its tree, a whole render counted on the write with the cause that its rendering holds no
// layout (wholeCauseNoRendering, as the write's next operation would count its own), and made only
// where the write took a state to record with it. A tree holding blocks the edit never read and no
// layout is not rendered: no state is recorded, and a load ahead of the version finds none, as
// where markdown is neither rendering.
func (l *Ledger) queueVersionState(ctx context.Context, artifactID string, number int, markdown string) error {
	if write := l.liveWriteFor(artifactID); write != nil && write.tree != nil {
		if write.markdown != markdown {
			return nil
		}
		layout := write.layout
		if layout == nil {
			if write.versionState == nil {
				return nil
			}
			tree, err := write.tree.Whole()
			if err != nil {
				return nil
			}
			done := write.wholeRenderAt("queueVersionState", wholeCauseNoRendering)
			write.countWholeRender()
			rendered, _, own, err := write.renderedSchema.RenderWithLayout(tree)
			done()
			if err != nil || rendered != markdown {
				return nil
			}
			layout = own
		}
		return storeVersionState(ctx, l.writer, artifactID, number, markdown, layout, write.versionState)
	}
	seed, held := l.seeds[artifactID]
	if !held || seed.rendered.markdown != markdown {
		return nil
	}
	return storeVersionState(ctx, l.writer, artifactID, number, markdown, seed.rendered.layout, seed.rendered.state)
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

// PendingQuestionBlocks is what the version of artifactID this transaction has queued declares,
// as the measure of the layout of the render that wrote it recorded block by block
// (pmdoc.Layout.QuestionBlocks), so the reader of the queued text reads no block of it again
// (refs.Pending). It answers false where the transaction queued no version of the document,
// where the live write's latest operation left no layout, where that layout's rendering is not
// the queued version's markdown, and where its blocks are not measured (pmdoc.Layout.MeasureBlocks):
// measuring them costs a render of each block, far more than the caller's own read of the
// markdown, so this reads a measure some other reader of the layout made and never makes one.
func (l *Ledger) PendingQuestionBlocks(artifactID string) ([]pmdoc.QuestionBlock, bool) {
	if l == nil || l.sealed {
		return nil, false
	}
	pending, queued := l.latest[artifactID]
	if !queued {
		return nil, false
	}
	write := l.liveWriteFor(artifactID)
	if write == nil || write.layout == nil || write.markdown != pending.markdown {
		return nil, false
	}
	return write.layout.QuestionBlocks()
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

func (l *Ledger) Commit(ctx context.Context) error {
	return l.CommitReading(ctx, nil)
}

func (l *Ledger) CommitReading(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	if err := l.commitReading(ctx, read); err != nil {
		return err
	}
	l.publish()
	l.joinRereads()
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
	err := l.releasedWrite()
	if err == nil {
		err = l.runQueue(ctx, l.commitWrites)
	}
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
		if shadow := write.newShadow(l.service); shadow != nil {
			captures = append(captures, roomCapture{room: artifactID, capture: authorCapture{state: write.state}, shadow: shadow})
		}
	}
	l.takeRoomCursors()
	err = l.service.commitConsuming(ctx, l.tx, captures, func(error) {
		l.endRebuilds()
	})
	if err == nil && l.service.afterLiveCommit != nil {
		for _, artifactID := range l.order {
			l.service.afterLiveCommit(artifactID)
		}
	}
	l.versions = nil
	if err != nil {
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

func (l *Ledger) releasedWrite() error {
	for _, artifactID := range l.order {
		if l.live[artifactID].released {
			return errForkReleased
		}
	}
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

func (l *Ledger) takeRoomCursors() {
	taken := make(map[*RoomFlush]bool, len(l.flushes))
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if flush := l.flushOf(artifactID, write.point.cursor); flush != nil {
			taken[flush] = true
			advanceRoomCursorThrough(flush.cursor, flush.appended(write.versions))
		} else {
			advanceRoomCursorThrough(write.point.cursor, write.versions)
		}
		for _, version := range write.versions {
			l.service.tookResidentVersion(artifactID, version)
		}
	}
	for _, flush := range l.flushes {
		if !taken[flush] {
			advanceRoomCursorThrough(flush.cursor, flush.appended(nil))
		}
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
	// A re-read entry still here is one of a version that never became durable, whose number
	// the next transaction takes: it reaches no room (joinRereads took the committed ones).
	l.rereads = nil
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
	if err := l.announceAppends(ctx); err != nil {
		return err
	}
	return l.stampAppendedRows(ctx)
}

// stampAppendedRows dates the rows this transaction's live writes appended at the moment its
// statement runs rather than at the transaction's start, which doc_updates.created_at defaults to
// (stampAppendedUpdatesStatement). It is the last statement of the write phase's one batch, after
// the settlement credit's and the announcement (commitWrites), so the rows carry the latest time
// a statement of this transaction can read, and the route's xid window stays that batch and the
// COMMIT: nothing of this is a step of its own (AfterWrites) and nothing waits for a result.
//
// A live write's rows are read as young for compactTail from that time: compaction's tail rule
// folds only rows older than it (compactRule, foldPointSQL), its queue schedules a room by the
// same column (checkCompaction), and a write whose transaction stood open longer than the tail
// would otherwise have the rows it just appended folded away before its publish had measured the
// prefix they belong to. The versions stamped are the ones each write appended for its room: its
// own updates and the room updates it stored ahead of them (RoomFlush.appended), which this
// transaction wrote too.
func (l *Ledger) stampAppendedRows(ctx context.Context) error {
	if len(l.order) == 0 {
		return nil
	}
	rooms := make([]string, 0, len(l.order))
	versions := make([]int64, 0, len(l.order))
	for _, artifactID := range l.order {
		live := l.live[artifactID]
		for _, version := range live.flushed.appended(live.versions) {
			rooms = append(rooms, artifactID)
			versions = append(versions, int64(version))
		}
	}
	if len(versions) == 0 {
		return nil
	}
	// l.tx, as announceAppends writes: a Join ledger's writer is l.tx, so the stamp joins the write
	// phase's batch (batchFor); a joinAtOnce ledger sets no writer, so it runs at once in l.tx.
	return write(ctx, l.tx, func(b *store.WriteBatch) error {
		// The clock sample the stamp test reads goes immediately before the stamp, on this batch
		// (queueCommitClockSample): a server sets none and queues nothing here.
		l.queueCommitClockSample(b)
		b.Queue("stamp the appended document updates", stampAppendedUpdatesStatement, rooms, versions)
		return nil
	})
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
		if seed.owesNothing {
			continue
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
		if err := recordAskAuthors(ctx, l.tx, artifactID, writtenAskAuthors(write)); err != nil {
			return err
		}
	}
	return nil
}

func seededAskAuthors(seed ledgerSeed) map[string]model.Actor {
	tree, _ := seed.rendered.tree.Whole()
	ids := askBlockIDs(tree)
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
		tree, _ := seed.rendered.tree.Whole()
		state.registerAskAuthors(askBlockIDs(tree), seed.actor)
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
		rendered, _ := write.rendering()
		return rendered
	}
	return l.seeds[artifactID].rendered
}

func (l *Ledger) writtenLayout(artifactID string) *pmdoc.Layout {
	if l == nil {
		return nil
	}
	if write := l.liveWriteFor(artifactID); write != nil && write.tree != nil {
		return write.layout
	}
	return l.seeds[artifactID].rendered.layout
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
	schema        pmdoc.SchemaContext
	tasks         pmdoc.StoredTaskIDs
	repaired      bool
}

func (l *Ledger) wroteWholeText(artifactID string, written renderedTree, repaired bool) {
	if l == nil {
		return
	}
	if l.wholeTexts == nil {
		l.wholeTexts = make(map[string]wholeText, 1)
	}
	tree, _ := written.tree.Whole()
	l.wholeTexts[artifactID] = wholeText{markdown: written.markdown, schemaVersion: written.schema.DocumentSince(tree), schema: written.schema, tasks: written.storedTasks(), repaired: repaired}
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
