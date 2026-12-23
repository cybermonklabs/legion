package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type versionWrite struct {
	named            bool
	summary          *string
	authors          []model.Actor
	capture          *authorCapture
	docUpdateVersion *int64
	// settled is who introduced each credited block of the document as the settlement writing the
	// version read it (askBlockSources), which the version's typed nodes take their authors from
	// (typedSources); nil for a version no settlement writes.
	settled *askBlockSources
	// closedIssue is set by a settlement of a closed issue's document (settlement.issueClosed),
	// and by the version a joined transaction writes as that settlement would (SettleVersion),
	// whose version moves no approval request and carries no approval (writeVersionTx): a move
	// rewrites an open request and appends its ask.edited, a carry appends an artifact.approved in
	// the reviewer's name, each an event that reaches a person, and such a settlement wakes nobody.
	closedIssue bool
	// settlement is set by a settlement's version alone (settlement.commitVersion, and
	// SettleVersion, which writes the version that settlement would), the one version write whose
	// move of the open approval request may keep it waiting on the person (MoveApprovalAsk's
	// bySettlement). A version a route writes - a named version, an edit, a summary edit - moves
	// the request to its agent, whatever text it stores.
	settlement bool
	// keptEditor is set by a settlement's version whose credit is only the editor a settlement on
	// the document's closed issue kept (settlementVersionCredit.kept), to that editor; the
	// version's own actor is then SettlementActor. A request such a version moves from a version
	// before the latest one spans the versions written while the issue was closed, whose move the
	// reopen left to this settlement (FollowClosedIssueVersions), so that move names that editor,
	// as the reopen's own move does (moveApprovalAsk, which takes those versions to hold that
	// editor's text, since no stored version says whose text each added).
	keptEditor *model.Actor
	// steps names the phases of the decisions step whose own write this version is (restoreCase,
	// conversionCase): set by the step's own version write (issueRestore.writeVersion), which
	// hands them to snapshotVersion and which no route reaches, and zero for every other version,
	// which the restore's and the conversion's carry cases do not reach.
	//
	// kept for one release: decisions-step
	steps decisionStepCases
}

// mergeInto copies src into *dst, allocating *dst if it is nil and src holds anything; a nil or
// empty src leaves *dst exactly as it was, nil included.
func mergeInto[K comparable, V any](dst *map[K]V, src map[K]V) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[K]V, len(src))
	}
	maps.Copy(*dst, src)
}

// recoverMutation, deferred around a document mutation, turns its panic into *err and logs it, to
// logger, the mutating service's (logTo), and reports through *panicked that the mutation panicked.
func recoverMutation(logger *slog.Logger, room string, err *error, panicked *bool) {
	if recovered := recover(); recovered != nil {
		*panicked = true
		*err = fmt.Errorf("document mutation panicked: %v\n%s", recovered, debug.Stack())
		logTo(logger).Error("dispatch: document mutation panicked", "room", room, "error", *err)
	}
}

// capRebuildKind says which write a liveOperation is where that write may store a fresh history of
// the document in place of being refused for the live state it leaves past the decode cap
// (recordLiveOperation, rebuildUpload): the two writes whose result is the document itself, an
// upload's whole replacement of it and an edit's batch.
type capRebuildKind uint8

const (
	// capRebuildNone is every other write - a mark, an ask's lifecycle, a margin record - which the
	// decode cap refuses, unless it is the decisions step's own write (liveOperation.decisionsStep).
	capRebuildNone capRebuildKind = iota
	// capRebuildUpload is ReplaceText's write.
	capRebuildUpload
	// capRebuildEdit is an edit batch's write (ApplyOps, applyOpsUnconditional).
	capRebuildEdit
)

// liveOperation is one operation of a joined transaction's write to a document: the transaction
// it appends in, the write it belongs to (liveWrite), the document its speculation runs on, the
// update that speculation made, and whether it recorded it. applyLive and applyMargin each open
// one (openLiveOperation), run its change inside one speculation (change) and record what it
// leaves (recordLiveOperation), so the refusals both meet run in one order, and the append and
// the record exist once.
type liveOperation struct {
	tx    pgx.Tx
	write *liveWrite
	// doc is the document this operation speculates on: the room's own document for a warm
	// write, the private document a cold write decoded from the store (speculationDocument).
	// The speculation restores it byte for byte, so the operation leaves it as it found it.
	doc *crdt.Doc
	// read is what the write's read of the room found of it (liveWrite.forkRead), copied when
	// the operation opens: a later read in the same operation (a joined read's) must not pair
	// this operation's rendering with another read's mark (publishedRendering). The read point's
	// pending-delete flag is read inside the write's first speculation, which runs after the
	// operation opens, so change completes the copy with it while the room point still stands.
	read forkReadMark
	// spec is what this operation's speculation read of the document it ran on: the state
	// vector once the change had run, its clock sum and the struct count the decode refusal
	// weighs (speculation, refuseUndecodable).
	spec speculation
	// state is the Yjs state the operation's change left, read in that speculation: the state its
	// recorded rendering is the rendering of (liveWrite.versionState).
	state    *versionState
	updates  [][]byte
	recorded bool
	// touched is what this operation did to the document's own blocks, read from its batch or
	// from the trees it started from and left (touchedTopLevel). The guard of a write that no
	// longer runs on the room's own document weighs it against the room's commits since the
	// read point (refuseStoredStateConflict), and recording the operation folds it into the
	// write's own record of the blocks its version holds its text of (liveWrite.foldTouched).
	touched operationTouch
	// panicked is whether the operation's change panicked (change), which abandon drops the
	// write's rendering for whatever updates holds.
	panicked bool
	// capRebuild is the kind of write the operation is where it may store a fresh history of the
	// document instead of being refused for the live state it leaves past the decode cap
	// (liveWriteOptions.capRebuild, rebuildUpload): an upload (ReplaceText) or an edit's batch.
	capRebuild capRebuildKind
	// decisionsStep gives only issueRestore's own writes the upload's rebuild permission
	// (applyDecisionsStep), never an ordinary live write, whatever actor it names.
	//
	// kept for one release: decisions-step
	decisionsStep bool
	// logger is the logger of the service that opened the operation (Service.logger), which a
	// panic of its change is logged to (recoverMutation).
	logger *slog.Logger
}

// openLiveOperation opens an operation on artifactID's document inside the transaction the
// context's ledger joined. It refuses a document the service is shutting down
// (ErrServiceUnavailable) and a context Join did not return (errUnjoined), then takes the
// transaction's write (joinLiveWrite) and the document its operation runs on (writeDocument).
// The caller defers the operation's abandon once it is open.
func (s *Service) openLiveOperation(ctx context.Context, artifactID string) (liveOperation, error) {
	if s.shuttingDown(artifactID) {
		return liveOperation{}, ErrServiceUnavailable
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return liveOperation{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	write, err := s.joinLiveWrite(ctx, ledger, artifactID)
	if err != nil {
		return liveOperation{}, err
	}
	doc, err := s.writeDocument(ctx, write)
	if err != nil {
		return liveOperation{}, err
	}
	// writeDocument answered the document this operation runs on: the room's own while no
	// commit has landed since the write's read point, and the write's stored state otherwise
	// (operationDocument). A commit that lands after this answer and before the operation's
	// speculation sends the operation to the stored state there (speculateWrite).
	// Each operation starts holding no result of its own: what the batch of the operation
	// before it computed is that operation's and never this one's (keepBatchResult,
	// operationRendering).
	write.keepBatchResult(nil)
	return liveOperation{tx: tx, write: write, doc: doc, read: write.forkRead, logger: s.logger}, nil
}

// abandon, deferred once the operation is open, undoes what an operation that changed the write's
// state but does not reach its record leaves on it: the state holds changes its transaction never
// recorded, so the rendering of it goes, and the write records where the operation
// abandoned its change (abandoned). An operation that made no update
// and did not panic changed nothing, since ygo emits an update only for a transaction that
// changes the document, so nothing is abandoned. One whose change panicked always is: ygo emits a
// panicking transaction's update, except when its phase 2 fails before handing the update on
// (buildPhase2, or a type observer it fires first), which leaves the write's state holding a
// change no update carries, so its updates cannot say what it left. What becomes of the
// rendering a joined read would take (liveWrite.rendering) is the abandon rule's: it stands
// where the write's recorded updates still describe it, and goes with the read point's where
// that read point held pending work the rebuild replays (abandoned).
func (op *liveOperation) abandon() {
	if !op.panicked && (op.recorded || len(op.updates) == 0) {
		return
	}
	// A stamp this failed operation ran (stampSparseAskBlockIDs, registerStampedAskBlocks) staged its
	// renamed ids and any carried-forward authors on these before refusal - a later operation of
	// the same transaction must not inherit them as its own.
	op.write.addedAskBlockIDs, op.write.renamedAskBlockIDs, op.write.carriedAskAuthors = nil, nil, nil
	op.write.abandoned(op.panicked)
}

// change runs mutate inside this operation's one speculation (speculateOperation), which leaves
// the document it ran on byte for byte as it found it and answers the update the change made:
// the update the record appends, the state vector and struct count the refusals read, and the
// Yjs state the change left (versionStateIn), which a version of the operation's rendering
// records. A panic in mutate is the operation's error (recoverMutation), and marks the operation
// panicked; the speculation restores the document before the panic leaves it, so nothing of the
// change stands anywhere. The speculation runs on the document openLiveOperation chose unless the
// room committed past the read point since (speculateWrite), and the operation then runs on the
// one chosen again.
func (op *liveOperation) change(ctx context.Context, s *Service, mutate func(txn *crdt.Transaction) error) (err error) {
	defer recoverMutation(op.logger, op.write.artifactID, &err, &op.panicked)
	var state *versionState
	doc, update, read, err := s.speculateWrite(ctx, op.write, op.doc, func(txn *crdt.Transaction) error {
		if err := mutate(txn); err != nil {
			return err
		}
		// The hook a test raises a panic in, once the change has run and before anything else
		// reads what the speculation left (SetAfterSpeculativeMutationForTest). It runs for an
		// operation's own change alone, never for a read made in a speculation of its own.
		if hook := s.afterSpeculativeMutation.Load(); hook != nil && *hook != nil {
			(*hook)()
		}
		state = versionStateIn(txn)
		return nil
	})
	if err != nil {
		return err
	}
	op.doc = doc
	op.spec = read
	op.state = state
	// The mark the operation opened with was copied before the write's first speculation, which
	// is where the read point's pending-delete flag is read (speculateOperation): a first
	// operation's copy holds that flag unset, and the room's commit note leads its proof with
	// it (roomRendering.publishedOn). The write's mark is taken again here, where that
	// speculation has run, and only while it still names the room point this operation opened
	// at: a read point that moved belongs to another operation's rendering.
	if op.read.roomPoint == op.write.forkRead.roomPoint {
		op.read = op.write.forkRead
	}
	if update != nil {
		op.updates = append(op.updates, update)
	}
	return nil
}

// recordLiveOperation records op, a change its caller has weighed, inside its transaction:
// rendered is the fork's tree as the change left it with that tree's rendering, and contentChanged
// whether the change moved the rendered markdown, the class its update is appended with. It
// refuses a live state ygo could not decode (refuseUndecodable), stores the room's updates the
// write's read point holds ahead of its own (Ledger.flushThrough), appends the update, refuses a
// write whose room failed before that append, keeps the rendering on the transaction's write for a
// version it writes later, and refreshes the document's anchors against the tree in the same
// transaction (writeVersionTx). An upload or an edit (liveOperation.capRebuild), or a write of the
// decisions step (applyDecisionsStep), whose live state refuseUndecodable refuses is stored as a
// fresh history in place of the append, unless a room of the document may be open (rebuildUpload).
// Only once all of that is done is op recorded, so a refusal anywhere in it leaves abandon to drop
// the fork and the rendering. rendering is recorded beside the update, index for index
// (liveWrite.renderings), so the two cannot fall out of step: it is what the room's commit note
// may take in place of rendering the room after the update (publishedRendering), the zero value
// for a fork read cold and for a margin write.
func (s *Service) recordLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, rendered renderedTree, contentChanged bool, rendering publishedRendering) error {
	// Every write is refused when the live state it leaves could not be decoded, the one check
	// that decodes a whole second copy of the document, except an upload, an edit or the decisions
	// step's own write, which rebuilds where nothing may hold its room (rebuildUpload) or is refused.
	// The caller has let go of whatever tree it held from before the change, so the decode runs
	// beside the document and the tree the change left, not a third tree.
	var update []byte
	var version persistence.Version
	if refusal := refuseUndecodable(op.spec); refusal != nil {
		// kept for one release: decisions-step
		if op.capRebuild == capRebuildNone && !op.decisionsStep {
			return refusal
		}
		var err error
		if update, version, err = s.rebuildUpload(ctx, op, rendered.tree); err != nil {
			return err
		}
		// The stored history is now the seed of the rendered tree, which the write's private
		// document holds alone, so that seed's state is the one the rendering is of.
		op.state = versionStateOf(op.doc)
	} else {
		var err error
		if update, err = mergeUpdates(op.updates); err != nil {
			return err
		}
		// The room's updates the fork holds and the store does not go first, in the room's order,
		// so this update follows in the store the state it was made on (Ledger.flushThrough). A
		// second operation of the transaction stores nothing more: the read point never moves.
		if err := ledgerFrom(ctx).flushThrough(ctx, op.tx, op.write.artifactID, op.write.point); err != nil {
			return fmt.Errorf("store the room's updates ahead of a live document write: %w", err)
		}
		if version, err = s.persistence.AppendUpdateTx(ctx, op.tx, op.write.artifactID, update, contentChanged); err != nil {
			return fmt.Errorf("append transactional live document update: %w", err)
		}
	}
	if len(op.write.versions) == 0 {
		s.hooks.parkLiveWrite(s.logger, op.write.artifactID, PauseAfterFirstAppend)
	}
	// The transaction holds the document's advisory lock from its read to its end, so no eviction
	// of the room can finish before then, and a later reload holds the write. A room that failed
	// before it may already have reloaded without the write, beyond the writer slot, which is on
	// the failed room: the write cannot reach it coherently, so it fails - before it records the
	// rendering below, which a refused write must not leave behind.
	if err := op.write.state.failure(); err != nil {
		// The 503 this becomes is the only other trace of a room that stays failed, so the
		// refusal names the room and the cause here too (see awaitRoomRecovery).
		s.log().Warn("dispatch: refuse a joined write on a failed document room",
			"room", op.write.artifactID, "error", LoggedError(err))
		return err
	}
	// The rendering is the document as the transaction now sees it, so a version it writes later
	// snapshots this tree rather than walking and rendering the document again
	// (captureLiveTextAndAuthors), and a later margin write records it again (applyMargin). Only
	// the transaction's next operation moves the fork, and it records its own, and splices its
	// blocks into the layout this one leaves (spliceInto).
	op.write.tree, op.write.markdown, op.write.offsets, op.write.layout, op.write.token = rendered.tree, rendered.markdown, rendered.offsets, rendered.layout, rendered.token
	op.write.versionState = op.state
	op.write.noRenderingCause = ""
	// The update joins the write's own before the version write runs, so every step of that
	// write that reads the write's state - the anchor refresh, which streams the document with
	// the write's updates as priors where the tree it is given holds a block no edit read
	// (anchorMarks) - sees the change this operation just made. A failure below fails the
	// transaction, so nothing of it is stored.
	op.write.updates = append(op.write.updates, update)
	if _, err := s.writeVersionTx(ctx, op.tx, op.write.artifactID, rendered, actor, nil); err != nil {
		return fmt.Errorf("refresh transactional document anchors: %w", err)
	}
	op.write.anchorsTree = rendered.tree
	op.write.versions = append(op.write.versions, version)
	op.write.renderings = append(op.write.renderings, rendering)
	// The blocks this operation changed are the write's own from here on: its version renders
	// them from the write's state and no later commit of the room can be read into them
	// (refuseStoredStateConflict). The state vector the speculation read is the write's state
	// vector now, the one its decode check weighs and its version is made on
	// (ReadPointClockForTest).
	op.write.foldTouched(op.touched)
	op.write.spec = op.spec
	op.recorded = true
	return nil
}

// applyLiveWriting runs a mutation that may return its resulting tree through applyLiveOperation.
func (s *Service) applyLiveWriting(ctx context.Context, artifactID string, actor model.Actor, mutate liveMutation) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, mutate, nil)
}

// applyLive is applyLiveWriting for a mutation that answers no tree: the operation reads the
// document back inside the same speculation. The callback receives only the transaction, not a
// document handle. The speculation already holds the document's lock, so its callback must use
// transaction-scoped reads and writes (txn.GetXmlFragment, rewriteInTransaction).
func (s *Service) applyLive(ctx context.Context, artifactID string, actor model.Actor, mutate func(txn *crdt.Transaction, current pmdoc.ValidDocument) error) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		return pmdoc.ValidDocument{}, mutate(txn, current)
	}, nil)
}

// liveBatch is what an agent edit's batch writes inside one speculation. It takes no tree to
// start from - the operation reads none for it - and answers the sparse document the batch
// started from, the document it left, and the anchor-mark sums of the two, read by the token
// passes rather than by a walk of trees whose untouched blocks hold no mark (anchorWatch).
type liveBatch func(txn *crdt.Transaction) (before, after pmdoc.ValidDocument, anchors anchorWatch, touched operationTouch, err error)

// liveMutation is what one live operation writes. It runs inside that operation's one
// speculation (speculateOperation), so it takes the speculation's transaction in place of a
// fork: every read it makes of the document takes no lock, since the speculation holds the
// document's write lock, and every write it makes is rolled back when the speculation ends, the
// update it made having been taken out of it.
//
// current is the document's whole tree as the operation found it, read inside that same
// speculation and owned, which applyLiveOperation reads anyway to weigh the write against: every
// mutation starts from it rather than reading the document again, and so holds no third copy of
// a heavy document. It is the zero document where the tree is outside the schema, where the
// mutation's own repair is the answer.
// The callback must not mutate current: the operation compares it with the resulting tree.
// Tree edits return path copies instead.
//
// It answers the tree it left, where it built one - the batch's result, the upload's
// replacement - which the operation takes in place of reading the document again, and the zero
// document where it built none, which the operation reads back inside the same speculation.
type liveMutation func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error)

// liveWriteOptions is what an operation takes beyond its mutation.
type liveWriteOptions struct {
	// rendered is an upload's supplied rendering, used only if it still describes the result.
	rendered *renderedTree
	// capRebuild permits an upload's or an edit batch's write to rebuild a history beyond the
	// decode cap when no room may be open (rebuildUpload); capRebuildNone for every other write.
	capRebuild capRebuildKind
	// decisionsStep grants the decisions step's own writes the same rebuild permission.
	// kept for one release: decisions-step
	decisionsStep bool
	// refuse holds the batch's dropped asks and stored-text judgement. Current callers
	// prevalidate table deletions separately, leaving its table-anchor collector empty.
	refuse *batchWrite
}

// applyLiveOperation runs one mutation or sparse edit batch inside a speculation and credits
// actor with its changes. Caller document writes run here except margin records (applyMargin).
// Both paths use openLiveOperation and recordLiveOperation, so each requires a joined
// transaction and checks growth and decodability before appending an update.
//
// A mutation receives the speculation's transaction and its owned starting tree (liveMutation);
// a sparse batch reads only its touched blocks (liveBatch). Callbacks use transaction-scoped
// reads and writes because the speculation holds the document's lock. The speculation restores
// the document before returning its update, and only Ledger.Commit publishes a recorded write
// to the room, browser or version authors. Producing no update returns websocket.ErrNoChanges;
// a room that fails before the append returns ErrServiceUnavailable.
//
// The result is checked for growth (refuseGrowth), CI check rules (refuseCICheckText,
// refuseCICheckBlocks), block pointers (refuseBlockPointers) and readings before it is recorded.
// Margin writes leave those parts unchanged and take only their margin growth bound.
// An upload may supply a rendering through opts.rendered; operationRendering uses it only while
// exact, otherwise rendering the resulting tree, including any anchors the upload carried over.
// opts.capRebuild and opts.decisionsStep may permit rebuilding an oversized history (rebuildUpload).
// A change refused for where an insert or a move lands names an anchor the identical change is
// taken at, once that change passes the checks below (qualifyPlacementRetries).
//
// The starting rendering is taken from the preceding operation or the read point
// (liveWrite.pointRendering) when known exact, and otherwise rendered on demand. The result's
// rendering comes from spliceWritten or a whole render. These renderings describe immutable
// states; abandon discards any rendering its recorded updates no longer vouch for.
func (s *Service) applyLiveOperation(ctx context.Context, artifactID string, actor model.Actor, opts liveWriteOptions, mutate liveMutation, batch liveBatch) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	op.capRebuild = opts.capRebuild
	// kept for one release: decisions-step
	op.decisionsStep = opts.decisionsStep
	write := op.write
	// An agent edit's batch takes its verdicts over the whole document from the totals a stored
	// version holds of the rendering it starts from, read here, before the speculation, so no
	// block it does not touch is measured for them (version_totals.go). The batch's copy of the
	// layout and the totals it read serve this operation alone, and a write outlives its
	// operations, so both are let go when the operation ends: the copy holds the record of every
	// block an owed measure read.
	write.batchLayout = nil
	defer func() { write.batchLayout, write.totals = nil, nil }()
	// A failed read of the totals is answered after the batch, so the batch's own refusal or failed
	// read comes first, as it did before versions stored totals; the batch then runs as one whose
	// version stored none, and nothing of it commits either way.
	var totalsErr error
	if batch != nil {
		totalsErr = loadHeldTotals(ctx, artifactID, write)
	}
	// The two trees the operation reads, both inside its one speculation and both owned: before,
	// the tree it started from, and tree, the tree its change left - the one the change answered
	// with, and a read of its own only where the change answered with none.
	//
	// A tree outside the Proof schema - the reader refuses it, or only the renderer does - is the
	// document's own refusal (OutsideSchemaError), which every schema refusal this operation
	// meets is then answered with, unless the operation repairs it. One holding an element this
	// build does not know (NewerContentError) is refused here, as any other error is: no
	// operation of this build repairs it, since a repair would delete what a newer build wrote.
	var before, tree pmdoc.ValidDocument
	var startErr error
	// An agent edit's batch reads no whole tree: it answers the sparse document it started from,
	// the document it left and the anchor sums its token passes read (liveBatch), so the two
	// reads below are never made for it.
	var anchors anchorWatch
	// touched is what the operation did to the document's own blocks, kept on the operation for
	// the guard of a write that no longer runs on the room's own document
	// (refuseStoredStateConflict) and for the write's own record of the blocks its version holds
	// its text of (liveWrite.foldTouched).
	var touched operationTouch
	mutateErr := op.change(ctx, s, func(txn *crdt.Transaction) error {
		if batch != nil {
			start, left, watch, wrote, err := batch(txn)
			if err != nil {
				// A refused batch answers the document it started from where it read one, which a
				// placement refusal's trials are judged against (qualifyPlacementRetries).
				before = start
				return err
			}
			before, tree, anchors, touched = start, left, watch, wrote
			return nil
		}
		before, startErr = s.readOperationTree(txn)
		if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
			return startErr
		}
		left, err := mutate(txn, before)
		if err != nil {
			return err
		}
		if left.Node() == nil {
			// A change that answered with no tree of its own: the document is read back inside
			// the same speculation, which is the second read such an operation makes.
			if left, err = s.readOperationTree(txn); err != nil {
				return err
			}
		}
		tree = left
		return nil
	})
	if mutateErr == nil && totalsErr != nil {
		return totalsErr
	}
	if batch != nil && mutateErr != nil && write.tree == nil && write.pointRendering == nil {
		// A failed sparse batch may not have returned its input tree. With no
		// trusted rendering, classify the restored input rather than a nil tree.
		// A known rendering already proves the input was readable.
		doc, _, _, err := s.speculateWrite(ctx, write, op.doc, func(txn *crdt.Transaction) error {
			done := wholeRenderAt("ReadInTransaction", wholeCauseNoRendering)
			before, startErr = s.readOperationTree(txn)
			done()
			return nil
		})
		if err != nil {
			return err
		}
		op.doc = doc
		if startErr != nil {
			// An edit batch cannot repair content the input reader refuses.
			return startErr
		}
	}
	// Any recorded table-anchor refusal must precede later batch errors, before append or
	// publish. Current callers collect those checks in prevalidateLiveOperations, not this list.
	if refusal := opts.refuse; refusal != nil {
		for _, check := range refusal.tableChecks {
			if err := s.rejectLiveTableAnchors(ctx, artifactID, check.snapshot.axis, check.snapshot.index, check.marks); err != nil {
				return stampOperation(check.operation, err)
			}
		}
		if len(refusal.dropped) > 0 {
			if err := s.refuseBatchDroppedAskBlocks(ctx, artifactID, refusal.dropped, refusal.dropAfter, refusal.by, true); err != nil {
				return err
			}
		}
	}
	// What the operation did to the document's own blocks: the batch's own answer, and for every
	// other write the difference between the tree it started from and the one it left. A later
	// operation of a write that no longer runs on the room's own document is released where a
	// commit since the read point changed a block the write's version holds its own text of, or
	// changed the document's own blocks where the write changes them too. Nothing of a
	// released write commits.
	if mutateErr == nil {
		if batch == nil {
			touched = touchedTopLevel(before.Node(), tree.Node())
		}
		op.touched = touched
		if err := s.refuseStoredStateConflict(write, touched); err != nil {
			return err
		}
	}
	// The rendering of the document the operation started from is taken only when something
	// needs it: a failure to classify, or the content comparison of a write that changed the
	// document. It is often known without rendering anything - the rendering the operation
	// before it left, else the read point's own (liveWrite.pointRendering, readFork says when
	// that is exact) - and is then picked up here, beside a readable tree alone, since one the
	// reader refuses is the refusal whatever else is known. The path it took is counted once,
	// when it is first needed (renderPathCounts).
	if write.readTree == nil && startErr == nil && len(write.updates) == 0 {
		write.readTree = before.Node()
	}
	var beforeMarkdown string
	var beforeLayout *pmdoc.Layout
	var beforeKnown bool
	var knownPath *atomic.Uint64
	if startErr == nil {
		switch {
		case write.tree != nil:
			beforeMarkdown, beforeLayout, beforeKnown, knownPath = write.markdown, write.layout, true, &s.renderPaths.beforeFromWrite
		case write.pointRendering != nil:
			beforeMarkdown, beforeLayout, beforeKnown, knownPath = write.pointRendering.markdown, write.pointRendering.layout, true, &s.renderPaths.beforeFromRoom
		}
		// The batch's own copy of that layout holds the totals of its blocks and the blocks it
		// measured, so the growth weigh and the stored verdict read no block it did not touch.
		beforeLayout = beforeLayoutOf(write, beforeLayout)
	}
	rendered := startErr != nil
	start := func() error {
		if !rendered {
			if beforeKnown {
				knownPath.Add(1)
			} else {
				// The render of the document the write started from, which for a cold write is
				// the render of what its load decoded (liveWrite.loadCause).
				done := wholeRenderAt("documentMarkdownValid", write.loadCause())
				beforeMarkdown, startErr = documentMarkdownValid(before)
				done()
				s.renderPaths.beforeRendered.Add(1)
			}
			rendered = true
		}
		return startErr
	}
	if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
		return startErr
	}
	// What says the write changed the document is its update: ygo emits one only for a
	// transaction that adds or deletes something (speculateOperation).
	if mutateErr != nil {
		return joinedSchemaError(s.qualifyPlacementRetries(ctx, op.tx, artifactID, before.Node(), opts.refuse, actor, func() (string, error) {
			err := start()
			return beforeMarkdown, err
		}, func() (*crdt.Doc, error) { return s.writeStateDocument(write) }, mutateErr), start)
	}
	// A write whose transactions changed nothing made no update and writes nothing. Appended, an
	// empty update would refresh the anchors and mark the document owing a settlement again
	// (updateOwedStatement): a settlement with nothing to save, and a document the repair's next
	// pass over a closed issue would sweep again while it still owed that settlement.
	if len(op.updates) == 0 {
		return websocket.ErrNoChanges
	}
	// The rendering of the document this operation left: the one its own change spliced into the
	// rendering the write held (spliceWritten), and a render of the whole document where it made
	// none, counted with the cause its splice declined for. Only a warm operation's layout is
	// ever taken (publishedRendering below). token is the document token the operation's batch
	// already encoded of this tree, "" where it encoded none.
	markdown, offsets, layout, token, err := s.operationRendering(&op, opts.rendered, tree)
	if err != nil {
		return joinedSchemaError(err, start)
	}
	// A write over a tree outside the Proof schema that leaves it readable is a repair, so it
	// necessarily changes the content a version stores, and what it leaves is weighed as a new
	// document's rendering is (SeedText): against nothing, with no anchor marks before it and no
	// typed-block state to be the only change. Other writes compare the markdown before and after,
	// the measure the room's commit note classifies a live update by (roomRendering.note): a
	// write that leaves the rendered markdown alone - an anchor mark, an attribute no rendering
	// carries - changes nothing a version stores.
	contentChanged, weighedFrom := true, (*pmdoc.Node)(nil)
	err = start()
	if err != nil && !errors.Is(err, ErrDocOutsideSchema) {
		return err
	}
	if touched.repaired {
		// The batch's stamp gave a typed block the id it lacked, so a whole read of the document
		// it started from answers that document as outside the schema: its write is weighed
		// against nothing, as above.
		beforeMarkdown, beforeLayout = "", nil
	}
	unchanged := beforeMarkdown == markdown
	if unchanged {
		// One string retained, not two equal ones: the write's rendering and the one it was
		// compared with.
		markdown = beforeMarkdown
	}
	if err == nil && !touched.repaired {
		contentChanged, weighedFrom = !unchanged, before.Node()
	}
	// The ask blocks the write added are read off the tree before it now, so that tree is done
	// with ahead of the decode check the record runs.
	var added map[string]struct{}
	if contentChanged {
		added = addedAskBlockIDs(before.Node(), tree.Node())
	}
	// The growth weigh, the judgement of the text the write stores and the refusals of what it
	// introduces (refuseWrittenTree), the same checks a placement trial's write is held to. An
	// agent edit's batch weighs its anchor marks by the sums its token passes read, and every
	// other write by the trees on either side of it.
	weighed := anchors
	if batch == nil {
		weighed = anchorWatch{before: weighedFrom, after: tree.Node()}
	}
	excused, err := s.refuseWrittenTree(ctx, op.tx, artifactID, growth{before: beforeMarkdown, after: markdown, beforeLayout: beforeLayout, afterLayout: layout, unchanged: unchanged, margin: nil, anchors: weighed, serverState: func() bool {
		return weighedFrom != nil && tree.Node().EqualOutsideServerState(weighedFrom)
	}}, weighedFrom, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets, layout: layout}, opts.refuse)
	if err != nil {
		return err
	}
	// The tree before the write has served every use it has, so it is let go before the record's
	// decode check.
	before, weighedFrom = pmdoc.ValidDocument{}, nil
	if batch != nil {
		// Batch locators and comparisons needed the input indexes. From here the
		// tree describes the state the write left, which later block reads use.
		pmdoc.RebaseSparseDocument(tree.Node())
	}
	// The commit note takes the rendering only when the room's published state matches the
	// state vector this operation read inside its speculation.
	var rendering publishedRendering
	if op.read.warm() {
		rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(markdown, offsets, layout), forkVector: op.spec.forkVector}
	}
	if err := s.recordLiveOperation(ctx, &op, actor, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets, layout: layout, token: token}, contentChanged, rendering); err != nil {
		return err
	}
	// Only a write the record step took logs its excused blocks; one it refuses logs none.
	s.logExcusedBlocks(artifactID, excused)
	// A server lifecycle write (withLifecycleWrite) is no edit of the document: it credits no
	// pending author and leaves the document's latest edit source as it was.
	if contentChanged && !isLifecycleWrite(ctx) {
		s.creditLiveWrite(op.write, actor)
		maps.DeleteFunc(added, func(id string, _ struct{}) bool {
			_, excluded := op.write.renamedAskBlockIDs[id]
			return excluded
		})
		mergeInto(&op.write.addedAskBlockIDs, added)
	}
	return nil
}

// operationRendering takes the sparse batch's rendering, or records a whole-render decline.
func (s *Service) operationRendering(op *liveOperation, upload *renderedTree, tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, string, error) {
	s.renderWholeForTest("writtenRendering", tree)
	batch := op.write.takeBatchResult(tree.Node())
	if batch.rendered != nil {
		return batch.rendered.markdown, batch.rendered.offsets, batch.rendered.layout, batch.token, nil
	}
	done := wholeRenderAt("writtenRendering", batch.cause)
	defer done()
	markdown, offsets, layout, err := writtenRendering(upload, op.read.warm(), tree)
	return markdown, offsets, layout, batch.token, err
}

// refuseWrittenTree keeps advice and final writes on the same rendering, stored-text and
// introduced-block checks. prior is the tree before the write, nil where it was outside the
// schema, which every introduced pointer, check block and reading is weighed against. Trials omit
// the growth watches: edit batches update only the XML fragment, not the margin's marks map;
// uploadedInput strips caller anchor marks, replacements retain only existing covering anchors,
// and moves keep the marked nodes. No batch operation adds an anchor id or author for anchorWatch
// to weigh.
func (s *Service) refuseWrittenTree(ctx context.Context, tx pgx.Tx, artifactID string, g growth, prior *pmdoc.Node, written renderedTree, judge *batchWrite) ([]pmdoc.StoredMisread, error) {
	if err := refuseGrowth(g); err != nil {
		return nil, err
	}
	var excused []pmdoc.StoredMisread
	if judge != nil && !g.unchanged {
		var err error
		excused, err = judge.judgeStored(prior != nil, g.beforeLayout, g.afterLayout, g.before, written.tree, written.markdown)
		if err != nil {
			return nil, err
		}
	}
	checks := checkBlockNodes(written.tree)
	introduced := introducedCIChecks(checks, prior)
	if err := refuseCICheckText(introduced); err != nil {
		return nil, err
	}
	if err := refuseCheckBranches(checks, prior); err != nil {
		return nil, err
	}
	if err := refuseBlockPointers(ctx, tx, artifactID, written.tree, prior, written.offsets); err != nil {
		return nil, err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introduced); err != nil {
		return nil, err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, written.tree, prior); err != nil {
		return nil, err
	}
	return excused, nil
}

// qualifyPlacementRetries admits each operation/tree trial against the same transaction and
// original tree as the final write, so placement cannot hide an earlier or later batch refusal.
// It returns the original error to preserve its wrappers and operation index. before is the tree
// the request started from. Where it holds a block with no id the document keeps, or an id two
// blocks share (pmdoc.BlockIDRepairCount), the retry's write stamps fresh ids before its batch runs
// (stampSparseAskBlockIDs), on a tree no trial ran on: a tried refusal then names no anchor and gives
// ErrUnkeptBlockIDs as each anchor's cause, before any store read. A missing before is answered the
// same way, as a guard: no batch runs on a tree the reader refuses. Otherwise the stamp mints
// nothing, and before is the tree each trial ran on. fork is the request's copy of the live
// document, a clone of which the writer writes each passing trial over (refuseUnwritableRetry).
// Where previous finds the document outside the schema, a write at any anchor is a repair, so each
// trial is judged as applyLiveOperation judges one: against no previous text and no prior tree.
//
// It judges what each trial writes, never the decode cap of the live state that write would leave:
// a retry past the cap is an edit, which rebuilds the document's history (rebuildUpload). It
// reserves nothing either: it writes and publishes nothing, locks no room and asks no other
// process, so a named anchor says the retry is taken as content, not that its rebuild will find no
// room open. The retry's own write still refuses that rebuild where a room of the document may be
// open (holdRoomForRebuild).
func (s *Service) qualifyPlacementRetries(ctx context.Context, tx pgx.Tx, artifactID string, before *pmdoc.Node, write *batchWrite, actor model.Actor, previous func() (string, error), fork func() (*crdt.Doc, error), err error) error {
	var refusal *ErrInsertDoesNotFit
	if !errors.As(err, &refusal) {
		return err
	}
	if refusal.tried && (before == nil || pmdoc.BlockIDRepairCount(before) > 0) {
		unkept := &ErrUnkeptBlockIDs{}
		refusal.aheadRetry, refusal.outsideRetry = nil, nil
		refusal.AheadRefused, refusal.OutsideRefused = unkept, unkept
		return err
	}
	var beforeMarkdown string
	var outside error
	prior := before
	rendered := false
	for _, candidate := range []struct {
		retry **placementRetry
		cause *error
	}{
		{retry: &refusal.aheadRetry, cause: &refusal.AheadRefused},
		{retry: &refusal.outsideRetry, cause: &refusal.OutsideRefused},
	} {
		retry := *candidate.retry
		*candidate.retry = nil
		if retry == nil {
			continue
		}
		qualify := func() error {
			var precondition *model.EditPrecondition
			if write != nil {
				precondition = write.precondition
			}
			if hasTableAnchorMutation(retry.ops) {
				_, checkErr := runBatch(newBatchTree(retry.batch.beforeTree), retry.ops, func(current *batchTree, operation model.EditOp) error {
					if precondition == nil {
						return s.validateTableEditAnchors(ctx, artifactID, current, operation)
					}
					_, _, checkErr := s.prevalidateTableEditAnchor(ctx, artifactID, current, operation)
					return checkErr
				}, retry.batch.before, nil)
				if checkErr != nil {
					return checkErr
				}
			}
			if precondition != nil {
				if _, checkErr := checkEditPrecondition(before, *precondition); checkErr != nil {
					return checkErr
				}
				if _, checkErr := requirePreconditionCoverage(newBatchTree(retry.batch.beforeTree), retry.ops, *precondition, retry.batch.before); checkErr != nil {
					return checkErr
				}
			}
			if dropped := droppedAskBlocks(retry.batch.beforeTree, retry.batch.tree); len(dropped) > 0 {
				if checkErr := s.refuseBatchDroppedAskBlocks(ctx, artifactID, dropped, retry.batch.tree, dropperOf(ctx, actor), false); checkErr != nil {
					return checkErr
				}
			}
			if !rendered {
				var renderErr error
				beforeMarkdown, renderErr = previous()
				if errors.Is(renderErr, ErrDocOutsideSchema) {
					beforeMarkdown, prior, outside = "", nil, renderErr
				} else if renderErr != nil {
					return renderErr
				}
				rendered = true
			}
			markdown, offsets, renderErr := documentMarkdownValidWithOffsets(retry.valid)
			if renderErr != nil {
				// What applyLiveOperation answers for a tree it cannot render (joinedSchemaError):
				// a schema refusal is this anchor's cause, and any other error is the request's.
				return joinedSchemaError(renderErr, func() error { return outside })
			}
			judge := batchWrite{ops: retry.ops, batch: retry.batch, valid: retry.valid}
			if _, checkErr := s.refuseWrittenTree(ctx, tx, artifactID, growth{
				before: beforeMarkdown, after: markdown, unchanged: beforeMarkdown == markdown,
				anchors:     anchorWatch{before: prior},
				serverState: func() bool { return prior != nil && retry.valid.Node().EqualOutsideServerState(prior) },
			}, prior, renderedTree{tree: retry.valid.Node(), markdown: markdown, offsets: offsets}, &judge); checkErr != nil {
				return checkErr
			}
			live, forkErr := fork()
			if forkErr != nil {
				return forkErr
			}
			return refuseUnwritableRetry(live, retry.valid, retry.batch.beforeTree)
		}
		if checkErr := qualify(); checkErr != nil {
			var invalidAsk *ErrInvalidAskBlock
			var invalidPrecondition *ErrInvalidPrecondition
			var failedPrecondition *ErrPreconditionFailed
			var answeredAsk *ErrAnsweredAskKept
			if !isEditRefusal(checkErr) && !errors.Is(checkErr, pmdoc.ErrBlockPointer) && !errors.Is(checkErr, ErrDocSchema) &&
				!errors.As(checkErr, &invalidAsk) && !errors.As(checkErr, &invalidPrecondition) &&
				!errors.As(checkErr, &failedPrecondition) && !errors.As(checkErr, &answeredAsk) {
				return checkErr
			}
			*candidate.cause = checkErr
		}
	}
	return err
}

// refuseUnwritableRetry is the writer's refusal of a placement retry, the identical batch at an
// anchor a refusal names, which writes valid over fork, the request's copy of the live document,
// from held, the tree the retry's batch starts from (pmdoc.UpdateDocument): the checks before it
// judge trees, and the live document can hold what the writer refuses to write over, such as an
// embed the reader takes as text. It writes over a private clone of fork, so fork and any room
// publishing it never see the trial. A clone decodes nothing, so a fork whose state is past the
// decode cap is judged as any other. It runs only on the refusal path.
func refuseUnwritableRetry(fork *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if fork == nil {
		return errors.New("a placement retry has no live document to write over")
	}
	copied := fork.Clone(documentCopyOptions(maxUpdateItems)...)
	// GetXmlFragment takes the document lock, which the transaction holds.
	fragment := copied.GetXmlFragment(fragmentName)
	return copied.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	})
}

// ErrUnkeptBlockIDs is why a placement refusal names no anchor: the tree the request read holds a
// block with no id the document keeps, or an id more than one block carries, which the edit gives
// a fresh id before its batch runs (qualifyPlacementRetries).
type ErrUnkeptBlockIDs struct{}

func (e *ErrUnkeptBlockIDs) Error() string {
	return "the document holds a block with no id, or an id two blocks share, so no anchor can be named until the document keeps those ids; a read of the document after that shows the ids to anchor on"
}

// excusedBlocksLogged is how many lines one write logs for the blocks its stored-text check
// excused (logExcusedBlocks).
const excusedBlocksLogged = 8

// logExcusedBlocks logs excused, the blocks of a write into room that the stored-text check found
// reading back otherwise as they already did in the text before the write, and so did not refuse
// the write for (pmdoc.StoredVerdict.Excused). Each line says what the check did, which is true
// when it is written: the write's commit can still fail, so no line says the
// block was stored. A block is named by its id and the kind of difference alone, never the
// document's text. At most excusedBlocksLogged lines are written; if there are more blocks,
// the last line reports the total and how many blocks were individually logged.
func (s *Service) logExcusedBlocks(room string, excused []pmdoc.StoredMisread) {
	limit := min(len(excused), excusedBlocksLogged)
	if len(excused) > excusedBlocksLogged {
		limit--
	}
	for _, block := range excused[:limit] {
		s.log().Warn("dispatch: the stored-text check excused a block that already read back otherwise before the write",
			"room", room, "block", block.Block, "difference", block.Kind)
	}
	if len(excused) > excusedBlocksLogged {
		s.log().Warn("dispatch: the stored-text check excused more blocks that already read back otherwise than it logs",
			"room", room, "excused", len(excused), "logged", limit)
	}
}

// writtenRendering is the markdown and block offsets of tree, the fork as an operation left
// it, with the layout a warm operation hands the room's commit note. It takes the write's
// rendering (liveWriteOptions.rendered) where the fork reads back as that very
// tree - its content, its structure, its block ids, its attributes and its marks
// (pmdoc.Node.EqualWithBlockIDs) - and a render of the fork otherwise. Rendering is deterministic
// over one tree, so the write's rendering of an equal tree is the very string, the very offsets
// and the very layout this render would make.
//
// Only a warm operation's rendering is ever taken from here (publishedRendering), and the room
// that takes it splices later commits into the layout beside its markdown (roomRendering.note),
// so a warm fork takes the write's rendering only with the layout that render recorded
// (renderTreeWithLayout) and renders the fork for one otherwise. A cold fork needs none: no
// room is offered its rendering.
func writtenRendering(written *renderedTree, warm bool, tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	if written != nil && written.tree != nil && (written.layout != nil || !warm) &&
		written.tree.EqualWithBlockIDs(tree.Node()) {
		return written.markdown, written.offsets, written.layout, nil
	}
	if warm {
		return documentRenderingValidWithLayout(tree)
	}
	markdown, offsets, err := documentMarkdownValidWithOffsets(tree)
	return markdown, offsets, nil, err
}

// applyMargin writes record as markID's margin record - a comment's or suggestion's, which a
// browser shows beside the document (ProjectMark) - inside the transaction the context's ledger
// joined. It is applyLive for the one write that changes the marks map alone and never the
// document's XML fragment, so the document's tree and rendering are the same on either side of it,
// and it skips the work applyLive does to tell what a write changed.
//
// It opens and records its operation through applyLive's own steps (openLiveOperation,
// recordLiveOperation), so it refuses a shutting-down document and an unjoined context
// (errUnjoined), refuses a live state ygo could not decode (refuseUndecodable) and appends its
// update at the same points, and refreshes the document's anchors against the tree in its own
// transaction (writeVersionTx) as every applyLive operation does - on an anchored comment's root
// that refresh is the first to see the comment's new row. Between those steps:
//
//   - It reads no tree to compare the write against and renders none. applyLive reads and renders
//     it to tell what the write leaves - the content class (the room's commit note's measure), the
//     ask blocks added (addedAskBlockIDs), the anchor marks gained - and here both are the same
//     fragment: the update changes no content, adds no ask block, and credits actor with nothing
//     (creditLiveWrite).
//   - The tree and rendering it records are the ones the transaction's last operation left on its
//     write (liveWrite.rendering, taken through reuseRendering), when no operation since has moved
//     the fork: the fork goes with its rendering whenever an operation that changed it fails
//     (abandon, releaseFork), so kept, they describe the fork's fragment exactly, and this write
//     does not move it. Otherwise it reads and renders the fork once (readForkTree), before the
//     write rather than after it, which the unmoved fragment makes the same reading: that is where
//     applyLive refuses a tree holding an element this build does not know (NewerContentError),
//     before anything of the write, so both leave the fork alike. A tree the reader or only the
//     renderer refuses is the document's OutsideSchemaError (treeOf, documentMarkdownWithOffsets),
//     the one applyLive answers from the tree it started from (joinedSchemaError), which is this
//     same fragment; applyLive answers it after its write, since a write can repair it, so this
//     one does too, and it comes before any growth refusal, as there.
//   - Of the growth weigh (refuseGrowth) only the margin bound applies (marginWatch). The anchor
//     marks the weigh counts (anchorWatch) are on the unchanged tree, so they carry what they
//     carried and their weigh never refuses - it walks every mark of the tree to say so
//     (anchorText) - and an unchanged rendering is never weighed.
//   - It records no rendering of its own (publishedRendering{}), where applyLive records a warm
//     operation's: its publish changes only the marks map, outside the fragment, so the room's
//     commit note finds it touched no block and renders nothing, unless the publish's apply
//     drained a parked edit, which changes the fragment and is classified from the state it left
//     (roomRendering.note).
//
// A marks-map Set always adds an item, so the write always changes the fork: unlike applyLive it
// never answers websocket.ErrNoChanges. A panic in it is its error (recoverMutation), as there.
func (s *Service) applyMargin(ctx context.Context, artifactID string, actor model.Actor, markID string, record map[string]any) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	// The tree and rendering the record keeps, and the margin weigh, all inside the operation's
	// one speculation: the marks map it sets is outside the document's fragment, so the document
	// reads the same on either side of the write, and a tree this build cannot read is refused
	// before the write, where applyLive refuses it. A tree outside the Proof schema is held back
	// to after the write, as applyLive holds it back: a write over such a tree can repair it.
	// The weigh reads the key's record before the write and after it, and the whole margin
	// where it grew, inside the speculation too: the rollback puts the old record back, so a
	// read after it would weigh the write against itself (marginWatch).
	rendered, reused := s.reuseRendering(op.write, "margin")
	var outsideSchema error
	var margin *marginWatch
	changeErr := op.change(ctx, s, func(txn *crdt.Transaction) error {
		marks := txn.GetMap(marksMapName)
		if !reused {
			valid, readErr := s.readOperationTree(txn)
			if readErr == nil {
				rendered.tree = valid.Node()
				done := wholeRenderAt("documentMarkdownValidWithOffsets", op.write.loadCause())
				rendered.markdown, rendered.offsets, readErr = documentMarkdownValidWithOffsets(valid)
				done()
			}
			if readErr != nil {
				if !errors.Is(readErr, ErrDocOutsideSchema) {
					return readErr
				}
				outsideSchema = readErr
			}
		}
		was, _ := txn.MapGet(marks, markID)
		marks.Set(txn, markID, record)
		now, _ := txn.MapGet(marks, markID)
		margin = &marginWatch{was: map[string]any{markID: was}, now: map[string]any{markID: now}}
		// The whole margin's text, read here because the rollback puts the old record back and
		// only a margin that grew can be refused by its bound (marginWatch.refusal).
		if marginText(now) > marginText(was) {
			for _, held := range txn.MapEntries(marks) {
				margin.held += marginText(held)
			}
		}
		return nil
	})
	if changeErr != nil {
		return changeErr
	}
	if outsideSchema != nil {
		return outsideSchema
	}
	if err := margin.refusal(); err != nil {
		return err
	}
	return s.recordLiveOperation(ctx, &op, actor, rendered, false, publishedRendering{})
}

// joinedSchemaError is the error a joined operation answers for err, a failure it met after it
// read the tree it started from (start). A schema refusal is that tree's own when the tree is
// outside the schema - start's OutsideSchemaError, the same one every route answers - and
// otherwise the operation's fault, since the tree it started from was readable. A refusal of the
// caller's own ask block keeps its reason, which writeHandlerError answers before any schema
// refusal.
func joinedSchemaError(err error, start func() error) error {
	var invalidAsk *ErrInvalidAskBlock
	if !errors.Is(err, ErrDocSchema) || errors.As(err, &invalidAsk) {
		return err
	}
	if startErr := start(); errors.Is(startErr, ErrDocOutsideSchema) {
		return startErr
	}
	return producedSchemaError(err)
}

type pointerCallerKey struct{}

// WithPointerCaller carries the authenticated caller separately from the actor the document
// records. The recorded actor must stay comparable to one loaded from storage.
func WithPointerCaller(ctx context.Context, caller model.Actor) context.Context {
	return context.WithValue(ctx, pointerCallerKey{}, caller)
}

// refuseBlockPointers judges newly introduced pointers and issue ties in the write's
// transaction. A target of the writing document is resolved through the rendering's offsets,
// untouched blocks included, with nothing built per block when a version is written. For a
// qualified need, BlockTargets reads the target as the writer, so a refusal does not distinguish
// an unreadable block from a missing one. Browser settlement and reconciliation index already
// stored text instead of refusing it.
func refuseBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	if err := pmdoc.CheckBlockPointers(tree, prior, func(pointers []pmdoc.BlockPointer) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
		// The address is resolved here, inside the check's one call, so a write that
		// introduces no pointer reads nothing for it.
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(model.Actor)
		return refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller)
	}); err != nil {
		return err
	}
	return pmdoc.CheckIssueTies(tree, prior, func() (string, error) {
		// The document's issue as its address reads it, which answers for a document this
		// transaction creates as well as for a stored one.
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return "", err
		}
		return address.IssueKey, nil
	})
}

// addressOfDocument is where document artifactID sits (refs.DocumentAddress): the address this
// transaction recorded for an artifacts row it is creating (Ledger.RegisterPendingArtifact),
// else the stored row's, read from its ref_key, issue_key, project_key and session_id columns. A
// stored address is left without the document's own dispatch:// reference (DocumentAddress.Ref):
// its one reader - refs.BlockTargets, which keys the write by its reference key and issue - reads
// none of it, and the one reader of that field reads it off a pending address alone
// (Ledger.PendingArtifact). A stored row's address carries no pending parent either: a
// transaction that is not creating the document creates no issue for it.
func addressOfDocument(ctx context.Context, tx pgx.Tx, artifactID string) (refs.DocumentAddress, error) {
	if address, pending := pendingArtifact(ctx, artifactID); pending {
		return address, nil
	}
	var address refs.DocumentAddress
	var issueKey *string
	if err := tx.QueryRow(ctx, `
		select coalesce(ref_key, ''), issue_key, coalesce(project_key, ''), coalesce(session_id, '')
		from artifacts where id = $1
	`, artifactID).Scan(&address.RefKey, &issueKey, &address.Project, &address.Session); err != nil {
		return refs.DocumentAddress{}, fmt.Errorf("read the address of document %s: %w", artifactID, err)
	}
	if issueKey != nil {
		address.IssueKey = *issueKey
	}
	return address, nil
}

func mergeUpdates(updates [][]byte) ([]byte, error) {
	switch len(updates) {
	case 0:
		return nil, websocket.ErrNoChanges
	case 1:
		return updates[0], nil
	default:
		update, err := crdt.MergeUpdatesV1(updates...)
		if err != nil {
			return nil, fmt.Errorf("merge live document updates: %w", err)
		}
		return update, nil
	}
}

// SeedRendering is the markdown a new document's seed of markdown stores, or the refusal that seed
// makes of the text before it writes anything (SeedText): the steps of the seed that read nothing
// but the text - its parse, its asks' content rule, its render, the weigh of that rendering
// against the limits one document holds (weighRendering), the rules of `ci_check` and `ci_repo`
// that read the attributes alone (refuseCICheckText), and a check's branches list
// (refuseCheckBranches, INVALID_CHECK_BRANCHES). It reads and writes nothing. The markdown
// round trip asked for a new document's refusals answers from it, so every refusal the seed makes
// of a text alone is the round trip's too, in the same words, and the seed makes these before any
// check that reads the database.
func SeedRendering(markdown string) (string, error) {
	seeded, _, _, err := seedRendering(markdown)
	return seeded.markdown, err
}

// seedRendering is the part of SeedText that reads the text alone: its parse over no live
// document, as an upload is taken, with the read-back that parse made (parseWrittenReplacing), its
// asks held to their content rule, its render with each block's offsets and its layout, that
// rendering weighed against the limits one document holds, against no rendering before it, and its
// check blocks held to the text-only rules of `ci_check`, `ci_repo` and `branches`. SeedText and
// SeedRendering share it, so the two refuse a text alike and store the same rendering of it, and
// the text is parsed once and rendered once. The layout is what the seed's version records of its
// blocks (storeVersionState); the rendering the seed hands on holds none, as a seed's always has.
func seedRendering(markdown string) (renderedTree, *pmdoc.Layout, pmdoc.WrittenReadBack, error) {
	tree, read, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	if err := validateWrittenAskBlocks(tree); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, &ErrInvalidAskBlock{Reason: err}
	}
	canonical, offsets, layout, err := renderTreeWithLayout(tree)
	if err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	if err := weighRendering("", canonical); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	checks := checkBlockNodes(tree)
	if err := refuseCICheckText(introducedCIChecks(checks, nil)); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	if err := refuseCheckBranches(checks, nil); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	return renderedTree{tree: tree, markdown: canonical, offsets: offsets}, layout, read, nil
}

// ReplacementRendering is the markdown the most permissive replacement of a whole document stores
// for markdown, or the refusal every replacement makes of it. That replacement is one over a
// document that already holds what the text holds, so it relaxes every rule a replacement relaxes
// (ReplaceText): it parses the text as such a replacement parses it
// (pmdoc.ParseWrittenAsReplacement), takes it as a write takes it (writtenInput) and renders it,
// and makes none of the steps only a new document's seed makes (seedRendering). Its refusals are
// those every replacement makes, in ReplaceText's words (textRefusalError): the parse's element
// budget, its schema and its read-back, the refusal of an ask that breaks its content rule in a
// text whose rendering does not read back, which that read-back's refusal names instead
// (askRefusalInstead), and a render that fails. It reads and writes nothing. The markdown round
// trip asked for no new document's refusals answers from it.
func ReplacementRendering(markdown string) (string, error) {
	parsed, _, err := pmdoc.ParseWrittenAsReplacement(markdown)
	tree, err := writtenInput(markdown, parsed, err)
	if err != nil {
		return "", err
	}
	return renderTree(tree)
}

// SeedText writes a new room's first Yjs update inside the caller's artifact
// creation transaction. A new room is loaded from this update on first use.
//
// The seed leaves the document owing a settlement, the one that stamps, indexes and versions what
// it wrote, which its caller schedules once the transaction has committed, unless ctx marks it
// CreateDocument's (withVersionedSeed) and its tree needs none (seedOwesSettlement). Such a seed
// records nothing owed: its append writes no pending-settlement row, as a room's parked bytes
// write none (withUnowedAppend, AppendParkedUpdate), and its commit records no latest edit source
// and leaves its room no record (ledgerSeed.owesNothing). So no resumption, room load or Shutdown
// finds a settlement owed and warms the room for one, and WriteDocumentText answers that the
// document owes none.
func (s *Service) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	// Every check of the text alone runs first (seedRendering), so a text that breaks one of them
	// and a rule below as well is refused for the text, as the markdown round trip refuses it.
	seeded, layout, read, err := seedRendering(markdown)
	if err != nil {
		return Stored{}, err
	}
	// A new document holds no pointer, no check block and no reading before this write, so every
	// one it seeds is checked: a pointer's target, a check's recorded result and the answer of the
	// ask a reading stands in, which the database holds. The check blocks are found again for the
	// recorded result, which a create pays once.
	if err := refuseBlockPointers(ctx, tx, artifactID, seeded.tree, nil, seeded.offsets); err != nil {
		return Stored{}, err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introducedCIChecks(checkBlockNodes(seeded.tree), nil)); err != nil {
		return Stored{}, err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, seeded.tree, nil); err != nil {
		return Stored{}, err
	}
	// The seed's state is what the version the caller queues of its rendering records
	// (Ledger.QueueVersion, versionState).
	update, state, err := encodeVersionedTree(seeded.tree, nil, nil)
	if err != nil {
		return Stored{}, fmt.Errorf("seed live document tree: %w", err)
	}
	seeded.state = state
	owes := !isVersionedSeed(ctx) || seedOwesSettlement(seeded.tree)
	appendCtx := ctx
	if !owes {
		appendCtx = withUnowedAppend(ctx)
	}
	if _, err := s.persistence.AppendUpdateTx(appendCtx, tx, artifactID, update, true); err != nil {
		return Stored{}, fmt.Errorf("seed live document: %w", err)
	}
	// The seeding actor is the caller's own first version author (written directly by the
	// caller, never through writeVersionTx), so it must not join `pending` - only the
	// settlement that indexes the seeded ask blocks needs to know who wrote them. The ledger
	// records it once the transaction commits (Ledger.creditRooms), so a seed that never commits
	// leaves the document no state, and a seed that owes no settlement leaves it none either.
	ledgerFrom(ctx).seeded(artifactID, seeded, layout, actor, owes)
	// The parse read its markdown back already, to refuse a document that reads back otherwise;
	// the rest of the request reads the rendering through that parse rather than making a second
	// one of it (Ledger.ReadBackOf).
	ledgerFrom(ctx).wroteReadBack(artifactID, read)
	// The version the caller queues of this rendering records the schema version that reads the
	// tree it was rendered from (Ledger.SchemaVersionOf), and the stage that records the version
	// counts that tree's task items rather than reading the rendering again (Stored).
	ledgerFrom(ctx).wroteWholeText(artifactID, seeded.markdown, seeded.tree, false)
	return Stored{Markdown: seeded.markdown, Tree: seeded.tree}, nil
}

// textRefusalError marks a refusal ReplaceText makes of its markdown alone: its parse's
// (parseWrittenReplacing), the ask rule's refusal that the parse's read-back names instead
// (askRefusalInstead) among them, and its render's (renderTreeWithLayout). ReplaceText answers
// the refusal it marks as it stands, in its own words and chain, without the context "replace
// live document" it puts before every other failure of the write: a new document's upload
// (SeedText) and the markdown round trip without new_document (ReplacementRendering) make the
// same refusals of the same text in those words. `dispatch artifact --force` asks that round trip
// before it uploads and throws the round trip's refusal, so this refusal reaches a client that
// uploads without that check: an older `dispatch`, a call whose check got no answer, or a caller
// of the API itself. Each of them gets the round trip's own words. A repair's render refusal
// reaches ReplaceText as the document's own refusal instead (joinedSchemaError), which carries
// no mark. Its text and what it wraps are the refusal's own. It is used by pointer, as pmdoc's
// unknownElementError is: two values of it compared with == compare the errors they hold, which
// panics where those are of one type that cannot be compared.
type textRefusalError struct{ error }

func (e *textRefusalError) Unwrap() error { return e.error }

// ReplaceText replaces the entire live document tree so connected clients
// receive document uploads as a regular server-side transaction. The precondition names the
// token of the version the caller believes it is replacing and is checked under the write's own
// locks; a replacement that names none is taken unchecked (see below). A replacement whose live
// state would pass the decode cap, because of the items earlier versions deleted, is stored as a
// fresh history of the document while no room of it is open (rebuildUpload).
func (s *Service) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return Stored{}, err
	}
	by := dropperOf(ctx, actor)
	// The live document's locks, in their order (see liveWrite), are taken by the write's one read
	// of the document (applyLive, readFork): its owner's lock and writer slot, then its advisory
	// lock with the head. The upload's version clears every pending author and each in-flight
	// credit that read held (Ledger.WroteVersion), so no edit may land between that read and its
	// commit. A document no room holds is read from the store under that lock (coldFork), which
	// loads no room for the write.
	var canonical string
	var read pmdoc.WrittenReadBack
	var unchanged bool
	// The rendering of the replacement, which this write makes to tell whether the upload changes
	// the document and answers its caller with: the write leaves that very tree in the fork,
	// unless it has anchors to carry over, so applyLive takes this rendering for the fork it
	// leaves rather than rendering the same text again (writtenRendering). It is rendered with
	// its layout, which a warm operation hands the room's commit note with it
	// (layoutRendering), so taking it costs the note no render either.
	var written renderedTree
	// repaired says this write replaced a tree outside the Proof schema, which it knows only under
	// the locks the operation holds; the ledger records it beside the rendering (wroteWholeText).
	var repaired bool
	// roomRead is the tree the write read, the room's browser edits no settlement has versioned
	// among it, nil for a repair, whose tree has no readable blocks.
	var roomRead *pmdoc.Node
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{rendered: &written, capRebuild: capRebuildUpload}, func(txn *crdt.Transaction, start pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		fragment := txn.GetXmlFragment(fragmentName)
		valid, err := startTree(start, txn)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			currentMarkdown, err = documentMarkdownValid(valid)
		}
		// A tree outside the Proof schema - one treeOf refuses, or one it reads that does not
		// render - has no readable text to compare or reanchor against: this replacement repairs it.
		// A tree holding an element this build does not know (ErrDocNewerContent) is refused, as
		// applyLive refuses it before this runs, so no replacement deletes that element.
		repairing := errors.Is(err, ErrDocOutsideSchema)
		repaired = repairing
		if err != nil && !repairing {
			return pmdoc.ValidDocument{}, err
		}
		if repairing {
			current = nil
		}
		// The token the upload names is checked here, inside the write's own locks and before
		// the replacement is parsed, so no other writer can land between the check and the
		// write, as a conditional edit checks it (ApplyOps). A replacement that names no token
		// is taken unchecked, as every replacement was before #3000: no deployed `dispatch`
		// client can name one on `dispatch artifact`, so refusing it refused every agent's
		// replacement. The upload route counts and logs each one it stores (api's
		// noteUnguardedReplacement), and the refusal comes back in a later change, once every
		// deployed client sends the token. A repair turns the check around: the live tree is
		// outside the Proof schema, so it renders no markdown and has no token at all, and this
		// upload is the only way to repair the document, so a repair names no token, and one
		// that names a token names a token this document has never had. That token is refused
		// rather than dropped, since a dropped guard tells the caller its write was conditional
		// when nothing had checked it. The upload route counts a repair it stores apart from the
		// replacements that name no token (api's noteDocumentRepair, WrittenText.Repaired).
		if repairing {
			if precondition != nil {
				return pmdoc.ValidDocument{}, ErrPreconditionUnavailable
			}
		} else if precondition != nil {
			if _, err := checkEditPrecondition(current, *precondition); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		}
		// The parse's refusal and the render's below are refusals of the markdown alone, which
		// the write answers in their own words (textRefusalError).
		var target *pmdoc.Node
		target, read, err = parseWrittenReplacing(current, markdown)
		if err != nil {
			return pmdoc.ValidDocument{}, &textRefusalError{err}
		}
		// A repair is a whole new document, held to every ask's content rule and to the bound
		// an ask's wording shares, as RebuildDocument holds supplied markdown, and it keeps
		// every open ask block, and every answered one where its writer is not a person.
		if repairing {
			if err := validateWrittenAskBlocks(target); err != nil {
				return pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			if err := s.refuseDroppedAskBlocks(ctx, artifactID, target, by); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		} else {
			if err := refuseChangedAsks(current, target, readWrittenAskBlockStrictly, newAskMarkdown()); err != nil {
				return pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			// A writer that is not a person may not take an answered ask's block out of the
			// document or retype it (refuseDroppedAnsweredAsks), and a person's own upload that
			// does records it as their removal (holdRemovals). Only the ask blocks this upload
			// drops are read for one, so an upload that keeps every ask block reads no ask.
			if dropped := droppedAskBlocks(current, target); len(dropped) > 0 {
				if err := answerDroppedAnsweredAsks(ctx, s.queryFrom(ctx), artifactID, target, droppedBlock(dropped), by, false); err != nil {
					return pmdoc.ValidDocument{}, err
				}
			}
			roomRead = current
		}
		var offsets []pmdoc.BlockOffset
		var layout *pmdoc.Layout
		if canonical, offsets, layout, err = renderTreeWithLayout(target); err != nil {
			return pmdoc.ValidDocument{}, &textRefusalError{err}
		}
		written = renderedTree{tree: target, markdown: canonical, offsets: offsets, layout: layout}
		if !repairing && currentMarkdown == canonical {
			unchanged = true
			return valid, nil
		}
		type reanchor struct {
			mark   anchoredMark
			range_ pmdoc.Range
			attrs  pmdoc.MarkAttrs
		}
		reanchors := make([]reanchor, 0, len(anchors))
		if !repairing {
			// One walk reads every row's mark, where one per row would make an upload cost the
			// document once per open anchor.
			keys := make([]pmdoc.MarkRef, len(anchors))
			for index, mark := range anchors {
				keys[index] = mark.markRef()
			}
			marks := pmdoc.FindMarks(current, keys)
			for index, mark := range anchors {
				found, ok := marks[keys[index]]
				if !ok {
					continue
				}
				reanchors = append(reanchors, reanchor{mark: mark, range_: found.Range, attrs: found.Attrs})
			}
		}
		// An upload over open anchors writes the room the target with its anchors already on it,
		// built first in a scratch document no one else sees: the target written there, each open
		// anchor marked again where its quote now stands, and the tree read back. Writing the
		// target to the room without its anchors and marking them again re-formats every anchored
		// run twice, stripping each anchor and adding it back: a tombstone per anchor per upload
		// that the room keeps for the document's life, even where the upload left the anchored text
		// unchanged. pmdoc.UpdateHolding, which writeJudged calls, leaves the text it finds
		// unchanged as it is, so writing the tree with its anchors leaves the anchored text the
		// upload did not touch alone.
		write := target
		if len(reanchors) > 0 {
			scratch := newDocumentCopy()
			scratchFragment := scratch.GetXmlFragment(fragmentName)
			if err := scratch.TransactE(func(txn *crdt.Transaction) error {
				if err := writeJudged(txn, scratchFragment, target); err != nil {
					return err
				}
				// One finder over target and one writer over the scratch fragment serve every row, so
				// the upload flattens target and reads the fragment's text ranges once, not once a row.
				// Both read nothing until the first row needs them. A row whose quote no longer
				// resolves keeps no mark, so its miss is never described. Each row is marked at the
				// occurrence of its quote nearest where it stood, and where that occurrence stands
				// somewhere the schema allows no mark of its type (pmdoc.ErrMarkNotAllowed: an ask's
				// quote in a code block, any anchor's in the front matter), at the next nearest that
				// allows it: an upload that copies anchored text into a code block or the front matter
				// and keeps the original leaves the anchor on the original. Only when no occurrence
				// allows the mark is the upload refused, as its markdown's to fix (reanchorError).
				finder := pmdoc.NewQuoteFinder(target)
				writer := pmdoc.NewMarkWriter(scratchFragment)
			reanchors:
				for _, reanchor := range reanchors {
					occurrences, err := finder.NearestFirst(reanchor.mark.anchor.Quote, reanchor.range_.From)
					if errors.Is(err, pmdoc.ErrTargetNotFound) {
						continue
					}
					if err != nil {
						return reanchorError(reanchor.mark, err)
					}
					mark := pmdoc.Mark{Type: reanchor.mark.markType, Attrs: reanchor.attrs}
					// Every occurrence the schema refuses the mark on is kept, so a quote with
					// nowhere left to stand names each place it stands, and how many places of each
					// kind, rather than the last place tried, and one fix of the markdown resolves
					// the upload.
					var notAllowed []error
					for _, occurrence := range occurrences {
						refused := writer.Mark(txn, occurrence, mark)
						if refused == nil || errors.Is(refused, pmdoc.ErrTargetNotFound) {
							continue reanchors
						}
						if !errors.Is(refused, pmdoc.ErrMarkNotAllowed) {
							return reanchorError(reanchor.mark, refused)
						}
						notAllowed = append(notAllowed, refused)
					}
					return reanchorError(reanchor.mark, notAllowed...)
				}
				var err error
				countWholeRead("ReadInTransaction")
				write, err = pmdoc.ReadInTransaction(txn, scratchFragment)
				return err
			}); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		}
		// A repair keeps nothing of the unreadable tree, which pmdoc.UpdateHolding would otherwise
		// diff against node by node, reading text content - an embed a crafted client wrote
		// into a paragraph, say - that it refuses.
		if length := fragment.Len(); repairing && length > 0 {
			fragment.Delete(txn, 0, length)
		}
		if err := writeJudged(txn, fragment, write); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		return writtenDocument(write)
	}, nil)
	// A write the document already held makes no change, and is as much a write that read its
	// markdown back as one the fragment took. A refusal of the markdown alone is answered as it
	// stands, as a new document's upload and the round trip answer it (textRefusalError); every
	// other failure is named the replacement's, unless it refuses a write too large to store, which
	// reaches its route in the bound's own words (wrapUnlessTooLarge).
	if err != nil && !(unchanged && errors.Is(err, websocket.ErrNoChanges)) {
		var refused *textRefusalError
		if errors.As(err, &refused) {
			return Stored{}, refused.error
		}
		return Stored{}, wrapUnlessTooLarge(err, "replace live document")
	}
	// A person's deletion of an answered ask's block in the browser that no settlement has
	// versioned is in the tree this write read already, so the drop above does not see it, and the
	// upload's version lists the uploader alone and clears the room's pending authors, which name
	// that person: it is held as that person's removal before the version is written, as the
	// settlement this version stands in for holds it (holdRoomRemovals).
	if roomRead != nil {
		authors, err := pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
		if err == nil {
			err = holdRoomRemovals(ctx, tx, artifactID, roomRead, authors)
		}
		if err != nil {
			return Stored{}, err
		}
	}
	ledger := ledgerFrom(ctx)
	// The parse read its markdown back already, to refuse a document that reads back otherwise;
	// the rest of the request reads the rendering through that parse rather than making a second
	// one of it (Ledger.ReadBackOf).
	ledger.wroteReadBack(artifactID, read)
	// The version the caller queues of this rendering records the schema version that reads the
	// tree it was rendered from, the replacement as parsed (Ledger.SchemaVersionOf): a write the
	// document already held stores that rendering too. A repair is recorded with it. The stage
	// that records the version counts that tree's task items rather than reading canonical again
	// (Stored).
	ledger.wroteWholeText(artifactID, canonical, written.tree, repaired)
	return Stored{Markdown: canonical, Tree: written.tree}, nil
}

// anchorKinds names, for a person, each mark type an open anchor carries (openAnchoredMarks).
var anchorKinds = map[string]string{
	string(MarkAsk):        "ask",
	string(MarkComment):    "comment",
	string(MarkSuggestion): "suggestion",
}

// reanchorError is an upload's refusal to put an open anchor back, causes being the finder's or the
// mark writer's refusal, and, where every occurrence of the quote refuses the mark, one refusal an
// occurrence, nearest first. A mark the schema allows nowhere the anchor's quote now stands
// (pmdoc.MarkNotAllowedError) is the caller's markdown to fix: ErrInvalidMarkdown, naming the
// anchor's kind and quote, each kind of place its text landed and how many such places, the kinds
// in the order of their first occurrence, so the nearest comes first, and the two ways
// out, holding no cause it wraps, so no route reads it as a document outside its schema. The count
// is what keeps one pass over the markdown enough: a quote left in two code blocks says so, rather
// than reading as one code block and refusing the upload again once its author has moved the first.
// Any other cause, or a mark type no open anchor carries, is a fault of the stored anchor or of
// the server: a plain ErrDocSchema, which the routes answer 500 and log, and never a stored
// document to repair, since the scratch document no peer can reach holds nothing but the caller's
// target.
func reanchorError(mark anchoredMark, causes ...error) error {
	kind, named := anchorKinds[mark.markType]
	places := make([]refusedPlace, 0, len(causes))
	for _, cause := range causes {
		var notAllowed *pmdoc.MarkNotAllowedError
		if !named || !errors.As(cause, &notAllowed) {
			return fmt.Errorf("%w: re-anchor %s %s: %v", ErrDocSchema, mark.markType, mark.anchor.MarkID, errors.Join(causes...))
		}
		place := notAllowed.Place()
		if index := slices.IndexFunc(places, func(seen refusedPlace) bool { return seen.singular == place }); index >= 0 {
			if !slices.Contains(places[index].at, notAllowed.At) {
				places[index].at = append(places[index].at, notAllowed.At)
			}
			continue
		}
		places = append(places, refusedPlace{singular: place, plural: notAllowed.PlacePlural(), at: []int{notAllowed.At}})
	}
	them, distinct := "it", 0
	for _, place := range places {
		distinct += len(place.at)
	}
	if distinct > 1 {
		them = "them"
	}
	counted := make([]string, len(places))
	for index, place := range places {
		counted[index] = place.String()
	}
	return fmt.Errorf("%w: the open %s anchored on %q would land in %s, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of %s, or resolve the %s first",
		ErrInvalidMarkdown, kind, mark.anchor.Quote, placeList(counted), them, kind)
}

// refusedPlace is one kind of place an upload left an anchor's quote where its mark is not allowed,
// with where each such place begins (pmdoc.MarkNotAllowedError.At): a quote left in two code blocks
// is one refusedPlace holding two, so the refusal says "two code blocks" and its author moves both
// out in one pass over the markdown, while two occurrences in one code block are one place. singular
// and plural are pmdoc.MarkNotAllowedError's words for the place, the plural empty where the schema
// holds one place of the kind at most.
type refusedPlace struct {
	singular string
	plural   string
	at       []int
}

// String names the place as a person counts it: "a code block" for one, "two code blocks" for two,
// and "the front matter" always, since a document inside the schema holds one.
func (p refusedPlace) String() string {
	count := len(p.at)
	if count < 2 || p.plural == "" {
		return p.singular
	}
	if count < len(spelledCounts) {
		return spelledCounts[count] + " " + p.plural
	}
	return strconv.Itoa(count) + " " + p.plural
}

// spelledCounts are the counts a person reads as a word before a place ("two code blocks"); past
// them the digits read better, and a quote standing in that many places is past counting at a
// glance anyway.
var spelledCounts = [...]string{2: "two", 3: "three", 4: "four", 5: "five", 6: "six", 7: "seven", 8: "eight", 9: "nine", 10: "ten"}

// placeList reads the places a refused anchor's quote stands as a person says them: "a code
// block", "the front matter and two code blocks".
func placeList(places []string) string {
	if len(places) < 2 {
		return strings.Join(places, "")
	}
	return strings.Join(places[:len(places)-1], ", ") + " and " + places[len(places)-1]
}

// personScopeKey marks the context of a write whose request credential holds the person scope
// (WithPersonScope).
type personScopeKey struct{}

// WithPersonScope marks ctx, a document write's context, as a write whose request credential
// holds the person scope, so the write is the person's own (writtenByPerson). A write route records
// a bearer's write as the session the bearer names (api's bearerSessionActor) and drops the
// credential from that actor, so a person's own token and an agent's token give one actor shape:
// only the route, which still holds the credential, can say which it was.
func WithPersonScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, personScopeKey{}, true)
}

// writtenByPerson reports whether a write is a person's own: its actor is a person (kind user: a
// signed-in person at a browser, since a write route records every bearer as a session), or its
// route marked it as the write of a credential holding the person scope (WithPersonScope). Every
// other writer - an agent's session, a pod's service account, the deployment's shared token -
// holds no person scope, and may not take an answered ask's block out of a document
// (refuseDroppedAnsweredAsks).
func writtenByPerson(ctx context.Context, actor model.Actor) bool {
	if actor.Kind == "user" {
		return true
	}
	marked, _ := ctx.Value(personScopeKey{}).(bool)
	return marked
}

// refuseDroppedAskBlocks refuses a write whose result holds no block for an open ask of the
// document: a question a person can still answer is not lost to a write. This is the
// whole-document reading - every open ask row whose block the written tree does not hold - and it
// serves the writers that replace the document whole, an upload repairing one (ReplaceText) and a
// rebuild (RebuildDocument), where every open ask row of the document is that write's own. Those
// two call it directly and nothing gates it: the tree they hand it is the whole document they
// write, so no set of dropped blocks narrows what it reads. An edit batch is held to its own
// blocks instead (refuseBatchDroppedAskBlocks), which the gate of that route, droppedAskBlocks,
// narrows to the blocks the batch dropped itself. A person's own editor is held to neither:
// settlement retracts the open ask of a block that leaves the document there, and records the
// person's removal of an answered one (holdRoomRemovals).
//
// by is who writes it (dropperOf). A write that is not a person's own is refused for an answered
// ask too, whose block the document's block index held and the written tree does not hold as an
// ask block (refuseDroppedAnsweredAsks). The refusal is ErrInvalidAskBlock for an open ask, which
// comes first, and ErrAnsweredAskKept for an answered one. A person's own write is taken, and
// records as that person's removal each answered ask whose block the document's block index held
// and the written tree does not (holdRemovals). The index is what the document held before this
// write, so an ask whose block an earlier write took out is neither refused to an agent nor a
// removal of a person's.
func (s *Service) refuseDroppedAskBlocks(ctx context.Context, artifactID string, target *pmdoc.Node, by dropper) error {
	q := s.queryFrom(ctx)
	open, err := s.openAskBlocks(ctx, artifactID)
	if err != nil {
		return err
	}
	held := openAskBlockIDs(target)
	for id := range held {
		delete(open, id)
	}
	if err := refuseLostAskBlocks(open); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	return answerDroppedAnsweredAsks(ctx, q, artifactID, target, func(blockID string) bool {
		_, kept := held[blockID]
		return !kept
	}, by, true)
}

// refuseBatchDroppedAskBlocks refuses an edit batch for the open asks of the blocks the batch
// dropped itself, dropped being its gate's own set (droppedAskBlocks). This is the edit route's
// reading (ApplyOps, applyOpsUnconditional): a document can carry an open ask row whose block went
// before this batch ran, and a batch that did not touch that block is not the write that lost it,
// so refusing on it would name the caller a block they never wrote, with advice they cannot act
// on. A batch that is not a person's own (by, dropperOf) is refused for the answered asks of
// those blocks too, after, the tree the batch leaves, being what tells a retyped block from a
// removed one (refuseDroppedAnsweredAsks). A person's own batch records each as that person's
// removal (holdRemovals) when record is set; a placement trial (qualifyPlacementRetries) sets it
// false, so its batch records nothing and refuses no removal of a person's.
func (s *Service) refuseBatchDroppedAskBlocks(ctx context.Context, artifactID string, dropped map[string]struct{}, after *pmdoc.Node, by dropper, record bool) error {
	q := s.queryFrom(ctx)
	open, err := s.openAskBlocks(ctx, artifactID)
	if err != nil {
		return err
	}
	for id := range open {
		if _, batch := dropped[id]; !batch {
			delete(open, id)
		}
	}
	if err := refuseLostAskBlocks(open); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	if !record {
		if by.person {
			return nil
		}
		return refuseDroppedAnsweredAsks(ctx, q, artifactID, after, droppedBlock(dropped), false)
	}
	return answerDroppedAnsweredAsks(ctx, q, artifactID, after, droppedBlock(dropped), by, false)
}

// droppedBlock answers whether a block is among dropped, the ask blocks a write dropped itself
// (droppedAskBlocks).
func droppedBlock(dropped map[string]struct{}) func(blockID string) bool {
	return func(blockID string) bool {
		_, lost := dropped[blockID]
		return lost
	}
}

// openAskBlocks is the block id of each open ask of the document.
func (s *Service) openAskBlocks(ctx context.Context, artifactID string) (map[string]struct{}, error) {
	rows, err := s.queryFrom(ctx).Query(ctx, `
		select block_id from asks
		where block_artifact_id = $1 and state = 'open' and block_id is not null
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read open ask blocks: %w", err)
	}
	defer rows.Close()
	open := map[string]struct{}{}
	for rows.Next() {
		var blockID string
		if err := rows.Scan(&blockID); err != nil {
			return nil, fmt.Errorf("scan open ask block: %w", err)
		}
		open[blockID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read open ask blocks: %w", err)
	}
	return open, nil
}

// refuseLostAskBlocks names the blocks a write loses whose asks are open, or nil where it loses
// none, and says what to do before the write.
func refuseLostAskBlocks(lost map[string]struct{}) error {
	if len(lost) == 0 {
		return nil
	}
	blockIDs := make([]string, 0, len(lost))
	for blockID := range lost {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Strings(blockIDs)
	if len(blockIDs) == 1 {
		return fmt.Errorf(
			"this write removes the open ask block %s, whose question a person can still answer; "+
				"answer or resolve its ask, or remove the block in the document editor, before this write",
			blockIDs[0],
		)
	}
	return fmt.Errorf(
		"this write removes the open ask blocks %s, whose questions a person can still answer; "+
			"answer or resolve each ask, or remove the blocks in the document editor, before this write",
		strings.Join(blockIDs, ", "),
	)
}

// ErrAnsweredAskKept refuses a write that is not a person's own (writtenByPerson) when it would
// take the block of an answered ask out of its document, or retype that block: a person's answered
// decision stays in the document they decided it in, and only a person's own write moves it.
// Nothing of the write is written.
type ErrAnsweredAskKept struct {
	// Asks are the answered asks the write would lose, in the order of their block ids.
	Asks []KeptAsk
}

// KeptAsk is one answered ask a refused write would lose: Ask, the address of its node
// (`dispatch://KEY/ask/<id>`); Question, its question as its row holds it; Block, the address of
// its block; and RetypedTo, the type the write gives that block, or "" for a write that removes it.
type KeptAsk struct {
	Ask, Question, Block, RetypedTo string
}

func (e *ErrAnsweredAskKept) Error() string {
	refusals := make([]string, len(e.Asks))
	for index, ask := range e.Asks {
		if ask.RetypedTo != "" {
			refusals[index] = fmt.Sprintf("ask %s, asking %q, is answered; an agent cannot retype its ask block %s to %s",
				ask.Ask, ask.Question, ask.Block, ask.RetypedTo)
			continue
		}
		refusals[index] = fmt.Sprintf("ask %s, asking %q, is answered; an agent cannot remove its ask block %s from this document",
			ask.Ask, ask.Question, ask.Block)
	}
	return strings.Join(refusals, ". ")
}

// refuseDroppedAnsweredAsks refuses a write that is not a person's own with ErrAnsweredAskKept for
// each answered ask of the document whose block the write loses, or answers nil where it loses
// none. lost answers whether the write loses the block of one id. after is the tree the write
// leaves: one that still holds a block under that id, as another type, is a write that retyped the
// block, and the refusal says so. standing narrows it to the asks whose block the document's block
// index holds as an ask block, as it narrows a person's removals (answerDroppedAnsweredAsks), for a
// write that replaces the document whole: an answered ask whose block a person removed earlier, or
// one the decisions step's restore still owes, is no block this write drops. The asks are read
// with their document's address, in the one statement, so the refusal names each ask's node and
// its block's address and quotes its question.
func refuseDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, after *pmdoc.Node, lost func(blockID string) bool, standing bool) error {
	rows, err := q.Query(ctx, `
		select k.id::text, k.block_id, k.question, k.issue_key,
		       d.issue_key, coalesce(d.project_key, ''), d.session_id, d.slug, d.kind, d.is_primary
		from asks k
		join artifacts d on d.id = k.block_artifact_id
		where k.block_artifact_id = $1 and k.state = 'answered' and k.block_id is not null
		  and (not $2 or exists (
			select 1 from document_blocks b
			where b.artifact_id = k.block_artifact_id and b.block_id = k.block_id and b.type = any($3::text[])))
		order by k.block_id
	`, artifactID, standing, pmdoc.WaitingTypes())
	if err != nil {
		return fmt.Errorf("read answered ask blocks: %w", err)
	}
	defer rows.Close()
	var kept []KeptAsk
	var blockIDs []string
	for rows.Next() {
		var askID, blockID, question, project, slug, kind string
		var askIssue, documentIssue, session *string
		var primary bool
		if err := rows.Scan(&askID, &blockID, &question, &askIssue, &documentIssue, &project, &session, &slug, &kind, &primary); err != nil {
			return fmt.Errorf("scan answered ask block: %w", err)
		}
		if !lost(blockID) {
			continue
		}
		ask := text.Ref{Project: project, Document: slug, ID: askID}
		if askIssue != nil {
			ask.IssueKey = *askIssue
		}
		kept = append(kept, KeptAsk{
			Ask:      refs.AskRef(ask),
			Question: question,
			Block:    refs.BlockRef(refs.ArtifactRef(documentIssue, project, session, slug, kind, primary), blockID),
		})
		blockIDs = append(blockIDs, blockID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read answered ask blocks: %w", err)
	}
	if len(kept) == 0 {
		return nil
	}
	retyped := make(map[string]string, len(blockIDs))
	for _, blockID := range blockIDs {
		retyped[blockID] = ""
	}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		id := node.ID()
		if held, wanted := retyped[id]; wanted && held == "" && !pmdoc.TypeWaitsOnPerson(node.Type) {
			retyped[id] = node.Type
		}
		return true
	})
	for index, blockID := range blockIDs {
		kept[index].RetypedTo = retyped[blockID]
	}
	return &ErrAnsweredAskKept{Asks: kept}
}

// droppedAskBlocks is each ask block before held that after does not, which is what a batch owes
// the asks table a read for: the question of a block the edit's result no longer holds may be one
// a person can still answer (refuseBatchDroppedAskBlocks). Both trees are already in hand, so a
// batch that drops none answers from memory and sends no statement. An ask block carrying no id is
// passed over, as the open asks are read by block id and no row can point at none.
func droppedAskBlocks(before, after *pmdoc.Node) map[string]struct{} {
	kept := openAskBlockIDs(after)
	var dropped map[string]struct{}
	pmdoc.WalkAskBlocks(before, func(id string) {
		if id == "" {
			return
		}
		if _, held := kept[id]; held {
			return
		}
		if dropped == nil {
			dropped = map[string]struct{}{}
		}
		dropped[id] = struct{}{}
	})
	return dropped
}

// Text returns the rendered document the caller sees. A resident room already holds that
// markdown; asking for text alone builds no block paths or tokens beside it.
func (s *Service) Text(ctx context.Context, artifactID string) (string, error) {
	read, tree, err := s.readDocumentMode(ctx, artifactID, readMarkdownOnly)
	switch {
	case err != nil:
		return "", err
	case read != nil:
		return read.markdown, nil
	case tree == nil:
		return "", nil
	}
	return documentMarkdown(tree)
}

// TextWithToken returns canonical markdown and a token over its full Proof tree,
// including inline marks that canonical Markdown does not render. It answers the markdown and
// the token the document's latest version stored, without reading the document, where that
// version is still the document's state (storedText); otherwise it takes the document's
// rendering or renders the tree readDocument returns (latestText).
func (s *Service) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	stored, token, err := s.latestText(ctx, artifactID, true)
	return stored.Text, token, err
}

// TextWithSchemaVersion is the document's text as TextWithToken answers it (latestText), as the
// versions.Stored that a caller that parses the text admits first (versions.Stored.Admit): where
// the document's latest version is still its state (storedText), that version as the store holds
// it, with its renderer version and the schema version it declares, which can be one this build
// does not read; otherwise the document's rendering, or the rendering of the tree readDocument
// returns, with schema version 0 and no renderer version. That rendering is made from the live
// tree, whose read refuses an element this build does not know and names it
// (NewerContentError), so it holds no element to admit.
func (s *Service) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	stored, _, err := s.latestText(ctx, artifactID, false)
	return stored, err
}

// latestText is the one read of TextWithToken and TextWithSchemaVersion, so the two answer the
// same text: where the document's latest version is still its state, that version as the store
// holds it and the document token it stored (storedText); otherwise the document's rendering and
// its token (readDocument), or the rendering of the tree readDocument returns, as a
// versions.Stored with schema version 0 and no renderer version. The token of that tree is taken
// only where withToken is set, so a read that does not answer it renders no token.
func (s *Service) latestText(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	stored, token, served, err := s.storedText(ctx, artifactID)
	if err != nil || served {
		return stored, token, err
	}
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return versions.Stored{}, "", err
	case read != nil:
		return versions.Stored{Text: read.markdown}, read.token, nil
	case tree == nil:
		return versions.Stored{}, "", nil
	case !withToken:
		markdown, err := documentMarkdown(tree)
		if err != nil {
			return versions.Stored{}, "", err
		}
		return versions.Stored{Text: markdown}, "", nil
	}
	markdown, token, err := renderTokenTree(tree)
	if err != nil {
		return versions.Stored{}, "", err
	}
	return versions.Stored{Text: markdown}, token, nil
}

// documentReadMode says what heldDocument returns for a resident room.
type documentReadMode uint8

const (
	// readTreeOnly reads the live tree alone, bypassing the resident rendering cache.
	readTreeOnly documentReadMode = iota
	// readRendered returns the resident rendering cache entry.
	readRendered
	// readRenderedWithAsks is readRendered plus an owned tree alongside the entry when the
	// document holds an ask block.
	readRenderedWithAsks
	// readMarkdownOnly can take the room's markdown without building a documentRead's block
	// projection. A layout the transaction reader refuses still takes the ordinary read path.
	readMarkdownOnly
)

// readDocument is the document the caller sees, without loading or writing a room. It takes
// the resident room's rendering (residentRead) or the stored state's rendering (coldRead).
// It returns the tree instead where the caller holds a fork, the room is behind the stored head,
// or the tree does not admit a cache entry. No stored state and no room gives neither.
func (s *Service) readDocument(ctx context.Context, artifactID string) (*documentRead, *pmdoc.Node, error) {
	return s.readDocumentMode(ctx, artifactID, readRendered)
}

func (s *Service) readDocumentMode(ctx context.Context, artifactID string, mode documentReadMode) (*documentRead, *pmdoc.Node, error) {
	read, tree, held, err := s.heldDocument(ctx, artifactID, mode)
	if err != nil || held {
		return read, tree, err
	}
	return s.coldRead(ctx, artifactID)
}

// heldTree is the admission read of a document this server holds. It takes the tree alone, never
// the resident rendering, so admission can still make its own check and preload.
func (s *Service) heldTree(ctx context.Context, artifactID string) (*pmdoc.Node, bool, error) {
	_, tree, held, err := s.heldDocument(ctx, artifactID, readTreeOnly)
	return tree, held, err
}

// heldDocument reads a document this server holds, once a failed room's recovery is done. A
// joined transaction's fork comes first (joinRead). Otherwise it reads the resident room according
// to mode (readTreeOnly, readMarkdownOnly, readRendered or readRenderedWithAsks). held is false
// where neither holds the document. A stale resident instance - loaded before a delete the
// document has had since, or one that holds an update the store never will - is absent through
// residentRoomAt: its updates cannot replace the stored document after a delete or restore.
// The read is older than neither the stored head (readStoredHeadAndDeletes) nor the resident room:
// a room behind that head - another process stored an update its catch-up has not applied yet -
// is read as the stored document merged with the updates only that room holds
// (storedWithUpdates), which does not fail the room, sound and only behind; the read waits for no
// catch-up. The merge keeps such a read from going backwards: the stored document at that head
// lacks the room's own update whose append is still in flight.
func (s *Service) heldDocument(ctx context.Context, artifactID string, mode documentReadMode) (*documentRead, *pmdoc.Node, bool, error) {
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, nil, false, err
	}
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	if fork != nil {
		tree, err := s.readForkTree(ctx, joinedLiveWrite(ctx, artifactID))
		return nil, tree.Node(), true, err
	}
	if s.srv.GetDoc(artifactID) == nil {
		return nil, nil, false, nil
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	// A stale instance is absent here (residentRoomAt): the stored document is what the read
	// answers then, as it does for a document no room holds.
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return nil, nil, false, nil
	}
	if !s.roomHoldsHead(live, head) {
		unstored, err := s.unstoredShare(artifactID, live)
		if err != nil {
			return nil, nil, false, err
		}
		tree, err := s.storedWithUpdates(ctx, artifactID, unstored)
		return nil, tree, true, err
	}
	if mode != readTreeOnly {
		if rendering := s.renderingOf(live); rendering != nil {
			if mode == readMarkdownOnly {
				var read *documentRead
				live.View(func(*crdt.ApplyView) {
					if held := rendering.rendering; held != nil && !held.layout.TransactionReaderRefused() {
						read = &documentRead{markdown: held.markdown}
					}
				})
				if read != nil {
					return read, nil, true, nil
				}
			}
			read, tree, err := rendering.residentRead(ctx, live, mode == readRenderedWithAsks)
			return read, tree, true, err
		}
	}
	tree, err := s.liveTree(live)
	return nil, tree, true, err
}

// loadTree is loadDecodedTree for a reader that keeps the tree alone.
func (s *Service) loadTree(ctx context.Context, artifactID string) (*pmdoc.Node, *guardedLoadResult, error) {
	tree, loaded, _, err := s.loadDecodedTree(ctx, artifactID)
	return tree, loaded, err
}

// loadDecodedTree is the tree of the document a socket's admission check reads (heldTree, else the
// stored document decoded), with the durable state it decoded the document from, nil when this
// server holds the document, and the document it decoded that state into, nil where it decoded
// none. A durable history that does not decode is ErrDocumentUnloadable and fails the room, as the
// room's own load of it would. The decode is the one the room's load makes (bootstrapLoadedState):
// into a fresh document with a random client of its own, under the room's pending cap
// (Service.maxPendingItems, which ygo sets on the room's document) and with ygo's format cleanup
// off. So a cold socket's admission can hand that document to the room's load as the room's own
// (LoadDocument), which then decodes nothing.
func (s *Service) loadDecodedTree(ctx context.Context, artifactID string) (*pmdoc.Node, *guardedLoadResult, *crdt.Doc, error) {
	tree, held, err := s.heldTree(ctx, artifactID)
	if err != nil || held {
		return tree, nil, nil, err
	}
	loaded, err := loadRoomHistory(ctx, s.persistence, artifactID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, nil, err
		}
		s.failRoom(artifactID, err)
		return nil, nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if len(loaded.Update) == 0 && len(loaded.guarded) == 0 {
		return nil, &loaded, nil, nil
	}
	if s.treeDecoding != nil {
		s.treeDecoding(artifactID, loaded.Update)
	}
	doc := newCappedDocumentCopy(s.maxPendingItems)
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		// The room carries the decode failure as its cause, which a reader that meets the
		// failed room answers as DOC_SERVICE_UNAVAILABLE; this read met the history itself.
		s.failRoom(artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, nil, nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	if err := restoreGuardedScratch(doc, loaded.guarded); err != nil {
		return nil, nil, nil, fmt.Errorf("judge the stored document's guarded part: %w", err)
	}
	countWholeRead("treeOf")
	tree, err = treeOf(doc)
	return tree, &loaded, doc, err
}

func renderTokenTree(tree *pmdoc.Node) (string, string, error) {
	markdown, err := documentMarkdown(tree)
	if err != nil {
		return "", "", err
	}
	token, err := nodeToken(tree)
	if err != nil {
		return "", "", err
	}
	return markdown, token, nil
}

// Blocks returns each stamped block and its byte range in canonical markdown.
func (s *Service) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	_, blocks, err := s.TextWithBlocks(ctx, artifactID)
	return blocks, err
}

// TextWithBlocks returns the canonical markdown and blocks of one document snapshot
// (readDocument), so their byte ranges index that markdown. The block slice is the
// caller's own: it may write into it (References). A document with no stored state answers ""
// with no blocks, as an empty document does; textWithBlocksAndState tells the two apart.
func (s *Service) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	markdown, blocks, _, err := s.textWithBlocksAndState(ctx, artifactID)
	return markdown, blocks, err
}

// textWithBlocksAndState is TextWithBlocks with hasState, whether the document has stored state to
// read: false where readDocument answers no rendering, no tree and no error, which it does only for
// a document with no stored state, and true for every rendering, an empty document's included,
// which renders no text and no blocks too. With an error, hasState is false. Only hasState tells an
// empty document from one with no stored state, so a caller holds an empty read to a version's text
// as any other read: taken for a document with no stored state, an older read of an empty version
// would stand for that version's stored markdown with no blocks, and be indexed or recorded so.
func (s *Service) textWithBlocksAndState(ctx context.Context, artifactID string) (markdown string, blocks []model.ArtifactBlock, hasState bool, err error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return "", nil, false, err
	case read != nil:
		return read.markdown, slices.Clone(read.blocks), true, nil
	case tree == nil:
		return "", nil, false, nil
	}
	markdown, blocks, err = documentBlocks(tree)
	return markdown, blocks, err == nil, err
}

// TextWithTokenAndBlocks returns canonical markdown, the whole-document token and blocks of one
// document snapshot (readDocument). A write cannot intervene between the markdown and block
// reads and leave the byte ranges indexing a different string. The block slice is the caller's
// own. A tree the document token cannot encode returns the same error as TextWithToken.
func (s *Service) TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return "", "", nil, err
	case read != nil:
		return read.markdown, read.token, slices.Clone(read.blocks), nil
	case tree == nil:
		return "", "", nil, nil
	}
	rendered, err := renderDocumentTree(tree)
	if err != nil {
		return "", "", nil, err
	}
	if rendered.tokenErr != nil {
		return "", "", nil, rendered.tokenErr
	}
	return rendered.markdown, rendered.token, rendered.blocks, nil
}

// documentBlocks renders tree once into its canonical markdown and the blocks whose byte ranges
// index into it, each with its token and, for a table, the blocks it holds and its rows. It leaves
// out the document's token, which none of its callers reads.
func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	rendered, err := renderDocumentTree(tree)
	if err != nil {
		return "", nil, err
	}
	return rendered.markdown, rendered.blocks, nil
}

// ReadStoredVersion is stored, a document version as the store holds it (versions.Stored), read
// back into a tree as every read of a stored version that can refuse it reads one
// (versions.Stored.Tree): admitted by the schema version it declares before any parse, then parsed
// as a rendering. A version that declares a schema version this build does not read, or that holds
// an element it does not know, is a NewerContentError, which every route answers 409
// DOC_NEWER_CONTENT; any other refusal is the parser's own error, which each caller answers as it
// answers that refusal (documentSchemaError where it reads a document's tree).
func ReadStoredVersion(stored versions.Stored) (*pmdoc.Node, error) {
	tree, err := stored.Tree()
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		return nil, newerContent(err)
	}
	if err != nil {
		return nil, err
	}
	return tree, nil
}

// versionBlockIDNamespace is the namespace of the ids VersionRenderingBlocks mints. It means
// nothing of its own: it only keeps those ids apart from every other name-based id.
var versionBlockIDNamespace = uuid.MustParse("3bd9c1cc-463e-4926-b80f-547a64560898")

// VersionRenderingBlocks is every block of a stored document version, read from that version's
// own markdown rather than the live tree: the version admitted by the schema version it declares
// (versions.Stored.Admit), then parsed as a rendering with a block-id mint of its own
// (pmdoc.ParseRenderingWithBlockIDs), then rendered once into its markdown and its blocks
// (documentBlocks). The markdown it answers is that rendering, which the blocks' byte ranges index.
// The parse reads stored with each CR LF and each lone carriage return written as a line feed
// (pmdoc.LineFeeds), as pmdoc.VersionSource reads a version: both end a line in CommonMark and in
// the browser editor, while the parser ends one at a line feed alone, and a version an older write
// stored can hold them, so its typed block's opening line would keep a carriage return the parser
// refuses. A version with line feeds alone is parsed as stored, with no copy.
// A block whose stored text names its id keeps it, and only a typed block's opening line can name
// one. The mint names the id of every other block from the stored text, line endings and all: its
// n-th id, n from 0, is the name-based UUID (RFC 9562 section 5.5, under versionBlockIDNamespace)
// of the stored text's hex SHA-256, a line feed and n. So one stored text gives each block the
// same id on each read, and two different stored texts mint different ids, a version with CR LF
// line endings other ids than its copy with line feeds alone. That is what lets an unchanged
// version's JSON with include=blocks keep the same bytes on each read, which api's
// conditional-read layer answers
// 304 (conditional_reads.go); a new random id on each read would move those bytes every time. The
// mint is the call's own, so reads on other goroutines share nothing, and n grows on each call, so
// it never answers one id twice and ensureBlockIDs, which asks again on a duplicate, gets a new
// one. No id it mints is one a reader knows from elsewhere: a reader that names an untyped block
// gives it an id from a record of its own (api's blocksAtTheCut, for a read of a document at a
// past time, since the live document holds the present only). A version that declares a schema
// version this build does not read, or holds an element it does not know, is a
// NewerContentError, any other refusal an OutsideSchemaError (documentSchemaError).
func VersionRenderingBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	if err := stored.Admit(); err != nil {
		return "", nil, documentSchemaError(err)
	}
	sum := sha256.Sum256([]byte(stored.Text))
	const prefix = 2*sha256.Size + 1
	name := make([]byte, prefix, prefix+20)
	hex.Encode(name, sum[:])
	name[prefix-1] = '\n'
	n := 0
	mint := func() string {
		name = strconv.AppendInt(name[:prefix], int64(n), 10)
		n++
		return uuid.NewSHA1(versionBlockIDNamespace, name).String()
	}
	tree, err := pmdoc.ParseRenderingWithBlockIDs(pmdoc.LineFeeds(stored.Text), mint)
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	return documentBlocks(tree)
}

// VersionBlocks is the typed blocks of a stored document version (VersionRenderingBlocks), with
// the rendering their byte ranges index; it is stored unless a renderer before this build's wrote
// the version otherwise. Only typed blocks are listed, because only a typed block has the same id
// in every read of the version and in every later version that keeps it: an untyped block's id
// is named from the version's text and its place (VersionRenderingBlocks), so it is the same in
// each read of one version and moves with any other change of the text.
func VersionBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	markdown, blocks, err := VersionRenderingBlocks(stored)
	if err != nil {
		return "", nil, err
	}
	typed := slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
		return !pmdoc.IsTypedBlock(block.Type)
	})
	return markdown, typed, nil
}

// renderDocumentTree validates tree once, refusing it as pmdoc.TableRows does, and reads it
// thereafter without validating it again: its markdown, its blocks and its document token come
// from that one reading.
func renderDocumentTree(tree *pmdoc.Node) (renderedDocument, error) {
	valid, err := pmdoc.ValidateDocument(tree, "TableRows")
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	rows, err := valid.TableRows()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	return assembleRenderedBlocks(valid, rows, nil)
}

// renderedDocument holds a tree's canonical markdown, its blocks, and
// its document token beside the error that refused that token. A tree holding a value no token can
// encode outside every block still renders, so the document token's error is the caller's to
// weigh rather than the rendering's.
type renderedDocument struct {
	markdown string
	blocks   []model.ArtifactBlock
	token    string
	tokenErr error
}

// assembleRenderedBlocks assembles the document's blocks and token. It takes exact markdown and offsets
// from rendered when given one, or renders them from tree. Descendants and tokens always come
// from the validated tree. A table block carries the rows of the first table in document order
// with its id, the one an edit naming that id changes. A block token or rendering error refuses
// the blocks; the document token's error is returned separately in tokenErr.
func assembleRenderedBlocks(tree pmdoc.ValidDocument, rows map[string][]pmdoc.TableRow, rendered *layoutRendering) (renderedDocument, error) {
	tableDescendants, err := tree.TableDescendantIDs()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	tokens := documentTokens(tree)
	if tokens.blocksErr != nil {
		return renderedDocument{}, documentSchemaError(tokens.blocksErr)
	}
	var markdown string
	var offsets []pmdoc.BlockOffset
	if rendered != nil {
		markdown, offsets = rendered.markdown, rendered.offsets
	} else {
		markdown, offsets, err = documentMarkdownValidWithOffsets(tree)
		if err != nil {
			return renderedDocument{}, err
		}
	}
	tables := make(map[string]*model.BlockTable, len(rows))
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{
			ID:            offset.ID,
			Type:          offset.Type,
			From:          offset.From,
			To:            offset.To,
			Token:         tokens.blocks[offset.ID],
			Attributes:    offset.Attributes,
			DescendantIDs: tableDescendants[offset.ID],
		}
		if offset.Type != "table" {
			continue
		}
		table, listed := tables[offset.ID]
		if !listed {
			table = blockTable(rows[offset.ID])
			tables[offset.ID] = table
		}
		blocks[index].Table = table
	}
	return renderedDocument{markdown: markdown, blocks: blocks, token: tokens.document, tokenErr: tokens.documentErr}, nil
}

// blockTable is a table's rows as the API carries them.
func blockTable(rows []pmdoc.TableRow) *model.BlockTable {
	table := &model.BlockTable{Rows: make([]model.BlockTableRow, len(rows))}
	for index, row := range rows {
		cells := make([]model.BlockTableCell, len(row.Cells))
		for column, cell := range row.Cells {
			cells[column] = model.BlockTableCell(cell)
		}
		table.Rows[index] = model.BlockTableRow{ID: row.ID, Index: row.Index, Cells: cells}
	}
	return table
}

// BlockPath is where the block carrying blockID stands in the document the caller sees.
// A cached read (readDocument) looks it up without walking the tree. When no block carries
// the ID, including in a document with no state, it returns pmdoc.ErrTargetNotFound.
func (s *Service) BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	if err != nil {
		return model.BlockPath{}, err
	}
	if read != nil {
		path, ok := read.paths[blockID]
		if !ok {
			return model.BlockPath{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
		}
		return modelBlockPath(path), nil
	}
	if tree == nil {
		return model.BlockPath{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
	}
	path, err := pmdoc.BlockPathOf(tree, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}

// modelBlockPath is path as the API carries it, in entries of its own. Its table position's row,
// column, header and cells are shared with path, which pmdoc.BlockPathsAndTableRows shares across a table's paths and
// the read cache across every read of one stored head (documentRead); nothing writes them.
func modelBlockPath(path pmdoc.BlockPath) model.BlockPath {
	out := model.BlockPath{ID: path.ID, Type: path.Type, Path: make([]model.BlockPathEntry, len(path.Path))}
	for index, entry := range path.Path {
		out.Path[index] = model.BlockPathEntry(entry)
	}
	if path.Table != nil {
		table := model.TablePosition(*path.Table)
		out.Table = &table
	}
	return out
}

// JoinWrite takes the calling transaction's write to artifactID (joinLiveWrite) and changes
// nothing: it has every other process holding a room of the document store that room's updates
// (flushOtherRooms), takes the document owner's advisory lock and then its writer slot, and
// leaves the transaction's later document calls to find the write already open.
//
// It is where a transaction that reads the document under its advisory lock before it writes
// joins its write: a comment or an ask anchored to a mark the document already holds
// (api/anchors.go, resolveAnchor's mark_id branch), which verifies the mark, joins the write,
// pins the version its anchor names, and, for a comment, writes the comment's margin record into
// the same transaction after that (VerifyMark, JoinWrite, SnapshotVersion, ProjectMark - that
// order).
//
// The join comes after VerifyMark, not before it: VerifyMark waits for a mark whose append is
// still in flight and re-reads the document on each of the room's updates (marks.go), and a
// write joined before it would have the first of those reads take the fork under the document's
// advisory lock (readFork, headUnderDocumentLock) and freeze it, so the wait would read the same
// frozen tree while holding the lock the awaited append waits on.
//
// It comes before SnapshotVersion because that is the first call that takes the lock. Without
// the join the version's capture takes it with no write joined (captureLiveTextAndAuthors,
// headUnderDocumentLock), and the transaction's first join - a comment's margin write
// (applyMargin), or nothing at all on an ask, which pins its version over rooms that were never
// asked to store - then asks for the flush while the transaction holds the lock every other
// process's append waits on, so the flush is skipped and the other process's room is never stored
// (roomQueries.ask). The quote branch needs no call: MarkQuote joins the write before anything
// takes the lock.
//
// The write it opens is a write like any other - it waits for the transaction holding the slot,
// refuses a failed room and a shutting-down document - and it records what the read beside that
// owner lock answered (lockArtifactOwner, liveWrite.ownerClosed), which is what sends a comment's
// anchor on a closed issue down the cold fork (closedIssueCommentMark).
func (s *Service) JoinWrite(ctx context.Context, artifactID string) error {
	if s.shuttingDown(artifactID) {
		return ErrServiceUnavailable
	}
	if _, joined := txFromContext(ctx); !joined {
		return errUnjoined
	}
	_, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
	return err
}

// SnapshotVersion returns the current immutable version, adding an unnamed version only when the
// live content has changed since the previous one. The version a comment's anchor is pinned to
// under WithCommentMarks is taken on a closed issue's document too. A retired document
// (RetireDocument), read under the owner's lock the version write takes, is given no version: the
// write is refused with a RetiredDocumentError (retiredWriteRefusal).
func (s *Service) SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, false, decisionStepCases{})
}

// SettleVersion is SnapshotVersion written as the document's settlement writes its version
// (settlement.commitVersion), inside the caller's joined transaction and under the owner lock it
// holds: the version moves the open approval request as a settlement's does, keeping it with the
// person where it holds the text that person was asked about (MoveApprovalAsk's bySettlement,
// restoresApprovedText): byte for byte, or, where another renderer version stored that text or
// none stamped it, as stored text this build reads as the version's text (readsAs);
// on a closed issue it moves no request and carries no approval
// (versionWrite.closedIssue); and it opens, moves or deletes the edit notice as a settlement's
// version does (settledEditNotice). Under a context its caller marked as a comment's writes
// (WithCommentMarks) it runs owner-verified, so a closed issue's document takes it. It writes the
// version in the caller's transaction, after that transaction's own writes to the document, so
// every store built from the latest version - the block index and its block texts, the mentions'
// excerpts, and document_search and the issue's search vector, which the version's insert
// triggers - holds the document as those writes leave it when the transaction commits, where the
// settlement those writes arm would write the same version a settle delay later.
//
// It is that same version. The settlement versions the document when an update since the latest
// version changed its content and the latest version does not hold the rendering
// (latestVersionRow.holds: byte for byte, or, for a version another renderer version wrote or
// none stamped, as markdown this build reads as that rendering); a snapshot when the latest
// version does not hold the rendering and, where this renderer version wrote that version, an
// update since changed the content or its markdown does not read as the rendering
// (snapshotVersion). For a transaction that changed the content itself, both rules come to the
// latest version not holding the rendering. A renderer change alone writes no version under
// either rule, since the latest version holds the same tree in another renderer version's
// spelling (TestSettlementWritesNoVersionForAnotherRendererVersionsSpellingOfTheSameTree).
// It names no version, and keeps no editor of a closed issue's
// (versionWrite.keptEditor): the version credits this transaction's writer, whose change it holds,
// so its credit is never only a kept editor (settlementVersionCredit.kept). Its approval move and
// carry are the ones the settlement's version of the same text would make. The settlement
// the transaction's writes armed still runs: it finds no content changed since this version
// (contentChangedSinceVersion) and writes none, and it keeps what this leaves to it - the block-id
// stamp, the ask blocks' repairs and the document's pending-settlement row, with the editor a
// closed issue keeps past it (clearSettlementPending).
func (s *Service) SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, true, decisionStepCases{})
}

// snapshotVersion is SnapshotVersion, and SettleVersion where settles is set. steps names the
// phases of the decisions step whose own write the version is (versionWrite.steps): the step's own
// version write passes them (issueRestore.writeVersion), and every other caller the zero value.
// Where it writes no version, because the latest version holds the live document, it answers the
// rendering of the live document it compared with that version (VersionResult.held).
func (s *Service) snapshotVersion(ctx context.Context, artifactID string, actor model.Actor, settles bool, steps decisionStepCases) (VersionResult, error) {
	ctx = commentMarkOperation(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, nil)
	if err != nil {
		return VersionResult{}, err
	}
	latest, err := latestVersionAgainst(ctx, tx, artifactID, &rendered.markdown)
	if err != nil {
		return VersionResult{}, err
	}
	if latest.holds(ctx, tx, artifactID, rendered.markdown) {
		return VersionResult{Version: latest.Version, held: rendered}, nil // kept for one release: decisions-step
	}
	// A latest version another renderer version wrote holds that renderer's spelling of the
	// document: during a release two builds serve one database, and a renderer change
	// (pmdoc.RendererVersion) leaves every version stored before it in the spelling it had. Such a
	// version, and one no renderer version stamps, holds this rendering where its markdown reads as
	// it (holds, readsAs), whatever changed since, so an edit typed and undone after it writes no
	// version of a render change alone. A latest version this renderer version wrote holds it where
	// no update since changed the content (contentChangedSinceVersion), as settlement's test has
	// it, and its markdown reads as this rendering too, since an edit the room holds that its
	// persistence has not stored yet is in no update row. Either way the line feeds the two end in
	// do not count (pmdoc.SameRendering). That compare reads the stored markdown, which the read
	// against this rendering may have left unread (readText).
	if !pmdoc.OtherRenderer(latest.rendererVersion) {
		changed, err := contentChangedSinceVersion(ctx, tx, artifactID, latest.docUpdateVersion)
		if err != nil {
			return VersionResult{}, err
		}
		if !changed {
			if err := latest.readText(ctx, tx, artifactID); err != nil {
				return VersionResult{}, err
			}
			if versionReadsAs(ctx, tx, latest.reread(artifactID, wholeCauseRespelledVersion, false), latest.schemaVersion, rendered.markdown) {
				return VersionResult{Version: latest.Version, held: rendered}, nil // kept for one release: decisions-step
			}
		}
	}
	mergeAuthor(capture.authors, actor)
	// The owner's lock holds the issue's state under this write, and a closed issue refuses it -
	// except the version a comment's anchor is pinned to, which a closed issue takes like the
	// comment itself (WithCommentMarks, commentMarkOperation above), and the version a comment's
	// delete settles, which a closed issue takes like the delete. A retired document is refused
	// whatever its issue.
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return VersionResult{}, err
	}
	if !open && !isOwnerVerified(ctx) {
		return VersionResult{}, ErrIssueClosed
	}
	// A person's deletion of an answered ask's block in the browser that no settlement has
	// versioned is in the room this version takes: it is held as the removal of the person among
	// the room's authors, as the settlement this version stands in for holds it, against the room
	// as the transaction read it before its own operations (holdRoomRemovals, roomReadTree).
	if err := holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, rendered.tree), capture.roomAuthors()); err != nil {
		return VersionResult{}, err
	}
	closedIssue := settles && !open
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
		steps:            steps, // kept for one release: decisions-step
		closedIssue:      closedIssue,
		settlement:       settles,
	})
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.settledEditNotice(ctx, tx, artifactID, closedIssue, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

// versionReadsAs reports whether the stored markdown of version, a version any build may have rendered,
// reads as the document whose rendering is markdown: this build reads that stored text and
// renders it again, through the room's re-read cache (rereadFacts, which counts the render with
// version's cause and keeps what it left), and the two are one rendering (pmdoc.SameRendering,
// which compares the bytes pmdoc.RenderingSum is taken over, so the sums answer it). A warm room
// reads and renders each such version once; a cold edit renders it on every comparison.
// declared is the schema version the version declares (versions.Stored.SchemaVersion), admitted
// before the read (pmdoc.AdmitDeclared): a version that declares one this build does not read
// reads as no document, as one holding an element it does not know does.
// It is the one rule a whole document is compared by; a fragment cut from one is compared by
// pmdoc.FragmentReadsAs.
func versionReadsAs(ctx context.Context, tx pgx.Tx, version rereadVersion, declared int, markdown string) bool {
	if pmdoc.AdmitDeclared(declared) != nil {
		return false
	}
	entry, err := rereadFacts(ctx, tx, version)
	return err == nil && entry.sum == pmdoc.RenderingSum(markdown)
}

// readsAs compares a stored text with this build's rendering on read-only paths, admitting the
// schema version it declares first as versionReadsAs does.
func readsAs(stored string, declared int, markdown string) bool {
	if pmdoc.AdmitDeclared(declared) != nil {
		return false
	}
	again, rendered := renderAgain(stored)
	return rendered && pmdoc.SameRendering(again, markdown)
}

// renderAgain is what this build renders stored, a version's markdown that any build may have
// rendered, as (pmdoc.RenderingOf), and false where stored reads as no document or its tree does
// not render. The render it makes is recorded as every render of a whole document is
// (countDocumentRender).
func renderAgain(stored string) (string, bool) {
	again, read, err := pmdoc.RenderingOf(stored)
	if read {
		countDocumentRender(again)
	}
	return again, err == nil
}

// holdsVersionRendering reports whether the stored markdown of version, stamped stamp
// (renderer_version) and declaring the schema version declared, holds rendering, the document as
// this build renders it: byte for byte, or, for a version another renderer version wrote or none
// stamped (pmdoc.OtherRenderer), as markdown this build reads as that rendering (versionReadsAs).
// The read is made only for such a version and only once the bytes differ, so a version this
// renderer version wrote pays nothing for it.
func holdsVersionRendering(ctx context.Context, tx pgx.Tx, version rereadVersion, stamp *int, declared int, rendering string) bool {
	if version.stored == rendering {
		return true
	}
	return pmdoc.OtherRenderer(stamp) && versionReadsAs(ctx, tx, version.otherwiseBecause(wholeCauseOtherRenderer), declared, rendering)
}

// holdsRendering is the uncached rendering comparison used by read-only callers.
// Version writes use holdsVersionRendering to retain the same rule through the room cache.
func holdsRendering(stored string, stamp *int, declared int, rendering string) bool {
	return stored == rendering || pmdoc.OtherRenderer(stamp) && readsAs(stored, declared, rendering)
}

// versionTextRead reads version $2 of document $1 through the accessor. A null $3 checks only
// that the version holds text. Otherwise the text is read only when its size matches $3 or
// another renderer wrote it. The schema declaration is read beside the text before any parse.
var versionTextRead = `
		select case when $3::integer is null then ''
		            when ` + versions.DocumentSizeOf("v") + ` = $3 or v.renderer_version is distinct from $4
		            then ` + versions.TextOf("v") + ` end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0)
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

// readVersionText reads a version's text, renderer stamp and schema declaration through
// (artifact_id, number), in one statement. With rendering, it fetches text only if its byte size
// matches or pmdoc.OtherRenderer applies. DocumentSizeOf reads the size without decoding the text.
// Only these cases can match holdsRendering.
//
// A nil rendering requests no text. A non-nil empty-string result then confirms that the version
// holds document text (versions.IsDocument), whole or as a delta. The excerpt reconciliation needs
// only that presence check for a document it could not read or that has no stored state
// (recordReconciledExcerpts); an empty read is the rendering "", compared as any other is
// (textWithBlocksAndState).
//
// A missing version, or one that holds no document text (a file version), answers nil, without an
// error. So does a text excluded by the size filter.
func readVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendering *string) (stored *string, stamp *int, declared int, err error) {
	var size any
	if rendering != nil {
		size = len(*rendering)
	}
	err = tx.QueryRow(ctx, versionTextRead, artifactID, number, size, pmdoc.RendererVersion).Scan(&stored, &stamp, &declared)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, 0, nil
	}
	if err != nil {
		return nil, nil, 0, fmt.Errorf("read document version %d: %w", number, err)
	}
	return stored, stamp, declared, nil
}

// prevalidateLiveOperations checks table anchors before the actual edit. A cold document
// supplies a whole tree. Otherwise speculation collects table-mark snapshots, then database
// checks run after the document is restored. The write transaction re-derives those snapshots
// before it writes. A placement refusal of the batch names an anchor only where the identical
// batch sent there is taken, as the write's own refusal does (qualifyPlacementRetries).
func (s *Service) prevalidateLiveOperations(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, actor model.Actor) ([]tableAnchorSnapshot, error) {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return nil, errUnjoined
	}
	refusal := &batchWrite{ops: ops, precondition: precondition}
	// Keep the decoded state until readFork takes the document lock. If a room
	// opens before then it wins; otherwise coldFork checks the state's full stamp
	// and reuses it instead of loading and decoding the same history twice.
	if !write.opened && len(write.updates) == 0 {
		live, err := s.residentRoom(ctx, artifactID)
		if err != nil {
			return nil, err
		}
		if live == nil {
			loaded, err := s.loadStoredDocument(ctx, artifactID)
			if err != nil {
				return nil, err
			}
			currentBlockWork().loadedState(blockWorkColdLoad)
			tree, err := treeOf(loaded.Doc)
			if err != nil {
				return nil, err
			}
			write.prevalidated = &loaded
			snapshots, err := s.prevalidateOperations(ctx, artifactID, tree, ops)
			if err != nil {
				return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, tree, refusal, actor, func() (string, error) {
					return documentMarkdown(tree)
				}, func() (*crdt.Doc, error) { return loaded.Doc, nil }, err)
			}
			return snapshots, nil
		}
	}
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	checks := &tableAnchorChecks{}
	var batchErr error
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		layout, markdown := heldLayout(write)
		sparse, err := s.newSparseBatch(txn, txn.GetXmlFragment(fragmentName), layout, markdown, false)
		if err != nil {
			return err
		}
		before, err := sparse.token()
		if err != nil {
			return err
		}
		_, batchErr = applyBatch(sparseBatchTree(sparse), ops, checks.collectTableAnchor, before)
		return nil
	}); err != nil {
		return nil, err
	}
	snapshots, err := s.checkTableAnchorReads(ctx, artifactID, checks.tableChecks, batchErr)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) {
		return snapshots, err
	}
	// A placement refusal's anchors are judged against the whole document, as a cold
	// prevalidation judges them above: the block-id repair its anchors wait on can stand in a
	// block the batch did not read. The document is read whole only once the batch is refused.
	whole, readErr := s.docTree(ctx, artifactID)
	if readErr != nil {
		return nil, readErr
	}
	return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, whole, refusal, actor, func() (string, error) {
		return documentMarkdown(whole)
	}, func() (*crdt.Doc, error) { return s.writeStateDocument(write) }, err)
}

// tableAskAnchorsQuery and tableCommentAnchorsQuery read each row of their table that is
// anchored on the document bound to $1 and records one of the marks bound to $2. Each finds its
// rows through its table's anchor index (anchorTarget.anchoredOn), so the read goes by the
// document's anchors rather than by the table; the text of each is built once, as the edit
// validation's statements are. Their caller's doc says why they take no row lock
// (checkTableAnchorRows).
var (
	tableAskAnchorsQuery = `
		select id::text, anchor->>'mark_id', state
		from asks
		where ` + asksAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`
	tableCommentAnchorsQuery = `
		select id::text, anchor->>'mark_id', resolved
		from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`
)

// checkTableAnchorRows refuses a table edit that would remove a row or column holding an open
// ask's or an unresolved comment's anchor, reading those rows as they stand. It takes no row
// lock: the caller holds the document owner's lock (joinLiveWrite), and every writer of an
// anchored ask or comment - its transitions, resolution, reopening, anchor refresh - takes that
// lock first, so what this reads holds still until the edit commits.
func checkTableAnchorRows(ctx context.Context, tx pgx.Tx, artifactID string, snapshots []tableAnchorSnapshot) error {
	byMark := make(map[string]tableAnchorSnapshot)
	for _, snapshot := range snapshots {
		for _, markID := range snapshot.markIDs {
			byMark[markID] = snapshot
		}
	}
	if len(byMark) == 0 {
		return nil
	}
	markIDs := make([]string, 0, len(byMark))
	for markID := range byMark {
		markIDs = append(markIDs, markID)
	}
	sort.Strings(markIDs)
	seen := make(map[string]struct{}, len(markIDs))
	var active []string
	rows, err := tx.Query(ctx, tableAskAnchorsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("read table ask anchors: %w", err)
	}
	for rows.Next() {
		var id, markID, state string
		if err := rows.Scan(&id, &markID, &state); err != nil {
			rows.Close()
			return fmt.Errorf("scan table ask anchor: %w", err)
		}
		seen[markID] = struct{}{}
		if state == "open" {
			active = append(active, "ask "+id+" (anchor "+markID+")")
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate table ask anchors: %w", err)
	}
	rows.Close()

	rows, err = tx.Query(ctx, tableCommentAnchorsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("read table comment anchors: %w", err)
	}
	for rows.Next() {
		var id, markID string
		var resolved bool
		if err := rows.Scan(&id, &markID, &resolved); err != nil {
			rows.Close()
			return fmt.Errorf("scan table comment anchor: %w", err)
		}
		seen[markID] = struct{}{}
		if !resolved {
			active = append(active, "comment "+id+" (anchor "+markID+")")
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate table comment anchors: %w", err)
	}
	rows.Close()
	for _, markID := range markIDs {
		if _, found := seen[markID]; !found {
			snapshot := byMark[markID]
			return &ErrInvalidOp{Field: "index", Reason: fmt.Sprintf("%s index %d has unindexed anchor mark: %s", snapshot.axis, snapshot.index, markID)}
		}
	}
	if len(active) == 0 {
		return nil
	}
	sort.Strings(active)
	first := byMark[markIDs[0]]
	return &ErrInvalidOp{Field: "index", Reason: fmt.Sprintf("%s index %d would remove active anchors: %s", first.axis, first.index, strings.Join(active, ", "))}
}

func (s *Service) warmLiveDocument(ctx context.Context, artifactID string) error {
	err := s.srv.Apply(ctx, artifactID, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	return nil
}

// currentToken is the whole-document token of the document the caller sees, for an edit that
// applies no operation and so writes no tree of its own to take one from.
func (s *Service) currentToken(ctx context.Context, artifactID string) (string, error) {
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	// A write whose last agent edit ran on a sparse document holds a tree whose untouched blocks
	// it never read, which no token encodes: the token of the state that write stands at is
	// streamed from the document instead (streamWriteToken).
	if !holdsUnreadBlock(tree) {
		return nodeToken(tree)
	}
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return "", fmt.Errorf("read the document token: the tree holds a block no read of this transaction filled, and the transaction holds no write of %s", artifactID)
	}
	return s.streamWriteToken(ctx, write)
}

// ApplyOps resolves every requested operation against the document's one Yjs
// transaction. A conditional edit checks its precondition, resolves the batch,
// and writes the plan inside that transaction, so no live writer can enter the
// check-to-apply window. An edit whose live state would pass the decode cap, because of the items
// the document's earlier versions deleted, is stored as a fresh history of the document while no
// room of it may be open (capRebuildEdit, rebuildUpload), and is refused otherwise, as the
// decode cap's ErrDocumentTooLarge, which the route serves as the edit's own refusal
// (isEditRefusal).
func (s *Service) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return EditOutcome{}, errUnjoined
	}
	// What this edit costs is counted from here: the block-work recorder starts a record of its
	// own (BlockWorkForTest), and a write its transaction already holds starts the counts its
	// line reports (logAgentEdit). A write this edit opens itself starts at zero.
	s.startBlockWork()
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		write.startAgentEdit()
	}
	if precondition == nil {
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor)
	}
	// The live document's locks, in their order (see liveWrite): its owner's lock and, unless the
	// room has failed, its writer slot; then its advisory lock, held from before the table anchor
	// rows are locked. The write's read of the document takes the lock again with the head
	// (readFork), after the table check, so the precondition is checked on the document the batch
	// is applied to. A document no room holds is forked from the store under that lock (coldFork),
	// which loads no room while the lock is held.
	if _, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID); err != nil {
		return EditOutcome{}, err
	}
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return EditOutcome{}, err
	}
	if len(ops) == 0 {
		// No operation to apply, so the document this check read is the document the caller's
		// next edit meets: its token is that edit's precondition.
		tree, err := s.docTree(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		token, err := checkEditPrecondition(tree, *precondition)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var (
		err       error
		outcome   EditOutcome
		snapshots []tableAnchorSnapshot
	)
	if hasTableAnchorMutation(ops) {
		snapshots, err = s.prevalidateLiveOperations(ctx, tx, artifactID, ops, precondition, actor)
		if err != nil {
			return EditOutcome{}, fmt.Errorf("prevalidate live document operations: %w", err)
		}
	}
	if err := checkTableAnchorRows(ctx, tx, artifactID, snapshots); err != nil {
		return EditOutcome{}, err
	}
	refusal := &batchWrite{ops: ops, precondition: precondition}
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{refuse: refusal, capRebuild: capRebuildEdit}, nil, func(txn *crdt.Transaction) (pmdoc.ValidDocument, pmdoc.ValidDocument, anchorWatch, operationTouch, error) {
		return s.runEditBatch(ctx, artifactID, txn, ops, precondition, snapshots, nil, &outcome, dropperOf(ctx, actor), refusal)
	})
	if err != nil {
		// A batch that resolved and wrote nothing is not a failure: it is the verdict the route
		// mints no version for.
		if errors.Is(err, websocket.ErrNoChanges) {
			return outcome, nil
		}
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	return outcome, nil
}

// runEditBatch is the body both edit routes run inside their one speculation (ApplyOps,
// applyOpsUnconditional): the sparse document the batch reads its blocks into, the document
// token before it, the precondition, the block-id stamp, the batch itself and its tail
// (finishBatch). It answers the document the batch started from, the document it left and the
// anchor sums the token passes read, which is everything the operation weighs it by
// (applyLiveOperation), and writes the route's verdict into outcome.
//
// Nothing here reads the whole document: the token, the census and the block bounds are
// streamed passes, and the blocks are read one by one as the operations name them.
func (s *Service) runEditBatch(ctx context.Context, artifactID string, txn *crdt.Transaction, ops []model.EditOp,
	precondition *model.EditPrecondition, snapshots []tableAnchorSnapshot, validate operationValidator,
	outcome *EditOutcome, by dropper, refusal *batchWrite) (pmdoc.ValidDocument, pmdoc.ValidDocument, anchorWatch, operationTouch, error) {
	none := pmdoc.ValidDocument{}
	fragment := txn.GetXmlFragment(fragmentName)
	// The clock the write has reached, read inside the speculation before it writes: the line
	// between the text this batch inserts and everything the write wrote before it.
	since := txn.StateVector()[authoredClient(ctx, artifactID)]
	write := joinedLiveWrite(ctx, artifactID)
	layout, markdown := heldBatchLayout(write)
	sparse, err := s.newSparseBatch(txn, fragment, layout, markdown, precondition != nil)
	if err != nil {
		return none, none, anchorWatch{}, operationTouch{}, err
	}
	if err := measureOwedIndexTotals(sparse, write); err != nil {
		return none, none, anchorWatch{}, operationTouch{}, err
	}
	start := sparseBatchTree(sparse)
	// The token of the live document and, in the same pass, the anchor marks its text carries,
	// which the growth weigh measures the write against (anchorWatch).
	beforeMarks, beforeSum := anchorMarkSum()
	before, err := sparse.tokenWithMarks(beforeMarks)
	if err != nil {
		return none, none, anchorWatch{}, operationTouch{}, err
	}
	if precondition != nil {
		if before, err = sparse.checkPrecondition(before, *precondition); err != nil {
			return none, none, anchorWatch{}, operationTouch{}, adviseRemovedPreconditionBlock(start, ops, err)
		}
	}
	if len(snapshots) > 0 {
		if err := verifyTableAnchors(start, ops, snapshots, before); err != nil {
			return none, none, anchorWatch{}, operationTouch{}, err
		}
	}
	// Block addressing (delete/move by id, whole-text delete) needs every block identified; a
	// browser-authored block the closer has not yet stamped gets its id here, and the same ids
	// persist through the update below.
	stamped, repaired, outsideSchema, err := stampSparseAskBlockIDs(sparse)
	if err != nil {
		return none, none, anchorWatch{}, operationTouch{}, err
	}
	if repaired {
		sparse.layout, err = sparse.layout.WithStampedStoredIDs(sparse.markdown, sparse.doc, sparse.census.RepairBlocks())
		if err != nil {
			return none, none, anchorWatch{}, operationTouch{}, err
		}
		if write != nil {
			write.batchLayout = sparse.layout
		}
	}
	batch, err := applyBatch(start, ops, validate, before)
	if err != nil {
		// A tried placement refusal is judged against the document the batch started from once
		// the speculation has ended (qualifyPlacementRetries), unless this edit's stamp gave a
		// block an id: the request then read the document before those ids, and the refusal
		// names no anchor, as it names none for no document at all.
		var placement *ErrInsertDoesNotFit
		if repaired || !errors.As(err, &placement) || !placement.tried {
			return none, none, anchorWatch{}, operationTouch{}, err
		}
		startValid, validErr := pmdoc.ValidateDocument(sparse.doc, "the sparse document")
		if validErr != nil {
			return none, none, anchorWatch{}, operationTouch{}, err
		}
		return startValid, none, anchorWatch{}, operationTouch{}, err
	}
	var unguarded []model.EditBlockPrecondition
	if precondition != nil {
		if unguarded, err = requirePreconditionCoverage(start, ops, *precondition, before); err != nil {
			return none, none, anchorWatch{}, operationTouch{}, err
		}
	}
	verdict, written, anchors, touched, err := s.finishBatch(ctx, artifactID, sparse, batch, len(ops), since, stamped, beforeSum(), by, refusal)
	if err != nil {
		return none, none, anchorWatch{}, operationTouch{}, err
	}
	verdict.UnguardedBlocks = unguarded
	touched.repaired = outsideSchema
	*outcome = verdict
	// The document the batch started from is the sparse one, whose stand-ins the blocks it read
	// fill in place: the operation weighs the write against it and reads the ask blocks it added
	// off it (applyLiveOperation).
	startValid, err := pmdoc.ValidateDocument(sparse.doc, "the sparse document")
	if err != nil {
		return none, none, anchorWatch{}, operationTouch{}, documentSchemaError(err)
	}
	return startValid, written, anchors, touched, nil
}

// heldLayout is the layout of the rendering write holds of the document its next batch starts
// from, as an edit's own copy (pmdoc.Layout.ForEdit), with that rendering's markdown, and nil
// where it holds none - a write whose room lost its rendering, whose batch then renders the
// document whole (wholeCauseNoRendering).
func heldLayout(write *liveWrite) (*pmdoc.Layout, string) {
	if write == nil {
		return nil, ""
	}
	held, _ := write.spliceInto()
	if held == nil {
		return nil, ""
	}
	return held.layout.ForEdit(), held.markdown
}

// stampSparseAskBlockIDs stamps the sparse document's block ids before the batch reads them.
// The census names every top-level block the stamp needs (BlockIDCensus.RepairBlocks);
// those blocks are filled and stamped through pmdoc.EnsureBlockIDsSparse. It answers the renamed
// ask blocks, whether any id changed, and whether a typed block lacked its id before the stamp.
// Only that last case puts the unstamped document outside the Proof schema.
// registerStampedAskBlocks stages renamed ids and authors only for the transaction's own write;
// a later batch refusal must leave no rename in the room.
func stampSparseAskBlockIDs(sparse *sparseBatch) ([]stampedAsk, bool, bool, error) {
	outsideSchema := false
	for _, index := range sparse.census.RepairBlocks() {
		if err := sparse.fill(index); err != nil {
			return nil, false, false, err
		}
		outsideSchema = outsideSchema || typedBlockWithoutID(sparse.stand[index])
	}
	before := askBlockOrder(sparse.doc)
	stamped, err := pmdoc.EnsureBlockIDsSparse(sparse.doc, sparse.census)
	if err != nil {
		return nil, false, false, err
	}
	if len(before) == 0 {
		return nil, stamped > 0, outsideSchema, nil
	}
	return stampedAskBlocks(before, askBlockOrder(sparse.doc)), stamped > 0, outsideSchema, nil
}

// typedBlockWithoutID reports whether block, or a block inside it, is a typed block with no id.
// The renderer writes a typed block's id on its directive line and refuses one that has none, so
// a document holding one renders as outside the Proof schema. Every other block renders without
// its id, so a missing id there leaves the document readable.
func typedBlockWithoutID(block *pmdoc.Node) bool {
	found := false
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) && node.ID() == "" {
			found = true
		}
		return !found
	})
	return found
}

// finishBatch is the tail both edit routes run once their batch has applied (runEditBatch): the
// block ids the result still lacks, the two ask rules it is held to, the write of the blocks the
// batch changed, the token of the document that write left, the rendering of what the batch
// wrote, and the outcome the route answers with, read back where the batch changed the document.
//
// The write comes before the token: the token is streamed from the document the transaction now
// holds, with no substitution, so an insert or a delete of a top-level block is in it.
// Changed compares that token with the one the batch started from.
//
// The rendering is the batch's blocks spliced into the one the write already holds
// (spliceWritten): it is the version's markdown, the bytes and offsets the read-back names its
// blocks from, and the layout the growth weigh measures (operationRendering). A declined splice
// reads every block the batch did not read and renders the document whole, counted with the
// decline's cause.
func (s *Service) finishBatch(ctx context.Context, artifactID string, sparse *sparseBatch, batch editBatch, ops int,
	since uint64, stamped []stampedAsk, beforeSum int, by dropper, refusal *batchWrite) (EditOutcome, pmdoc.ValidDocument, anchorWatch, operationTouch, error) {
	refuse := func(err error) (EditOutcome, pmdoc.ValidDocument, anchorWatch, operationTouch, error) {
		return EditOutcome{}, pmdoc.ValidDocument{}, anchorWatch{}, operationTouch{}, err
	}
	var err error
	if batch, err = settleBatchTree(batch); err != nil {
		return refuse(err)
	}
	next := batch.tree
	refusal.dropped, refusal.dropAfter, refusal.by = droppedAskBlocks(batch.beforeTree, next), next, by
	valid, err := pmdoc.ValidateDocument(next, "UpdateDocumentBlocks")
	if err != nil {
		return refuse(err)
	}
	runs, _ := sparse.runs(next)
	touched := sparse.touchedBlocks(next, runs)
	only := touched.ids
	if sparse.layout.TransactionReaderRefused() {
		// The whole updater can rewrite text in blocks the sparse operations kept. Its loss
		// record must include those actual insertions, not only the operations' targets.
		only = nil
	}
	if err := recordInsertedText(ctx, artifactID, "", false, sparse.fragment, since, only, batch.writes, func() error {
		var err error
		if sparse.layout.TransactionReaderRefused() {
			// The whole write judges next against what the fragment holds (pmdoc.Update reads
			// it), since the batch holds no whole tree of it to pass as held.
			err = pmdoc.Update(sparse.txn, sparse.fragment, valid.Node())
		} else {
			err = pmdoc.UpdateDocumentBlocks(sparse.txn, sparse.fragment, valid, runs)
		}
		if err != nil {
			return err
		}
		s.registerStampedAskBlocks(ctx, artifactID, stamped)
		return nil
	}); err != nil {
		return refuse(err)
	}
	afterMarks, afterSum := anchorMarkSum()
	after, err := sparse.tokenWithMarks(afterMarks)
	if err != nil {
		return refuse(err)
	}
	anchors := anchorWatch{beforeSum: beforeSum, afterSum: afterSum(), summed: true}
	batch.after = after
	outcome, written, err := batch.outcome(ops)
	if err != nil {
		return refuse(err)
	}
	// What the batch computed of the document it left, for the operation recording it to take
	// (batchResult): the rendering its blocks splice into the one the write holds, the cause a
	// decline named, and the token the pass above streamed of that document.
	write := joinedLiveWrite(ctx, artifactID)
	result := batchResult{tree: written.Node(), token: outcome.Token}
	// What the batch wrote is what the runs changed, inserted or deleted, which is not the same
	// as what the token says: a move of one of two identically worded neighbours writes blocks
	// and leaves the token as it was (editBatch.outcome). The rendering the operation leaves
	// must describe the document either way, so the splice runs on what was written.
	wrote := false
	for _, run := range runs {
		if run.Edit != pmdoc.BlockKept {
			wrote = true
			break
		}
	}
	if write != nil && wrote {
		held, missing := write.spliceInto()
		result.rendered, result.cause = spliceWritten(held, missing, sparse, written.Node())
	}
	if write != nil {
		write.keepBatchResult(&result)
	}
	if wrote && result.rendered == nil {
		// A declined splice renders the document whole, which needs every block of it: the
		// blocks the batch never read are read here, once, and the trees it left hold them from
		// then on, since every tree of the batch shares its stand-ins.
		//
		// That render is made here and once: its markdown and offsets are the bytes the
		// read-back names its blocks from, and its layout and markdown are the rendering the
		// operation leaves, which takes it rather than rendering the document again
		// (operationRendering). A write with no rendering of its own renders nothing here: it
		// holds no batch result to take, and the operation renders what it left.
		if err := sparse.fillAll(); err != nil {
			return refuse(err)
		}
		if write != nil {
			done := wholeRenderAt("writtenRendering", result.cause)
			markdown, offsets, layout, renderErr := writtenRendering(nil, write.forkRead.warm(), written)
			done()
			if renderErr != nil {
				return refuse(renderErr)
			}
			result.rendered = &renderedTree{tree: written.Node(), markdown: markdown, offsets: offsets, layout: layout}
		}
	}
	// A batch that left the document as it was wrote nothing to read back, so it pays for no
	// render of the document.
	if outcome.Changed {
		// The edit changed the document, so the write it runs on logs what it cost once it
		// commits (logAgentEdit).
		if write != nil {
			write.noteAgentEdit()
		}
		// Exercise the recorder's whole-render control on either path (renderWholeForTest).
		s.renderWholeForTest("read-back", written)
		if result.rendered != nil {
			// The read-back names its blocks from the bytes and offsets the splice wrote, or
			// from the one whole render a declined splice made above, so the edit renders the
			// document once at most for that result.
			outcome.Written, err = batch.readBackOf(written, result.rendered.markdown, result.rendered.offsets)
		} else {
			done := wholeRenderAt("read-back", result.cause)
			outcome.Written, err = batch.readBack(written)
			done()
		}
		if err != nil {
			return refuse(err)
		}
	}
	refusal.batch, refusal.valid = batch, written
	if result.rendered != nil {
		if err := refusal.prepareStored(sparse.layout, result.rendered.layout); err != nil {
			return refuse(err)
		}
	}
	return outcome, written, anchors, touched, nil
}

// applyOpsUnconditional preserves the precondition-free edit path's existing validation and
// live-mutation behavior. Its batch below runs inside the operation's one speculation on the
// sparse document (runEditBatch), never on the live room's own tree: applyLive refuses an
// unjoined context (errUnjoined), a structural guarantee rather than a rule this function keeps.
func (s *Service) applyOpsUnconditional(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor) (EditOutcome, error) {
	if len(ops) == 0 {
		// Nothing to apply: the caller still gets the token of the document as it stands, the
		// precondition its next edit passes.
		token, err := s.currentToken(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var outcome EditOutcome
	refusal := &batchWrite{ops: ops}
	var snapshots []tableAnchorSnapshot
	var validate operationValidator = refusal.collectTableAnchor
	if hasTableAnchorMutation(ops) {
		write, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		// Read before the table check so even a refused unconditional batch leaves its
		// transaction a read point. A commit during the check's row wait sends the operation
		// to the write's stored state. Conditional edits instead validate the current document
		// before taking their write's read point (ApplyOps, prevalidateLiveOperations).
		if err := s.openWrite(ctx, write); err != nil {
			err = invalidBlockPointerOp(err)
			if isEditRefusal(err) {
				return EditOutcome{}, err
			}
			return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
		}
		tx, _ := txFromContext(ctx)
		snapshots, err = s.prevalidateLiveOperations(ctx, tx, artifactID, ops, nil, actor)
		if err != nil {
			err = invalidBlockPointerOp(err)
			if isEditRefusal(err) {
				return EditOutcome{}, err
			}
			return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
		}
		if err := checkTableAnchorRows(ctx, tx, artifactID, snapshots); err != nil {
			return EditOutcome{}, err
		}
		validate = nil
	}
	err := s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{refuse: refusal, capRebuild: capRebuildEdit}, nil, func(txn *crdt.Transaction) (pmdoc.ValidDocument, pmdoc.ValidDocument, anchorWatch, operationTouch, error) {
		return s.runEditBatch(ctx, artifactID, txn, ops, nil, snapshots, validate, &outcome, dropperOf(ctx, actor), refusal)
	})
	if err != nil {
		if errors.Is(err, websocket.ErrNoChanges) {
			return outcome, nil
		}
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	return outcome, nil
}

// startTree is the tree a mutate starts from: current, applyLive's own read of the fork, or, when
// that tree is outside the schema (nil), the fork read again, for the refusal its caller answers
// or the repair it makes.
func startTree(current pmdoc.ValidDocument, txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	if current.Node() != nil {
		return current, nil
	}
	countWholeRead("ReadInTransaction")
	return treeInTransaction(txn)
}

// KeepAskBlockInStep writes ask's state, as the answer, resolve and decline routes leave it, into
// the ask's own block, in the transaction ctx joined, as the release before writes it, at once
// rather than at the document's next settlement, so the settlement the write arms writes a
// version showing it. While another build serves (anotherBuildServes), whose pages read an ask's
// state from its block, it writes the attributes the roll window keeps in step with the asks row
// (rollWindowAskAttributes); an answer the document has no room for, by what one upload may hold
// (answerHasRoom), is written without its words - the block says who answered and when
// (rollWindowAskAttributesWithheld) - and the ask keeps it whole, as the release before writes
// such a block. Once the fleet is one build it writes the ones a version keeps (keptAskState): the
// state, and for an answer who answered and when, which the release before's readers of a stored
// version read the ask's state from, and never the answer's words. An ask with no block, and a
// block the document no longer holds as an ask, are written nothing, and so is a block whose
// document is retired (RetireDocument), read under the document owner's lock
// (retiredUnderOwnerLock): the answer, resolution or decline is taken, and the retired document,
// which takes no new text, gets none. It serves the roll window's write and the form a version
// keeps (root-deletes.txt lists it under stored-ask-state), so it goes with the last of those.
//
// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func (s *Service) KeepAskBlockInStep(ctx context.Context, ask model.Ask, actor model.Actor) error {
	if ask.BlockID == nil {
		return nil
	}
	if ask.BlockArtifactID == nil {
		return fmt.Errorf("ask %q has block id without block artifact", ask.ID)
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	retired, err := retiredUnderOwnerLock(ctx, tx, *ask.BlockArtifactID)
	if err != nil || retired {
		return err
	}
	twoBuilds, err := anotherBuildServes(ctx, tx)
	if err != nil {
		return err
	}
	// Once the fleet is one build, ask holds what the route states on the ask's node in this
	// transaction, its writes queued behind this one, so the block is written from the node as the
	// commit leaves it.
	keep := fleetAskAttributes(twoBuilds, ask, "")
	err = s.applyLiveWriting(ctx, *ask.BlockArtifactID, actor, func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		valid, err := startTree(current, txn)
		if err != nil {
			return pmdoc.ValidDocument{}, err
		}
		tree := valid.Node()
		var block *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == *ask.BlockID {
				block = node
			}
			return block == nil
		})
		if block == nil || !pmdoc.TypeWaitsOnPerson(block.Type) {
			return valid, nil
		}
		kept := attributesOf(block)
		if !keep(kept) {
			return valid, nil
		}
		if holdsAnswerWords(kept) {
			room, err := answerHasRoom(tree, block, kept.Attrs)
			if err != nil {
				return pmdoc.ValidDocument{}, err
			}
			if !room {
				s.log().Warn("dispatch: an answer is left out of its block", "room", *ask.BlockArtifactID, "block", *ask.BlockID, "ask", ask.ID)
				kept = attributesOf(block)
				if !rollWindowAskAttributesWithheld(ask, "")(kept) {
					return valid, nil
				}
			}
		}
		names := pmdoc.ServerAttributesInMarkdown(kept.Type)
		attributes := make(pmdoc.BlockValues, len(names))
		for _, name := range names {
			attributes[name] = kept.Attrs.Block[name]
		}
		next, err := pmdoc.SetBlockAttributes(tree, *ask.BlockID, attributes)
		if err != nil {
			return pmdoc.ValidDocument{}, err
		}
		if err := pmdoc.Update(txn, txn.GetXmlFragment(fragmentName), next); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		return writtenDocument(next)
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return wrapUnlessTooLarge(err, "keep an ask block in step with its ask")
	}
	return nil
}

// NamedVersion records the live document as a deliberately named immutable version. Like
// SeedText and SnapshotVersion it runs inside the caller's joined transaction, which credits
// its authors and publishes its events when it commits (Ledger.Commit). It takes the document
// owner's lock first, the lock its capture's read takes (joinRead) and holds to the version's
// write, and refuses there a closed issue's document (ErrIssueClosed) and a retired document
// (RetireDocument), which takes no new text, with a RetiredDocumentError (retiredWriteRefusal):
// neither is read, so no room of a retired document is loaded for it, and neither is versioned.
func (s *Service) NamedVersion(ctx context.Context, artifactID, summary string, actor model.Actor) (VersionResult, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return VersionResult{}, err
	}
	if !open {
		return VersionResult{}, ErrIssueClosed
	}
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, &actor)
	if err != nil {
		return VersionResult{}, err
	}
	// The room's removals no settlement holds yet, as SnapshotVersion holds them (holdRoomRemovals).
	if err := holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, rendered.tree), capture.roomAuthors()); err != nil {
		return VersionResult{}, err
	}
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		named:            true,
		summary:          new(summary),
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
	})
	if err != nil {
		return VersionResult{}, err
	}
	// A person's credit in this version opens the edit notice: the owner lock this transaction
	// holds keeps the sweep's lock order (sendEditNotice).
	if err := s.recordEditNotice(ctx, tx, artifactID, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

// serviceTransact wraps Server.Apply's transact so the room's update observer can tell the
// service's own repairs - the sweep of marks no row records - from browser peers' edits, and
// credits their changes to no one: the Apply call's origin is registered in serviceOrigins on the
// first transaction and forgotten by release. Observers fire before a transaction returns, so
// release is safe once the Apply callback is done with transact.
func (s *Service) serviceTransact(transact func(func(*crdt.Transaction))) (wrapped func(func(*crdt.Transaction)), release func()) {
	var origin any
	wrapped = func(inner func(*crdt.Transaction)) {
		transact(func(txn *crdt.Transaction) {
			if origin == nil {
				origin = txn.Origin
				s.serviceOrigins.Store(origin, struct{}{})
			}
			if s.inServiceTransaction != nil {
				s.inServiceTransaction(txn)
			}
			inner(txn)
		})
	}
	release = func() {
		if origin != nil {
			s.serviceOrigins.Delete(origin)
		}
	}
	return wrapped, release
}

// registerStampedAskBlocks stages, on the write's own liveWrite (joinedLiveWrite - every caller
// is joined, applyLive refuses otherwise before the mutate closure this always runs inside ever
// starts), every id the stamp (stampSparseAskBlockIDs) renamed - for applyLive's own before/after diff
// to exclude, via write.renamedAskBlockIDs - and the author carried forward for each one that has
// a recorded author to carry (carriedAskAuthors, the same rule a settlement's or the backfill's
// own suppressed stamp applies), via write.carriedAskAuthors. Neither is written into the room's
// own bookkeeping here: Ledger.creditRooms registers both only once the write they belong to
// actually commits, the same point it already registers write.addedAskBlockIDs, since a write
// refused after this call returns (growth, a later validation failure) must not leave the room
// holding a trace of it. Call once stampSparseAskBlockIDs has run.
func (s *Service) registerStampedAskBlocks(ctx context.Context, room string, stamped []stampedAsk) {
	if len(stamped) == 0 {
		return
	}
	write := joinedLiveWrite(ctx, room)
	renamed := make(map[string]struct{}, len(stamped))
	for _, ask := range stamped {
		renamed[ask.minted] = struct{}{}
	}
	mergeInto(&write.renamedAskBlockIDs, renamed)

	state := s.lockState(room)
	carried := state.carriedAskAuthors(stamped)
	s.unlockState(room, state)
	mergeInto(&write.carriedAskAuthors, carried)
}

// captureLiveTextAndAuthors is the tree a version records and whom it lists, its authors taken
// under the document's advisory lock. A transaction with a write of its own versions that write's
// state (captureWrite). Without one, it takes the document's locks in their order (see liveWrite)
// before anything else: the owner's lock and the writer slot, the room loaded, then the advisory
// lock, which every write to the pending authors and every in-flight credit's landing hold, so the
// authors it reads stay where it read them until the version's transaction ends. It reads the room
// at an exact commit position (readPoint) and stores every update of the room through it that no
// writer has stored yet before the version (Ledger.flushThrough), then takes the head those
// appends leave (transactionHead), which the version records as its doc_update_version, so that
// cursor holds every update the version's text does.
// It lists the pending authors it reads after those appends, which wrote the authors of the
// updates they stored, and the in-flight credits observed before its read: a credit observed
// after, for a change the version does not hold, stays pending for the next version.
// The room is read inside the Apply that loads it, as docTree reads it: a room looked up again
// once that Apply returned can have been evicted in between.
//
// A version is never rendered from a room behind the durable head (the gate's derived rule,
// appendDerived): with two envoy-dispatch processes on one Postgres, that room can lack what the
// other process appended until its catch-up takes it in, and the version would record that
// update's cursor over text missing it, so no later settlement would version those words either.
// A room found behind the head inside the Apply, under the document's advisory lock
// this transaction holds, is versioned from the stored document instead, as a write behind the
// head forks from it (coldFork), and stores nothing of the room. That holds no change still in
// flight in the room, so the version lists none of the room's in-flight credits
// (withoutInflight): a credit whose append lands later is owed then, and one whose append the gate
// refuses is credited again when its browser resends the edit.
//
// The other version taken from the stored document, storing nothing of the room, is a comment's
// anchor on a closed issue (closedIssueCommentAnchor), whose room holds updates the store will
// never take. It is decided before the room is read, because such a version reads none of it,
// and before anything is stored rather than from a refused flush: the gate cuts a flush of the
// room's run at the first update its closed issue no longer admits, and a flush cut that way
// answers ErrIssueClosed and records nothing, so a version that learned of the close there would
// roll its transaction back and take the comment with it (Service.flushThrough). Decided first,
// the transaction appends nothing of the room at all, and the read of the pool that owns loads is
// exact: this transaction holds the document's advisory lock from the head it read
// (headUnderDocumentLock), so the store stands at that head and no append can move it
// (storedWithUpdates). The mark such a version pins is the store's too: VerifyMark reads the
// same stored tree for it, so a mark only the room holds is no anchor at all
// (closedIssueCommentAnchor).
func (s *Service) captureLiveTextAndAuthors(ctx context.Context, room string, actor *model.Actor) (renderedTree, authorCapture, error) {
	tx, _ := txFromContext(ctx)
	if write := joinedLiveWrite(ctx, room); write != nil {
		return s.captureWrite(ctx, tx, room, write, actor)
	}
	if _, err := s.joinRead(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.warmLiveDocument(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	// The warmed-read hook deliberately evicts a loaded room in tests. It runs before this
	// transaction takes the document lock: CloseRoom flushes a room's persistence, which may
	// need that lock, so invoking it from the tree read while we hold the lock would be a cycle.
	if s.afterReadWarm != nil {
		s.afterReadWarm(room)
	}
	// The head under the document's advisory lock, which this transaction holds from here to its
	// end: every append, this process's own included, waits for it, so no room's cursor moves and
	// the head stays where it is read until this transaction's own appends move it.
	head, deletes, err := headUnderDocumentLock(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	// An update observer credits a change only once the room holds it, so each in-flight credit
	// observed by now is for a change the read below holds.
	state := s.lockState(room)
	through := state.creditSeq.Load()
	s.unlockState(room, state)
	if s.afterCaptureAuthorsTake != nil {
		s.afterCaptureAuthorsTake(room)
	}
	// fromStore is a version taken from the stored document, storing none of the room's updates:
	// a comment's anchor on a closed issue (closedIssueCommentAnchor), decided before the room is
	// read at all, since such a version reads none of it, a room standing behind the durable
	// head, which only that read can tell, and a room whose instance holds an update the store
	// never will (roomCursor.refusalDropped) or was loaded before a delete the document has had
	// since, which the count read with the head tells (Service.closeStaleRoom, the core of the one
	// door to a room): the state of either holds what the store never will.
	fromStore, err := s.closedIssueCommentAnchor(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	var read []byte
	var point roomPoint
	if !fromStore {
		var readErr error
		err = s.srv.Apply(ctx, room, func(live *crdt.Doc, _ func(func(*crdt.Transaction))) {
			if s.closeStaleRoom(room, s.instanceOf(live), deletes) {
				fromStore = true
				return
			}
			if cursor := s.cursorOf(live); cursor != nil && (cursor.heldThrough() != head || cursor.droppedRefusal()) {
				fromStore = true
				return
			}
			read, point, _, readErr = s.readPoint(room, live)
			// The read's own drain can mark the instance (classifyDrained): the version then reads the store.
			if readErr == nil && point.cursor.droppedRefusal() {
				read, point, fromStore = nil, roomPoint{}, true
			}
		})
		if readErr != nil {
			return renderedTree{}, authorCapture{}, readErr
		}
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return renderedTree{}, authorCapture{}, fmt.Errorf("warm live document: %w", err)
		}
	}
	// The state the tree is read from, which the version records (versionState): the stored
	// document's, or the room's at its read point, which read holds.
	var tree *pmdoc.Node
	var taken *versionState
	if fromStore {
		tree, taken, err = s.storedVersionTree(ctx, room)
	} else if err = ledgerFrom(ctx).flushThrough(ctx, tx, room, point); err == nil {
		tree, taken, err = stateTree(read)
	}
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	// The head the version records, read past the appends above so the cursor it keeps holds every
	// update its text does. The version takes it from here (renderedTree.head) rather than reading
	// the head again where it is written (queueVersionInsert).
	stored, err := transactionHead(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	capture, err := s.capturePendingAuthors(ctx, tx, room, nil, actor, through)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if fromStore {
		capture = capture.withoutInflight(actor)
	}
	versioned, err := storableVersionTree(ctx, tx, room, tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(versioned)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	return renderedTree{tree: versioned, markdown: markdown, offsets: offsets, head: &stored, state: taken.withTransformed(tree, versioned)}, capture, nil
}

// storableVersionTree is tree, the document artifactID a version write takes without settling it
// first (NamedVersion, SnapshotVersion and so the edit route's version, captureLiveTextAndAuthors
// and captureWrite), as a version stores it: once the fleet is one build (anotherBuildServes), each
// ask block that has no ask row and is no copy of an ask has every attribute a version can store
// taken off (withoutStoredAskAttributes), as settlement takes them off it
// (unindexedAskResolution): it keeps none of the eight attributes, whatever state its live tree gives
// it, the state="resolved" a closed issue's settlement or the close's sweep wrote while another
// build served among them. Each ask block that has an ask (keptAskBlocks) has only what no version
// written then holds taken off, the answer's words and selection and an open state
// (withoutUnkeptAskAttributes), as the document's next settlement takes them off the live tree
// (askReadableWrite), and keeps the state of an ask that is not open, the answerer and time and a
// copy's provenance as the live tree holds them, which every write of an ask's state keeps in step
// with it (keptAskState: KeepAskBlockInStep, WriteIssueAskStates, settlement). Each container on
// the way to a block it changes and each such block is a fresh node, and tree itself is left as it
// is. It is tree where no ask block holds an attribute a version can store, and where another
// build serves, whose pages read the attributes, which settlement keeps in step with each ask
// meanwhile. The fleet is read only for a tree holding one (holdsStoredAskAttribute).
//
// The full strip remains when roll-window handling is removed. The fleet read belongs to that
// handling. The lighter strip of a block that has an ask follows the form a version keeps.
func storableVersionTree(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	// kept for one release: roll-window-attributes
	if !holdsStoredAskAttribute(tree) {
		return tree, nil
	}
	// kept for one release: roll-window-attributes
	if twoBuilds, err := anotherBuildServes(ctx, tx); err != nil || twoBuilds {
		return tree, err
	}
	// kept for one release: stored-ask-state
	withAsk, err := keptAskBlocks(ctx, tx, artifactID, tree)
	if err != nil {
		return tree, err
	}
	return withAskBlocks(tree, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		strip := withoutStoredAskAttributes
		// kept for one release: stored-ask-state
		if withAsk[node.ID()] {
			if !holdsUnkeptAskAttribute(node) {
				return node, false
			}
			strip = withoutUnkeptAskAttributes
		} else if !slices.ContainsFunc(pmdoc.ServerAttributesInMarkdown(node.Type), func(name string) bool {
			_, held := node.Attrs.Block[name]
			return held
		}) {
			return node, false
		}
		taken := attributesOf(node)
		if !strip(taken) {
			return node, false
		}
		copied := *node
		copied.Attrs = taken.Attrs
		return &copied, true
	}), nil
}

// holdsStoredAskAttribute reports whether an ask block of tree holds an attribute a version can
// store (pmdoc.ServerAttributesInMarkdown): the one tree storableVersionTree reads the fleet for, since it
// stores every other as it is.
//
// kept for one release: roll-window-attributes
func holdsStoredAskAttribute(tree *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = pmdoc.TypeWaitsOnPerson(node.Type) && slices.ContainsFunc(pmdoc.ServerAttributesInMarkdown(node.Type), func(name string) bool {
			_, present := node.Attrs.Block[name]
			return present
		})
		return !held
	})
	return held
}

// keptAskBlocks is askBlocksWithAnAsk for tree where one of its ask blocks holds what a version
// keeps of an ask (holdsKeptAskAttribute), and nil where none does: such a tree's blocks hold
// none but the attributes withoutUnkeptAskAttributes takes off whatever ask a block has, so the
// rows and copies its blocks have are not read for it (storableVersionTree).
//
// kept for one release: stored-ask-state
func keptAskBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (map[string]bool, error) {
	kept := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		kept = pmdoc.TypeWaitsOnPerson(node.Type) && holdsKeptAskAttribute(node)
		return !kept
	})
	if !kept {
		return nil, nil
	}
	return askBlocksWithAnAsk(ctx, tx, artifactID, tree)
}

// strippedAskBlocks is, for each top-level block of rendered whose ask blocks the strip changes,
// that block with the change made, under its index among the document's top-level blocks. It is
// empty where the strip changes nothing.
//
// Which blocks those are is read from the rendering alone wherever the rendering can say it: an
// ask block that has an ask keeps everything but the answer's words and an open state
// (withoutUnkeptAskAttributes), so an indexed, answered ask holding only its state and answerer
// is neither read nor rendered because its strip changes nothing. An
// ask block no row indexes may still be a copy of another document's ask. Its retained wording
// is matched against the transaction's candidates and histories before choosing which holders
// the strip needs to read.
//
// kept for one release: stored-ask-state
func (s *Service) strippedAskBlocks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	write *liveWrite,
	rendered renderedTree,
	blocks []renderedAskBlock,
) (map[int]*pmdoc.Node, error) {
	// kept for one release: stored-ask-state
	keeping := slices.ContainsFunc(blocks, func(block renderedAskBlock) bool { return block.kept })
	var rows map[string]model.Ask
	if keeping {
		var err error
		if rows, err = loadAskBlocks(ctx, tx, artifactID); err != nil {
			return nil, err
		}
	}
	// Source rows and histories are transaction-visible; the layout retains wording, not a
	// copy verdict. Missing metadata alone may require a holder read before classification.
	var copies map[string]bool
	if keeping {
		wordings, err := s.askWordingsForCopy(ctx, &rendered, write, blocks, func(id string) bool {
			_, indexed := rows[id]
			return indexed
		})
		if err != nil {
			return nil, err
		}
		if copies, err = s.copiedAskBlocks(ctx, tx, artifactID, rows, wordings); err != nil {
			return nil, err
		}
	}
	var wanted []renderedAskBlock
	for _, block := range blocks {
		if !block.stored {
			continue
		}
		if _, indexed := rows[block.id]; (indexed || copies[block.id]) && !block.unkept {
			// A successful copy match whose strip changes nothing reads no live holder and
			// clones no attribute map.
			continue
		}
		wanted = append(wanted, block)
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	nodes, err := s.askBlockNodes(ctx, rendered, write, wanted)
	if err != nil {
		return nil, err
	}
	changed := map[int]*pmdoc.Node{}
	for _, block := range wanted {
		held, read := nodes[block.id]
		if !read {
			continue
		}
		strip := withoutStoredAskAttributes
		// kept for one release: stored-ask-state
		if _, indexed := rows[block.id]; indexed || copies[block.id] {
			strip = withoutUnkeptAskAttributes
		}
		top := held.top
		source := changed[top]
		if source == nil {
			source = held.holder
		}
		next, took := withBlocksOfTypeChanged(source, pmdoc.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
			if id := node.ID(); id != block.id {
				return node, false
			}
			taken := attributesOf(node)
			if !strip(taken) {
				return node, false
			}
			copied := *node
			copied.Attrs = taken.Attrs
			return &copied, true
		})
		if !took {
			continue
		}
		changed[top] = next
	}
	return changed, nil
}

// captureWrite is captureLiveTextAndAuthors for a transaction with a write of its own to room: the
// version records the state the write's last operation left, which holds the room as its one
// read found it (readFork) and nothing the room committed after
// that read. The write stores that read's room updates ahead of its own (Ledger.flushThrough), so the
// state is the fold of the stored updates through the write's last, the version's
// doc_update_version (the head this transaction's queued writes leave, whose last append is the
// write's, read where the version is written: queueVersionInsert). A browser edit the room
// committed after the read is in no update stored before the write's, so it is in this version
// neither: the settlement that follows the write's publish versions it.
//
// It lists the pending authors this transaction reads, the write's own, and the in-flight credits
// observed by the write's read (captureAuthors). It reads the authors after the write's room
// updates are stored, so the authors those appends wrote are among them, and deleted by the
// version's commit with the rest.
//
// A browser change the room committed after the read, on this process or another, can still have
// removed the text the write inserted, and the write must not be versioned as applied then
// (refuseLostWrite).
func (s *Service) captureWrite(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor) (renderedTree, authorCapture, error) {
	// Establish a read point only if this write has none. A captured rendering already
	// describes the write's state; choosing an operation document here can decode the whole
	// stored state after a browser commit, only to discard it when reuseRendering succeeds.
	if err := s.openWrite(ctx, write); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	// A version takes the same read-point seams as an operation, without constructing an
	// operation document that a reusable rendering would immediately replace.
	if s.afterForkRead != nil {
		s.afterForkRead(write.artifactID)
	}
	if s.checkRendering != nil {
		s.checkRendering("fork", write)
	}
	if err := ledgerFrom(ctx).flushThrough(ctx, tx, room, write.point); err != nil {
		return renderedTree{}, authorCapture{}, fmt.Errorf("store the room's updates ahead of a version: %w", err)
	}
	capture, err := s.capturePendingAuthors(ctx, tx, room, write, actor, write.forkSeq)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.refuseLostWrite(ctx, room, write, actor); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if s.afterCaptureFork != nil {
		s.afterCaptureFork(room)
	}
	if write.cold {
		capture = capture.withoutInflight(actor)
	}
	if rendering, reused := s.reuseRendering(write, "capture"); reused {
		// The rendering says which of its ask blocks the strip would change, from the attributes
		// its offsets carry, so a version whose ask blocks a version may keep their attributes on
		// costs it no read and no render (storableVersionRendering). The state it is the rendering
		// of came with it (liveWrite.versionState).
		stored, err := s.storableVersionRendering(ctx, tx, room, write, rendering)
		if err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		return stored, capture, nil
	}
	valid, err := s.readForkTree(ctx, write)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	// The state the version's text is the rendering of, which the version records (versionState).
	state, err := s.writeVersionState(ctx, write)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	tree, err := storableVersionTree(ctx, tx, room, valid.Node())
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	return renderedTree{tree: tree, markdown: markdown, offsets: offsets, state: state.withTransformed(valid.Node(), tree)}, capture, nil
}

// storedTree is the tree of artifactID's stored document at its head, for a version whose room
// stands behind that head (captureLiveTextAndAuthors, prevalidationTree with no room resident).
func (s *Service) storedTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	return s.storedWithUpdates(ctx, artifactID, nil)
}

// storedVersionTree is storedTree with the versionState of the stored document it read, which a
// version taken from the store records (captureLiveTextAndAuthors).
func (s *Service) storedVersionTree(ctx context.Context, artifactID string) (*pmdoc.Node, *versionState, error) {
	loaded, err := s.loadStoredDocument(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	countWholeRead("treeOf")
	tree, err := treeOf(loaded.Doc)
	if err != nil {
		return nil, nil, err
	}
	return tree, versionStateOf(loaded.Doc), nil
}

// storedWithUpdates is the tree of artifactID's stored document at its head with unstored merged
// into it: the updates a resident room behind that head holds that the store may not
// (unstoredShare), which a read of such a room takes (heldTree, docTree) so that it is older than
// neither the store nor the room - the store holds what another process committed, and the merge
// holds the keystroke whose append is still in flight. The caller reads that share before this
// load, so an append landing between the two only repeats here what the store already took. With
// no such update this is the stored document itself, which is a version's (storedTree).
//
// It is read on the pool that owns loads (LoadDocument), as a cold write's fork reads the stored
// document (coldFork), never through the caller's transaction or a second connection of the
// shared pool, and the document it merges into is that load's own, which nothing else holds, so
// no room is read or written here. A version's caller holds the document's advisory lock, so no
// append lands between the head it compared against and this read; a read's holds nothing, and
// its load reads a head at or past the one it compared against. A load that fails does not fail
// the room, where coldFork's does: coldFork reads the store in place of a room, so its failure is
// the document's, while here the room is sound and only behind, and its catch-up brings it to the
// head (roomCatchUps). The caller answers ErrServiceUnavailable instead, and its caller retries.
func (s *Service) storedWithUpdates(ctx context.Context, artifactID string, unstored []byte) (*pmdoc.Node, error) {
	loaded, err := s.loadStoredDocument(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	doc := loaded.Doc
	if len(unstored) > 0 {
		if err := crdt.ApplyUpdateV1(doc, unstored, nil); err != nil {
			return nil, fmt.Errorf("%w: merge a room's not-yet-stored updates into the stored document: %w", ErrServiceUnavailable, err)
		}
	}
	countWholeRead("treeOf")
	return treeOf(doc)
}

// loadStoredDocument is artifactID's stored document as LoadDocument reads it, with a fresh
// document in place of none. A load that fails is the document's own refusal where the store
// cannot decode it or the caller gave up, and ErrServiceUnavailable otherwise, which the caller's
// caller retries.
func (s *Service) loadStoredDocument(ctx context.Context, artifactID string) (LoadedDocument, error) {
	loaded, err := s.persistence.LoadDocument(ctx, artifactID)
	if err != nil {
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return LoadedDocument{}, err
		}
		return LoadedDocument{}, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if loaded.Doc == nil {
		loaded.Doc = newDocumentCopy()
	}
	return loaded, nil
}

// latestVersionRow is a document's latest version as a write reads it to decide whether to write
// the next: the version, its stored markdown, the update its write recorded (doc_update_version),
// the renderer version that wrote that markdown (renderer_version), nil where no write stamped
// one, the schema version the version declares (versions.Stored.SchemaVersion), 0 where it
// declares none, and whether this transaction queued the version and has not written it
// (latestVersion), which says where a compare that renders it again keeps what it left
// (rereadKeep).
//
// unread says the markdown was not read with the row: a read against a rendering
// (latestVersionAgainst) leaves it in the table where the version cannot hold that rendering, and
// a compare that needs it after all reads it then (readText).
type latestVersionRow struct {
	model.Version
	markdown         string
	unread           bool
	docUpdateVersion int64
	rendererVersion  *int
	schemaVersion    int
	queued           bool
}

// reread names the version to a compare that renders it again, counting that render with cause
// and keeping what it left in the slot approved names (rereadVersion).
func (v latestVersionRow) reread(artifactID, cause string, approved bool) rereadVersion {
	return rereadVersion{artifactID: artifactID, number: v.Number, stored: v.markdown, cause: cause, queued: v.queued, approved: approved}
}

// holds reports whether the version holds rendering, the document as this build renders it, by
// holdsVersionRendering's rule: byte for byte, or, for a version another renderer version wrote or none
// stamped, as markdown this build reads as that rendering (versionReadsAs), which a version
// declaring a schema version this build does not read never does. A version a renderer change
// alone left in another spelling of the same tree is unchanged by that rule, so no version is
// written for the change, and a document whose latest version this renderer version wrote pays
// nothing for the read.
//
// A row read against rendering (latestVersionAgainst) whose markdown is unread holds markdown of
// another length that this renderer version wrote, which that rule finds does not hold it.
func (v latestVersionRow) holds(ctx context.Context, tx pgx.Tx, artifactID, rendering string) bool {
	if v.unread {
		return false
	}
	return holdsVersionRendering(ctx, tx, v.reread(artifactID, "", false), v.rendererVersion, v.schemaVersion, rendering)
}

// readText reads the version's markdown where its row left it unread (latestVersionAgainst), for
// a compare that needs the stored text itself.
func (v *latestVersionRow) readText(ctx context.Context, tx pgx.Tx, artifactID string) error {
	if !v.unread {
		return nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, v.Number)
	if err != nil {
		return fmt.Errorf("read latest document version: %w", err)
	}
	v.markdown, v.unread = stored.Text, false
	return nil
}

// stored is the version as the accessor reads a stored row (versions.Stored): its number, its
// stored markdown, the renderer version that wrote it and the schema version it declares, which
// admits it before a parse of it (versions.Stored.Tree).
func (v latestVersionRow) stored() versions.Stored {
	return versions.Stored{Number: v.Number, Text: v.markdown, RendererVersion: v.rendererVersion, SchemaVersion: v.schemaVersion}
}

// VersionOf is the version a read of it answers, built from the Metadata the accessor reads of its
// row (versions.Version, versions.Newest), since the accessor imports no model: its authors are
// decoded from the JSON the row stores, and authors that decode to no list of actors are an error.
func VersionOf(metadata versions.Metadata) (model.Version, error) {
	version := model.Version{
		Number:    metadata.Number,
		Named:     metadata.Named,
		Summary:   metadata.Summary,
		CreatedAt: metadata.CreatedAt,
		Size:      metadata.Size,
		MIME:      metadata.MIME,
		SHA256:    metadata.SHA256,
	}
	if err := json.Unmarshal(metadata.Authors, &version.Authors); err != nil {
		return model.Version{}, fmt.Errorf("decode version authors: %w", err)
	}
	return version, nil
}

// latestVersion is artifactID's latest version as tx sees it: the last one this transaction has
// queued and not yet written, when it has one (writeVersionTx), else the stored one, read through
// the accessor's fragments. A queued version carries the renderer version its row stores, nil
// where its write stored no render stamp (queueVersionInsert), so it reads as that row will once
// written. A document's latest version holds document text: one that stores a file is an error.
func latestVersion(ctx context.Context, tx pgx.Tx, artifactID string) (latestVersionRow, error) {
	return latestVersionAgainst(ctx, tx, artifactID, nil)
}

// latestVersionAgainst is latestVersion for a write that compares the version with rendering, the
// document as it renders it now (holds): a stored version's markdown is read with the row only
// where that compare reads it - where its length is the rendering's, so the bytes may be the same,
// or where another renderer version wrote it or none stamped it, so this build reads it again
// (holdsVersionRendering) - and is otherwise left unread, since a version of that document is as
// long as the document, and readText reads it where a later compare needs it. A nil rendering
// reads the markdown always, as latestVersion does. The row is read as versions.Newest reads it,
// its text, size and schema version through the accessor's fragments.
func latestVersionAgainst(ctx context.Context, tx pgx.Tx, artifactID string, rendering *string) (latestVersionRow, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, queued := ledger.latest[artifactID]; queued {
			pending.queued = true
			return pending, nil
		}
	}
	var size any
	if rendering != nil {
		size = len(*rendering)
	}
	var metadata versions.Metadata
	var text *string
	var file bool
	var version latestVersionRow
	if err := tx.QueryRow(ctx, `
		select v.number, v.named, v.summary, v.authors, v.created_at, v.mime, v.sha256, `+versions.SizeOf("v")+`,
			case when $2::integer is null or `+versions.DocumentSizeOf("v")+` = $2 or v.renderer_version is distinct from $3
				then `+versions.TextOf("v")+` end,
			not `+versions.IsDocument("v")+`, coalesce(`+versions.SchemaVersionOf("v")+`, 0), v.doc_update_version, v.renderer_version
		from artifact_versions v where v.artifact_id = $1
		order by v.number desc limit 1
	`, artifactID, size, pmdoc.RendererVersion).Scan(&metadata.Number, &metadata.Named, &metadata.Summary, (*[]byte)(&metadata.Authors),
		&metadata.CreatedAt, &metadata.MIME, &metadata.SHA256, &metadata.Size, &text, &file, &version.schemaVersion,
		&version.docUpdateVersion, &version.rendererVersion); err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	if file {
		return latestVersionRow{}, fmt.Errorf("read latest document version: version %d of %s stores a file, which holds no document text", metadata.Number, artifactID)
	}
	var err error
	if version.Version, err = VersionOf(metadata); err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	if text == nil {
		version.unread = true
	} else {
		version.markdown = *text
	}
	return version, nil
}

// contentChangedSinceVersion reports whether an update past cursor changed the document's content,
// as tx sees the history: the appends tx's ledger has queued (pendingRoom), every one past cursor,
// and the stored rows, less those a queued prune recovery deletes. A queued rebuild's seed is a
// content change itself.
func contentChangedSinceVersion(ctx context.Context, tx pgx.Tx, artifactID string, cursor int64) (bool, error) {
	pending := pendingRoomOf(ctx, tx, artifactID)
	var ceiling *int64
	if pending != nil {
		if pending.changed {
			return true, nil
		}
		ceiling = pending.recovered
	}
	var changed bool
	if err := tx.QueryRow(ctx, `
		select exists(
			select 1 from doc_updates
			where artifact_id = $1 and version > $2 and content_changed
			  and ($3::bigint is null or version <= $3)
		)
	`, artifactID, cursor, ceiling).Scan(&changed); err != nil {
		return false, fmt.Errorf("check content updates since version: %w", err)
	}
	return changed, nil
}

// versionWriteResult is a written version together with the counted reference targets its body
// moved: the caller that appends the version event names them, so a reader holding those
// nodes' batched backlink counts refreshes exactly their rows. blocks is what the version's
// block index stated in the node and tuple store, which that same caller appends under the
// event it appends (graphstore.Caused).
type versionWriteResult struct {
	version model.Version
	changes model.ReferenceChanges
	blocks  graphstore.Uncaused
}

// renderedTree is a document tree with its canonical markdown and each identified block's byte
// range in that markdown, all from one render (pmdoc.RenderWithBlockOffsets), so a version write
// stores the markdown and indexes its blocks and cuts its mentions' excerpts from that render
// rather than rendering the tree again for them. An upload that changes the document renders it
// twice: ReplaceText renders the document as it stands, to tell whether the upload changes it,
// and renders the replacement it parsed, which it answers its caller with; applyLive takes that
// second rendering for the tree the write left, where the fork reads back as that very tree
// (writtenRendering), and the blocks and excerpts are cut from it, which
// IndexDocumentReferences checks is the version's markdown.
//
// layout is the pmdoc.Layout of that same render, recorded by a write that hands its rendering
// to the operation it writes through (applyLiveOperation's upload) and by the splice an agent
// edit's batch makes (spliceWritten), since a warm operation offers the room's commit note a
// rendering and its layout together (layoutRendering); every other rendered tree leaves it nil.
//
// token is the document token of tree where its writer encoded one already - an agent edit's
// batch takes its verdict from that very encoding (editBatch.outcome) - which the version's
// render stamp takes rather than encoding the tree a third time (renderStampOf); "" where none
// was encoded.
type renderedTree struct {
	tree     *pmdoc.Node
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	token    string
	// head is the head of the document's stored history the capture read the tree at under the
	// document's advisory lock (captureLiveTextAndAuthors without a write of its own), which the
	// version records as its update cursor; nil when the capture read none.
	head *int64
	// declared is the schema version the stored version markdown was read from declares
	// (versions.Stored.SchemaVersion), which admits that markdown before a parse of it
	// (versions.Stored.Tree); 0 for a rendering this build made.
	declared int
	// state is what the writer took of the Yjs state tree was read from, which the version
	// records (storeVersionState), and nil where it took none.
	state *versionState
}

// writeVersionTx is the only path that changes the durable version protocol:
// version writes index references and blocks, move open approval asks to the new version, carry
// the document's newest approval to the version by carryApproval's rules (every ask block of the
// version agrees with its node, and the version holds the approved text byte for byte or every
// difference from it is one of the carry cases, carryVerdict), refresh anchors, and retain their
// author capture until the enclosing transaction commits. A nil spec records no version but keeps
// a transactional tree mutation's anchors in the same path. A settlement's version of a closed
// issue's document (versionWrite.closedIssue) neither moves an approval request nor carries an
// approval: each appends an event that reaches a person, and that settlement wakes nobody.
//
// Everything the version is decided on runs where it is called: its number and time
// (versionSlot), the update cursor it records, the row it returns, the index's plans, the move's
// and the carry's reads and the anchor refresh's walk. Its writes go through write in this order -
// the version's insert, the task counts, the index, the move, the carry, the anchors - so a
// transaction whose writes are queued runs them in its write phase, and the ledger records the
// version as it will stand (latestVersion).
func (s *Service) writeVersionTx(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, actor model.Actor, spec *versionWrite) (versionWriteResult, error) {
	markdown, tree := rendered.markdown, rendered.tree
	if spec == nil {
		return versionWriteResult{}, s.refreshAnchors(ctx, tx, artifactID, tree, actor)
	}

	// What the version's markdown was rendered from, so a text read of a document still standing
	// there serves it rather than rendering the document again (storedText), and the schema
	// version that reads that tree, which the row records: the record the render that wrote the
	// markdown kept of its blocks where it kept one, so the blocks an agent edit did not read count
	// without being read (pmdoc.Layout.Since), and the tree's own otherwise (pmdoc.DocumentSince).
	schemaVersion := pmdoc.DocumentSince
	if rendered.layout != nil {
		schemaVersion = rendered.layout.Since
	}
	version, err := queueVersionInsert(ctx, tx, artifactID, markdown, spec.authors, spec.named, spec.summary, spec.docUpdateVersion, renderStampOf(s.logger, artifactID, tree, rendered.token), schemaVersion(tree))
	if err != nil {
		return versionWriteResult{}, err
	}
	// The version's tree is the source of the issue's task counts, so they are written in
	// the same transaction. A rendering with a layout answers those counts from its per-block
	// records, or from the totals an edit carries where they are not measured (an edit counts
	// task items in the blocks it wrote and takes every other block's share of the totals,
	// pmdoc.Layout.TasksRecorded). A layout holding neither - a splice that could not keep the
	// totals exact - has the counts read off the markdown, and a rendering with no layout counts
	// the tree. A count is never taken from a layout that holds none.
	var taskErr error
	switch progress, counted := rendered.layout.TasksRecorded(); {
	case counted:
		taskErr = recordTaskProgress(ctx, tx, artifactID, progress)
	case rendered.layout != nil:
		done := wholeRenderAt("CountTasksMarkdown", wholeCauseNoTaskCounts)
		progress, err := pmdoc.CountTasksMarkdown(markdown)
		if err != nil {
			taskErr = fmt.Errorf("count the stored document's task items: %w", err)
		} else {
			taskErr = recordTaskProgress(ctx, tx, artifactID, progress)
		}
		done()
	default:
		taskErr = RecordTaskProgress(ctx, tx, artifactID, tree)
	}
	if taskErr != nil {
		return versionWriteResult{}, taskErr
	}
	// The totals of this rendering, which the next edit of it reads rather than measuring a block
	// it does not touch: an agent edit's as its splice carried them, any other writer's measured
	// here (version_totals.go). The state the rendering was read from is recorded beside them, with
	// what that render recorded of its blocks, so a room loaded ahead of this version takes its
	// totals by the delta of the blocks changed since (version_states.go).
	layout, err := recordVersionTotals(ctx, tx, artifactID, version.Number, markdown, tree, rendered.layout)
	if err != nil {
		return versionWriteResult{}, err
	}
	if err := storeVersionState(ctx, tx, artifactID, version.Number, markdown, layout, rendered.state); err != nil {
		return versionWriteResult{}, err
	}
	// The version's references, its mentions' excerpts and its blocks are indexed from the render
	// this version's markdown came from, in its own transaction, so GET /api/v1/references serves
	// them without rendering the document. What the index states carries the removals a person's
	// own write of this transaction made of answered asks' blocks, which wait for the event that
	// records this version with the rest of it (removalsOf).
	changes, blocks, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled)
	if err != nil {
		return versionWriteResult{}, err
	}
	if !spec.closedIssue {
		// The open approval request follows the document version without leaving its thread or
		// opening another Inbox row. The request then waits on its agent until it is handed back,
		// unless this is a settlement's version (versionWrite.settlement), the request waited on
		// the person and this version holds the text it named (restoresApprovedText: byte for
		// byte, or, for a version another renderer version stored, as this build renders it), or
		// differs from it in the server-owned attributes of its ask blocks alone, which keeps it
		// with the person (MoveApprovalAsk). A move over versions written while the issue was
		// closed names the editor a closed issue's settlement kept, where this version names
		// SettlementActor only because it adds none of that editor's text
		// (versionWrite.keptEditor). The keep-turn rule and the carry share one reader for the
		// blocks a sparse edit did not read.
		read := s.carryBlockReader(ctx, artifactID, tree)
		if err := moveApprovalAsk(ctx, tx, s.events, artifactID, version, rendered, read, actor, spec.keptEditor, spec.settlement, s.origins); err != nil {
			return versionWriteResult{}, err
		}
		// The document's newest approval carries to the version this writes by carryApproval's
		// rules: every ask block of the version agrees with its node, and the version holds the
		// approved text again or every difference from it is one of the carry cases
		// (carryVerdict). It runs after the move, so an open request already names this version
		// when the carry answers it in the approver's name.
		if err := s.carryApproval(ctx, tx, artifactID, version, rendered, read, spec.steps, eventSink(ctx)); err != nil {
			return versionWriteResult{}, err
		}
	}
	// The transaction's own live operation already refreshed this tree's anchors
	// (recordLiveOperation); refreshing the same tree twice reads and re-derives every open anchor
	// for no change.
	// Neither call goes: this is the only refresh a version written without a live write of its
	// own gets - settlement and a standalone named version - and the spec == nil arm above is
	// the only one a mark-only write, which writes no version, gets at all.
	if live := joinedLiveWrite(ctx, artifactID); live == nil || live.anchorsTree != tree {
		if err := s.refreshAnchors(ctx, tx, artifactID, tree, actor); err != nil {
			return versionWriteResult{}, err
		}
	}
	if spec.capture != nil {
		if ledger := ledgerFrom(ctx); ledger != nil && ledger.tx == tx {
			ledger.recordVersion(artifactID, version, *spec.capture)
		}
	}
	return versionWriteResult{version: version, changes: changes, blocks: blocks}, nil
}

// queueVersionInsert is how every document version is written: it numbers and dates the next
// version of artifactID (versionSlot), records the update cursor the version is written against -
// docUpdateVersion when the caller names one, else the head this transaction's queued writes leave
// the document's stored history at (transactionHead), which every caller that names none reads
// under the document's advisory lock it holds to the end, so it is the head the insert meets -
// and queues the insert in tx's write phase (write). The ledger that queues tx's writes records
// the version as it will stand, so the reads that follow in this transaction take it from there
// rather than from a table that holds the row only once the write phase has run (latestVersion,
// PendingVersionMarkdown). schemaVersion is pmdoc.DocumentSince of the tree markdown is the
// rendering of, which the row records (versionInsert).
func queueVersionInsert(ctx context.Context, tx pgx.Tx, artifactID, markdown string, authors []model.Actor, named bool, summary *string, docUpdateVersion *int64, stamp RenderStamp, schemaVersion int) (model.Version, error) {
	number, createdAt, err := versionSlot(ctx, tx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	var cursor int64
	if docUpdateVersion != nil {
		cursor = *docUpdateVersion
	} else if cursor, err = transactionHead(ctx, tx, artifactID); err != nil {
		return model.Version{}, err
	}
	splice, err := spliceOfStoredVersion(ctx, tx, artifactID, number, markdown)
	if err != nil {
		return model.Version{}, err
	}
	version, insert, err := versionInsert(artifactID, markdown, authors, number, createdAt, named, summary, cursor, stamp, schemaVersion, splice)
	if err != nil {
		return model.Version{}, err
	}
	if err := write(ctx, tx, insert); err != nil {
		return model.Version{}, err
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.queuedVersion(artifactID, latestVersionRow{Version: version, markdown: markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer, schemaVersion: schemaVersion})
	}
	return version, nil
}

// versionSplice is a version's markdown as the stored markdown of the version before it with one
// run of its bytes replaced: the bytes [at, at+cut) of version previous's markdown are with in the
// new one. The zero versionSplice is none, and its insert sends the markdown whole.
type versionSplice struct {
	previous int
	at, cut  int
	with     string
}

// spliceOfStoredVersion is the new version number of artifactID, whose markdown is markdown, as a
// splice of the stored text of the version before it, where that text is the document as this
// transaction's write read it (Ledger.ReadRendering): an edit's version is the document it read
// with the blocks it changed, so its insert sends those bytes and not the document's. Whether the
// stored text is that text is asked of the row, by its length and SHA-256, which Postgres reads
// where the text is (versions.DocumentSizeOf, versions.TextSHA256Of), so the splice the insert
// makes stores exactly markdown. It is none where the transaction has queued a version of the
// document already, whose markdown no row holds yet, where it holds no such rendering, and where
// the stored text is another.
//
// The run it replaces starts and ends where a character of markdown does, so the bytes it sends
// are UTF-8 a text parameter holds; the bytes it replaces need not be, since the splice is made on
// the row's bytes (versions.Splice).
func spliceOfStoredVersion(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string) (versionSplice, error) {
	// The row is read in the read phase alone: a version queued while the write phase runs
	// (Ledger.sealed) sends its markdown whole, so no read comes between the phase's statements.
	ledger := queueFor(ctx, tx)
	if number < 2 || ledger == nil || ledger.sealed {
		return versionSplice{}, nil
	}
	if _, queued := ledger.latest[artifactID]; queued {
		return versionSplice{}, nil
	}
	read, sum, held := ledger.ReadRendering(artifactID)
	if !held {
		return versionSplice{}, nil
	}
	var same bool
	err := tx.QueryRow(ctx, `
		select coalesce(`+versions.DocumentSizeOf("v")+` = $3::integer and `+versions.TextSHA256Of("v")+` = $4::text, false)
		from artifact_versions v where v.artifact_id = $1 and v.number = $2
	`, artifactID, number-1, len(read), hex.EncodeToString(sum[:])).Scan(&same)
	if errors.Is(err, pgx.ErrNoRows) {
		return versionSplice{}, nil
	}
	if err != nil {
		return versionSplice{}, fmt.Errorf("read the document version before version %d: %w", number, err)
	}
	if !same {
		return versionSplice{}, nil
	}
	at, cut, with := spliceRun(read, markdown)
	return versionSplice{previous: number - 1, at: at, cut: cut, with: with}, nil
}

// spliceRun is markdown as read with one run of its bytes replaced: read[:at] + with +
// read[at+cut:] is markdown. The run is the bytes between the two texts' common prefix and common
// suffix, widened to start and end where a character of markdown does, so with is whole UTF-8
// characters wherever markdown is UTF-8.
func spliceRun(read, markdown string) (at, cut int, with string) {
	prefix := 0
	for prefix < len(read) && prefix < len(markdown) && read[prefix] == markdown[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(read)-prefix && suffix < len(markdown)-prefix && read[len(read)-1-suffix] == markdown[len(markdown)-1-suffix] {
		suffix++
	}
	for prefix > 0 && prefix < len(markdown) && !utf8.RuneStart(markdown[prefix]) {
		prefix--
	}
	end := len(markdown) - suffix
	for end < len(markdown) && !utf8.RuneStart(markdown[end]) {
		end++
	}
	suffix = len(markdown) - end
	return prefix, len(read) - suffix - prefix, markdown[prefix:end]
}

// versionInsert is a document version's row as its insert leaves it - its size is its markdown's
// (versions.SizeOf), its authors what they decode to - and the step that inserts it, whose
// statement the accessor writes (versions.Insert). stamp is what the markdown was rendered from,
// stored with the head this insert meets, so a text read of a document still standing there serves
// the stored markdown rather than rendering the document again (storedText): the head and the
// transaction standing at it are read in the insert itself, which the write phase runs after the
// appends this transaction queued before it. schemaVersion is the schema version that reads the
// markdown, pmdoc.DocumentSince of the tree it is the rendering of, which the row records; one
// below 1, a caller's that holds no tree, is refused (versions.ErrInvalidSchemaVersion), so no
// row records 0.
//
// Where splice names the version before this one, the insert makes the markdown from that row's
// text, replacing the run splice names (versions.Splice), so the statement carries the bytes the
// version changed rather than the document; it inserts nothing where that row is gone, which no
// write of this transaction does under the document's lock, and the step then fails.
func versionInsert(artifactID, markdown string, authors []model.Actor, number int, createdAt time.Time, named bool, summary *string, docUpdateVersion int64, stamp RenderStamp, schemaVersion int, splice versionSplice) (model.Version, WriteStep, error) {
	encodedAuthors, err := json.Marshal(authors)
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("encode document version authors: %w", err)
	}
	size := len(markdown)
	version := model.Version{Number: number, Named: named, Summary: summary, CreatedAt: createdAt, Size: &size}
	if err := json.Unmarshal(encodedAuthors, &version.Authors); err != nil {
		return model.Version{}, nil, fmt.Errorf("decode document version authors: %w", err)
	}
	params := versions.InsertParams{
		With:          RenderStampHead,
		Columns:       `artifact_id, number, authors, named, summary, doc_update_version, created_at, ` + RenderStampColumns,
		Values:        `$1, $2, $3, $4, $5, $6, $7, ` + RenderStampValues + `, $8, $9`,
		Args:          []any{artifactID, number, encodedAuthors, named, summary, docUpdateVersion, createdAt, stamp.Token, stamp.Renderer},
		Markdown:      markdown,
		SchemaVersion: schemaVersion,
	}
	if splice.previous == 0 {
		statement, args, err := versions.Insert(params)
		if err != nil {
			return model.Version{}, nil, fmt.Errorf("write document version %d of %s: %w", number, artifactID, err)
		}
		return version, execStep("write document version", statement, args...), nil
	}
	params.Values = `$1::uuid, $2::integer, $3::jsonb, $4::boolean, $5::text, $6::bigint, $7::timestamptz, ` + RenderStampValues + `, $8::text, $9::integer`
	params.From = `artifact_versions previous where previous.artifact_id = $1::uuid and previous.number = $10::integer`
	params.Args = append(params.Args, splice.previous)
	params.Markdown = ""
	params.Splice = &versions.Splice{Previous: "previous", At: splice.at, Cut: splice.cut, With: splice.with}
	statement, args, err := versions.Insert(params)
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("write document version %d of %s: %w", number, artifactID, err)
	}
	return version, func(b *store.WriteBatch) error {
		b.Queue("write document version", statement, args...).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("write document version %d: version %d, whose markdown it splices, is gone", number, splice.previous)
			}
			return nil
		})
		return nil
	}, nil
}

// versionSlot numbers and dates the next version of artifactID tx writes: through the ledger tx's
// writes are queued on (Ledger.NextVersion), which counts the versions it has queued and not yet
// written, or else read at once, one past the latest stored version at the transaction's now(),
// the time the row's own default would give it.
func versionSlot(ctx context.Context, tx pgx.Tx, artifactID string) (int, time.Time, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.NextVersion(ctx, artifactID)
	}
	latest, at, err := latestStoredVersion(ctx, tx, artifactID)
	if err != nil {
		return 0, time.Time{}, err
	}
	return latest + 1, at, nil
}

// latestStoredVersion is the number of artifactID's latest stored version, 0 for none, with the
// transaction's now().
func latestStoredVersion(ctx context.Context, q store.Queryer, artifactID string) (int, time.Time, error) {
	var number int
	var at time.Time
	if err := q.QueryRow(ctx, `
		select coalesce(max(number), 0), now() from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number, &at); err != nil {
		return 0, time.Time{}, fmt.Errorf("number the document's next version: %w", err)
	}
	return number, at, nil
}

func actorKey(actor model.Actor) string {
	return actor.Kind + "\x00" + actor.ID
}

// mergeAuthor puts actor into authors, a map keyed by actorKey that a version's author list is
// read from. One writer can reach the map more than once - a write whose credential proved its
// session and another that only named it - and the entry is Proven only when every write merged
// into it was (model.Actor.Proven), in whichever order they came: a session that claimed a write
// must not read as proven because a proven write of the same session sits beside it. Every
// other field is the later actor's, as a plain assignment leaves it.
func mergeAuthor(authors map[string]model.Actor, actor model.Actor) {
	key := actorKey(actor)
	if held, merged := authors[key]; merged {
		actor.Proven = actor.Proven && held.Proven
	}
	authors[key] = actor
}

// mergeAuthors merges every author of from into authors (mergeAuthor).
func mergeAuthors(authors, from map[string]model.Actor) {
	for _, actor := range from {
		mergeAuthor(authors, actor)
	}
}

func actorSlice(actors map[string]model.Actor) []model.Actor {
	keys := make([]string, 0, len(actors))
	for key := range actors {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]model.Actor, 0, len(keys))
	for _, key := range keys {
		result = append(result, actors[key])
	}
	return result
}
