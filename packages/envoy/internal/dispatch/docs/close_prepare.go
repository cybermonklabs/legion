package docs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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
			return entry.settlement.markdown, entry.version, true
		}
	}
	return "", 0, false
}

// PrepareIssueClose queues pending document settlement in the caller's joined ledger, and returns
// each ask that the settlement moved: the document's blocks and its approval request.
// The caller must already hold every issue and event-owner lock and must discard the
// complete ledger on failure. It neither withdraws the projected asks nor commits them.
// Like every settlement, it is made for no run, whatever run the close is made for.
func (s *Service) PrepareIssueClose(ctx context.Context, issueKey string, deferred []CloseSnapshot) ([]model.Ask, error) {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.service != s || ledger.tx == nil {
		return nil, errUnjoined
	}
	if err := ledger.writes.Refusal(); err != nil {
		return nil, err
	}
	ctx = store.WithRun(withOwnerVerified(ctx), "")
	mark := ledger.writes.Mark()
	tx := ledger.tx
	rows, err := tx.Query(ctx, issueDocumentIDs, issueKey)
	if err != nil {
		return nil, fmt.Errorf("list the issue's close documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issue's close documents: %w", err)
	}
	writes := make([]*liveWrite, 0, len(documents))
	for _, document := range documents {
		write, err := s.joinLiveWrite(ctx, ledger, document)
		if err != nil {
			return nil, err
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
			return nil, err
		}
		_, queued := ledger.owedRows[write.artifactID]
		if !owed && !queued && !s.roomHeld(write.artifactID) && len(write.updates) == 0 {
			continue
		}
		stored, deletes, err := historyHeadUnderDocumentLock(ctx, tx, write.artifactID)
		if err != nil {
			return nil, err
		}
		stamp, err := readDocumentStamp(ctx, tx, write.artifactID)
		if err != nil {
			return nil, err
		}
		snapshot := CloseSnapshot{document: write.artifactID, stored: stamp, deletes: deletes}
		if slices.Contains(deferred, snapshot) {
			live, err := s.roomToForkFrom(ctx, write, stored, deletes)
			if err != nil {
				return nil, err
			}
			if live == nil {
				continue
			}
		}
		fork, err := s.forkLive(ctx, write)
		if err != nil {
			return nil, closePreparationFailure(snapshot, err)
		}
		if err := write.state.failure(); err != nil {
			return nil, err
		}
		snapshot.forked, snapshot.content = true, sha256.Sum256(crdt.EncodeStateAsUpdateV1(fork, nil))
		if slices.Contains(deferred, snapshot) {
			continue
		}
		candidates = append(candidates, candidate{write: write, fork: fork, snapshot: snapshot})
	}
	for _, candidate := range candidates {
		if err := lockSettlementFence(ctx, tx, candidate.write.artifactID); err != nil {
			return nil, err
		}
	}
	for _, candidate := range candidates {
		if err := s.prepareCloseDocument(ctx, ledger, candidate.write, candidate.fork, candidate.snapshot.blockIDs()); err != nil {
			return nil, closePreparationFailure(candidate.snapshot, err)
		}
	}
	ledger.writes.WithoutRunSince(mark)
	projected := map[string]model.Ask{}
	for _, document := range documents {
		for _, ask := range ledger.Asks.Blocks(document) {
			projected[ask.ID] = ask
		}
		if request := ledger.Asks.Approval(document); request != nil && request.IssueKey != nil && *request.IssueKey == issueKey {
			projected[request.ID] = *request
		}
	}
	asks := slices.Collect(maps.Values(projected))
	slices.SortFunc(asks, func(a, b model.Ask) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return asks, nil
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

func (s *Service) prepareCloseDocument(ctx context.Context, ledger *Ledger, write *liveWrite, fork *crdt.Doc, mint func() string) error {
	room, tx := write.artifactID, ledger.tx
	owner, _, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return err
	}
	if owner.IssueKey == nil {
		return fmt.Errorf("prepare document %s before issue close: the document has no issue owner", room)
	}
	valid, err := s.readForkTree(fork)
	if err != nil {
		return err
	}
	before, _, err := renderTreeWithOffsets(valid.Node())
	if err != nil && pmdoc.BlockIDRepairCount(valid.Node()) == 0 {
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
	st := &settlement{service: s, room: room, state: write.state, tx: tx, ledger: ledger, owner: owner, latest: latest, credit: credit, read: valid.Node()}
	st.readHead = latest.docUpdateVersion
	op := liveOperation{tx: tx, write: write, fork: fork, read: write.forkRead, logger: s.logger}
	defer op.abandon()
	write.forkMarkdown = nil
	var renamed []stampedAsk
	_, err = op.change(func() error {
		st.reconciled, _, renamed, err = stampBlockIDs(fork, nil, nil, mint)
		return err
	})
	if err != nil {
		return err
	}
	carried := make(map[string]model.Actor, len(renamed))
	for _, rename := range renamed {
		if actor, found := st.credit.askSources.authors[rename.previous]; found && !rename.copied {
			carried[rename.minted] = actor
		}
	}
	st.credit.askSources = stagedCloseAskSources(st.credit.askSources, renamed)
	if err := recordStampedAskAuthors(ctx, tx, room, renamed, carried); err != nil {
		return err
	}
	st.reconciliation, err = s.reconcileIssueCloseBlocks(ctx, tx, room, owner, st.reconciled, st.credit)
	if err != nil {
		return err
	}
	st.reconciliation.withholdAnswersWithoutRoom(s.logger, room, st.reconciled, before)
	if err := st.reconciliation.reconcileCICheckBlocks(ctx, tx, s.log(), room, owner, st.reconciled, st.credit.actor); err != nil {
		return err
	}
	if err := st.reconciliation.reconcileDecisionBlocks(ctx, tx, room, st.reconciled); err != nil {
		return err
	}
	if len(st.reconciliation.repairs) > 0 {
		if _, err := op.change(func() error { return st.reconciliation.writeLive(fork, nil) }); err != nil {
			return err
		}
	}
	st.versioned = st.reconciled
	if len(op.updates) > 0 {
		valid, err = s.readForkTree(fork)
		if err != nil {
			return err
		}
		st.versioned = valid.Node()
	}
	var layout *pmdoc.Layout
	st.markdown, st.offsets, layout, err = renderTreeWithLayout(st.versioned)
	if err != nil {
		return err
	}
	if len(op.updates) > 0 {
		var rendering publishedRendering
		if op.read.warm() {
			rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(st.markdown, st.offsets, layout), forkVector: fork.StateVector()}
		}
		if err := s.recordLiveOperation(ctx, &op, st.credit.versionActor(), renderedTree{tree: st.versioned, markdown: st.markdown, offsets: st.offsets}, before != st.markdown, rendering); err != nil {
			return err
		}
	} else {
		write.tree, write.markdown, write.offsets = st.versioned, st.markdown, st.offsets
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
	ledger.closing = append(ledger.closing, preparedClose{settlement: st, renamed: renamed, generation: generation, version: version})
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
