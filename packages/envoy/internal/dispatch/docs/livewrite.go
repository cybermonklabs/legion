package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type liveWrite struct {
	artifactID         string
	state              *roomState
	ownerClosed        bool
	deletes            int64
	clientID           crdt.ClientID
	fork               *crdt.Doc
	point              roomPoint
	forkSeq            uint64
	forkHold           *roomHold
	cold               bool
	prepared           *preparedDocument
	rebuilt            bool
	rebuiltAt          int
	updates            [][]byte
	renderings         []publishedRendering
	versions           []persistence.Version
	flushed            *RoomFlush
	shadow             *roomShadow
	tree               *pmdoc.Node
	markdown           string
	offsets            []pmdoc.BlockOffset
	forkMarkdown       *string
	forkRead           forkReadMark
	anchorsTree        *pmdoc.Node
	readTree           *pmdoc.Node
	credits            map[string]model.Actor
	creditedBy         map[string]persistence.Version
	actor              *model.Actor
	creditSeq          uint64
	addedAskBlockIDs   map[string]struct{}
	renamedAskBlockIDs map[string]struct{}
	carriedAskAuthors  map[string]model.Actor
	loss               *lossCheck
	lost               []int
	lostVerdict        bool
	done               chan struct{}
	finished           bool
}

type forkReadMark struct {
	roomPoint
	noPendingDeletes bool
}

func (m forkReadMark) warm() bool {
	return m.cursor != nil
}

type liveWriteOrigin struct {
	slot      *suppressSlot
	rendering publishedRendering
	shadow    *roomShadow
}

type publishedRendering struct {
	forkReadMark
	rendered   *layoutRendering
	forkVector crdt.StateVector
}

func joinedLiveWrite(ctx context.Context, artifactID string) *liveWrite {
	return ledgerFrom(ctx).liveWriteFor(artifactID)
}

func (s *Service) joinLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	if write := ledger.liveWriteFor(artifactID); write != nil {
		return write, nil
	}
	// A reservation flushed and took the slot before BEGIN, holding the owner, so this write waits inside for no other writer.
	reserved := reservationFor(ctx, artifactID).take(ledger)
	if reserved == nil {
		if err := s.flushOtherRooms(ctx, ledger.tx, artifactID); err != nil {
			return nil, err
		}
	}
	owner, open, err := lockArtifactOwner(ctx, ledger.tx, artifactID)
	if err != nil {
		return nil, err
	}
	if err := s.retiredWriteRefusal(ctx, ledger.tx, artifactID, owner); err != nil {
		return nil, err
	}
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, err
	}
	write := reserved
	if write == nil {
		if write, err = s.openLiveWrite(ctx, ledger, artifactID); err != nil {
			return nil, err
		}
	}
	write.ownerClosed = !open
	return write, nil
}

func (s *Service) openLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	write, err := s.reserveLiveWrite(ctx, artifactID, true)
	if err != nil {
		return nil, err
	}
	ledger.addLiveWrite(write)
	return write, nil
}

// reserveLiveWrite takes artifactID's writer slot as openLiveWrite does, for no ledger yet: a
// reservation (LiveWriteReservation) takes it before its transaction begins, with opened false,
// and hands it to the transaction's ledger at its first write, which opens it then (openWriter).
// A slot taken unopened moves nothing of the room's but the slot: a request the reservation
// precedes that is refused before its first document write leaves the room's generation, its
// armed settlement and its warmed mark as they were.
func (s *Service) reserveLiveWrite(ctx context.Context, artifactID string, opened bool) (*liveWrite, error) {
	write := &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID(), done: make(chan struct{})}
	for {
		state := s.lockState(artifactID)
		if state.reloading {
			s.unlockState(artifactID, state)
			s.log().Warn("dispatch: refuse a write on a document room closing on a replaced stored history", "room", artifactID)
			return nil, fmt.Errorf("%w: room %s", errRoomReloading, artifactID)
		}
		if retiring := state.retiring; retiring != nil {
			s.unlockState(artifactID, state)
			if err := s.awaitRetirement(ctx, artifactID, retiring); err != nil {
				return nil, err
			}
			continue
		}
		if state.liveWriter == nil {
			state.liveWriter = write
			if opened {
				s.openWriterLocked(state)
			}
			s.unlockState(artifactID, state)
			write.state = state
			break
		}
		done := state.liveWriter.done
		s.unlockState(artifactID, state)
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return write, nil
}

func (s *Service) openWriterLocked(state *roomState) {
	state.roomGeneration = s.nextRoomGeneration()
	state.warmed = nil
	took := s.takeOverSettlementLocked(state)
	state.settleDeferred = state.settleDeferred || took
}

func (s *Service) openWriter(write *liveWrite) {
	state := write.state
	state.mu.Lock()
	s.openWriterLocked(state)
	s.unlockState(write.artifactID, state)
}

func (s *Service) awaitLiveWriter(ctx context.Context, artifactID string) error {
	own := reservationFor(ctx, artifactID).held()
	for {
		state := s.lockExistingState(artifactID)
		if state == nil {
			return nil
		}
		writer := state.liveWriter
		s.unlockState(artifactID, state)
		if writer == nil || writer == own {
			return nil
		}
		select {
		case <-writer.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) forkLive(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	var fork *crdt.Doc
	var err error
	switch {
	case write.fork != nil:
		fork = write.fork
	case write.finished:
		return nil, errForkReleased
	case len(write.updates) == 0:
		fork, err = s.readFork(ctx, write)
	default:
		fork, err = s.rebuildFork(ctx, write)
	}
	if err != nil {
		return nil, err
	}
	if s.afterForkRead != nil {
		s.afterForkRead(write.artifactID)
	}
	if s.checkRendering != nil {
		s.checkRendering("fork", write)
	}
	return fork, nil
}

var errForkReleased = fmt.Errorf("%w: the transaction can no longer write this document: the write has ended, or an operation failed after it changed the document and the document has changed since", ErrServiceUnavailable)

func (s *Service) rebuildFork(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	var fork *crdt.Doc
	updates := write.updates
	switch {
	case write.rebuilt:
		fork, updates = crdt.New(forkOptions(write.clientID)...), write.updates[write.rebuiltAt:]
	case write.prepared != nil:
		base := write.prepared
		if !base.stored || base.doc == nil {
			base.keepBase = true
			return nil, base.stale("an operation abandoned the fork the transaction took up from it")
		}
		fork = base.doc.Clone(forkOptions(write.clientID)...)
	case write.cold:
		loaded, err := s.persistence.Load(ctx, write.artifactID)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
		}
		if fork, err = buildFork(write.clientID, loaded.Update); err != nil {
			return nil, fmt.Errorf("fork live document: %w", err)
		}
	default:
		live := s.srv.GetDoc(write.artifactID)
		if live == nil {
			return nil, errForkReleased
		}
		var err error
		if fork, _, _, err = s.forkPoint(write.artifactID, live, write.clientID, &write.point); err != nil {
			return nil, err
		}
	}
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(fork, update, nil); err != nil {
			return nil, fmt.Errorf("fork live document with transaction writes: %w", err)
		}
	}
	write.clientID = fork.ClientID()
	write.fork, write.forkMarkdown = fork, nil
	return fork, nil
}

func (s *Service) readFork(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	tx, _ := txFromContext(ctx)
	if err := s.allowWriteInject(ctx, websocket.InjectInfo{Room: write.artifactID, Op: websocket.OpApply}, !write.ownerClosed); err != nil {
		return nil, fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
	}
	head, deletes, err := headUnderDocumentLock(ctx, tx, write.artifactID)
	if err != nil {
		return nil, err
	}
	write.deletes = deletes
	var prepared *preparedDocument
	if pendingRoomOf(ctx, tx, write.artifactID) == nil {
		prepared = preparedDocumentFor(ctx, write.artifactID)
	}
	if live := s.residentRoomAt(write.artifactID, deletes); live != nil && !closedIssueCommentMark(ctx, write) {
		if !s.roomBehindHead(ctx, write.artifactID, live, head) {
			// The room serves the fork; a stored document the preparation read goes now, not
			// beside the fork for the rest of the transaction.
			if prepared != nil {
				prepared.dropStored()
			}
			return s.warmFork(write, live)
		}
		if prepared != nil && !prepared.stored {
			return nil, prepared.staleUnread("its room stands behind the stored head")
		}
	}
	if prepared != nil {
		return s.adoptPrepared(ctx, tx, write, prepared)
	}
	return s.coldFork(ctx, write, head, deletes)
}

func (s *Service) roomToForkFrom(ctx context.Context, write *liveWrite, head, deletes int64) *crdt.Doc {
	live := s.residentRoomAt(write.artifactID, deletes)
	if live == nil {
		return nil
	}
	if closedIssueCommentMark(ctx, write) || s.roomBehindHead(ctx, write.artifactID, live, head) {
		return nil
	}
	return live
}

func closedIssueCommentMark(ctx context.Context, write *liveWrite) bool {
	return write.ownerClosed && commentMarkAnchor(ctx)
}

func (s *Service) roomBehindHead(ctx context.Context, room string, live *crdt.Doc, head int64) bool {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false
	}
	return transactionCursor(ctx, room, cursor).heldThrough() != head
}

func (s *Service) warmFork(write *liveWrite, live *crdt.Doc) (*crdt.Doc, error) {
	seq := write.state.creditSeq.Load()
	fork, point, read, err := s.forkPoint(write.artifactID, live, write.clientID, nil)
	if err != nil {
		return nil, err
	}
	write.clientID = fork.ClientID()
	var hold *roomHold
	point.cursor = nil
	if instance := s.instanceOf(live); instance != nil {
		hold, point.cursor = &instance.hold, &instance.cursor
	}
	write.fork, write.point, write.forkSeq, write.forkHold, write.cold = fork, point, seq, hold, false
	write.prepared = nil
	write.forkRead, write.forkMarkdown = read.mark, read.markdown
	return fork, nil
}

func (s *Service) coldFork(ctx context.Context, write *liveWrite, head, deletes int64) (*crdt.Doc, error) {
	loaded, err := s.persistence.Load(ctx, write.artifactID)
	if err != nil {
		return nil, s.storedReadFailure(write.artifactID, err, true)
	}
	if live := s.roomToForkFrom(ctx, write, head, deletes); live != nil {
		loaded.Update = nil
		return s.warmFork(write, live)
	}
	fork, err := buildFork(write.clientID, loaded.Update)
	loaded.Update = nil
	if err != nil {
		s.failRoom(write.artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	write.clientID = fork.ClientID()
	write.fork, write.point, write.forkSeq, write.cold = fork, roomPoint{}, 0, true
	write.prepared = nil
	write.forkRead, write.forkMarkdown = forkReadMark{}, nil
	write.forkHold = &roomHold{loaded: int64(loaded.Version)}
	return fork, nil
}

var ErrPreparationStale = errors.New("docs: the document state prepared before the transaction no longer stands")

type Preparation struct {
	service   *Service
	documents map[string]*preparedDocument
	order     []string
	ledger    *Ledger
	admitted  int64
	dry       bool
}

type preparedDocument struct {
	artifactID        string
	needsStored       bool
	stored            bool
	doc               *crdt.Doc
	stamp             DocumentStamp
	err               error
	verify            *preparedMark
	rebuild           *preparedRebuild
	delta             *preparedDelta
	adopted, keepBase bool
}

type preparedMark struct {
	kind         MarkKind
	id           string
	commentMarks bool
	done         bool
}

type preparedRebuild struct {
	ready   bool
	cause   string
	err     error
	rebuilt *RebuiltDocument
	dry     *dryRebuild
}

type preparationContextKey struct{}

func preparedDocumentFor(ctx context.Context, artifactID string) *preparedDocument {
	prepared, _ := ctx.Value(preparationContextKey{}).(*Preparation)
	if prepared == nil || !prepared.active() {
		return nil
	}
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.tx == nil || ledger.sealed {
		return nil
	}
	if prepared.ledger == nil {
		prepared.ledger, ledger.preparation = ledger, prepared
	} else if prepared.ledger != ledger {
		return nil
	}
	d := prepared.documents[artifactID]
	if d == nil {
		d = &preparedDocument{artifactID: artifactID}
		prepared.documents[artifactID] = d
		prepared.order = append(prepared.order, artifactID)
	}
	return d
}

func (d *preparedDocument) stale(why string) error {
	d.needsStored = true
	return fmt.Errorf("%w: document %s: %s", ErrPreparationStale, d.artifactID, why)
}

func (d *preparedDocument) staleUnread(why string) error {
	if d.adopted {
		d.keepBase = true
	}
	return d.stale(why)
}

func (d *preparedDocument) dropStored() {
	d.stored, d.doc, d.stamp, d.err, d.delta = false, nil, DocumentStamp{}, nil, nil
}

func (s *Service) WithPrepared(ctx context.Context, artifactIDs []string, attempt func(context.Context) error) error {
	prepared, err := s.prepare(ctx, artifactIDs)
	if err != nil {
		return err
	}
	defer prepared.Release()
	for {
		err := attempt(prepared.Context(ctx))
		if errors.Is(err, store.ErrRowsBusy) && prepared.active() {
			refused, waitErr := s.store.Pool.WaitForRefusedTry(ctx, err)
			if waitErr != nil {
				return waitErr
			}
			if refused {
				s.log().Debug("dispatch: a try of a transaction's writes was refused; it writes again once the lock is free", "error", err)
				continue
			}
		}
		if !errors.Is(err, ErrPreparationStale) || !prepared.active() {
			return err
		}
		s.log().Debug("dispatch: prepare a transaction's documents again outside it", "error", err)
		if err := prepared.Again(ctx); err != nil {
			return err
		}
	}
}

func (s *Service) prepare(ctx context.Context, artifactIDs []string) (*Preparation, error) {
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
		return &Preparation{service: s}, nil
	}
	prepared := s.newPreparation(artifactIDs)
	if err := prepared.Again(ctx); err != nil {
		prepared.Release()
		return nil, err
	}
	return prepared, nil
}

func (s *Service) newPreparation(artifactIDs []string) *Preparation {
	order := slices.Compact(slices.Sorted(slices.Values(artifactIDs)))
	documents := make(map[string]*preparedDocument, len(order))
	for _, artifactID := range order {
		documents[artifactID] = &preparedDocument{artifactID: artifactID}
	}
	return &Preparation{service: s, documents: documents, order: order}
}

func (p *Preparation) active() bool {
	return p.documents != nil
}

func (p *Preparation) Context(ctx context.Context) context.Context {
	if !p.active() {
		return ctx
	}
	return context.WithValue(ctx, preparationContextKey{}, p)
}

func (p *Preparation) Again(ctx context.Context) error {
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
		return poolguard.ErrNestedAcquire
	}
	if !p.active() {
		return nil
	}
	p.ledger = nil
	p.drop()
	s := p.service
	var stored []*preparedDocument
	for _, artifactID := range p.order {
		if err := ctx.Err(); err != nil {
			return err
		}
		d := p.documents[artifactID]
		d.adopted = false
		if mark := d.verify; mark != nil && !mark.done {
			s.awaitMark(ctx, artifactID, mark)
			mark.done = true
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if d.rebuild != nil {
			s.readyRebuild(ctx, d, p.dry)
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.rebuild.dry != nil {
				continue
			}
		}
		ready := false
		if live := s.srv.GetDoc(artifactID); live != nil {
			var err error
			if ready, err = s.readyRoom(ctx, artifactID, live); err != nil {
				return err
			}
		}
		if ready && !d.needsStored {
			continue
		}
		stored = append(stored, d)
	}
	if err := p.admit(ctx, stored); err != nil {
		return err
	}
	for {
		if err := s.loadPreparedAll(ctx, stored); err != nil {
			return err
		}
		before := p.admitted
		if err := p.admit(ctx, stored); err != nil {
			return err
		}
		if p.admitted == before {
			return nil
		}
	}
}

const preparedWeightStatement = `
	select coalesce(sum(greatest(weighed.bytes, $3::bigint) * weighed.copies), 0)::bigint
	from (
		select d.copies, coalesce(sum(octet_length(u.update)), 0)::bigint as bytes
		from unnest($1::uuid[], $2::int[]) with ordinality as d(artifact_id, copies, place)
		left join doc_updates u on u.artifact_id = d.artifact_id
			and u.version >= coalesce((select f.floor from doc_history_floors f where f.artifact_id = d.artifact_id), 0)
		group by d.place, d.copies
	) weighed`

func (p *Preparation) admit(ctx context.Context, docs []*preparedDocument) error {
	reads := p.service.reads
	if reads == nil || len(docs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(docs))
	copies := make([]int32, 0, len(docs))
	for _, d := range docs {
		held := int32(1)
		if d.keepBase {
			held = 2
		}
		ids, copies = append(ids, d.artifactID), append(copies, held)
	}
	rooms, err := p.service.store.Pool.Rooms()
	if err != nil {
		return p.reserve(ctx, reads.preparedBudget)
	}
	var weight int64
	if err := rooms.QueryRow(ctx, preparedWeightStatement, ids, copies, int64(preparedDocumentFloor)).Scan(&weight); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return p.reserve(ctx, reads.preparedBudget)
	}
	return p.reserve(ctx, weight)
}

func (p *Preparation) reserve(ctx context.Context, weight int64) error {
	reads := p.service.reads
	weight = min(weight, reads.preparedBudget)
	if weight <= p.admitted {
		return nil
	}
	p.drop()
	if err := reads.admitPrepared(ctx, weight); err != nil {
		return err
	}
	p.admitted = weight
	return nil
}

func (s *Service) readyRoom(ctx context.Context, artifactID string, live *crdt.Doc) (bool, error) {
	head, _, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return false, ctx.Err()
	}
	if s.roomHoldsHead(live, head) {
		return true, nil
	}
	if _, err := s.catchUpRoom(ctx, s.store.Pool, artifactID, live); err != nil {
		return false, ctx.Err()
	}
	return s.srv.GetDoc(artifactID) == live && s.roomHoldsHead(live, head), nil
}

func (s *Service) loadPrepared(ctx context.Context, d *preparedDocument) {
	loaded, err := s.persistence.LoadDocument(ctx, d.artifactID)
	if err != nil {
		d.dropStored()
		d.stored, d.err = true, err
		return
	}
	doc := loaded.Doc
	if doc == nil {
		doc = crdt.New(forkOptions(crdt.NewClientID())...)
	}
	d.stored, d.doc, d.stamp, d.err = true, doc, loaded.Stamp, nil
}

func (s *Service) loadPreparedAll(ctx context.Context, docs []*preparedDocument) error {
	if len(docs) < 2 {
		for _, d := range docs {
			s.loadPrepared(ctx, d)
		}
		return ctx.Err()
	}
	rooms := make([]string, len(docs))
	for index, d := range docs {
		rooms[index] = d.artifactID
	}
	reads, err := s.persistence.pgVersioned().readStoredTogether(ctx, rooms)
	if err != nil {
		for _, d := range docs {
			d.dropStored()
			d.stored, d.err = true, err
		}
		return ctx.Err()
	}
	together := withStoredReads(ctx, reads)
	var alone []*preparedDocument
	for _, d := range docs {
		if !reads.holds(d.artifactID) {
			alone = append(alone, d)
			continue
		}
		s.loadPrepared(together, d)
		if err := ctx.Err(); err != nil {
			reads.release()
			return err
		}
	}
	reads.release()
	for _, d := range alone {
		s.loadPrepared(ctx, d)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) storedReadFailure(artifactID string, err error, failRoom bool) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if failRoom {
		s.failRoom(artifactID, err)
	}
	if errors.Is(err, ErrDocumentUnloadable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}

func (s *Service) catchUpPrepared(ctx context.Context, q store.Queryer, prepared *preparedDocument, failRoom bool) error {
	if !prepared.stored {
		return prepared.staleUnread("no stored document was prepared")
	}
	if prepared.err != nil {
		return s.storedReadFailure(prepared.artifactID, prepared.err, failRoom)
	}
	current, err := s.currentPrepared(ctx, q, prepared)
	if err != nil {
		return err
	}
	if !current {
		return prepared.stale("its stored history moved past what the transaction catches up")
	}
	return nil
}

func (p *Preparation) drop() {
	for _, d := range p.documents {
		d.dropStored()
	}
	if p.service.reads != nil {
		p.service.reads.releasePrepared(p.admitted)
	}
	p.admitted = 0
}

func (p *Preparation) Release() {
	p.drop()
	p.documents, p.ledger = nil, nil
}

const preparedDeltaStatement = `
	select s.version, s.row_xmin,
	       coalesce((select d.xmin::text from doc_updates d where d.artifact_id = $1 and d.version >= ` + historyFloor + ` and d.version = $2), ''),
	       coalesce((select sum(octet_length(d.update)) from doc_updates d
	                 where d.artifact_id = $1 and d.version >= ` + historyFloor + ` and d.version > $2 and d.version <= s.version), 0)::bigint
	from (` + documentStampSQL + `
	) s`

var preparedDeltasStatement = `
	select documents.place, delta.*
	from unnest($1::uuid[], $2::bigint[]) with ordinality as documents(artifact_id, read_version, place)
	cross join lateral (` + strings.NewReplacer("$1", "documents.artifact_id", "$2", "documents.read_version").Replace(preparedDeltaStatement) + `
	) delta
	order by documents.place`

type preparedDelta struct {
	against DocumentStamp
	head    DocumentStamp
	rowAt   string
	bytes   int64
}

func (s *Service) preparedDeltaOf(ctx context.Context, q store.Queryer, d *preparedDocument) (preparedDelta, error) {
	if kept := d.delta; kept != nil {
		d.delta = nil
		if kept.against == d.stamp {
			return *kept, nil
		}
	}
	read := []*preparedDocument{d}
	if prepared, _ := ctx.Value(preparationContextKey{}).(*Preparation); prepared != nil && prepared.active() && reservedRoom(ctx, d.artifactID) {
		for _, artifactID := range prepared.order {
			other := prepared.documents[artifactID]
			if other != d && other.stored && other.err == nil && other.delta == nil && reservedRoom(ctx, artifactID) {
				read = append(read, other)
			}
		}
	}
	if len(read) == 1 {
		delta := preparedDelta{against: d.stamp}
		err := q.QueryRow(ctx, preparedDeltaStatement, d.artifactID, d.stamp.Version).Scan(&delta.head.Version, &delta.head.Row, &delta.rowAt, &delta.bytes)
		return delta, err
	}
	ids := make([]string, len(read))
	versions := make([]int64, len(read))
	for index, document := range read {
		ids[index], versions[index] = document.artifactID, document.stamp.Version
	}
	rows, err := q.Query(ctx, preparedDeltasStatement, ids, versions)
	if err != nil {
		return preparedDelta{}, err
	}
	deltas := make([]preparedDelta, len(read))
	for rows.Next() {
		var place int64
		var delta preparedDelta
		if err := rows.Scan(&place, &delta.head.Version, &delta.head.Row, &delta.rowAt, &delta.bytes); err != nil {
			rows.Close()
			return preparedDelta{}, err
		}
		delta.against = read[place-1].stamp
		deltas[place-1] = delta
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return preparedDelta{}, err
	}
	for index, other := range read[1:] {
		other.delta = &deltas[index+1]
	}
	return deltas[0], nil
}

const preparedRowsStatement = `
	select version, update, xmin::text from doc_updates
	where artifact_id = $1 and version >= ` + historyFloor + ` and version > $2 and version <= $3
	order by version`

func (s *Service) currentPrepared(ctx context.Context, q store.Queryer, d *preparedDocument) (bool, error) {
	delta, err := s.preparedDeltaOf(ctx, q, d)
	if err != nil {
		return false, fmt.Errorf("read the document's stored state against the read prepared of it: %w", err)
	}
	head := delta.head
	if head == d.stamp {
		return true, nil
	}
	if head.Version < d.stamp.Version || (d.stamp.Version > 0 && delta.rowAt != d.stamp.Row) || delta.bytes > roomAppendBatchBytes {
		return false, nil
	}
	rows, err := q.Query(ctx, preparedRowsStatement, d.artifactID, d.stamp.Version, head.Version)
	if err != nil {
		return false, fmt.Errorf("read the stored updates past the read prepared of the document: %w", err)
	}
	var updates [][]byte
	var last DocumentStamp
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&last.Version, &update, &last.Row); err != nil {
			rows.Close()
			return false, fmt.Errorf("read the stored updates past the read prepared of the document: %w", err)
		}
		updates = append(updates, update)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read the stored updates past the read prepared of the document: %w", err)
	}
	if last != head {
		return false, nil
	}
	parked := d.doc.PendingStats()
	merged, err := mergeUpdates(updates)
	if err == nil {
		err = crdt.ApplyUpdateV1(d.doc, merged, nil)
	}
	if err != nil || parksMore(parked, d.doc.PendingStats()) {
		d.dropStored()
		return false, nil
	}
	d.stamp = head
	return true, nil
}

func (s *Service) adoptPrepared(ctx context.Context, q store.Queryer, write *liveWrite, prepared *preparedDocument) (*crdt.Doc, error) {
	if err := s.catchUpPrepared(ctx, q, prepared, true); err != nil {
		return nil, err
	}
	fork, loaded := prepared.doc, prepared.stamp.Version
	if prepared.keepBase {
		fork = prepared.doc.Clone(forkOptions(write.clientID)...)
	} else {
		prepared.doc, prepared.stored = nil, false
	}
	prepared.adopted = true
	write.clientID = fork.ClientID()
	write.fork, write.point, write.forkSeq, write.cold = fork, roomPoint{}, 0, true
	write.prepared = prepared
	write.forkRead, write.forkMarkdown = forkReadMark{}, nil
	write.forkHold = &roomHold{loaded: loaded}
	return fork, nil
}

func parksMore(before, after crdt.PendingStats) bool {
	return after.Items > before.Items || after.DeleteRanges > before.DeleteRanges
}

func (s *Service) preparedStoredTree(ctx context.Context, q store.Queryer, prepared *preparedDocument) (*pmdoc.Node, error) {
	if err := s.catchUpPrepared(ctx, q, prepared, false); err != nil {
		return nil, err
	}
	return treeOf(prepared.doc)
}

func (s *Service) preparedTree(ctx context.Context, artifactID string, prepared *preparedDocument) (*pmdoc.Node, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return s.preparedStoredTree(ctx, tx, prepared)
	}
	release, open := s.srv.holdOpen(artifactID, live)
	if !open {
		return nil, prepared.stale("its room is closing")
	}
	defer release()
	if !s.roomHoldsHead(live, head) {
		if prepared.stored {
			if unstored, err := s.unstoredShare(artifactID, live); err == nil && len(unstored) == 0 {
				return s.preparedStoredTree(ctx, tx, prepared)
			}
		}
		return nil, prepared.stale("its room stands behind the stored head")
	}
	return s.liveTree(live)
}

func (w *liveWrite) reseatRebuilt(seed []byte) (*crdt.Doc, error) {
	fork, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return nil, fmt.Errorf("decode rebuilt document: %w", err)
	}
	w.clientID = fork.ClientID()
	w.fork, w.point, w.forkSeq, w.cold = fork, roomPoint{}, 0, true
	w.forkRead, w.forkMarkdown = forkReadMark{}, nil
	w.rebuilt, w.rebuiltAt = true, len(w.updates)
	return fork, nil
}

func forkOptions(client crdt.ClientID) []crdt.DocOption {
	return documentCopyOptions(maxUpdateItems, crdt.WithClientID(client))
}

func buildFork(client crdt.ClientID, state []byte) (*crdt.Doc, error) {
	fork := crdt.New(forkOptions(client)...)
	if len(state) == 0 {
		return fork, nil
	}
	if err := decodeStoredState(fork, state); err != nil {
		return nil, err
	}
	return fork, nil
}

func (w *liveWrite) heldThrough() int64 {
	return w.withOwnAppends(w.point.cursor.heldThrough())
}

func (w *liveWrite) droppedRefusal() bool {
	return w.point.cursor.droppedRefusal()
}

func (w *liveWrite) outlivedDelete(deletes int64) bool {
	return w.point.cursor.outlivedDelete(deletes)
}

func (w *liveWrite) withOwnAppends(base int64) int64 {
	return foldAppended(base, w.flushed.appended(w.versions))
}

func (w *liveWrite) rendering(fork *crdt.Doc) (renderedTree, bool) {
	if w.tree == nil || w.fork != fork {
		return renderedTree{}, false
	}
	return renderedTree{tree: w.tree, markdown: w.markdown, offsets: w.offsets}, true
}

func (w *liveWrite) releaseFork() {
	w.fork = nil
	w.tree, w.markdown, w.offsets, w.anchorsTree, w.forkMarkdown = nil, "", nil, nil, nil
}

func (s *Service) joinRead(ctx context.Context, artifactID string) (*crdt.Doc, error) {
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		return s.forkLive(ctx, write)
	}
	if tx, joined := txFromContext(ctx); joined {
		if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
			return nil, err
		}
		return nil, s.awaitLiveWriter(ctx, artifactID)
	}
	return nil, nil
}

func (s *Service) docTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if fork != nil {
		if rendering, reused := s.reuseRendering(joinedLiveWrite(ctx, artifactID), fork, "docTree"); reused {
			return rendering.tree, nil
		}
		valid, err := s.readForkTree(fork)
		return valid.Node(), err
	}
	if prepared := preparedDocumentFor(ctx, artifactID); prepared != nil {
		if err := s.allowInject(ctx, websocket.InjectInfo{Room: artifactID, Op: websocket.OpApply}); err != nil {
			return nil, fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
		}
		return s.preparedTree(ctx, artifactID, prepared)
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	var tree *pmdoc.Node
	var treeErr error
	var unstored []byte
	behind, stale := false, false
	err = s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if s.closeStaleRoom(artifactID, s.instanceOf(doc), deletes) {
			stale = true
			return
		}
		if !s.roomHoldsHead(doc, head) {
			behind = true
			unstored, treeErr = s.unstoredShare(artifactID, doc)
			return
		}
		tree, treeErr = s.liveTree(doc)
	})
	if treeErr != nil {
		return nil, treeErr
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return nil, err
	}
	if stale {
		return s.storedTree(ctx, artifactID)
	}
	if behind {
		return s.storedWithUpdates(ctx, artifactID, unstored)
	}
	return tree, nil
}

func (s *Service) readForkTree(fork *crdt.Doc) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	return treeOfUnshared(fork)
}

func (s *Service) reuseRendering(write *liveWrite, fork *crdt.Doc, at string) (renderedTree, bool) {
	rendering, ok := write.rendering(fork)
	if !ok {
		return renderedTree{}, false
	}
	s.forkTrees.renderingReused.Add(1)
	if s.checkRendering != nil {
		s.checkRendering(at, write)
	}
	return rendering, true
}

func (s *Service) creditLiveWrite(write *liveWrite, actor model.Actor) {
	if write.credits == nil {
		write.credits = make(map[string]model.Actor)
		write.creditedBy = make(map[string]persistence.Version)
	}
	mergeAuthor(write.credits, actor)
	key := actorKey(actor)
	write.creditedBy[key] = write.versions[len(write.versions)-1]
	write.actor = new(actor)
	if write.state != nil {
		write.creditSeq = write.state.creditSeq.Add(1)
	}
}

func (s *Service) publishLiveWrite(write *liveWrite) {
	defer s.finishLiveWrite(write)
	s.hooks.parkLiveWrite(s.logger, write.artifactID, PauseAfterCommit)
	defer s.closeShadow(write)
	if s.beforePublish != nil {
		s.beforePublish(write)
	}
	write.releaseFork()
	if !s.roomHeld(write.artifactID) {
		if len(write.updates) > 0 {
			s.scheduleSettle(write.artifactID)
		}
		s.recordPublishedLoss(write)
		return
	}
	for index, update := range write.updates {
		var shadow *roomShadow
		if index == len(write.updates)-1 {
			shadow = write.shadow
		}
		err := s.publishLiveUpdate(write.artifactID, update, write.versions[index], write.renderings[index], shadow)
		if err == nil {
			continue
		}
		s.log().Error("dispatch: publish committed live document write", "room", write.artifactID, "error", err)
		if s.afterPublishRefused != nil {
			s.afterPublishRefused(write.artifactID)
		}
		if !errors.Is(err, ErrServiceUnavailable) {
			s.failRoom(write.artifactID, err)
		}
		return
	}
	s.recordPublishedLoss(write)
}

func (s *Service) publishLiveUpdate(room string, update []byte, version persistence.Version, rendering publishedRendering, shadow *roomShadow) error {
	ctx := withOwnerVerified(context.Background())
	slot := s.prepareSuppressedPersistence(room)
	origin := &liveWriteOrigin{slot: slot, rendering: rendering, shadow: shadow}
	recorded, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		instance := s.instanceOf(doc)
		if instance != nil {
			instance.hold.add(int64(version))
			advanceRoomCursor(&instance.cursor, version)
		}
		return crdt.ApplyUpdateV1(doc, update, origin)
	})
	if err != nil {
		s.cancelSuppressedPersistence(room, slot)
		return fmt.Errorf("apply committed live document write: %w", err)
	}
	if len(recorded) == 0 {
		s.cancelSuppressedPersistence(room, slot)
		return nil
	}
	applied, err := mergeUpdates(recorded)
	if err != nil {
		s.cancelSuppressedPersistence(room, slot)
		return fmt.Errorf("merge committed live document write: %w", err)
	}
	if err := s.srv.BroadcastUpdate(ctx, room, applied); err != nil {
		if errors.Is(err, websocket.ErrRoomNotFound) {
			return nil
		}
		return fmt.Errorf("broadcast committed live document write: %w", err)
	}
	return nil
}

func (s *Service) finishLiveWrite(write *liveWrite) {
	if write.finished {
		return
	}
	write.finished = true
	write.releaseFork()
	write.updates, write.renderings = nil, nil
	write.shadow, write.prepared = nil, nil
	write.readTree = nil
	state := write.state
	state.mu.Lock()
	state.liveWriter = nil
	if state.settleDeferred {
		state.settleDeferred = false
		s.scheduleSettleLocked(write.artifactID, state)
	}
	s.unlockState(write.artifactID, state)
	close(write.done)
}
