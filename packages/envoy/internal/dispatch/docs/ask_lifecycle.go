package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BlockRef names one block of one document: the document's artifact id and the block's id.
type BlockRef struct {
	ArtifactID string
	BlockID    string
}

// logUnindexedAskBlocks logs each ask block with no ask row that a write to issueKey's
// documents marked resolved: it is not an ask yet, so it has no record to show. A settlement
// while the issue is closed keeps it resolved and opens no ask for it, and once the issue
// reopens, which marks its document owed (MarkReopenOwedAskDocuments), a settlement indexes it
// as a new open ask. WriteIssueAskStates and RebuildDocument each log the blocks they mark
// themselves, to logger, their service's (logTo), so every caller sees them logged once, whatever
// it does with them. Only a write while another build serves marks a block
// (readIssueAskStateWrites).
//
// kept for one release: roll-window-attributes
func logUnindexedAskBlocks(logger *slog.Logger, issueKey string, blocks []BlockRef) {
	for _, block := range blocks {
		logTo(logger).Warn("dispatch: mark resolved an ask block no settlement indexed before its issue closed",
			"issue", issueKey, "artifact", block.ArtifactID, "block", block.BlockID)
	}
}

// errSettleJoined refuses SettleIssueDocuments inside a transaction: each settlement opens a
// transaction of its own and takes the issue's owner lock, which a caller's open transaction can
// hold.
var errSettleJoined = errors.New("docs: an issue's documents settle outside every transaction")

// issueDocumentIDs lists the documents of the issue $1 that are neither deleted nor retired, in
// id order: the order WriteIssueAskStates writes them. Deleted documents are left unchanged until
// their restore writes and settles them (WriteDocumentAskStates, SettleRestoredDocument).
// WriteIssueAskStates reads each document's retirement again under its owner's lock before it
// writes into it (retiredUnderOwnerLock).
const issueDocumentIDs = `select a.id::text from artifacts a where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) order by a.id`

// IssueDocuments lists issueKey's documents that are not retired, read on q, in the order
// WriteIssueAskStates writes them (issueDocumentIDs). A route that writes the issue's ask states
// reads it on the pool before its transaction, to prepare those documents for its first attempt
// (Service.WithPrepared); WriteIssueAskStates reads it again under the owner's lock, and that read
// decides.
func IssueDocuments(ctx context.Context, q store.Queryer, issueKey string) ([]string, error) {
	rows, err := q.Query(ctx, issueDocumentIDs, issueKey)
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	return documents, nil
}

// issueDocumentRooms lists the non-deleted documents of the issue $1, a retired one too, in id
// order: the order SettleIssueDocuments settles them. A retired document's settlement stores the
// updates it reads and writes no version (commitVersion, which reads artifactOwner.Retired under
// the owner's lock the settlement takes). A deleted document keeps its pending settlement until
// its restore (SettleRestoredDocument).
const issueDocumentRooms = `select a.id::text from artifacts a where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) order by a.id`

type lifecycleWriteContextKey struct{}

// withLifecycleWrite marks the live writes made with ctx as server lifecycle writes
// (WriteIssueAskStates): the server writing into an ask's blocks the state an issue's close or
// reopen gave it. Such a write is no edit of the document, so it credits no pending author and
// leaves the document's latest edit source (roomState.lastActor) as it was (applyLive). A
// settlement then names the person who last edited the document, as the author of an ask block it
// indexes with no author of its own and on its derived events, never the closer or the reopener,
// however the room is released and loaded between the close and the reopen: where a settlement
// while the issue was closed deleted the pending row that named that person, the row the reopen's
// write inserts names the editor that settlement kept (doc_closed_edit_sources,
// settlementPendingStatement). A settlement while the issue is closed indexes no ask block, and
// gives its derived events the settlement's own actor (reconcileAskBlocks, planRepairs).
func withLifecycleWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, lifecycleWriteContextKey{}, true)
}

func isLifecycleWrite(ctx context.Context) bool {
	lifecycle, _ := ctx.Value(lifecycleWriteContextKey{}).(bool)
	return lifecycle
}

// WriteIssueAskStates writes the state of each of asks into the blocks that show it in every
// document of issueKey, in the documents' id order, as the fleet stands (anotherBuildServes): an
// ask's own block on its document, and every block readCopiedAskSources classifies as a copy of
// one of asks on another. While another build serves, whose pages read an ask's state from its
// block, each block gets the attributes settlement keeps in step with the ask through the roll
// window (rollWindowAskAttributes), a copy still naming its source (copied_from,
// copied_from_document); once the fleet is one build, each gets the ones a version keeps
// (keptAskState), which the release before's readers of a stored version read its state from,
// written from the ask's node as this transaction's commit leaves it (readIssueAskStateWrites), so
// the settlement this write leaves owed writes a version showing it. So asks carry the state the
// caller wants shown: resolved for an issue's close, open for its reopen, and on a fleet of one
// build too each writes one version (R3). When the close or the reopen is that version's whole
// change (changesAskAttributesAlone: text a person was editing in the browser can settle into the
// same version), the version changes only those attributes: the close's comes from a settlement on
// the closed issue, which moves no approval request and carries no approval
// (versionWrite.closedIssue), so a standing approval reads stale until the reopen; the reopen's
// settlement carries it by R5's case. Every other block is
// left as it is - the blocks of other asks, their copies, a block under one of asks' block ids
// that asks something else - and so is a block settlement could not read. Classification reads
// the database as it stands now: the caller writes the asks' rows after this for a close, and
// before it for a reopen.
//
// A document outside the Proof schema is left as it is, as settlement leaves it, and so is one
// whose stored history does not load (ErrDocumentUnloadable): nothing can read or open it, so no
// reader sees its blocks open, and the history a retry would meet is the same. Each is logged,
// naming the issue and the document, and the other documents are written as if it were not
// there, so the close, reopen or repair writing them is not refused for good. While the issue is
// closed, a rebuild from the latest version is the one way such a document loads again, and that
// rebuild writes the close's states into the document it seeds (RebuildDocument), so the blocks
// this left as they were do not come back open on the closed issue. Every other error, a failed or
// rebuilding room's ErrServiceUnavailable and the database's included, is returned.
//
// A retired document (RetireDocument), which takes no new text, is written nothing, and nothing is
// refused for it: the other documents are written, so a close or a reopen is never refused for a
// document the decisions step retired. The list leaves retired documents out (issueDocumentIDs),
// and each document's retirement is read again under its owner's lock before it is written
// (retiredUnderOwnerLock), so a retirement that commits after the list is read is read there too.
//
// An answered ask, which the close's final sweep passes, is written into its copies alone, never
// into its own block, which settlement keeps in step with its row. While another build serves,
// each copy gets the ask's state, answerer and time with the answer's words left out
// (answeredCopyWrite), as settlement writes a block whose document has no room for them: applyLive
// weighs no server attribute (pmdoc.Node.EqualOutsideServerState), so no write here is weighed for
// size, and none adds an answer's bytes to a document. A copy that already holds the answer in full
// is left as it is, and
// the document's next settlement, which this write leaves owed and which runs whether or not the
// issue is closed, writes the words into the rest where the document has room for them, as it
// writes any copy (withholdAnswersWithoutRoom).
//
// With markUnindexed it also writes every readable ask block that neither has an ask of its own on
// its document nor is a copy of another document's ask (unindexedAskResolution): a block no
// settlement has indexed yet, which no longer reads open once its issue has closed. While another
// build serves it is written state="resolved" for that build's pages; once the fleet is one build
// it keeps none of the seven attributes a version can store, and the text routes answer it resolved
// (textAsks). A settlement while the issue is closed keeps it so with no ask, and once the issue
// reopens, which marks its document owed (MarkReopenOwedAskDocuments), a settlement indexes it as a
// new open ask.
// Once every document is written, it logs each such block it changed (logUnindexedAskBlocks), so
// no caller logs them again, and returns them for a caller that counts them. Among these is every
// readable ask block that repeats the id an earlier ask block of its document holds and does not
// read state="resolved" - a browser's paste copies a block with its id - which a write addressed
// by id cannot reach, since such a write lands on the id's first holder (repairLive). It is
// written by its place among the document's ask blocks instead (markRepeatedAskBlocks), and
// logged and returned under the id it repeats. Its id is left as it is: stamping it an id of its
// own is settlement's job. The document's next settlement stamps it, and keeps it resolved with no
// ask while the issue is closed, as it keeps any block with no row (reconcileAskBlocks); a
// settlement after the reopen indexes it as a new open ask.
//
// It runs in the transaction ctx joined (errUnjoined otherwise), and its caller holds the issue's
// owner lock (store.LockOwner), as settlement holds it, so the writes are owner-verified: they
// reach a document whose room is flagged closed, and one no room holds, while every other write to
// a closed issue's document is refused. A write credits no one (withLifecycleWrite): it adds no
// pending author, leaves the authors already pending and the document's latest edit source as they
// were, and writes no version itself: the settlement it leaves owed writes the one version of it,
// and none whose markdown repeats the latest version is written. A document it changes nothing in
// is written nothing.
func (s *Service) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]BlockRef, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	if len(asks) == 0 && !markUnindexed {
		return nil, nil
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	twoBuilds, err := anotherBuildServes(ctx, tx)
	if err != nil {
		return nil, err
	}
	given := asksByID(asks)
	documents, err := IssueDocuments(ctx, tx, issueKey)
	if err != nil {
		return nil, err
	}
	// Every document the writes below reach, read under the owner's lock the caller holds, in the
	// list's order and before the first of them can find its document stale, so one preparation
	// outside the transaction reads them all (preparedDocumentFor). A retired document takes no
	// write, so it is neither prepared nor written.
	targets := documents[:0]
	for _, document := range documents {
		retired, err := retiredUnderOwnerLock(ctx, tx, document)
		if err != nil {
			return nil, fmt.Errorf("read whether document %s is retired: %w", document, err)
		}
		if !retired {
			targets = append(targets, document)
			preparedDocumentFor(ctx, document)
		}
	}
	ctx = withLifecycleWrite(withOwnerVerified(ctx))
	owner := artifactOwner{IssueKey: &issueKey}
	var unindexed []BlockRef
	for _, document := range targets {
		marked, err := s.writeDocumentAskStates(ctx, tx, document, owner, given, actor, markUnindexed, twoBuilds)
		if err != nil {
			return nil, fmt.Errorf("write the ask states of document %s: %w", document, err)
		}
		unindexed = append(unindexed, marked...)
	}
	// kept for one release: roll-window-attributes
	logUnindexedAskBlocks(s.logger, issueKey, unindexed)
	return unindexed, nil
}

// WriteDocumentAskStates is WriteIssueAskStates for one document, artifactID, of an issue or of a
// project: it writes the state of each of asks into the blocks that show it in that document
// alone - an ask's own block, and a block readCopiedAskSources classifies as a copy of one of
// asks - and leaves every other document as it is. The restore of a deleted document calls it
// with the asks it opens again, or on a closed issue makes withdrawn (api.restoreDocumentAsks), as
// the reopen writes the asks it restores: the delete wrote nothing into the document, and a close
// while it was deleted wrote nothing into it either (issueDocumentIDs), so its blocks show its asks
// as they stood before the delete, and this brings them to the rows as the restore leaves them. It
// marks no unindexed block. A retired document is left unchanged, as WriteIssueAskStates leaves it:
// restoring its deleted mark does not clear its retirement or let it take new text.
//
// It runs as WriteIssueAskStates runs: in the transaction ctx joined (errUnjoined otherwise),
// whose caller holds the document owner's lock, owner-verified and crediting no one
// (withLifecycleWrite), as the fleet stands (anotherBuildServes), and a document outside the
// Proof schema or whose history cannot load is logged and left as it is. A document no room holds
// is forked from the store (coldFork), so the write loads no room of the document while its row
// still reads deleted, which no load of a room would take (issueOpen).
func (s *Service) WriteDocumentAskStates(ctx context.Context, artifactID string, asks []model.Ask, actor model.Actor) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	if len(asks) == 0 {
		return nil
	}
	retired, err := retiredUnderOwnerLock(ctx, tx, artifactID)
	if err != nil {
		return fmt.Errorf("read whether document %s is retired: %w", artifactID, err)
	}
	if retired {
		return nil
	}
	owner, err := documentOwner(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	twoBuilds, err := anotherBuildServes(ctx, tx)
	if err != nil {
		return err
	}
	given := asksByID(asks)
	if _, err := s.writeDocumentAskStates(withLifecycleWrite(withOwnerVerified(ctx)), tx, artifactID, owner, given, actor, false, twoBuilds); err != nil {
		return fmt.Errorf("write the ask states of document %s: %w", artifactID, err)
	}
	return nil
}

// asksByID is asks by id, the asks the ask-state writes are given (writeDocumentAskStates).
func asksByID(asks []model.Ask) map[string]model.Ask {
	given := make(map[string]model.Ask, len(asks))
	for _, ask := range asks {
		given[ask.ID] = ask
	}
	return given
}

// SettleRestoredDocument marks the document artifactID owing a settlement, in the transaction ctx
// joined (errUnjoined otherwise), and arms that settlement once the transaction commits
// (Ledger.Commit), as SettleCopiesOf arms a copy's. The restore of a deleted document calls it
// (api.restoreArtifact). A settlement of a deleted document ends without a word and keeps its
// pending row (settlement.documentRemoved), so the settlement that row names - an edit a person
// typed before the delete that no settlement saved - runs once the restore has committed, and the
// edit is in the document's next version. A document that owed none settles all the same, so its
// blocks show each ask as the restore leaves it, and a copy it holds of another document's ask
// shows that ask as it now stands, which no settlement of copies wrote while the document was
// deleted (owedCopiesQuery). A settlement that finds nothing to change writes no version.
//
// The mark sets marked_at to now and leaves the latest edit source and the latest person sender a
// standing row names as they are, as owedCopiesOf's mark does, and it is queued for the write phase
// (markSettlementPending). Its caller holds the document owner's lock and its room's, which every
// settlement of the document takes before it reads or deletes the row.
func (s *Service) SettleRestoredDocument(ctx context.Context, artifactID string) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	if err := markSettlementPending(ctx, tx, []string{artifactID}, nil, false, true, nil, false); err != nil {
		return err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, artifactID)
	return nil
}

// writeDocumentAskStates is WriteIssueAskStates for one document, artifactID, in one live write,
// as the fleet stands (twoBuilds), and returns the unindexed blocks it marked resolved.
func (s *Service) writeDocumentAskStates(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	asks map[string]model.Ask,
	actor model.Actor,
	markUnindexed, twoBuilds bool,
) ([]BlockRef, error) {
	given := func(row model.Ask) (model.Ask, bool) {
		ask, wanted := asks[row.ID]
		return ask, wanted
	}
	var writes *issueAskStateWrites
	err := s.applyLive(ctx, artifactID, actor, func(doc *crdt.Doc, current pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
		if current.Node() == nil {
			// Settlement reads none of its ask blocks either (settleRoomWithin).
			s.log().Warn("dispatch: leave the ask blocks of a document outside Proof schema as they are", "artifact", artifactID)
			return nil
		}
		var err error
		writes, err = readIssueAskStateWrites(ctx, tx, artifactID, owner, current.Node(), given, markUnindexed, twoBuilds)
		if err != nil || writes.empty() {
			return err
		}
		// The writes are made on the fork as it stands (rewriteLive), each on the block carrying its
		// id, as settlement makes its repairs (repairLive), and each repeat on the block at its place
		// (markRepeatedAskBlocks), all in one rewrite of the fork, whose tree is the one current read.
		// A document none of them changes is left as it was, and applyLive writes nothing for it.
		_, err = rewriteLive(doc, nil, writes.apply)
		return err
	})
	switch {
	case err == nil, errors.Is(err, websocket.ErrNoChanges):
	case errors.Is(err, ErrDocumentUnloadable) && !errors.Is(err, ErrServiceUnavailable):
		// Nothing can load the document, so no reader sees its blocks open, and a retry meets the
		// same history: the close, reopen or repair writing it goes on without it. The rebuild
		// that makes it load again writes its closed issue's states itself (RebuildDocument).
		logged := []any{"project", owner.Project, "artifact", artifactID, "error", LoggedError(err)}
		if owner.IssueKey != nil {
			logged = []any{"issue", *owner.IssueKey, "artifact", artifactID, "error", LoggedError(err)}
		}
		s.log().Warn("dispatch: leave the ask blocks of a document whose history cannot load as they are", logged...)
		return nil, nil
	default:
		return nil, err
	}
	if writes == nil {
		return nil, nil
	}
	// kept for one release: roll-window-attributes
	return writes.marked, nil
}

// reopenOwedAskDocuments lists, in id order, the live documents of the issue $1 whose ask blocks a
// settlement after the issue's reopen has to reconcile: one that holds an ask block no settlement
// has indexed, the blocks doc_ask_block_authors keeps an author for, or will once the write phase
// has run ($6, the documents whose authors the reopen's own writes queued); one that is the block
// document (asks.block_artifact_id) of an open ask, the asks the reopen restores among them ($5,
// whose rows the table still reads withdrawn); and one that is the block document of an ask a
// settlement retracted. The retraction is settlementRetraction's rule in SQL, read off the stored
// resolution: kind "retracted", and an actor $2 (kind) and $3 (id) or a reason that opens with $4
// (SettlementActor, SettlementRetractionReason), so the two change together. A deleted document is
// left out, as issueDocumentIDs leaves it out: no settlement of it runs, and its restore marks the
// settlement it owes (SettleRestoredDocument).
const reopenOwedAskDocuments = `
	select a.id::text from artifacts a
	where a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		and (exists (select from doc_ask_block_authors b where b.artifact_id = a.id)
			or a.id = any($6::uuid[])
			or exists (
				select from asks k
				where k.block_artifact_id = a.id and k.block_id is not null
					and (k.state = 'open' or k.id = any($5::uuid[])))
			or exists (
				select from asks k
				where k.block_artifact_id = a.id and k.block_id is not null and k.state = 'resolved'
					and k.resolution->>'kind' = 'retracted'
					and ((k.resolution->'actor'->>'kind' = $2 and k.resolution->'actor'->>'id' = $3)
						or starts_with(k.resolution->>'reason', $4))))
	order by a.id`

// MarkReopenOwedAskDocuments marks owing a settlement each document of issueKey whose ask blocks a
// settlement after the issue's reopen has to reconcile. The issue's reopen calls it once it has
// restored the asks the close withdrew and written their state into their blocks
// (WriteRestoredAsks, WriteIssueAskStates), which marks owed only a document it writes: one
// holding a block of a restored ask, or a copy of one. A settlement of a closed issue's document
// changes no ask and deletes the document's pending row, as every settlement that commits does
// (reconcileAskBlocks, clearSettlementPending), so without this mark the documents below would
// get no settlement until their next edit:
//
//   - one that holds an ask block no settlement has indexed, a document with a row in
//     doc_ask_block_authors, the durable record of those blocks and their authors
//     (ask_authors.go): the closed issue's settlement saved such a block resolved and recorded its
//     author, and the settlement after the reopen opens its ask, credited to that author;
//   - one that is the block document of an open ask, the document asks.block_artifact_id names,
//     where settlement reads the ask's own block (loadAskBlocks): when the block of an ask the
//     close withdrew left that document while the issue was closed, the closed issue's settlement
//     left the ask withdrawn, the reopen restored it with no block to write, and the settlement
//     after the reopen retracts it, as it retracts an open ask whose block left on an open issue.
//     A copy of the block in another document of the issue is no block of the ask's own: the
//     reopen's ask-state write writes it, and the retraction settles it again (owedCopiesOf);
//   - one that is the block document of an ask a settlement retracted when its block left
//     (settlementRetracted): when the block came back while the issue was closed, the closed
//     issue's settlement left the ask retracted, and the settlement after the reopen restores it,
//     as it restores a returning block's ask on an open issue.
//
// A document marked for an open ask whose block it still holds, or for a retracted ask whose block
// has not come back, gets a settlement that finds nothing to change and writes no version.
//
// The mark sets marked_at to now, which a new row takes as its default, and leaves the latest
// edit source and the latest person sender a row names as they are; a row it inserts names the
// editor a settlement while the issue was closed kept (doc_closed_edit_sources,
// settlementPendingStatement), so the settlement the mark leaves owed names that editor on the
// events of the ask blocks that editor's text holds, and names SettlementActor on a version that
// adds none of that text (settlementAuthors).
// It arms nothing: the room's next load, a timer or the resumption runs the settlement
// (onLoadDocument, RunSettlementResumption).
//
// It runs in the transaction ctx joined (errUnjoined otherwise), and its caller holds the issue's
// owner lock, as a settlement of each of the issue's documents holds it, so no settlement reads or
// changes the rows this lists between the list and the mark. The list is read where it is called,
// the reopen's read phase, as that transaction's queued writes leave the rows: the asks whose
// restore it queued read open (restoredAsksOf), and the documents whose block authors it queued
// hold them (Ledger.queuedAskAuthors). The mark is queued after the writes queued before it (the
// restore and the ask-state write), for the write phase (markSettlementPending).
func (s *Service) MarkReopenOwedAskDocuments(ctx context.Context, issueKey string) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	var authored []string
	if ledger := queueFor(ctx, tx); ledger != nil {
		for room, authors := range ledger.askAuthors {
			if len(authors) > 0 {
				authored = append(authored, room)
			}
		}
	}
	rows, err := tx.Query(ctx, reopenOwedAskDocuments, issueKey, SettlementActor.Kind, SettlementActor.ID, SettlementRetractionReason,
		restoredAsksOf(ctx, tx), authored)
	if err != nil {
		return fmt.Errorf("list the issue's documents whose ask blocks wait for its reopen: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the issue's documents whose ask blocks wait for its reopen: %w", err)
	}
	if len(documents) == 0 {
		return nil
	}
	return markSettlementPending(ctx, tx, documents, nil, false, true, nil, false)
}

// ClosedIssueVersion is the latest version of one document of an issue that the issue's reopen
// follows (ClosedIssueVersions): the version that the open approval request naming the document
// moves to, and the version that an approval is carried to, in mover's name.
type ClosedIssueVersion struct {
	artifactID string
	version    model.Version
	markdown   string
	mover      model.Actor
}

// FollowedDocuments is documents, the documents an open approval request names, as the reopen's
// follow of versions leaves them (FollowClosedIssueVersions): each document that versions holds
// at its version there. The reopen judges a request it restores at these versions, the ones the
// request names once the reopen has ended.
func FollowedDocuments(documents []model.AskApprovalDocument, versions []ClosedIssueVersion) []model.AskApprovalDocument {
	followed := slices.Clone(documents)
	for index := range followed {
		for _, version := range versions {
			if version.artifactID == followed[index].ArtifactID {
				followed[index].Version = version.version.Number
			}
		}
	}
	return followed
}

// ClosedIssueVersions is, at the reopen of issueKey, each document of the issue, in id order, that
// FollowClosedIssueVersions follows, at its latest version: what writeVersionTx skips for a version
// that a settlement of a closed issue's document writes (versionWrite.closedIssue). Before a
// closed issue's document settled, the first settlement after the reopen wrote that text, moved
// the request and carried the approval. Without the follow a restored request names the version
// from before the close, so a person's approval from it reviews that version and reads stale, and
// an approved text that a settlement wrote back while the issue was closed stays without its
// approval. The reopen reads them once it has queued the ask blocks it restores and the mark of
// the documents they leave owed, and before it restores an approval request, which it judges at
// the versions that the follow leaves it (FollowedDocuments).
//
// A document whose updates are ahead of its latest version, stored or queued by this transaction
// (contentChangedSinceVersion), is left out, for the settlement it owes. That settlement's version
// moves the open request with no judgment, as each version write moves an open request: the
// request then waits on its agent, unless the version holds the text that Dispatch judged, and the
// approval of a version that breaks the form is refused. The reopen's own ask-state write is such
// an update, and that settlement's version holds the text the reopen leaves, which its own write
// compares with the version the request names and with the approved text. A reopen that writes
// back the text the person was asked about then keeps the request with the person, which a move
// to the closed issue's version, whose blocks show the close's resolved states, would not. Where
// that settlement's version lists no author, it adds none of the kept editor's text and names
// SettlementActor, but its move of a request that names a version from before the close spans the
// closed issue's versions and names the kept editor, as this move does (versionWrite.keptEditor).
//
// The one case this leaves stale is a document whose stored updates past its latest version render
// that version again. Its settlement writes no version, since a settlement versions only a
// rendering that differs from the latest version, so nothing moves the request or runs the carry,
// and the request keeps naming the version from before the close. Such updates come only after
// the closed issue's settlement that wrote the latest version, which stored every update it read.
// So they are a browser's edit and its exact undo, both stored after that settlement and inside
// the close margin, the one window in which the append gate stores a closed issue's browser
// update, so that settlement must also have run inside the margin; or the seed of a rebuild, from
// that version, of a document whose history cannot load. The close's sweep and the ask repair
// write nothing into a document whose blocks already show the states they write.
//
// A retired document (RetireDocument), which takes no new text, is left out, so it is followed in
// nothing: no request is moved onto its latest version and no approval is carried to it, and the
// issue's other documents are followed. Its retirement is read under its owner's lock
// (retiredUnderOwnerLock), whatever the list read.
//
// Each version names its mover: the editor that a settlement while the issue was closed credited
// and kept for the document (doc_closed_edit_sources, clearSettlementPending), since the edit that
// moves the request is that editor's, saved in that settlement's version, not the reopener's act,
// and the version's own write on an open issue names its editor so. Before a closed issue's
// document settled, the first settlement after the reopen named the same editor, read off the
// pending row that stood through the closed period, so a move that hands the request to its agent
// wakes the route and the claimant as it did then. A document with no kept source, whose closed
// issue's settlements named no editor, is moved in the name of SettlementActor, the actor of a
// settlement that cannot name the editor: such an ask.edited wakes nobody itself
// (events.Broker.Notify), the reopen's own ask.opened in the reopener's name does, and it reaches
// the request's followers as every ask.edited does that is not quiet.
//
// It runs in the transaction ctx joined (errUnjoined otherwise), in the reopen's read phase, and
// its caller holds the issue's owner lock, as a settlement of each of the issue's documents holds
// it, so no settlement writes a version, or a kept source, between this read and the follow. It
// writes nothing.
func (s *Service) ClosedIssueVersions(ctx context.Context, issueKey string) ([]ClosedIssueVersion, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	rows, err := tx.Query(ctx, issueDocumentEditSources, issueKey)
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closedEditSource, error) {
		var document closedEditSource
		err := row.Scan(&document.artifactID, &document.lastActor)
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	var versions []ClosedIssueVersion
	for _, document := range documents {
		retired, err := retiredUnderOwnerLock(ctx, tx, document.artifactID)
		if err != nil {
			return nil, fmt.Errorf("read whether document %s is retired: %w", document.artifactID, err)
		}
		if retired {
			continue
		}
		mover := SettlementActor
		if document.lastActor != nil {
			if err := json.Unmarshal(document.lastActor, &mover); err != nil {
				return nil, fmt.Errorf("decode the closed edit source of document %s: %w", document.artifactID, err)
			}
		}
		latest, err := latestVersion(ctx, tx, document.artifactID)
		if err != nil {
			return nil, fmt.Errorf("read the latest version of document %s: %w", document.artifactID, err)
		}
		owed, err := contentChangedSinceVersion(ctx, tx, document.artifactID, latest.docUpdateVersion)
		if err != nil {
			return nil, fmt.Errorf("read the updates of document %s after its latest version: %w", document.artifactID, err)
		}
		if !owed {
			versions = append(versions, ClosedIssueVersion{artifactID: document.artifactID, version: latest.Version, markdown: latest.markdown, mover: mover})
		}
	}
	return versions, nil
}

// FollowClosedIssueVersions does, at the reopen of issueKey, for each of versions
// (ClosedIssueVersions), what the version's own write does on an open issue: it moves the open
// approval request that names the document to that version (MoveApprovalAsk), in the version's
// mover's name, and then carries an approval to that version (carryStandingApproval). The issue's
// reopen calls it once it has queued the restore of the asks the close withdrew and their
// ask.opened events, so each restored request reads open again (openApprovalAsk), and a request's
// move and the carry's answer are queued after its ask.opened. A request that the reopen left
// resolved is no open request, so nothing moves it. The carry's events are in the approver's name,
// as every carry's are.
//
// Nothing is moved or carried twice. MoveApprovalAsk moves nothing when the request already names
// the version, as it does after every version written while the request was open, whose own write
// moved it. The carry runs only while the newest review approves a version before the latest one:
// a version whose own write carried an approval, or that this carried at an earlier reopen, is
// already approved. A version whose own write ran the carry and carried nothing is refused again,
// since the rule reads its stored text and the rows as they stand. So the ask repair's restore
// after a reopen, and a later reopen, change nothing more.
//
// Once every document is followed, it deletes the kept source of each document of the issue that
// owes no settlement: no settlement left owed by the reopen names it, and a row a later write
// inserts naming no editor of its own would name that old editor (settlementPendingStatement).
// The kept source of a document that owes one stays for that settlement, which deletes it. The
// delete is queued after every write the reopen queued before it, so it reads the pending rows
// those writes leave, the reopen's mark among them.
//
// It runs in the transaction ctx joined (errUnjoined otherwise), the one that read versions, and
// its caller holds the issue's owner lock. Every read and the document work - the requests, each
// carry's parse and rules - run where it is called, the reopen's read phase, and every write is
// queued for the write phase, in the order made: the move and the carry write asks rows, reviews
// and events, and the cleanup deletes kept sources alone. It takes no copy lock and writes no
// pending row. The events it appends reach ctx's ledger (eventSink), which publishes them once
// the transaction commits.
func (s *Service) FollowClosedIssueVersions(ctx context.Context, issueKey string, versions []ClosedIssueVersion) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	for _, version := range versions {
		if err := s.followVersion(ctx, tx, version); err != nil {
			return fmt.Errorf("follow the latest version of document %s: %w", version.artifactID, err)
		}
	}
	return writeExec(ctx, tx, "delete the closed edit sources of the issue's settled documents", dropSettledClosedEditSources, issueKey)
}

// closedEditSource is one document of an issue as issueDocumentEditSources lists it: its id and
// the editor a settlement while the issue was closed kept for it, the stored jsonb, nil for none.
type closedEditSource struct {
	artifactID string
	lastActor  []byte
}

// issueDocumentEditSources lists the non-deleted documents of the issue $1 in id order, a retired
// one too, each with its kept closed edit source (doc_closed_edit_sources), null for none. The
// reopen follows no version of a deleted document; ClosedIssueVersions checks retirement under
// the owner's lock before it follows one.
const issueDocumentEditSources = `
	select a.id::text, kept.last_actor
	from artifacts a left join doc_closed_edit_sources kept on kept.artifact_id = a.id
	where a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
	order by a.id`

// dropSettledClosedEditSources deletes the kept closed edit source of each document of the issue
// $1 that owes no settlement (FollowClosedIssueVersions).
const dropSettledClosedEditSources = `
	delete from doc_closed_edit_sources kept
	using artifacts a
	where a.id = kept.artifact_id and a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from doc_settlements_pending p where p.artifact_id = kept.artifact_id)`

// followVersion is FollowClosedIssueVersions for one document's version.
func (s *Service) followVersion(ctx context.Context, tx pgx.Tx, latest ClosedIssueVersion) error {
	// A latest version the request does not name yet was written while the issue was closed,
	// since every version written while it was open moved the request: by a settlement, or by a
	// comment anchor's snapshot (SnapshotVersion under WithCommentMarks), the one route that writes
	// a closed issue's version. No stored version says which wrote it, so the move reads it as a
	// settlement's and keeps the person's turn where that settlement's own version write would
	// have kept it.
	if err := MoveApprovalAsk(ctx, tx, s.events, latest.artifactID, latest.version, latest.markdown, latest.mover, true, s.origins); err != nil {
		return err
	}
	if err := refuseSecondCarry(ctx, tx, latest.artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, latest.artifactID)
	if err != nil || newest == nil || newest.State != "approved" || newest.Version >= latest.version.Number {
		return err
	}
	// The answer carry reads the version's blocks from its tree, as the version's own write reads
	// the live tree it rendered: the stored text's read-back is that tree.
	tree, err := pmdoc.ParseRendering(latest.markdown)
	if err != nil {
		return skipUnreadableVersion(s.logger, latest.artifactID, latest.version.Number, err)
	}
	return s.carryStandingApproval(ctx, tx, latest.artifactID, latest.version.Number, renderedTree{tree: tree, markdown: latest.markdown}, *newest, decisionStepCases{}, eventSink(ctx))
}

// issueAskStateWrites is what WriteIssueAskStates writes into one document of an issue, read off
// one tree of it (readIssueAskStateWrites) and made on a tree by apply.
type issueAskStateWrites struct {
	artifactID string
	// writes are the attribute writes to the blocks carrying their ids (repairLive).
	writes settlementReconciliation
	// repeats are the blocks repeating an earlier ask block's id, each marked resolved at its
	// place (markRepeatedAskBlocks).
	// kept for one release: roll-window-attributes
	repeats []repeatedAskBlock
	// marked are the unindexed blocks apply changed to read state="resolved".
	// kept for one release: roll-window-attributes
	marked []BlockRef
}

// readIssueAskStateWrites reads, in tx, the writes WriteIssueAskStates makes to tree, the document
// artifactID of owner, an issue whose row the caller holds, as the fleet stands (twoBuilds, as
// anotherBuildServes read it). For each readable ask block that an ask of the document indexes,
// or that readCopiedAskSources classifies as a copy of an ask on another document, wanted is
// handed that ask's row and answers the ask whose state the block is to show and whether it is to
// be written at all. An answered ask's own block is never written; its copies are written as
// settlement writes any copy (askReadableWrite), but while another build serves, a copy of an
// answered ask gets its answer's words only where it already holds them (answeredCopyWrite). With
// markUnindexed, every other readable ask block is written as settlement writes a closed issue's
// block no row indexes (unindexedAskResolution), and while another build serves every one
// repeating an earlier ask block's id that does not read resolved is marked resolved. So while another build serves, each
// block gets the attributes the release before's pages read its state from
// (rollWindowAskAttributes, resolveUnindexedAskBlock), and once the fleet is one build the ones a
// version keeps (keptAskState), written from the node of the block's ask, or of a copy's source,
// as this transaction's commit leaves it (askNodeAnswers, keptFromItsNode), as settlement writes
// them. wanted hands back the row as it stands for a block it shows as the store holds it - the
// close's final sweep, a closed issue's rebuild - and that row can be ahead of its node where a
// process of the release before wrote it alone: such a
// block is written from the row (keptFromItsNode). An ask wanted hands back in another state than
// its row's is one whose change the caller plans after this write in the same transaction - the
// close's withdrawal (api's planWithdrawal) - and is written as wanted gives it. It changes
// nothing in tree.
//
// The one-build writes are R5's and stay; each branch on twoBuilds is the roll window's and goes
// with it.
func readIssueAskStateWrites(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	wanted func(row model.Ask) (model.Ask, bool),
	markUnindexed, twoBuilds bool,
) (*issueAskStateWrites, error) {
	found := &issueAskStateWrites{artifactID: artifactID}
	blocks, repeats := readableAskBlocks(tree)
	// kept for one release: roll-window-attributes
	if markUnindexed && twoBuilds {
		found.repeats = repeats
	}
	if len(blocks) == 0 {
		return found, nil
	}
	// An issue's documents take no copy lock (lockProjectCopies): the caller holds the issue's
	// owner lock, as every transaction reading or marking the copies among its documents does.
	read, err := readBlockAsks(ctx, tx, artifactID, &owner, blocks, readCopiedAskSources)
	if err != nil {
		return nil, err
	}
	rows, sources := read.rows, read.sources
	// kept for one release: stored-ask-state
	kept, err := shownAsks(ctx, tx, twoBuilds, read)
	if err != nil {
		return nil, err
	}
	// kept for one release: stored-ask-state
	shown := func(ask, row model.Ask) model.Ask {
		if ask.State != row.State {
			return ask
		}
		return kept(ask)
	}
	for _, block := range blocks {
		if row, indexed := rows[block.id]; indexed {
			if ask, write := wanted(row); write && ask.State != "answered" {
				found.writes.repairs = append(found.writes.repairs, askRepair(block.id, askReadableWrite(twoBuilds, shown(ask, row), "")))
			}
			continue
		}
		if source, copied := sources[block.id]; copied {
			if ask, write := wanted(source.ask); write {
				copyWrite := askReadableWrite(twoBuilds, shown(ask, source.ask), source.document)
				// kept for one release: roll-window-attributes
				if twoBuilds && ask.State == "answered" {
					copyWrite = answeredCopyWrite(ask, source.document)
				}
				found.writes.repairs = append(found.writes.repairs, askRepair(block.id, copyWrite))
			}
			continue
		}
		if markUnindexed {
			ref := BlockRef{ArtifactID: artifactID, BlockID: block.id}
			resolve := unindexedAskResolution(twoBuilds)
			found.writes.repairs = append(found.writes.repairs, askRepair(block.id, func(node *pmdoc.Node) bool {
				if !resolve(node) {
					return false
				}
				// kept for one release: roll-window-attributes
				if twoBuilds {
					found.marked = append(found.marked, ref)
				}
				return true
			}))
		}
	}
	return found, nil
}

// empty reports whether w has nothing to write.
func (w *issueAskStateWrites) empty() bool {
	// kept for one release: roll-window-attributes
	if len(w.repeats) > 0 {
		return false
	}
	return len(w.writes.repairs) == 0
}

// apply makes w's writes on live, a tree of w's document, recording each unindexed block it marks
// resolved, and reports whether any changed it.
func (w *issueAskStateWrites) apply(live *pmdoc.Node) bool {
	repaired := w.writes.repairLive(live)
	// kept for one release: roll-window-attributes
	repeated := markRepeatedAskBlocks(live, w.artifactID, w.repeats)
	// kept for one release: roll-window-attributes
	w.marked = append(w.marked, repeated...)
	return repaired || len(repeated) > 0
}

// closedIssueAskState is the ask a block showing row shows once row's issue has closed, as the
// close's final sweep writes it: the row as it stands, for a resolved ask - among them every ask
// the close withdrew - and for an answered one. An open row is none: no close leaves one, and the
// repair that withdraws the asks a close by an older release left open writes their blocks.
func closedIssueAskState(row model.Ask) (model.Ask, bool) {
	return row, row.State == "resolved" || row.State == "answered"
}

// answeredCopyWrite is the write the close's final sweep and a closed issue's rebuild make, while
// another build serves, to a copy of ask, an answered ask, on the document whose address is copied
// (readIssueAskStateWrites): the copy is made to agree with ask with the answer's words left out
// (askReadableWriteWithheld), since neither write is weighed for size. A copy that already agrees
// with ask, words and all, as a settlement before the close wrote it where its document had room,
// is left as it is: leaving the words out would take from the closed issue's document an answer
// its settlement weighed and kept.
//
// kept for one release: roll-window-attributes
func answeredCopyWrite(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	whole := askReadableWith(rollWindowAskAttributes(true, ask, copied))
	withheld := askReadableWriteWithheld(ask, copied)
	return func(node *pmdoc.Node) bool {
		if !whole(attributesOf(node)) {
			return false
		}
		return withheld(node)
	}
}

// resolveUnindexedAskBlock writes state="resolved" into node, a readable ask block that is no ask
// yet - no ask row indexes it, or it repeats the id an earlier ask block of its document holds,
// and it is no copy of another document's ask - and reports whether that changed it: the state
// such a block shows while its issue is closed, since the close withdrew every ask of the issue.
// It is the one write of that state. The close's final sweep makes it (WriteIssueAskStates with
// markUnindexed: readIssueAskStateWrites, markRepeatedAskBlocks), and so does a settlement of a
// closed issue's document, which opens no ask for such a block (reconcileAskBlocks). The block
// stays without a row, and a settlement after the issue reopens opens its ask. Once the fleet is
// one build, the close's sweep and settlement write unindexedAskResolution instead, which takes
// every attribute a version can store off the block.
//
// kept for one release: roll-window-attributes
func resolveUnindexedAskBlock(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	if state, _ := view.State(); state == pmdoc.AskStateResolved {
		return false
	}
	view.SetState(pmdoc.AskStateResolved)
	return true
}

// unindexedAskResolution is the write to a readable ask block that is no ask and no copy of one,
// on a closed issue's document, as the fleet stands (twoBuilds): resolveUnindexedAskBlock while
// another build serves, whose pages read the block's state from it, and once the fleet is one
// build none of the seven attributes a version can store (withoutStoredAskAttributes), since a
// block that has no ask row and is no copy keeps none of them (R5); the text routes answer it
// resolved in their asks (textAsks). It reports whether it changed the block. The one-build write
// is R5's and stays; the roll window's branch goes with it.
func unindexedAskResolution(twoBuilds bool) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return resolveUnindexedAskBlock
	}
	return withoutStoredAskAttributes
}

// readableAskBlocks is every ask block of tree settlement reads (parseAskBlock), each id's first
// holder alone: a write addressed by id lands on the first block carrying it (repairLive), and a
// later block repeating it is no ask until settlement stamps it an id of its own. Unlike
// collectAskBlocksForSettlement, a repeated id leaves the rest of the document readable, so a
// browser's paste does not stop an issue from closing.
//
// It returns apart, as repeats, every later holder settlement reads that carries a non-empty id an
// earlier ask block of tree already holds and does not read state="resolved", each with its place
// among tree's ask blocks in document order: the address a write to it takes, which its id is not
// (markRepeatedAskBlocks).
func readableAskBlocks(tree *pmdoc.Node) ([]askBlock, []repeatedAskBlock) {
	var blocks []askBlock
	// kept for one release: roll-window-attributes
	var repeats []repeatedAskBlock
	seen := map[string]struct{}{}
	index := -1
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		index++
		id := node.ID()
		if _, repeated := seen[id]; repeated {
			// kept for one release: roll-window-attributes
			if state, _ := pmdoc.AskOf(node).State(); id != "" && state != pmdoc.AskStateResolved {
				if _, err := parseAskBlock(node); err == nil {
					repeats = append(repeats, repeatedAskBlock{index: index, id: id})
				}
			}
			return true
		}
		seen[id] = struct{}{}
		if block, err := parseAskBlock(node); err == nil {
			blocks = append(blocks, block)
		}
		return true
	})
	return blocks, repeats
}

// repeatedAskBlock is an ask block that repeats the id an earlier ask block of its document holds
// (readableAskBlocks): index is its place among the document's ask blocks in document order, and
// id the id it repeats.
//
// kept for one release: roll-window-attributes
type repeatedAskBlock struct {
	index int
	id    string
}

// markRepeatedAskBlocks writes state="resolved" into each of repeats in live, the tree of the
// document artifactID that readableAskBlocks read them from: into the ask block at the repeat's
// place among live's ask blocks, while that block still carries the id the repeat names and does
// not read resolved already. It returns a BlockRef, under the repeated id, for each block it
// changed. repeats are in document order, as readableAskBlocks returns them. Only the close's
// sweep while another build serves hands it any (readIssueAskStateWrites).
//
// kept for one release: roll-window-attributes
func markRepeatedAskBlocks(live *pmdoc.Node, artifactID string, repeats []repeatedAskBlock) []BlockRef {
	if len(repeats) == 0 {
		return nil
	}
	var marked []BlockRef
	next, index := 0, -1
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		index++
		if index < repeats[next].index {
			return true
		}
		repeat := repeats[next]
		next++
		if id := node.ID(); id == repeat.id && resolveUnindexedAskBlock(node) {
			marked = append(marked, BlockRef{ArtifactID: artifactID, BlockID: repeat.id})
		}
		return next < len(repeats)
	})
	return marked
}

// The bounds on SettleIssueDocuments' retries. Every settlement it runs is one the close of an
// issue waits for before it opens its transaction, and the request that closes the issue waits
// with it, so the retries are few and short: a settlement that stopped short because the room's
// updates had not landed yet, or because the room had to be reloaded at its durable head, settles
// on the next attempt, and one that has not settled in three is not going to settle while a person
// waits on the close. The budget is for the whole issue, not each document. It bounds the waits for
// the rooms' durable appends and whether a retry starts, not a settlement already running, and
// every document gets its first attempt whatever is left of it. The pause is a few times the
// millisecond the room's own waits poll at, long enough for a persistence worker to store the
// update an attempt met.
const (
	issueSettleAttempts   = 3
	issueSettleBudget     = 3 * time.Second
	issueSettleRetryPause = 20 * time.Millisecond
)

// SettleIssueDocuments runs, on the calling goroutine, the settlement each document of issueKey
// owes, as Shutdown's drain does: it waits for the room's durable appends to land, reads whether
// the document owes a settlement, and settles it at its room's current generation, in place of the
// timer armed for it, if one is. Every new ask block the documents hold is then an ask, credited
// to its author as settlement credits one, which the close of an issue withdraws with the rest:
// a settlement after the close opens no ask, and saves a block it finds with none resolved
// (reconcileAskBlocks).
//
// A settlement that stops short (settleOutcome) is run again, up to issueSettleAttempts times for
// each document and within issueSettleBudget for the whole issue, no retry starting once the
// budget is spent (every document still gets its first attempt, as before the retries): a timer's
// settlement would retry it later (followUpSettlement), but the close does not wait for later, and
// a block left unindexed when it commits is no ask it can withdraw with a record. A settlement
// stops short on a room that holds updates its persistence has not stored or made durable yet,
// which the next attempt, after a pause of issueSettleRetryPause, finds stored; on one superseded
// by a write that landed while it ran, which the next attempt settles with that write; and on a
// room whose stored history was replaced under it, which the settlement closes for a reload
// (reloadReplacedRoom) and leaves owing its settlement, so the next attempt warms the room from
// the head and settles every update. A room another envoy-dispatch process's append left behind
// is caught up between the settlement's transactions (catchUpOutside), and that settlement goes on
// in a fresh one. A settlement still short after its last attempt, or once ctx ends or the service
// stops, which no further attempt would get past, is logged and returned, joined with the others:
// the document's pending-settlement row keeps the debt, for the room's next load or the
// resumption (RunSettlementResumption). The budget, the pause and each wait for the appends run
// on the service's clock (Deps.Clock).
//
// It opens a transaction of its own for each settlement, which takes the issue's owner lock, so it
// is refused inside a transaction: a joined context's, or, for a context the pool tracks, any
// (store.ErrNestedAcquire).
func (s *Service) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	if ledgerFrom(ctx).inTransaction() {
		return errSettleJoined
	}
	rooms, err := s.documentRooms(ctx, "the issue's documents", issueDocumentRooms, issueKey)
	if err != nil {
		return err
	}
	deadline := s.clock.Now().Add(issueSettleBudget)
	var failures []error
	for _, room := range rooms {
		var err error
		for attempt := 1; attempt <= issueSettleAttempts && (attempt == 1 || s.clock.Now().Before(deadline)); attempt++ {
			if attempt > 1 && (ctx.Err() != nil || s.stopping.Load()) {
				break
			}
			if err = s.settleOwedNow(ctx, room, deadline); err == nil || attempt == issueSettleAttempts {
				break
			}
			_ = s.clock.Sleep(ctx, min(issueSettleRetryPause, deadline.Sub(s.clock.Now())))
		}
		if err != nil {
			s.log().Warn("dispatch: settle a document of an issue", "issue", issueKey, "room", room, "error", LoggedError(err))
			failures = append(failures, fmt.Errorf("settle document %s: %w", room, err))
		}
	}
	return errors.Join(failures...)
}

// settleOwedNow settles room, when its document owes a settlement, on the calling goroutine, and
// reports why the document still owes one afterwards: the reason a settlement that stopped short
// gives (settleOutcome), whatever stopped it, in place of the retry or re-arming a timer's
// settlement would do (followUpSettlement); or, for one that ended with no reason - among them one
// another write superseded and one the gate refused on a room behind its durable head, which leave
// the debt to the pending-settlement row - that the row still stands. Its caller decides whether to
// run it again (SettleIssueDocuments). It waits for the room's durable appends to land first, but
// not past deadline, so no attempt hangs past its caller's budget waiting for them; the settlement
// itself runs under ctx alone. It takes the settles count of the timer it runs in place of, or one
// of its own, so Shutdown joins it as it would the timer's settlement, and holds the room's state
// across it, so the state the settlement looks up is the one whose generation it runs at.
func (s *Service) settleOwedNow(ctx context.Context, room string, deadline time.Time) error {
	waitCtx, cancel := s.clock.WithDeadline(ctx, deadline)
	err := s.waitForDurableAppends(waitCtx, room)
	cancel()
	if err != nil {
		return fmt.Errorf("wait for the room's appends to become durable: %w", err)
	}
	owes, err := settlementPending(ctx, s.store.Pool, room)
	if err != nil || !owes {
		return err
	}
	state := s.lockState(room)
	if !s.takeSettleTimer(state.settle) && !s.admit(&s.settles) {
		s.unlockState(room, state)
		return ErrServiceUnavailable
	}
	generation := state.roomGeneration
	state.settling++
	s.unlockState(room, state)
	outcome := s.settleRoomWithin(ctx, room, generation, false)
	state.mu.Lock()
	state.settling--
	s.unlockState(room, state)
	s.retireSettlementRoom(room)
	s.settles.Done()
	if outcome.err != nil {
		return outcome.err
	}
	if owes, err = settlementPending(ctx, s.store.Pool, room); err != nil {
		return err
	}
	if owes {
		return errors.New("the document still owes a settlement")
	}
	return nil
}
