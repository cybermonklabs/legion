package docs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (s *CloseSnapshot) takeContent(state []byte, written [][]byte) {
	digest := sha256.New()
	_, _ = digest.Write(state)
	for _, update := range written {
		_, _ = digest.Write(update)
	}
	s.forked = true
	digest.Sum(s.content[:0])
}

func (s CloseSnapshot) blockIDs() func() string {
	return repeatableBlockIDs(closeBlockIDNamespace, sha256.Sum256(append([]byte(s.document), s.content[:]...)))
}

// ClosePreparationError leaves this exact unreadable snapshot to a bounded retry or sweep.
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
// Like every settlement, it is made for no run, whatever run the close is made for.
func (s *Service) PrepareIssueClose(ctx context.Context, issueKey string, deferred []CloseSnapshot) error {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.service != s || ledger.tx == nil {
		return errUnjoined
	}
	if err := ledger.writes.Refusal(); err != nil {
		return err
	}
	ctx = store.WithRun(withOwnerVerified(ctx), "")
	mark := ledger.writes.Mark()
	tx := ledger.tx
	rows, err := tx.Query(ctx, issueDocumentIDs, issueKey)
	if err != nil {
		return fmt.Errorf("list the issue's close documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the issue's close documents: %w", err)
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
		op       liveOperation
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
		stored, deletes, err := historyHeadUnderDocumentLock(ctx, tx, write.artifactID)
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
		op, err := s.operationOn(ctx, tx, write)
		if err != nil {
			return closePreparationFailure(snapshot, err)
		}
		if err := write.state.failure(); err != nil {
			return err
		}
		if err := s.takeCloseContent(ctx, &op, &snapshot); err != nil {
			return closePreparationFailure(snapshot, err)
		}
		if slices.Contains(deferred, snapshot) {
			continue
		}
		candidates = append(candidates, candidate{op: op, snapshot: snapshot})
	}
	for _, candidate := range candidates {
		if err := lockSettlementFence(ctx, tx, candidate.op.write.artifactID); err != nil {
			return err
		}
	}
	for _, candidate := range candidates {
		if err := s.prepareCloseDocument(ctx, ledger, &candidate.op, &candidate.snapshot); err != nil {
			return closePreparationFailure(candidate.snapshot, err)
		}
	}
	ledger.writes.WithoutRunSince(mark)
	return nil
}

func closePreparationFailure(snapshot CloseSnapshot, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || store.ReadSQLState(err).PgError() != nil {
		return err
	}
	if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrDocSchema) || errors.Is(err, ErrDocNewerContent) {
		return &ClosePreparationError{Snapshot: snapshot, Err: err}
	}
	return err
}

type closeStamp struct {
	read, stamped *pmdoc.Node
	renamed       []stampedAsk
}

func (s *Service) takeCloseContent(ctx context.Context, op *liveOperation, snapshot *CloseSnapshot) error {
	doc, _, _, err := s.speculateWrite(ctx, op.write, op.doc, func(*crdt.Transaction) error { return nil })
	if err != nil {
		return err
	}
	state := crdt.EncodeStateAsUpdateV1(doc, nil)
	if s.releasedSinceReadPoint(op.write, doc) != nil {
		if doc, err = s.operationDocument(ctx, op.write); err != nil {
			return err
		}
		state = crdt.EncodeStateAsUpdateV1(doc, nil)
	}
	op.doc, op.read = doc, op.write.forkRead
	snapshot.takeContent(state, op.write.priors())
	return nil
}

func (s *Service) stampClose(ctx context.Context, op *liveOperation, mint func() string) (closeStamp, error) {
	var made closeStamp
	err := op.change(ctx, s, func(txn *crdt.Transaction) error {
		valid, err := s.readOperationTree(op.write, txn)
		if err != nil {
			return err
		}
		made.read = valid.Node()
		made.stamped, _, made.renamed, _, err = stampBlockIDsWith(func(edit func(*pmdoc.Node) bool) (*pmdoc.Node, error) {
			return rewriteInTransactionWith(txn, edit, writeJudged)
		}, nil, nil, mint)
		return err
	})
	return made, err
}

func renderBeforeClose(tree *pmdoc.Node) (string, error) {
	markdown, _, err := renderTreeWithOffsets(tree)
	if err != nil && pmdoc.BlockIDRepairCount(tree) > 0 {
		return "", nil
	}
	return markdown, err
}

type closeVersion struct {
	staged    stagedVersion
	before    string
	rendering *layoutRendering
}

func (s *Service) stageCloseVersion(ctx context.Context, op *liveOperation, stamp closeStamp) (closeVersion, error) {
	schema := pmdoc.ServedSchema()
	var made closeVersion
	tree := stamp.stamped
	if len(op.updates) > 0 {
		valid, err := op.readTree(ctx, s)
		if err != nil {
			return closeVersion{}, err
		}
		tree = valid.Node()
		if made.before, err = renderBeforeClose(stamp.read); err != nil {
			return closeVersion{}, err
		}
	}
	markdown, offsets, layout, err := renderTreeWithLayout(tree)
	if err != nil {
		return closeVersion{}, err
	}
	made.staged = stagedVersion{
		rendered: renderedTree{tree: tree, markdown: markdown, offsets: offsets},
		stamp:    renderStampOf(s.logger, op.write.artifactID, tree, schema),
		since:    pmdoc.DocumentSince(tree),
	}
	made.rendering = layoutRenderingWith(schema, markdown, offsets, layout)
	return made, nil
}

func (s *Service) prepareCloseDocument(ctx context.Context, ledger *Ledger, op *liveOperation, snapshot *CloseSnapshot) error {
	write, room, tx := op.write, op.write.artifactID, ledger.tx
	owner, _, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return err
	}
	if owner.IssueKey == nil {
		return fmt.Errorf("prepare document %s before issue close: the document has no issue owner", room)
	}
	defer op.abandon()
	restamp := false
	stamp, err := underDocumentSchema(ctx, room, func() (closeStamp, error) {
		if restamp {
			if err := s.reforkLiveOperation(ctx, op); err != nil {
				return closeStamp{}, err
			}
			if err := write.state.failure(); err != nil {
				return closeStamp{}, err
			}
			if err := s.takeCloseContent(ctx, op, snapshot); err != nil {
				return closeStamp{}, err
			}
		}
		restamp = true
		return s.stampClose(ctx, op, snapshot.blockIDs())
	})
	write.pointRendering = nil
	if err != nil {
		return err
	}
	latest, err := latestVersion(ctx, tx, room)
	if err != nil {
		return err
	}
	if err := ledger.flushThrough(ctx, tx, room, write.point); err != nil {
		return err
	}
	credit, err := s.settlementCredit(ctx, tx, write.state, room, settlementRead{point: write.point, through: write.forkSeq})
	if err != nil {
		return err
	}
	write.state.mu.Lock()
	if write.cold {
		credit.askSources = askBlockSources{authors: maps.Clone(write.state.askAuthors)}
		mergeInto(&credit.askSources.authors, write.state.pendingAskAuthors)
	} else {
		credit.askSources = write.state.askSources()
	}
	generation := write.state.roomGeneration
	write.state.mu.Unlock()
	st := &settlement{service: s, room: room, state: write.state, tx: tx, ledger: ledger, owner: owner, latest: latest, credit: credit, read: stamp.read, reconciled: stamp.stamped}
	st.readHead = latest.docUpdateVersion
	carried := make(map[string]model.Actor, len(stamp.renamed))
	for _, rename := range stamp.renamed {
		if actor, found := st.credit.askSources.authors[rename.previous]; found && !rename.copied {
			carried[rename.minted] = actor
		}
	}
	st.credit.askSources = stagedCloseAskSources(st.credit.askSources, stamp.renamed)
	if err := recordStampedAskAuthors(ctx, tx, room, stamp.renamed, carried); err != nil {
		return err
	}
	st.reconciliation, err = s.reconcileIssueCloseBlocks(ctx, tx, room, owner, st.reconciled, st.credit)
	if err != nil {
		return err
	}
	if err := st.reconciliation.reconcileCICheckBlocks(ctx, tx, s.log(), room, owner, st.reconciled, st.credit.actor); err != nil {
		return err
	}
	if err := st.reconciliation.reconcileDecisionBlocks(ctx, tx, room, st.reconciled); err != nil {
		return err
	}
	if len(st.reconciliation.repairs) > 0 {
		if err := op.change(ctx, s, func(txn *crdt.Transaction) error {
			return rewriteInTransaction(txn, st.reconciliation.repairLive)
		}); err != nil {
			return err
		}
	}
	made, err := underDocumentSchema(ctx, room, func() (closeVersion, error) { return s.stageCloseVersion(ctx, op, stamp) })
	if err != nil {
		return err
	}
	rendered := made.staged.rendered
	st.versioned, st.staged = rendered.tree, made.staged
	if len(op.updates) > 0 {
		var rendering publishedRendering
		if op.read.warm() {
			rendering = publishedRendering{forkReadMark: op.read, rendered: made.rendering, forkVector: op.spec.forkVector}
		}
		if err := s.recordLiveOperation(ctx, op, st.credit.versionActor(), rendered, made.before != rendered.markdown, rendering); err != nil {
			return err
		}
	} else {
		write.tree, write.markdown, write.offsets = rendered.tree, rendered.markdown, rendered.offsets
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
		state.unsettled = len(state.inflight) > 0
		if !state.unsettled {
			state.lastActor = nil
		}
	}
}
