package docs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CloseSnapshot identifies exactly the document state a close could not prepare.
// It contains no fork, ledger or transaction and can be carried across a discarded attempt.
type CloseSnapshot struct {
	document string
	stored   DocumentStamp
	deletes  int64
	content  [sha256.Size]byte
	forked   bool
}

func (s CloseSnapshot) DocumentID() string { return s.document }

var closeBlockIDNamespace = uuid.MustParse("113c5d8b-8449-4755-813d-ee7995ac1ae8")

func (s *CloseSnapshot) takeContent(fork *crdt.Doc) {
	s.forked, s.content = true, sha256.Sum256(crdt.EncodeStateAsUpdateV1(fork, nil))
}

func (s CloseSnapshot) blockIDs() func() string {
	return repeatableBlockIDs(closeBlockIDNamespace, sha256.Sum256(append([]byte(s.document), s.content[:]...)))
}

// ClosePreparationError leaves this exact snapshot, which the close cannot read or has no room to
// write into, to a bounded retry, and then to the settlement that the document still owes after the
// close.
// The caller must discard its entire transaction and ledger before trying again.
type ClosePreparationError struct {
	Snapshot CloseSnapshot
	Err      error
}

func (e *ClosePreparationError) Error() string {
	return fmt.Sprintf("prepare document %s before issue close: %v", e.Snapshot.document, e.Err)
}

func (e *ClosePreparationError) Unwrap() error { return e.Err }

type preparedClose struct {
	settlement *settlement
	renamed    []stampedAsk
	generation uint64
	version    int
}

// PreparedDocumentMarkdown returns a successfully prepared private rendering and its
// queued or unchanged version number. Deferred and untouched documents are absent.
func (l *Ledger) PreparedDocumentMarkdown(artifactID string) (markdown string, version int, prepared bool) {
	if l == nil || l.writes.Sealed() {
		return "", 0, false
	}
	for _, entry := range l.closing {
		if entry.settlement.room == artifactID {
			return entry.settlement.staged.rendered.markdown, entry.version, true
		}
	}
	return "", 0, false
}

// PrepareIssueClose queues pending document settlement in the caller's joined ledger, whose Asks
// then hold each ask that the settlement moved.
// The caller must already hold every issue and event-owner lock and must discard the
// complete ledger on failure. It neither withdraws the asks nor commits them.
// Under WithOneSettlementWait it waits for a document that another write holds only for what is left
// of that time, and leaves one that is not free by then to the settlement that the document still
// owes after the close.
// Like every settlement, it is made for no run, whatever run the close is made for.
func (s *Service) PrepareIssueClose(ctx context.Context, issueKey string, deferred []CloseSnapshot) error {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.service != s || ledger.tx == nil {
		return errUnjoined
	}
	if err := ledger.writes.Refusal(); err != nil {
		return err
	}
	ctx = context.WithValue(withOwnerVerified(ctx), openRoomWaitedKey{}, &openRoomWaited{})
	mark := ledger.writes.Mark()
	tx := ledger.tx
	listed, err := listDocuments(ctx, tx, issueDocumentIDs, issueKey)
	if err != nil {
		return err
	}
	documents, err := listDocuments(ctx, tx, owingIssueDocuments, issueKey, append(s.appendingRooms(listed), ledger.changedDocuments()...))
	if err != nil {
		return err
	}
	writes := make([]*liveWrite, 0, len(documents))
	for _, document := range documents {
		write, err := s.joinLiveWrite(ctx, ledger, document)
		if err != nil {
			return err
		}
		writes = append(writes, write)
	}
	type candidate struct {
		write    *liveWrite
		fork     *crdt.Doc
		snapshot CloseSnapshot
	}
	candidates := make([]candidate, 0, len(writes))
	for _, write := range writes {
		if _, _, prepared := ledger.PreparedDocumentMarkdown(write.artifactID); prepared {
			continue
		}
		owed, err := settlementPending(ctx, tx, write.artifactID)
		if err != nil {
			return err
		}
		_, queued := ledger.owedRows[write.artifactID]
		if !owed && !queued && !s.roomHeld(write.artifactID) && len(write.updates) == 0 {
			continue
		}
		stored, deletes, err := s.historyHeadToClose(ctx, tx, write.artifactID)
		if errors.Is(err, errDocumentRoomHeld) {
			continue
		}
		if err != nil {
			return err
		}
		stamp, err := readDocumentStamp(ctx, tx, write.artifactID)
		if err != nil {
			return err
		}
		snapshot := CloseSnapshot{document: write.artifactID, stored: stamp, deletes: deletes}
		if slices.Contains(deferred, snapshot) {
			live, err := s.roomToForkFrom(ctx, write, stored, deletes)
			if err != nil {
				return err
			}
			if live == nil {
				continue
			}
		}
		fork, err := s.forkLive(ctx, write)
		if err != nil {
			return closePreparationFailure(snapshot, err)
		}
		if err := write.state.failure(); err != nil {
			return err
		}
		snapshot.takeContent(fork)
		if slices.Contains(deferred, snapshot) {
			continue
		}
		candidates = append(candidates, candidate{write: write, fork: fork, snapshot: snapshot})
	}
	for _, candidate := range candidates {
		if err := lockSettlementFence(ctx, tx, candidate.write.artifactID); err != nil {
			return err
		}
	}
	for _, candidate := range candidates {
		if err := s.prepareCloseDocument(ctx, ledger, candidate.write, candidate.fork, &candidate.snapshot); err != nil {
			return closePreparationFailure(candidate.snapshot, err)
		}
	}
	ledger.writes.WithoutRunSince(mark)
	return nil
}

func (s *Service) historyHeadToClose(ctx context.Context, tx pgx.Tx, room string) (historyHead, int64, error) {
	if settlementWaitOf(ctx) != nil && pendingRoomOf(ctx, tx, room) == nil {
		wait := s.settlementWaitUnder(ctx)
		waited := s.countWait(wait)
		err := lockDocumentRoomWithin(ctx, tx, room, max(wait.left, time.Millisecond))
		waited()
		if err != nil {
			return historyHead{}, 0, err
		}
	}
	return historyHeadUnderDocumentLock(ctx, tx, room)
}

// AwaitRoomCleared waits until the failed room of a document that PrepareIssueClose could not
// prepare has left this process's memory. Until then a write that joins the document is refused, so
// the caller waits here, with no transaction open, before it tries again.
func (s *Service) AwaitRoomCleared(ctx context.Context, artifactID string) error {
	return s.awaitRoomRecovery(ctx, artifactID)
}

func closePreparationFailure(snapshot CloseSnapshot, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || store.ReadSQLState(err).PgError() != nil {
		return err
	}
	if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrDocSchema) || errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrDocumentTooLarge) {
		return &ClosePreparationError{Snapshot: snapshot, Err: err}
	}
	return err
}

type closeStamp struct {
	schema        pmdoc.Schema
	read, stamped *pmdoc.Node
	renamed       []stampedAsk
	places        settledPlaces
}

func (s *Service) stampClose(ctx context.Context, op *liveOperation, mint func() string) (closeStamp, error) {
	schema := pmdoc.ServedSchema()
	valid, err := s.readForkTree(op.fork)
	if err != nil {
		return closeStamp{}, err
	}
	made := closeStamp{schema: schema, read: valid.Node()}
	marks, err := s.marksToPlace(ctx, op.tx, op.write.artifactID, made.read)
	if err != nil {
		return closeStamp{}, err
	}
	_, err = op.change(func() error {
		stamped, err := stampDocumentWith(op.fork, marks, nil, mint, func(rewrite liveRewrite) error {
			return op.fork.TransactE(rewrite.uncounted, nil)
		})
		made.stamped, made.renamed, made.places = stamped.tree, stamped.renamed, stamped.places
		return err
	})
	return made, err
}

func renderBeforeClose(stamp closeStamp, schema pmdoc.Schema) (string, error) {
	markdown, _, err := renderTreeWithOffsets(stamp.read)
	if err != nil && (stamp.schema != schema || pmdoc.BlockIDRepairCount(stamp.read) > 0) {
		return "", nil
	}
	return markdown, err
}

type closeVersion struct {
	staged    stagedVersion
	before    string
	rendering *layoutRendering
}

func (s *Service) stageCloseVersion(op *liveOperation, stamp closeStamp) (closeVersion, error) {
	schema := pmdoc.ServedSchema()
	var made closeVersion
	tree := stamp.stamped
	if len(op.updates) > 0 || stamp.schema != schema {
		valid, err := s.readForkTree(op.fork)
		if err != nil {
			return closeVersion{}, err
		}
		tree = valid.Node()
	}
	if len(op.updates) > 0 {
		var err error
		if made.before, err = renderBeforeClose(stamp, schema); err != nil {
			return closeVersion{}, err
		}
	}
	markdown, offsets, layout, err := renderTreeWithLayout(tree)
	if err != nil {
		return closeVersion{}, err
	}
	made.staged = s.stampedVersion(op.write.artifactID, renderedTree{tree: tree, markdown: markdown, offsets: offsets, schema: schema})
	made.rendering = layoutRenderingWith(schema, markdown, offsets, layout)
	return made, nil
}

func (s *Service) prepareCloseDocument(ctx context.Context, ledger *Ledger, write *liveWrite, fork *crdt.Doc, snapshot *CloseSnapshot) error {
	room, tx := write.artifactID, ledger.tx
	owner, _, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return err
	}
	if owner.IssueKey == nil {
		return fmt.Errorf("prepare document %s before issue close: the document has no issue owner", room)
	}
	op := liveOperation{tx: tx, write: write, fork: fork, read: write.forkRead, logger: s.logger}
	defer op.abandon()
	stamp, err := repeatUnderDocumentSchema(ctx, room, func(overtaken bool) (closeStamp, error) {
		if overtaken {
			if err := s.reforkLiveOperation(ctx, &op); err != nil {
				return closeStamp{}, err
			}
			if err := write.state.failure(); err != nil {
				return closeStamp{}, err
			}
			snapshot.takeContent(op.fork)
		}
		return s.stampClose(ctx, &op, snapshot.blockIDs())
	})
	write.forkRendering = nil
	if err != nil {
		return err
	}
	op.settled = &stamp.places
	latest, err := latestVersion(ctx, tx, room)
	if err != nil {
		return err
	}
	if err := s.storeRoomAhead(ctx, tx, write.artifactID, write.state, write.point, "a close"); err != nil {
		return err
	}
	credit, err := s.settlementCredit(ctx, tx, write.state, room, settlementRead{point: write.point, through: write.forkSeq})
	if err != nil {
		return err
	}
	write.state.mu.Lock()
	credit.askSources = write.state.askSources()
	if write.cold {
		credit.askSources.observed = nil
	}
	generation := write.state.roomGeneration
	write.state.mu.Unlock()
	st := &settlement{service: s, room: room, state: write.state, tx: tx, ledger: ledger, owner: owner, latest: latest, credit: credit, read: stamp.read, reconciled: stamp.stamped, places: stamp.places}
	st.readHead = latest.docUpdateVersion
	if err := recordStampedAskAuthors(ctx, tx, room, stamp.renamed, st.credit.askSources.authors); err != nil {
		return err
	}
	st.credit.askSources = stagedCloseAskSources(st.credit.askSources, stamp.renamed)
	st.reconciliation, err = s.reconcileIssueCloseBlocks(ctx, tx, room, owner, st.reconciled, st.latest, st.credit)
	if err != nil {
		return err
	}
	if err := st.reconcileOtherBlocks(ctx, &st.reconciliation); err != nil {
		return err
	}
	if st.reconciliation.changedTree() {
		if _, err := op.change(func() error {
			_, err := rewriteLiveUnlessRefused(op.fork, st.reconciliation.writeLive, pmdoc.Update, func(rewrite liveRewrite) error {
				return op.fork.TransactE(rewrite.uncounted, nil)
			})
			return err
		}); err != nil {
			return err
		}
	}
	made, err := underDocumentSchema(ctx, room, func() (closeVersion, error) { return s.stageCloseVersion(&op, stamp) })
	if err != nil {
		return err
	}
	rendered := made.rendering.of(made.staged.rendered.tree)
	st.versioned, st.staged = rendered.Tree, made.staged
	if len(op.updates) > 0 {
		var rendering publishedRendering
		if op.read.warm() {
			rendering = publishedRendering{forkReadMark: op.read, tree: rendered.Tree, rendered: made.rendering, forkVector: op.fork.StateVector()}
		}
		if err := s.recordLiveOperation(ctx, &op, st.credit.versionActor(), rendered, made.before != rendered.Markdown, rendering); err != nil {
			return err
		}
	} else {
		write.rendered, write.renderingStored = rendered, true
	}
	stored, err := transactionHistoryHead(ctx, tx, room)
	if err != nil {
		return err
	}
	st.snapshotCursor = stored.head
	versioning, err := st.queueVersion(ctx)
	if err != nil {
		return err
	}
	version := latest.Number
	if versioning {
		version++
	}
	ledger.closing = append(ledger.closing, preparedClose{settlement: st, renamed: stamp.renamed, generation: generation, version: version})
	ledger.owedSettlements = append(ledger.owedSettlements, st.reconciliation.owedCopies...)
	return nil
}

func stagedCloseAskSources(sources askBlockSources, renamed []stampedAsk) askBlockSources {
	for _, ask := range renamed {
		if sources.observed != nil {
			sources.observed[ask.minted] = struct{}{}
			if !ask.copied {
				delete(sources.observed, ask.previous)
			}
		}
		if actor, found := sources.authors[ask.previous]; found && !ask.copied {
			sources.authors[ask.minted] = actor
		} else {
			delete(sources.authors, ask.minted)
		}
	}
	return sources
}

func (prepared *preparedClose) consumeLocked() {
	st := prepared.settlement
	state := st.state
	state.recordStampedAskBlocks(prepared.renamed)
	for _, block := range st.reconciliation.indexedAskBlocks {
		delete(state.askAuthors, block)
		delete(state.pendingAskAuthors, block)
		for _, rename := range prepared.renamed {
			if rename.minted == block && !rename.copied {
				delete(state.askAuthors, rename.previous)
				delete(state.pendingAskAuthors, rename.previous)
			}
		}
	}
	if state.roomGeneration == prepared.generation {
		state.settleFailures = 0
	}
}
