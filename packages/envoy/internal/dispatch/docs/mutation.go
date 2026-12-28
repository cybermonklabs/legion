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

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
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
	settled          *askBlockSources
	closedIssue      bool
	settlement       bool
	deferBlockIndex  bool
	keptEditor       *model.Actor
	// kept for one release: decisions-step
	steps decisionStepCases
}

func mergeInto[K comparable, V any](dst *map[K]V, src map[K]V) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[K]V, len(src))
	}
	maps.Copy(*dst, src)
}

func recoverMutation(logger *slog.Logger, room string, err *error, panicked *bool) {
	if recovered := recover(); recovered != nil {
		*panicked = true
		*err = fmt.Errorf("document mutation panicked: %v\n%s", recovered, debug.Stack())
		logTo(logger).Error("dispatch: document mutation panicked", "room", room, "error", *err)
	}
}

type capRebuildKind uint8

const (
	capRebuildNone capRebuildKind = iota
	capRebuildUpload
	capRebuildEdit
)

type liveOperation struct {
	tx         pgx.Tx
	write      *liveWrite
	doc        *crdt.Doc
	read       forkReadMark
	spec       speculation
	state      *versionState
	tasks      pmdoc.StoredTaskIDs
	schema     pmdoc.SchemaContext
	updates    [][]byte
	recorded   bool
	touched    operationTouch
	panicked   bool
	margin     bool
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep bool
	logger        *slog.Logger
	loss          *lossCheck
}

func (s *Service) openLiveOperation(ctx context.Context, artifactID string) (liveOperation, error) {
	if s.shuttingDown(artifactID) {
		return liveOperation{}, ErrServiceUnavailable
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return liveOperation{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	schema := operationSchema(ctx)
	write, err := s.joinLiveWrite(ctx, ledger, artifactID)
	if err != nil {
		return liveOperation{}, err
	}
	write.schema = schema
	doc, err := s.writeDocument(ctx, write)
	if err != nil {
		return liveOperation{}, err
	}
	// The first operation may move its unread point to the room's current state under the
	// speculation's lock. Once an operation or joined read has used that point, later room
	// commits send the write to its stored state (speculateWrite).
	// Each operation starts holding no result of its own: what the batch of the operation
	// before it computed is that operation's and never this one's (keepBatchResult,
	// operationRendering).
	write.keepBatchResult(nil)
	return liveOperation{tx: tx, write: write, doc: doc, read: write.forkRead, logger: s.logger, loss: write.loss}, nil
}

func (op *liveOperation) abandon() {
	if !op.recorded {
		op.write.loss = op.loss
	}
	if !op.panicked && (op.recorded || len(op.updates) == 0) {
		return
	}
	op.write.addedAskBlockIDs, op.write.renamedAskBlockIDs, op.write.carriedAskAuthors = nil, nil, nil
	op.write.abandoned(op.panicked)
}

func (op *liveOperation) change(ctx context.Context, s *Service, mutate func(txn *crdt.Transaction) error) (err error) {
	defer recoverMutation(op.logger, op.write.artifactID, &err, &op.panicked)
	var state *versionState
	doc, update, read, err := s.speculateWrite(ctx, op.write, op.doc, func(txn *crdt.Transaction) error {
		if err := keepOwnDeletionsOut(op.write, txn.GetXmlFragment(fragmentName), func() error { return mutate(txn) }); err != nil {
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
	// The speculation fills the point's pending-delete flag and may move an unread first
	// operation to a newer point. Its publish must use the mark of the point it actually read.
	op.read = op.write.forkRead
	if update != nil {
		op.updates = append(op.updates, update)
	}
	return nil
}

func (s *Service) recordLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, rendered renderedTree, contentChanged bool, rendering publishedRendering) error {
	var update []byte
	var version persistence.Version
	if refusal := refuseUndecodable(op.spec); refusal != nil {
		// kept for one release: decisions-step
		if op.capRebuild == capRebuildNone && !op.decisionsStep {
			return refusal
		}
		whole, err := rendered.tree.Whole()
		if err != nil {
			return err
		}
		if update, version, err = s.rebuildUpload(ctx, op, whole); err != nil {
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
	if err := op.write.state.failure(); err != nil {
		s.log().Warn("dispatch: refuse a joined write on a failed document room",
			"room", op.write.artifactID, "error", LoggedError(err))
		return err
	}
	op.write.tree, op.write.markdown, op.write.offsets, op.write.layout, op.write.token = rendered.tree, rendered.markdown, rendered.offsets, rendered.layout, rendered.token
	op.write.tasks = rendered.storedTasks()
	op.write.renderedSchema = rendered.schema
	op.write.versionState = op.state
	op.write.noRenderingCause = ""
	writesFragment := op.write.writesFragment
	op.write.updates = append(op.write.updates, update)
	op.write.writesFragment = writesFragment || !op.margin
	if _, err := s.writeVersionTx(ctx, op.tx, op.write.artifactID, rendered, actor, nil); err != nil {
		op.write.updates, op.write.writesFragment = op.write.updates[:len(op.write.updates)-1], writesFragment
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
type liveBatch func(txn *crdt.Transaction) (before, after pmdoc.ValidSparseDocument, anchors anchorWatch, touched operationTouch, err error)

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

type liveWriteOptions struct {
	rendered   *renderedTree
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep bool
	refuse        *batchWrite
}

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
	// read comes first; the batch then runs as one whose version stored none, and nothing of it
	// commits either way.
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
	// reads below are never made for it. The weighs after the change read both documents as
	// sparse ones, a whole tree holding no block it did not read.
	var sparseBefore, sparseTree pmdoc.ValidSparseDocument
	var anchors anchorWatch
	// touched is what the operation did to the document's own blocks, kept on the operation for
	// the guard of a write that no longer runs on the room's own document
	// (refuseStoredStateConflict) and for the write's own record of the blocks its version holds
	// its text of (liveWrite.foldTouched).
	var touched operationTouch
	var idless idlessBlocks
	var fragmentChanged bool
	mutateErr := op.change(ctx, s, func(txn *crdt.Transaction) error {
		if batch != nil {
			start, left, watch, wrote, err := batch(txn)
			if err != nil {
				// A refused batch answers the document it started from where it read one, which a
				// placement refusal's trials are judged against (qualifyPlacementRetries).
				sparseBefore = start
				return err
			}
			sparseBefore, sparseTree, anchors, touched = start, left, watch, wrote
			return nil
		}
		before, startErr = s.readOperationTree(write, txn, write.schema)
		if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
			return startErr
		}
		fragment := txn.GetXmlFragment(fragmentName)
		idless = idlessTopLevel(fragment, before.Node())
		left, err := mutate(txn, before)
		if err != nil {
			return err
		}
		fragmentChanged = slices.Contains(txn.ChangedTypes(), crdt.SharedType(fragment))
		if left.Node() == nil {
			// A change that answered with no tree of its own: the document is read back inside
			// the same speculation, which is the second read such an operation makes.
			if left, err = s.readOperationTree(write, txn, write.schema); err != nil {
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
			done := write.wholeRenderAt("ReadInTransaction", wholeCauseNoRendering)
			before, startErr = s.readOperationTree(write, txn, write.schema)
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
			if err := s.refuseBatchDroppedAskBlocks(ctx, artifactID, refusal.dropSchema, refusal.dropped, refusal.dropAfter, refusal.by, true); err != nil {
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
			touched = touchedTopLevel(before.Node(), tree.Node(), idless, fragmentChanged)
		}
		write.nameAsTheRoomDoes(&touched)
		op.touched = touched
		if err := s.refuseStoredStateConflict(write, touched); err != nil {
			return err
		}
	}
	if write.readAskBlocks == nil && startErr == nil && len(write.updates) == 0 {
		write.readAskBlocks = s.readPointAskBlocks(write, before, sparseBefore)
	}
	var beforeErr error
	if batch == nil {
		sparseBefore, sparseTree = before.Sparse(), tree.Sparse()
	} else if before.Node() == nil {
		// The whole document the batch started from, for the render that weighs a write
		// against it where no rendering of it is held: every block of it read where the batch
		// read them all (a declined splice reads them, sparseBatch.fillAll), and otherwise
		// the refusal that render answers.
		before, beforeErr = sparseBefore.Whole()
	}
	var beforeMarkdown string
	var beforeLayout *pmdoc.Layout
	var beforeKnown bool
	var knownPath *atomic.Uint64
	dropped := false
	if startErr == nil {
		switch {
		case write.tree != nil:
			beforeMarkdown, beforeLayout, beforeKnown, knownPath = write.markdown, write.layout, true, &s.renderPaths.beforeFromWrite
			dropped = !write.renderedSchema.EqualEffective(write.schema)
		case write.pointRendering != nil:
			beforeMarkdown, beforeLayout, beforeKnown, knownPath = write.pointRendering.markdown, write.pointRendering.layout, true, &s.renderPaths.beforeFromRoom
			dropped = !write.pointRendering.madeUnder(write.schema)
		}
		if dropped {
			beforeMarkdown, beforeLayout, beforeKnown = "", nil, false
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
				cause := write.loadCause()
				if dropped {
					cause = wholeCauseSchemaInstall
				}
				done := write.wholeRenderAt("documentMarkdownValid", cause)
				write.countWholeRender()
				if beforeMarkdown, startErr = "", beforeErr; startErr == nil {
					beforeMarkdown, startErr = documentMarkdownValid(before)
				}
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
	if mutateErr != nil {
		return joinedSchemaError(s.qualifyPlacementRetries(ctx, op.tx, artifactID, before.Node(), opts.refuse, actor, func() (string, error) {
			err := start()
			return beforeMarkdown, err
		}, func() (*crdt.Doc, error) { return s.writeStateDocument(write) }, mutateErr), start)
	}
	if len(op.updates) == 0 {
		return websocket.ErrNoChanges
	}
	markdown, offsets, layout, token, err := s.operationRendering(&op, opts.rendered, sparseTree)
	if err != nil {
		return joinedSchemaError(err, start)
	}
	contentChanged, weighedFrom := true, (*pmdoc.SparseDocument)(nil)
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
		markdown = beforeMarkdown
	}
	if err == nil && !touched.repaired {
		contentChanged, weighedFrom = !unchanged, sparseBefore.Document()
	}
	written := sparseTree.Document()
	var added map[string]struct{}
	if contentChanged {
		added = addedAskBlockIDs(op.write.schema, sparseBefore.Document(), written)
	}
	// The growth weigh, the judgement of the text the write stores and the refusals of what it
	// introduces (refuseWrittenTree), the same checks a placement trial's write is held to. An
	// agent edit's batch weighs its anchor marks by the sums its token passes read, and every
	// other write by the trees on either side of it.
	weighed := anchors
	if batch == nil {
		weighed = anchorWatch{after: tree.Node()}
		if weighedFrom != nil {
			weighed.before = before.Node()
		}
	}
	excused, err := s.refuseWrittenTree(ctx, op.tx, artifactID, growth{before: beforeMarkdown, after: markdown, beforeLayout: beforeLayout, afterLayout: layout, unchanged: unchanged, margin: nil, anchors: weighed, serverState: func() bool {
		return weighedFrom != nil && op.write.schema.SparseEqualOutsideServerState(written, weighedFrom)
	}}, weighedFrom, renderedTree{tree: written, markdown: markdown, offsets: offsets, layout: layout}, opts.refuse, op.write.schema)
	if err != nil {
		return err
	}
	if opts.refuse != nil && !unchanged {
		layout = opts.refuse.now
	} else if unchanged {
		layout = layout.WithSameBytesStoredTaskIDs(beforeLayout)
		if opts.refuse != nil && opts.refuse.prepared && opts.refuse.cause == "" {
			layout = layout.WithAdmittedStoredTaskIDs()
		}
	}
	before, sparseBefore, weighedFrom = pmdoc.ValidDocument{}, pmdoc.ValidSparseDocument{}, nil
	if batch != nil {
		// Batch locators and comparisons needed the input indexes. From here the
		// tree describes the state the write left, which later block reads use.
		written.Rebase()
	}
	var rendering publishedRendering
	if op.read.warm() {
		rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(op.schema, markdown, offsets, layout), forkVector: op.spec.forkVector}
	}
	if err := s.recordLiveOperation(ctx, &op, actor, renderedTree{tree: written, markdown: markdown, offsets: offsets, layout: layout, tasks: op.tasks, schema: op.schema, token: token}, contentChanged, rendering); err != nil {
		return err
	}
	s.logExcusedBlocks(artifactID, excused)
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

// readPointAskBlocks is the ask blocks of the state the write's first operation read
// (liveWrite.readAskBlocks): before's, a whole tree read where one was, and otherwise those of
// the read point's rendering, which a sparse batch's document holds none of for the blocks it did
// not read.
func (s *Service) readPointAskBlocks(write *liveWrite, before pmdoc.ValidDocument, sparse pmdoc.ValidSparseDocument) map[string]struct{} {
	if before.Node() != nil {
		return openAskBlockIDs(write.schema, before.Node())
	}
	var offsets []pmdoc.BlockOffset
	if write.pointRendering != nil {
		offsets = write.pointRendering.offsets
	}
	return renderedAskBlockIDs(write.schema, sparse.Document(), offsets)
}

// operationRendering takes the sparse batch's rendering, or records a whole-render decline.
func (s *Service) operationRendering(op *liveOperation, upload *renderedTree, tree pmdoc.ValidSparseDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, string, error) {
	s.renderWholeForTest(op.write, "writtenRendering", tree)
	batch := op.write.takeBatchResult(tree.Document())
	if batch.rendered != nil {
		op.tasks = batch.rendered.storedTasks()
		op.schema = batch.rendered.schema
		return batch.rendered.markdown, batch.rendered.offsets, batch.rendered.layout, batch.token, nil
	}
	done := op.write.wholeRenderAt("writtenRendering", batch.cause)
	defer done()
	markdown, offsets, layout, err := writtenRendering(op.write, upload, op.read.warm(), tree)
	op.schema = tree.SchemaContext()
	if layout == nil && err == nil {
		op.tasks = op.schema.StoredTaskIDsFromText(markdown)
	}
	return markdown, offsets, layout, batch.token, err
}

func (s *Service) refuseWrittenTree(ctx context.Context, tx pgx.Tx, artifactID string, g growth, prior *pmdoc.SparseDocument, written renderedTree, judge *batchWrite, schema pmdoc.SchemaContext) ([]pmdoc.StoredMisread, error) {
	if err := refuseGrowth(schema, g); err != nil {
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
	if err := refuseBlockPointers(ctx, tx, artifactID, written.tree, prior, written.offsets, schema); err != nil {
		return nil, err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introduced); err != nil {
		return nil, err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, written.tree, prior, schema); err != nil {
		return nil, err
	}
	return excused, nil
}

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
				checked := &batchTree{schema: retry.batch.schema, doc: retry.batch.beforeTree}
				checked.write = joinedLiveWrite(ctx, artifactID)
				_, checkErr := runBatch(checked, retry.ops, func(current *batchTree, operation model.EditOp) error {
					if precondition == nil {
						return s.validateTableEditAnchors(ctx, artifactID, current, operation)
					}
					_, _, checkErr := s.prevalidateTableEditAnchor(ctx, artifactID, current, operation)
					return checkErr
				}, retry.batch.before, blockReadBacks{})
				if checkErr != nil {
					return checkErr
				}
			}
			if precondition != nil {
				if _, checkErr := checkEditPreconditionSchema(retry.batch.schema, before, *precondition); checkErr != nil {
					return checkErr
				}
				covered := &batchTree{schema: retry.batch.schema, doc: retry.batch.beforeTree}
				covered.write = joinedLiveWrite(ctx, artifactID)
				if _, checkErr := requirePreconditionCoverage(covered, retry.ops, *precondition, retry.batch.before); checkErr != nil {
					return checkErr
				}
			}
			if dropped := droppedAskBlocks(retry.batch.schema, retry.batch.beforeTree, retry.batch.tree); len(dropped) > 0 {
				if checkErr := s.refuseBatchDroppedAskBlocks(ctx, artifactID, retry.batch.schema, dropped, retry.batch.tree, dropperOf(ctx, actor), false); checkErr != nil {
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
			joinedLiveWrite(ctx, artifactID).countWholeRender()
			markdown, offsets, renderErr := documentMarkdownValidWithOffsets(retry.valid)
			if renderErr != nil {
				return joinedSchemaError(renderErr, func() error { return outside })
			}
			judge := batchWrite{ops: retry.ops, batch: retry.batch, valid: retry.valid.Sparse()}
			if _, checkErr := s.refuseWrittenTree(ctx, tx, artifactID, growth{
				before: beforeMarkdown, after: markdown, unchanged: beforeMarkdown == markdown,
				anchors: anchorWatch{before: prior},
				serverState: func() bool {
					return prior != nil && retry.batch.schema.EqualOutsideServerState(retry.valid.Node(), prior)
				},
			}, pmdoc.WholeDocument(prior), renderedTree{tree: pmdoc.WholeDocument(retry.valid.Node()), markdown: markdown, offsets: offsets}, &judge, retry.batch.schema); checkErr != nil {
				return checkErr
			}
			live, forkErr := fork()
			if forkErr != nil {
				return forkErr
			}
			held, heldErr := retry.batch.beforeTree.Whole()
			if heldErr != nil {
				return heldErr
			}
			return refuseUnwritableRetry(live, retry.valid, held)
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

func refuseUnwritableRetry(fork *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if fork == nil {
		return errors.New("a placement retry has no live document to write over")
	}
	copied := fork.Clone(documentCopyOptions(maxUpdateItems)...)
	fragment := copied.GetXmlFragment(fragmentName)
	return copied.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	})
}

type ErrUnkeptBlockIDs struct{}

func (e *ErrUnkeptBlockIDs) Error() string {
	return "the document holds a block with no id, or an id two blocks share, so no anchor can be named until the document keeps those ids; a read of the document after that shows the ids to anchor on"
}

const excusedBlocksLogged = 8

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

func writtenRendering(write *liveWrite, written *renderedTree, warm bool, tree pmdoc.ValidSparseDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	if written != nil && written.tree != nil && (written.layout != nil || !warm) &&
		written.tree.EqualWithBlockIDs(tree.Document()) {
		return written.markdown, written.offsets, written.layout, nil
	}
	whole, err := tree.Whole()
	if err != nil {
		return "", nil, nil, err
	}
	write.countWholeRender()
	if warm {
		return documentRenderingValidWithLayout(whole)
	}
	markdown, offsets, err := documentMarkdownValidWithOffsets(whole)
	return markdown, offsets, nil, err
}

func (s *Service) applyMargin(ctx context.Context, artifactID string, actor model.Actor, markID string, record map[string]any) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	op.margin = true
	rendered, reused := s.reuseRendering(op.write, "margin")
	var outsideSchema error
	var margin *marginWatch
	changeErr := op.change(ctx, s, func(txn *crdt.Transaction) error {
		marks := txn.GetMap(marksMapName)
		if !reused {
			valid, readErr := s.readOperationTree(op.write, txn, op.write.schema)
			if readErr == nil {
				rendered.tree = pmdoc.WholeDocument(valid.Node())
				cause := op.write.loadCause()
				if _, held := op.write.rendering(); held {
					cause = wholeCauseSchemaInstall
				}
				done := op.write.wholeRenderAt("documentMarkdownValidWithOffsets", cause)
				op.write.countWholeRender()
				rendered.markdown, rendered.offsets, readErr = documentMarkdownValidWithOffsets(valid)
				if readErr == nil {
					rendered.schema = valid.SchemaContext()
					rendered.tasks = rendered.schema.StoredTaskIDsFromText(rendered.markdown)
				}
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

func WithPointerCaller(ctx context.Context, caller model.Actor) context.Context {
	return context.WithValue(ctx, pointerCallerKey{}, caller)
}

func refuseBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.SparseDocument, offsets []pmdoc.BlockOffset, schema pmdoc.SchemaContext) error {
	if err := schema.CheckBlockPointers(tree, prior, func(pointers []pmdoc.BlockPointer) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(model.Actor)
		return refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller)
	}); err != nil {
		return err
	}
	return schema.CheckIssueTies(tree, prior, func() (string, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return "", err
		}
		return address.IssueKey, nil
	})
}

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

func SeedRendering(markdown string) (string, error) {
	seeded, _, _, err := seedRenderingSchema(pmdoc.CurrentSchemaContext(), markdown)
	return seeded.markdown, err
}

func seedRenderingSchema(schema pmdoc.SchemaContext, markdown string) (renderedTree, *pmdoc.Layout, pmdoc.WrittenReadBack, error) {
	tree, read, err := parseWrittenReplacingSchema(schema, nil, markdown, nil)
	if err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	if err := validateWrittenAskBlocks(schema, tree); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, &ErrInvalidAskBlock{Reason: err}
	}
	canonical, offsets, layout, err := schema.RenderWithLayout(tree)
	countDocumentRender(canonical)
	if err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, renderTreeError(err)
	}
	if err := weighRendering(schema, "", canonical); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	checks := checkBlockNodes(pmdoc.WholeDocument(tree))
	if err := refuseCICheckText(introducedCIChecks(checks, nil)); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	if err := refuseCheckBranches(checks, nil); err != nil {
		return renderedTree{}, nil, pmdoc.WrittenReadBack{}, err
	}
	return renderedTree{tree: pmdoc.WholeDocument(tree), markdown: canonical, offsets: offsets, layout: layout, schema: schema}, layout, read, nil
}

func ReplacementRendering(markdown string) (string, error) {
	schema := pmdoc.CurrentSchemaContext()
	parsed, _, err := schema.ParseWrittenAsReplacement(markdown)
	tree, err := writtenInput(schema, markdown, parsed, err)
	if err != nil {
		return "", err
	}
	markdown, _, err = renderTreeForSchema(schema, tree)
	return markdown, err
}

func (s *Service) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	schema := operationSchema(ctx)
	seeded, _, read, err := seedRenderingSchema(schema, markdown)
	if err != nil {
		return Stored{}, err
	}
	if err := refuseBlockPointers(ctx, tx, artifactID, seeded.tree, nil, seeded.offsets, schema); err != nil {
		return Stored{}, err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introducedCIChecks(checkBlockNodes(seeded.tree), nil)); err != nil {
		return Stored{}, err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, seeded.tree, nil, seeded.schema); err != nil {
		return Stored{}, err
	}
	// The seed's state is what the version the caller queues of its rendering records
	// (Ledger.QueueVersion, versionState).
	seedTree, err := seeded.tree.Whole()
	if err != nil {
		return Stored{}, err
	}
	update, state, err := encodeVersionedTree(seeded.schema, seedTree, nil, nil)
	if err != nil {
		return Stored{}, fmt.Errorf("seed live document tree: %w", err)
	}
	seeded.state = state
	owes := !isVersionedSeed(ctx) || seedOwesSettlement(seeded.schema, seedTree)
	appendCtx := ctx
	if !owes {
		appendCtx = withUnowedAppend(ctx)
	}
	if _, err := s.persistence.AppendUpdateTx(appendCtx, tx, artifactID, update, true); err != nil {
		return Stored{}, fmt.Errorf("seed live document: %w", err)
	}
	ledgerFrom(ctx).seeded(artifactID, seeded, actor, owes)
	ledgerFrom(ctx).wroteReadBack(artifactID, read)
	ledgerFrom(ctx).wroteWholeText(artifactID, seeded, false)
	return Stored{Markdown: seeded.markdown, Tree: seedTree}, nil
}

type textRefusalError struct{ error }

func (e *textRefusalError) Unwrap() error { return e.error }

// locks; a replacement that names none is taken unchecked (see below). It also names the count of
// deletes the caller made the replacement at, and a replacement made at another count than the
// document's is refused (withCallerContent, writeDocument). A replacement whose live
func (s *Service) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	schema := operationSchema(ctx)
	ctx = withSchemaContext(ctx, schema)
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return Stored{}, err
	}
	by := dropperOf(ctx, actor)
	asks, err := s.readDroppedAskRows(ctx, artifactID, schema)
	if err != nil {
		return Stored{}, err
	}
	if precondition != nil {
		write, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
		if err != nil {
			return Stored{}, err
		}
		write.conditional = true
	}
	var canonical string
	var read pmdoc.WrittenReadBack
	var unchanged bool
	var written renderedTree
	var repaired bool
	var roomRead *pmdoc.Node
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{rendered: &written, capRebuild: capRebuildUpload}, func(txn *crdt.Transaction, start pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		fragment := txn.GetXmlFragment(fragmentName)
		live := joinedLiveWrite(ctx, artifactID)
		schema := live.schema
		valid, err := startTree(live, start, txn)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			live.countWholeRender()
			currentMarkdown, err = documentMarkdownValid(valid)
		}
		repairing := errors.Is(err, ErrDocOutsideSchema)
		repaired = repairing
		if err != nil && !repairing {
			return pmdoc.ValidDocument{}, err
		}
		if repairing {
			current = nil
		}
		if repairing {
			if precondition.ChecksContent() {
				return pmdoc.ValidDocument{}, ErrPreconditionUnavailable
			}
		} else if precondition.ChecksContent() {
			if _, err := checkEditPreconditionSchema(schema, current, *precondition); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		}
		var target *pmdoc.Node
		target, read, err = parseWrittenReplacingSchema(schema, current, markdown, live.wholeRenders())
		if err != nil {
			return pmdoc.ValidDocument{}, &textRefusalError{err}
		}
		if repairing {
			if err := validateWrittenAskBlocks(schema, target); err != nil {
				return pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			if err := asks.refuseDropped(ctx, artifactID, target, by); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		} else {
			if err := refuseChangedAsks(schema, current, target, writtenAskBlockReader(schema), newAskMarkdown(schema)); err != nil {
				return pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			if dropped := droppedAskBlocks(schema, pmdoc.WholeDocument(current), pmdoc.WholeDocument(target)); len(dropped) > 0 {
				if err := answerDroppedAsks(ctx, artifactID, schema, asks.answered, pmdoc.WholeDocument(target), droppedBlock(dropped), by, false); err != nil {
					return pmdoc.ValidDocument{}, err
				}
			}
			roomRead = current
		}
		var offsets []pmdoc.BlockOffset
		var layout *pmdoc.Layout
		live.countWholeRender()
		canonical, offsets, layout, err = schema.RenderWithLayout(target)
		countDocumentRender(canonical)
		if err != nil {
			return pmdoc.ValidDocument{}, &textRefusalError{renderTreeError(err)}
		}
		written = renderedTree{tree: pmdoc.WholeDocument(target), markdown: canonical, offsets: offsets, layout: layout, schema: schema}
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
		write := target
		if len(reanchors) > 0 {
			scratch := newDocumentCopy()
			scratchFragment := scratch.GetXmlFragment(fragmentName)
			if err := scratch.TransactE(func(txn *crdt.Transaction) error {
				if err := writeJudged(schema, txn, scratchFragment, target); err != nil {
					return err
				}
				finder := schema.NewQuoteFinder(target)
				writer := schema.NewMarkWriter(scratchFragment)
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
				joinedLiveWrite(ctx, artifactID).countWholeRead("ReadInTransaction")
				write, err = schema.ReadInTransaction(txn, scratchFragment)
				return err
			}); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		}
		if length := fragment.Len(); repairing && length > 0 {
			fragment.Delete(txn, 0, length)
		}
		if err := writeJudged(schema, txn, fragment, write); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		return writtenDocumentSchema(schema, write)
	}, nil)
	if err != nil && !(unchanged && errors.Is(err, websocket.ErrNoChanges)) {
		var refused *textRefusalError
		if errors.As(err, &refused) {
			return Stored{}, refused.error
		}
		return Stored{}, wrapUnlessTooLarge(err, "replace live document")
	}
	if roomRead != nil {
		authors, err := s.pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
		if err == nil {
			err = holdRoomRemovals(ctx, tx, artifactID, schema, renderedAskBlockIDs(schema, pmdoc.WholeDocument(roomRead), nil), authors)
		}
		if err != nil {
			return Stored{}, err
		}
	}
	ledger := ledgerFrom(ctx)
	ledger.wroteReadBack(artifactID, read)
	ledger.wroteWholeText(artifactID, written, repaired)
	writtenTree, _ := written.tree.Whole()
	return Stored{Markdown: canonical, Tree: writtenTree}, nil
}

var anchorKinds = map[string]string{
	string(MarkAsk):        "ask",
	string(MarkComment):    "comment",
	string(MarkSuggestion): "suggestion",
}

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

type refusedPlace struct {
	singular string
	plural   string
	at       []int
}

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

var spelledCounts = [...]string{2: "two", 3: "three", 4: "four", 5: "five", 6: "six", 7: "seven", 8: "eight", 9: "nine", 10: "ten"}

func placeList(places []string) string {
	if len(places) < 2 {
		return strings.Join(places, "")
	}
	return strings.Join(places[:len(places)-1], ", ") + " and " + places[len(places)-1]
}

type personScopeKey struct{}

func WithPersonScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, personScopeKey{}, true)
}

func writtenByPerson(ctx context.Context, actor model.Actor) bool {
	if actor.Kind == "user" {
		return true
	}
	marked, _ := ctx.Value(personScopeKey{}).(bool)
	return marked
}

func (s *Service) refuseDroppedAskBlocks(ctx context.Context, artifactID string, schema pmdoc.SchemaContext, target *pmdoc.Node, by dropper) error {
	asks, err := s.readDroppedAskRows(ctx, artifactID, schema)
	if err != nil {
		return err
	}
	return asks.refuseDropped(ctx, artifactID, target, by)
}

type droppedAskRows struct {
	schema   pmdoc.SchemaContext
	open     map[string]struct{}
	answered []answeredAskRow
}

func (s *Service) readDroppedAskRows(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (droppedAskRows, error) {
	open, err := s.openAskBlocks(ctx, artifactID)
	if err != nil {
		return droppedAskRows{}, err
	}
	answered, err := readAnsweredAskRows(ctx, s.queryFrom(ctx), artifactID, schema)
	if err != nil {
		return droppedAskRows{}, err
	}
	return droppedAskRows{schema: schema, open: open, answered: answered}, nil
}

func (rows droppedAskRows) refuseDropped(ctx context.Context, artifactID string, target *pmdoc.Node, by dropper) error {
	held := openAskBlockIDs(rows.schema, target)
	lost := map[string]struct{}{}
	for id := range rows.open {
		if _, kept := held[id]; !kept {
			lost[id] = struct{}{}
		}
	}
	if err := refuseLostAskBlocks(lost); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	return answerDroppedAsks(ctx, artifactID, rows.schema, rows.answered, pmdoc.WholeDocument(target), func(blockID string) bool {
		_, kept := held[blockID]
		return !kept
	}, by, true)
}

func (s *Service) refuseBatchDroppedAskBlocks(ctx context.Context, artifactID string, schema pmdoc.SchemaContext, dropped map[string]struct{}, after *pmdoc.SparseDocument, by dropper, record bool) error {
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
		return refuseDroppedAnsweredAsks(ctx, q, artifactID, schema, after, droppedBlock(dropped), false)
	}
	return answerDroppedAnsweredAsks(ctx, q, artifactID, schema, after, droppedBlock(dropped), by, false)
}

func droppedBlock(dropped map[string]struct{}) func(blockID string) bool {
	return func(blockID string) bool {
		_, lost := dropped[blockID]
		return lost
	}
}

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

type ErrAnsweredAskKept struct {
	Asks []KeptAsk
}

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

func refuseDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, schema pmdoc.SchemaContext, after *pmdoc.SparseDocument, lost func(blockID string) bool, standing bool) error {
	answered, err := readAnsweredAskRows(ctx, q, artifactID, schema)
	if err != nil {
		return err
	}
	return refuseDroppedAsks(schema, answered, after, lost, standing)
}

type answeredAskRow struct {
	ask, block, question string
	askIssue             *string
	document             string
	project, slug        string
	stands               bool
}

func readAnsweredAskRows(ctx context.Context, q store.Queryer, artifactID string, schema pmdoc.SchemaContext) ([]answeredAskRow, error) {
	rows, err := q.Query(ctx, `
		select k.id::text, k.block_id, k.question, k.issue_key,
		       d.issue_key, coalesce(d.project_key, ''), d.session_id, d.slug, d.kind, d.is_primary,
		       exists (
			select 1 from document_blocks b
			where b.artifact_id = k.block_artifact_id and b.block_id = k.block_id and b.type = any($2::text[]))
		from asks k
		join artifacts d on d.id = k.block_artifact_id
		where k.block_artifact_id = $1 and k.state = 'answered' and k.block_id is not null
		order by k.block_id
	`, artifactID, schema.WaitingTypes())
	if err != nil {
		return nil, fmt.Errorf("read answered ask blocks: %w", err)
	}
	defer rows.Close()
	var answered []answeredAskRow
	for rows.Next() {
		var row answeredAskRow
		var kind string
		var documentIssue, session *string
		var primary bool
		if err := rows.Scan(&row.ask, &row.block, &row.question, &row.askIssue, &documentIssue, &row.project, &session, &row.slug, &kind, &primary, &row.stands); err != nil {
			return nil, fmt.Errorf("scan answered ask block: %w", err)
		}
		row.document = refs.ArtifactRef(documentIssue, row.project, session, row.slug, kind, primary)
		answered = append(answered, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read answered ask blocks: %w", err)
	}
	return answered, nil
}

func refuseDroppedAsks(schema pmdoc.SchemaContext, answered []answeredAskRow, after *pmdoc.SparseDocument, lost func(blockID string) bool, standing bool) error {
	var kept []KeptAsk
	var blockIDs []string
	for _, row := range answered {
		if (standing && !row.stands) || !lost(row.block) {
			continue
		}
		ask := text.Ref{Project: row.project, Document: row.slug, ID: row.ask}
		if row.askIssue != nil {
			ask.IssueKey = *row.askIssue
		}
		kept = append(kept, KeptAsk{
			Ask:      refs.AskRef(ask),
			Question: row.question,
			Block:    refs.BlockRef(row.document, row.block),
		})
		blockIDs = append(blockIDs, row.block)
	}
	if len(kept) == 0 {
		return nil
	}
	retyped := make(map[string]string, len(blockIDs))
	for _, blockID := range blockIDs {
		retyped[blockID] = ""
	}
	after.WalkRead(func(node *pmdoc.Node) bool {
		id := node.ID()
		if held, wanted := retyped[id]; wanted && held == "" && !schema.TypeWaitsOnPerson(node.Type) {
			retyped[id] = node.Type
		}
		return true
	})
	for index, blockID := range blockIDs {
		kept[index].RetypedTo = retyped[blockID]
	}
	return &ErrAnsweredAskKept{Asks: kept}
}

func droppedAskBlocks(schema pmdoc.SchemaContext, before, after *pmdoc.SparseDocument) map[string]struct{} {
	kept := map[string]struct{}{}
	walkReadAskBlocks(schema, after, func(id string) {
		if id != "" {
			kept[id] = struct{}{}
		}
	})
	var dropped map[string]struct{}
	walkReadAskBlocks(schema, before, func(id string) {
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

func (s *Service) Text(ctx context.Context, artifactID string) (string, error) {
	schema := operationSchema(ctx)
	read, tree, err := s.readDocumentMode(ctx, artifactID, readMarkdownOnly, schema)
	switch {
	case err != nil:
		return "", err
	case read != nil:
		return read.markdown, nil
	case tree == nil:
		return "", nil
	}
	markdown, _, err := documentMarkdownForSchema(schema, tree)
	return markdown, err
}

func (s *Service) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	stored, token, err := s.latestText(ctx, artifactID, true)
	return stored.Text, token, err
}

func (s *Service) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	stored, _, err := s.latestText(ctx, artifactID, false)
	return stored, err
}

func (s *Service) latestText(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	stored, token, served, err := s.storedText(ctx, artifactID)
	if err != nil || served {
		return stored, token, err
	}
	schema := operationSchema(ctx)
	read, tree, err := s.readDocument(ctx, artifactID, schema)
	switch {
	case err != nil:
		return versions.Stored{}, "", err
	case read != nil:
		return versions.Stored{Text: read.markdown}, read.token, nil
	case tree == nil:
		return versions.Stored{}, "", nil
	case !withToken:
		markdown, _, err := documentMarkdownForSchema(schema, tree)
		if err != nil {
			return versions.Stored{}, "", err
		}
		return versions.Stored{Text: markdown}, "", nil
	}
	markdown, token, err := renderTokenTree(schema, tree)
	if err != nil {
		return versions.Stored{}, "", err
	}
	return versions.Stored{Text: markdown}, token, nil
}

type documentReadMode uint8

const (
	readTreeOnly documentReadMode = iota
	readRendered
	readRenderedWithAsks
	// readMarkdownOnly can take the room's markdown without building a documentRead's block
	// projection. A layout the transaction reader refuses still takes the ordinary read path.
	readMarkdownOnly
)

func (s *Service) readDocument(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*documentRead, *pmdoc.Node, error) {
	return s.readDocumentMode(ctx, artifactID, readRendered, schema)
}

func (s *Service) readDocumentMode(ctx context.Context, artifactID string, mode documentReadMode, schema pmdoc.SchemaContext) (*documentRead, *pmdoc.Node, error) {
	read, tree, held, err := s.heldDocument(ctx, artifactID, mode, schema)
	if err != nil || held {
		return read, tree, err
	}
	return s.coldRead(ctx, artifactID)
}

func (s *Service) heldTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, bool, error) {
	_, tree, held, err := s.heldDocument(ctx, artifactID, readTreeOnly, schema)
	return tree, held, err
}

func (s *Service) heldDocument(ctx context.Context, artifactID string, mode documentReadMode, schema pmdoc.SchemaContext) (*documentRead, *pmdoc.Node, bool, error) {
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, nil, false, err
	}
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	if fork != nil {
		tree, err := s.readForkTree(ctx, joinedLiveWrite(ctx, artifactID), schema)
		return nil, tree.Node(), true, err
	}
	if s.srv.GetDoc(artifactID) == nil {
		return nil, nil, false, nil
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return nil, nil, false, nil
	}
	if !s.roomHoldsHead(live, head) {
		unstored, err := s.unstoredShare(artifactID, live)
		if err != nil {
			return nil, nil, false, err
		}
		tree, err := s.storedWithUpdates(ctx, artifactID, unstored, schema)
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
	tree, err := s.liveTreeForSchema(live, schema)
	return nil, tree, true, err
}

func (s *Service) loadTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, *guardedLoadResult, error) {
	tree, loaded, _, err := s.loadDecodedTree(ctx, artifactID, schema)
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
func (s *Service) loadDecodedTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, *guardedLoadResult, *crdt.Doc, error) {
	tree, held, err := s.heldTree(ctx, artifactID, schema)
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
		s.failRoom(artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, nil, nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	if err := restoreGuardedScratch(doc, loaded.guarded); err != nil {
		return nil, nil, nil, fmt.Errorf("judge the stored document's guarded part: %w", err)
	}
	joinedLiveWrite(ctx, artifactID).countWholeRead("treeOf")
	tree, err = treeOfSchema(doc, schema)
	return tree, &loaded, doc, err
}

func renderTokenTree(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, string, error) {
	markdown, _, err := documentMarkdownForSchema(schema, tree)
	if err != nil {
		return "", "", err
	}
	token, err := nodeTokenSchema(schema, tree)
	if err != nil {
		return "", "", err
	}
	return markdown, token, nil
}

func (s *Service) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	_, blocks, err := s.TextWithBlocks(ctx, artifactID)
	return blocks, err
}

func (s *Service) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	markdown, blocks, _, err := s.textWithBlocksAndState(ctx, artifactID, operationSchema(ctx))
	return markdown, blocks, err
}

func (s *Service) textWithBlocksAndState(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (markdown string, blocks []model.ArtifactBlock, hasState bool, err error) {
	read, tree, err := s.readDocument(ctx, artifactID, schema)
	switch {
	case err != nil:
		return "", nil, false, err
	case read != nil:
		return read.markdown, modelArtifactBlocks(read.blocks), true, nil
	case tree == nil:
		return "", nil, false, nil
	}
	markdown, blocks, err = documentBlocks(schema, tree)
	return markdown, blocks, err == nil, err
}

func (s *Service) TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error) {
	schema := operationSchema(ctx)
	read, tree, err := s.readDocument(ctx, artifactID, schema)
	switch {
	case err != nil:
		return "", "", nil, err
	case read != nil:
		return read.markdown, read.token, modelArtifactBlocks(read.blocks), nil
	case tree == nil:
		return "", "", nil, nil
	}
	rendered, err := renderDocumentTree(schema, tree)
	if err != nil {
		return "", "", nil, err
	}
	if rendered.tokenErr != nil {
		return "", "", nil, rendered.tokenErr
	}
	return rendered.markdown, rendered.token, rendered.modelBlocks(), nil
}

func documentBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	rendered, err := renderDocumentTree(schema, tree)
	if err != nil {
		return "", nil, err
	}
	return rendered.markdown, rendered.modelBlocks(), nil
}

// ReadStoredVersion reads stored under the schema this process serves at the call.
func ReadStoredVersion(stored versions.Stored) (*pmdoc.Node, error) {
	return readStoredVersion(pmdoc.CurrentSchemaContext(), stored)
}

func readStoredVersion(schema pmdoc.SchemaContext, stored versions.Stored) (*pmdoc.Node, error) {
	tree, err := storedTreeForSchema(schema, stored)
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		return nil, newerContent(err)
	}
	if err != nil {
		return nil, err
	}
	return tree, nil
}

var versionBlockIDNamespace = uuid.MustParse("3bd9c1cc-463e-4926-b80f-547a64560898")

func VersionRenderingBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	return versionRenderingBlocks(pmdoc.CurrentSchemaContext(), stored)
}

func versionRenderingBlocks(schema pmdoc.SchemaContext, stored versions.Stored) (string, []model.ArtifactBlock, error) {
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
	tree, err := schema.ParseRenderingWithBlockIDs(pmdoc.LineFeeds(stored.Text), mint)
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	return documentBlocks(schema, tree)
}

func VersionBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	schema := pmdoc.CurrentSchemaContext()
	markdown, blocks, err := versionRenderingBlocks(schema, stored)
	if err != nil {
		return "", nil, err
	}
	typed := slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
		return !schema.IsTypedBlock(block.Type)
	})
	return markdown, typed, nil
}

func renderDocumentTree(schema pmdoc.SchemaContext, tree *pmdoc.Node) (renderedDocument, error) {
	valid, err := schema.ValidateDocument(tree, "TableRows")
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	rows, err := valid.TableRows()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	return assembleRenderedBlocks(valid, rows, nil)
}

// API-only fields must not enlarge the block array retained by document reads.
type renderedBlock struct {
	ID            string
	Type          string
	From          int
	To            int
	Token         string
	Attributes    []blockwire.BlockAttributeValue
	Table         *model.BlockTable
	DescendantIDs []string
}

func (block *renderedBlock) modelBlock() model.ArtifactBlock {
	return model.ArtifactBlock{
		ID:            block.ID,
		Type:          block.Type,
		From:          block.From,
		To:            block.To,
		Token:         block.Token,
		Attributes:    block.Attributes,
		Table:         block.Table,
		DescendantIDs: block.DescendantIDs,
	}
}

func modelArtifactBlocks(blocks []renderedBlock) []model.ArtifactBlock {
	if blocks == nil {
		return nil
	}
	out := make([]model.ArtifactBlock, len(blocks))
	for index := range blocks {
		out[index] = blocks[index].modelBlock()
	}
	return out
}

func renderedBlockOffsets(blocks []renderedBlock) []pmdoc.BlockOffset {
	if blocks == nil {
		return nil
	}
	offsets := make([]pmdoc.BlockOffset, len(blocks))
	for index := range blocks {
		block := &blocks[index]
		offsets[index] = pmdoc.BlockOffset{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
	}
	return offsets
}

type renderedDocument struct {
	markdown      string
	offsets       []pmdoc.BlockOffset
	blockTokens   map[string]string
	tableRows     map[string][]pmdoc.TableRow
	descendantIDs map[string][]string
	token         string
	tokenErr      error
}

func (rendered *renderedDocument) blocks() []renderedBlock {
	tables := make(map[string]*model.BlockTable, len(rendered.tableRows))
	blocks := make([]renderedBlock, len(rendered.offsets))
	for index := range rendered.offsets {
		blocks[index] = rendered.block(&rendered.offsets[index], tables)
	}
	return blocks
}

func (rendered *renderedDocument) modelBlocks() []model.ArtifactBlock {
	tables := make(map[string]*model.BlockTable, len(rendered.tableRows))
	blocks := make([]model.ArtifactBlock, len(rendered.offsets))
	for index := range rendered.offsets {
		block := rendered.block(&rendered.offsets[index], tables)
		blocks[index] = block.modelBlock()
	}
	return blocks
}

func (rendered *renderedDocument) block(offset *pmdoc.BlockOffset, tables map[string]*model.BlockTable) renderedBlock {
	block := renderedBlock{
		ID:            offset.ID,
		Type:          offset.Type,
		From:          offset.From,
		To:            offset.To,
		Token:         rendered.blockTokens[offset.ID],
		Attributes:    offset.Attributes,
		DescendantIDs: rendered.descendantIDs[offset.ID],
	}
	if offset.Type == "table" {
		table, listed := tables[offset.ID]
		if !listed {
			table = blockTable(rendered.tableRows[offset.ID])
			tables[offset.ID] = table
		}
		block.Table = table
	}
	return block
}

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
	return renderedDocument{
		markdown:      markdown,
		offsets:       offsets,
		blockTokens:   tokens.blocks,
		tableRows:     rows,
		descendantIDs: tableDescendants,
		token:         tokens.document,
		tokenErr:      tokens.documentErr,
	}, nil
}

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

func (s *Service) BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	schema := operationSchema(ctx)
	read, tree, err := s.readDocument(ctx, artifactID, schema)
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
	s.renderPaths.blockPathWalks.Add(1)
	path, err := schema.BlockPathOf(tree, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}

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

func (s *Service) SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, false, decisionStepCases{}, operationSchema(ctx))
}

func (s *Service) SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, true, decisionStepCases{}, operationSchema(ctx))
}

func (s *Service) snapshotVersion(ctx context.Context, artifactID string, actor model.Actor, settles bool, steps decisionStepCases, schema pmdoc.SchemaContext) (VersionResult, error) {
	ctx = withSchemaContext(commentMarkOperation(ctx), schema)
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, nil, schema)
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
	if err := holdRoomRemovals(ctx, tx, artifactID, schema, roomAskBlocks(ctx, artifactID, rendered), capture.roomAuthors()); err != nil {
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
	schema, err := schemaContextOf(ctx)
	if err != nil || schema.AdmitDeclared(declared) != nil {
		return false
	}
	entry, err := rereadFacts(ctx, tx, version, schema)
	return err == nil && entry.sum == pmdoc.RenderingSum(markdown)
}

func readsAs(schema pmdoc.SchemaContext, stored string, declared int, markdown string) bool {
	if schema.AdmitDeclared(declared) != nil {
		return false
	}
	again, rendered := renderAgain(schema, stored)
	return rendered && pmdoc.SameRendering(again, markdown)
}

func renderAgain(schema pmdoc.SchemaContext, stored string) (string, bool) {
	again, read, err := schema.RenderingOf(stored)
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

func holdsRendering(schema pmdoc.SchemaContext, stored string, stamp *int, declared int, rendering string) bool {
	return stored == rendering || pmdoc.OtherRenderer(stamp) && readsAs(schema, stored, declared, rendering)
}

var versionTextRead = `
		select case when $3::integer is null then ''
		            when ` + versions.DocumentSizeOf("v") + ` = $3 or v.renderer_version is distinct from $4
		            then ` + versions.TextOf("v") + ` end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0)
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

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

func (s *Service) prevalidateLiveOperations(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, actor model.Actor, schema pmdoc.SchemaContext) ([]tableAnchorSnapshot, error) {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return nil, errUnjoined
	}
	write.schema = schema
	ctx = withSchemaContext(ctx, schema)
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
			joinedLiveWrite(ctx, artifactID).blockWork().loadedState(blockWorkColdLoad)
			tree, err := treeOfSchema(loaded.Doc, schema)
			if err != nil {
				return nil, err
			}
			write.prevalidated = &loaded
			snapshots, err := s.prevalidateOperations(ctx, artifactID, tree, ops, schema)
			if err != nil {
				return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, tree, refusal, actor, func() (string, error) {
					write.countWholeRender()
					markdown, _, err := documentMarkdownForSchema(schema, tree)
					return markdown, err
				}, func() (*crdt.Doc, error) { return loaded.Doc, nil }, err)
			}
			return snapshots, nil
		}
	}
	// A write that has not read the document takes no read point from this read: its operation's
	// speculation takes it, and checks these anchors again there (verifyTableAnchors), as the base
	// reads the room here and forks it after.
	read := s.operationDocument
	if !write.opened {
		read = s.writeStateAt
	}
	doc, err := read(ctx, write)
	if err != nil {
		return nil, err
	}
	checks := &tableAnchorChecks{}
	var batchErr error
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		layout, markdown := heldLayout(write)
		sparse, err := s.newSparseBatch(write, txn, txn.GetXmlFragment(fragmentName), write.schema, layout, markdown, false)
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
	whole, readErr := s.docTree(ctx, artifactID, schema)
	if readErr != nil {
		return nil, readErr
	}
	return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, whole, refusal, actor, func() (string, error) {
		write.countWholeRender()
		markdown, _, err := documentMarkdownForSchema(schema, whole)
		return markdown, err
	}, func() (*crdt.Doc, error) { return s.writeStateDocument(write) }, err)
}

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

func (s *Service) currentToken(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (string, error) {
	tree, write, err := s.documentTree(ctx, artifactID, schema)
	if err != nil {
		return "", err
	}
	// A write whose last agent edit ran on a sparse document holds a tree whose untouched blocks
	// it never read, which no token encodes: the token of the state that write stands at is
	// streamed from the document instead (streamWriteToken).
	if whole, err := tree.Whole(); err == nil {
		return nodeTokenSchema(schema, whole)
	}
	return s.streamWriteToken(ctx, write)
}

// check-to-apply window. An edit whose precondition names only the count of deletes the caller
// made it at is unconditional; at another count than the document's it is refused
// (withCallerContent, writeDocument). An edit whose live state would pass the decode cap, because of
// the items the document's earlier versions deleted, is stored as a fresh history of the document
// while no room of it may be open (batchWrite.options, rebuildUpload), and is refused otherwise, as
// the decode cap's ErrDocumentTooLarge, which the route serves as the edit's own refusal
func (s *Service) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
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
	schema := operationSchema(ctx)
	ctx = withSchemaContext(ctx, schema)
	if !precondition.ChecksContent() {
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor, schema)
	}
	write, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
	if err != nil {
		return EditOutcome{}, err
	}
	write.conditionalEdit = true
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return EditOutcome{}, err
	}
	if len(ops) == 0 {
		tree, err := s.docTree(ctx, artifactID, schema)
		if err != nil {
			return EditOutcome{}, err
		}
		token, err := checkEditPreconditionSchema(schema, tree, *precondition)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var (
		outcome   EditOutcome
		snapshots []tableAnchorSnapshot
	)
	if hasTableAnchorMutation(ops) {
		snapshots, err = s.prevalidateLiveOperations(ctx, tx, artifactID, ops, precondition, actor, schema)
		if err != nil {
			return EditOutcome{}, fmt.Errorf("prevalidate live document operations: %w", err)
		}
	}
	if err := checkTableAnchorRows(ctx, tx, artifactID, snapshots); err != nil {
		return EditOutcome{}, err
	}
	refusal := &batchWrite{ops: ops, precondition: precondition}
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{refuse: refusal, capRebuild: capRebuildEdit}, nil, func(txn *crdt.Transaction) (pmdoc.ValidSparseDocument, pmdoc.ValidSparseDocument, anchorWatch, operationTouch, error) {
		return s.runEditBatch(ctx, artifactID, txn, ops, precondition, snapshots, nil, &outcome, dropperOf(ctx, actor), refusal)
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
	outcome *EditOutcome, by dropper, refusal *batchWrite) (pmdoc.ValidSparseDocument, pmdoc.ValidSparseDocument, anchorWatch, operationTouch, error) {
	none := pmdoc.ValidSparseDocument{}
	fragment := txn.GetXmlFragment(fragmentName)
	// The clock the write has reached, read inside the speculation before it writes: the line
	// between the text this batch inserts and everything the write wrote before it.
	since := txn.StateVector()[authoredClient(ctx, artifactID)]
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return none, none, anchorWatch{}, operationTouch{}, errUnjoined
	}
	renderDroppedRendering(txn, write)
	layout, markdown := heldBatchLayout(write)
	sparse, err := s.newSparseBatch(write, txn, fragment, write.schema, layout, markdown, precondition != nil)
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
	if expected := reviewedDocument(ctx); expected != "" && expected != before {
		return none, none, anchorWatch{}, operationTouch{}, reviewedDocumentChanged(expected, before)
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
		startValid, validErr := sparse.schema.ValidateSparseDocument(sparse.doc, "the sparse document")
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
	startValid, err := sparse.schema.ValidateSparseDocument(sparse.doc, "the sparse document")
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
		block, _ := sparse.doc.Block(index)
		outsideSchema = outsideSchema || typedBlockWithoutID(sparse.schema, block)
	}
	before := askBlockOrder(sparse.schema, sparse.doc)
	stamped, err := pmdoc.EnsureBlockIDsSparse(sparse.doc, sparse.census)
	if err != nil {
		return nil, false, false, err
	}
	if len(before) == 0 {
		return nil, stamped > 0, outsideSchema, nil
	}
	return stampedAskBlocks(before, askBlockOrder(sparse.schema, sparse.doc)), stamped > 0, outsideSchema, nil
}

// typedBlockWithoutID reports whether block, or a block inside it, is a typed block with no id.
// The renderer writes a typed block's id on its directive line and refuses one that has none, so
// a document holding one renders as outside the Proof schema. Every other block renders without
// its id, so a missing id there leaves the document readable.
func typedBlockWithoutID(schema pmdoc.SchemaContext, block *pmdoc.Node) bool {
	found := false
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		if schema.IsTypedBlock(node.Type) && node.ID() == "" {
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
	since uint64, stamped []stampedAsk, beforeSum int, by dropper, refusal *batchWrite) (EditOutcome, pmdoc.ValidSparseDocument, anchorWatch, operationTouch, error) {
	refuse := func(err error) (EditOutcome, pmdoc.ValidSparseDocument, anchorWatch, operationTouch, error) {
		return EditOutcome{}, pmdoc.ValidSparseDocument{}, anchorWatch{}, operationTouch{}, err
	}
	var err error
	if batch, err = settleBatchTree(batch); err != nil {
		return refuse(err)
	}
	next := batch.tree
	refusal.dropped, refusal.dropAfter, refusal.dropSchema, refusal.by = droppedAskBlocks(batch.schema, batch.beforeTree, next), next, batch.schema, by
	valid, err := batch.schema.ValidateSparseDocument(next, "UpdateDocumentBlocks")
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
			// The whole write judges next against what the fragment holds (Update reads it),
			// since the batch holds no whole tree of it to pass as held.
			whole, wholeErr := valid.Whole()
			if wholeErr != nil {
				return wholeErr
			}
			err = whole.SchemaContext().Update(sparse.txn, sparse.fragment, whole.Node())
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
	result := batchResult{tree: written.Document(), token: outcome.Token}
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
		result.rendered, result.cause = spliceWritten(held, missing, sparse, written.Document())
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
			done := write.wholeRenderAt("writtenRendering", result.cause)
			markdown, offsets, layout, renderErr := writtenRendering(write, nil, write.forkRead.warm(), written)
			done()
			if renderErr != nil {
				return refuse(renderErr)
			}
			result.rendered = &renderedTree{tree: written.Document(), markdown: markdown, offsets: offsets, layout: layout, schema: written.SchemaContext()}
			if layout == nil {
				result.rendered.tasks = result.rendered.schema.StoredTaskIDsFromText(markdown)
			}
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
		s.renderWholeForTest(write, "read-back", written)
		if result.rendered != nil {
			// The read-back names its blocks from the bytes and offsets the splice wrote, or
			// from the one whole render a declined splice made above, so the edit renders the
			// document once at most for that result.
			outcome.Written, err = batch.readBackOf(written, result.rendered.markdown, result.rendered.offsets)
		} else {
			done := write.wholeRenderAt("read-back", result.cause)
			outcome.Written, err = batch.readBack(write, written)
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

func (s *Service) applyOpsUnconditional(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, schema pmdoc.SchemaContext) (EditOutcome, error) {
	if len(ops) == 0 {
		token, err := s.currentToken(ctx, artifactID, schema)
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
		snapshots, err = s.prevalidateLiveOperations(ctx, tx, artifactID, ops, nil, actor, schema)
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
	err := s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{refuse: refusal, capRebuild: capRebuildEdit}, nil, func(txn *crdt.Transaction) (pmdoc.ValidSparseDocument, pmdoc.ValidSparseDocument, anchorWatch, operationTouch, error) {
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

func startTree(write *liveWrite, current pmdoc.ValidDocument, txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	if current.Node() != nil {
		return current, nil
	}
	write.countWholeRead("ReadInTransaction")
	return treeInTransactionSchema(txn, write.schema)
}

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
	err = s.applyLiveWriting(ctx, *ask.BlockArtifactID, actor, func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		valid, err := startTree(joinedLiveWrite(ctx, *ask.BlockArtifactID), current, txn)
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
		schema := valid.SchemaContext()
		if block == nil || !schema.TypeWaitsOnPerson(block.Type) {
			return valid, nil
		}
		kept := attributesOf(block)
		if !fleetAskAttributes(schema, twoBuilds, ask, "")(kept) {
			return valid, nil
		}
		if holdsAnswerWords(kept) {
			room, err := answerHasRoom(schema, tree, block, kept.Attrs)
			if err != nil {
				return pmdoc.ValidDocument{}, err
			}
			if !room {
				s.log().Warn("dispatch: an answer is left out of its block", "room", *ask.BlockArtifactID, "block", *ask.BlockID, "ask", ask.ID)
				kept = attributesOf(block)
				if !rollWindowAskAttributesWithheld(schema, ask, "")(kept) {
					return valid, nil
				}
			}
		}
		names := schema.ServerAttributesInMarkdown(kept.Type)
		attributes := make(pmdoc.BlockValues, len(names))
		for _, name := range names {
			attributes[name] = kept.Attrs.Block[name]
		}
		next, err := schema.SetBlockAttributes(tree, *ask.BlockID, attributes)
		if err != nil {
			return pmdoc.ValidDocument{}, err
		}
		if err := schema.Update(txn, txn.GetXmlFragment(fragmentName), next); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		return writtenDocumentSchema(schema, next)
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return wrapUnlessTooLarge(err, "keep an ask block in step with its ask")
	}
	return nil
}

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
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, &actor, operationSchema(ctx))
	if err != nil {
		return VersionResult{}, err
	}
	if err := holdRoomRemovals(ctx, tx, artifactID, rendered.schema, roomAskBlocks(ctx, artifactID, rendered), capture.roomAuthors()); err != nil {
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
	if err := s.recordEditNotice(ctx, tx, artifactID, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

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

func (s *Service) captureLiveTextAndAuthors(ctx context.Context, room string, actor *model.Actor, schema pmdoc.SchemaContext) (renderedTree, authorCapture, error) {
	ctx = withSchemaContext(ctx, schema)
	tx, _ := txFromContext(ctx)
	if write := joinedLiveWrite(ctx, room); write != nil {
		return s.captureWrite(ctx, tx, room, write, actor, schema)
	}
	if _, err := s.joinRead(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.warmLiveDocument(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if s.afterReadWarm != nil {
		s.afterReadWarm(room)
	}
	head, deletes, err := headUnderDocumentLock(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	state := s.lockState(room)
	through := state.creditSeq.Load()
	s.unlockState(room, state)
	if s.afterCaptureAuthorsTake != nil {
		s.afterCaptureAuthorsTake(room)
	}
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
		tree, taken, err = s.storedVersionTree(ctx, room, schema)
	} else if err = ledgerFrom(ctx).flushThrough(ctx, tx, room, point); err == nil {
		tree, taken, err = stateTreeSchema(read, schema)
	}
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	stored, err := transactionHead(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	bound := s.readCreditBound(ctx, room, through, point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, nil, actor, bound)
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
	markdown, offsets, err := documentMarkdownForSchema(schema, versioned)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	return renderedTree{tree: pmdoc.WholeDocument(versioned), markdown: markdown, offsets: offsets, schema: schema, tasks: schema.StoredTaskIDsFromText(markdown), head: &stored, state: taken.withTransformed(tree, versioned)}, capture, nil
}

func storableVersionTree(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return tree, err
	}
	// kept for one release: roll-window-attributes
	if !holdsStoredAskAttribute(schema, tree) {
		return tree, nil
	}
	// kept for one release: roll-window-attributes
	if twoBuilds, err := anotherBuildServes(ctx, tx); err != nil || twoBuilds {
		return tree, err
	}
	// kept for one release: stored-ask-state
	withAsk, err := keptAskBlocks(ctx, tx, artifactID, schema, tree)
	if err != nil {
		return tree, err
	}
	stored := withoutStoredAskAttributes(schema)
	return withAskBlocks(schema, tree, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		strip := stored
		// kept for one release: stored-ask-state
		if withAsk[node.ID()] {
			if !holdsUnkeptAskAttribute(node) {
				return node, false
			}
			strip = withoutUnkeptAskAttributes
		} else if !slices.ContainsFunc(schema.ServerAttributesInMarkdown(node.Type), func(name string) bool {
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

// kept for one release: roll-window-attributes
func holdsStoredAskAttribute(schema pmdoc.SchemaContext, tree *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = schema.TypeWaitsOnPerson(node.Type) && slices.ContainsFunc(schema.ServerAttributesInMarkdown(node.Type), func(name string) bool {
			_, present := node.Attrs.Block[name]
			return present
		})
		return !held
	})
	return held
}

// kept for one release: stored-ask-state
func keptAskBlocks(ctx context.Context, tx pgx.Tx, artifactID string, schema pmdoc.SchemaContext, tree *pmdoc.Node) (map[string]bool, error) {
	kept := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		kept = schema.TypeWaitsOnPerson(node.Type) && holdsKeptAskAttribute(node)
		return !kept
	})
	if !kept {
		return nil, nil
	}
	return askBlocksWithAnAsk(ctx, tx, artifactID, schema, tree)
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
	stored := withoutStoredAskAttributes(rendered.schema)
	for _, block := range wanted {
		held, read := nodes[block.id]
		if !read {
			continue
		}
		strip := stored
		// kept for one release: stored-ask-state
		if _, indexed := rows[block.id]; indexed || copies[block.id] {
			strip = withoutUnkeptAskAttributes
		}
		top := held.top
		source := changed[top]
		if source == nil {
			source = held.holder
		}
		next, took := withBlocksOfTypeChanged(source, rendered.schema.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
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

func (s *Service) captureWrite(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor, schema pmdoc.SchemaContext) (renderedTree, authorCapture, error) {
	write.schema = schema
	// Establish a read point only if this write has none. A captured rendering already
	// describes the write's state; choosing an operation document here can decode the whole
	// stored state after a browser commit, only to discard it when reuseRendering succeeds.
	if err := s.openWrite(ctx, write); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := refuseStaleContentAt(ctx, write.deletes); err != nil {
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
	bound := s.readCreditBound(ctx, room, write.forkSeq, write.point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, write, actor, bound)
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
	valid, err := s.readForkTree(ctx, write, schema)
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
	cause := ""
	if _, held := write.rendering(); held {
		cause = wholeCauseSchemaInstall
	}
	done := write.wholeRenderAt("captureWrite", cause)
	write.countWholeRender()
	rendering, err := rebuildRendering(schema, tree)
	done()
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	return renderedTree{tree: pmdoc.WholeDocument(tree), markdown: rendering.markdown, offsets: rendering.offsets, layout: rendering.layout, schema: schema, tasks: schema.StoredTaskIDsFromText(rendering.markdown), state: state.withTransformed(valid.Node(), tree)}, capture, nil
}

func (s *Service) storedTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
	return s.storedWithUpdates(ctx, artifactID, nil, schema)
}

func (s *Service) storedVersionTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, *versionState, error) {
	loaded, err := s.loadStoredDocument(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	joinedLiveWrite(ctx, artifactID).countWholeRead("treeOf")
	tree, err := treeOfSchema(loaded.Doc, schema)
	if err != nil {
		return nil, nil, err
	}
	return tree, versionStateOf(loaded.Doc), nil
}

func (s *Service) storedWithUpdates(ctx context.Context, artifactID string, unstored []byte, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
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
	joinedLiveWrite(ctx, artifactID).countWholeRead("treeOf")
	return treeOfSchema(doc, schema)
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

type latestVersionRow struct {
	model.Version
	markdown         string
	unread           bool
	docUpdateVersion int64
	rendererVersion  *int
	schemaVersion    int
	taskRunStarts    map[string]int
	queued           bool
}

// reread names the version to a compare that renders it again, counting that render with cause
// and keeping what it left in the slot approved names (rereadVersion).
func (v latestVersionRow) reread(artifactID, cause string, approved bool) rereadVersion {
	return rereadVersion{artifactID: artifactID, number: v.Number, stored: v.markdown, cause: cause, queued: v.queued, approved: approved}
}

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

func (v latestVersionRow) stored() versions.Stored {
	return versions.Stored{Number: v.Number, Text: v.markdown, RendererVersion: v.rendererVersion, SchemaVersion: v.schemaVersion}
}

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

type versionWriteResult struct {
	version model.Version
	changes model.ReferenceChanges
	blocks  graphstore.Uncaused
}

type renderedTree struct {
	tree     *pmdoc.SparseDocument
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	tasks    pmdoc.StoredTaskIDs
	schema   pmdoc.SchemaContext
	token    string
	head     *int64
	declared int
	state    *versionState
}

func (r renderedTree) storedTasks() pmdoc.StoredTaskIDs {
	if r.layout != nil {
		return r.layout.StoredTaskIDs()
	}
	return r.tasks
}

func (r renderedTree) schemaVersion() (int, error) {
	if r.layout != nil {
		return r.layout.Since(r.tree)
	}
	whole, err := r.tree.Whole()
	if err != nil {
		return 0, err
	}
	return r.schema.DocumentSince(whole), nil
}

func (s *Service) writeVersionTx(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, actor model.Actor, spec *versionWrite) (versionWriteResult, error) {
	if hook := s.commitHooks.beforeVersionWrite.Load(); hook != nil {
		if err := (*hook)(artifactID); err != nil {
			return versionWriteResult{}, err
		}
	}
	markdown, tree := rendered.markdown, rendered.tree
	if spec == nil {
		return versionWriteResult{}, s.refreshAnchors(ctx, tx, artifactID, tree, actor)
	}
	if rendered.schema.Identity() == (pmdoc.StoredTaskContext{}) {
		return versionWriteResult{}, errSchemaUnpinned
	}
	ctx = withSchemaContext(ctx, rendered.schema)
	schemaVersion, err := rendered.schemaVersion()
	if err != nil {
		return versionWriteResult{}, err
	}
	version, err := queueVersionInsert(ctx, tx, artifactID, markdown, rendered.storedTasks(), spec.authors, spec.named, spec.summary, spec.docUpdateVersion, renderStampOf(s.logger, artifactID, tree, rendered.token, rendered.schema), schemaVersion, rendered.schema)
	if err != nil {
		return versionWriteResult{}, err
	}
	var taskErr error
	whole, wholeErr := tree.Whole()
	switch progress, counted := rendered.layout.TasksRecorded(); {
	case counted:
		taskErr = recordTaskProgress(ctx, tx, artifactID, progress)
	case rendered.layout != nil || wholeErr != nil:
		progress, err := rendered.schema.CountTasksMarkdown(markdown)
		if err != nil {
			taskErr = fmt.Errorf("count the stored document's task items: %w", err)
		} else {
			taskErr = recordTaskProgress(ctx, tx, artifactID, progress)
		}
	default:
		taskErr = RecordTaskProgress(ctx, tx, artifactID, whole)
	}
	if taskErr != nil {
		return versionWriteResult{}, taskErr
	}
	if err := recordVersionRows(ctx, tx, artifactID, version.Number, markdown, tree, rendered.layout, rendered.state); err != nil {
		return versionWriteResult{}, err
	}
	changes, blocks, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled, spec.deferBlockIndex)
	if err != nil {
		return versionWriteResult{}, err
	}
	if !spec.closedIssue {
		read := s.carryBlockReader(ctx, artifactID, tree)
		if err := moveApprovalAsk(ctx, tx, s.events, artifactID, version, rendered, read, actor, spec.keptEditor, spec.settlement, s.origins); err != nil {
			return versionWriteResult{}, err
		}
		if err := s.carryApproval(ctx, tx, artifactID, version, rendered, read, spec.steps, eventSink(ctx)); err != nil {
			return versionWriteResult{}, err
		}
	}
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

func queueVersionInsert(ctx context.Context, tx pgx.Tx, artifactID, markdown string, tasks pmdoc.StoredTaskIDs, authors []model.Actor, named bool, summary *string, docUpdateVersion *int64, stamp RenderStamp, schemaVersion int, schema pmdoc.SchemaContext) (model.Version, error) {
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
	ledger := queueFor(ctx, tx)
	var pending *map[string]int
	if ledger != nil {
		if previous, ok := ledger.latest[artifactID]; ok && previous.Number == number-1 {
			pending = &previous.taskRunStarts
		}
	}
	ids, err := tasks.IDsForContext(schema)
	if err != nil {
		return model.Version{}, fmt.Errorf("read task run starts for document %s version %d: %w", artifactID, number, err)
	}
	starts, err := versions.TaskRunStartsForIDs(ctx, tx, artifactID, number, ids, pending)
	if err != nil {
		return model.Version{}, fmt.Errorf("read task run starts for document %s version %d: %w", artifactID, number, err)
	}
	version, insert, err := versionInsert(artifactID, markdown, authors, number, createdAt, named, summary, cursor, stamp, schemaVersion, splice, starts)
	if err != nil {
		return model.Version{}, err
	}
	if err := write(ctx, tx, insert); err != nil {
		return model.Version{}, err
	}
	if ledger != nil {
		ledger.queuedVersion(artifactID, latestVersionRow{
			Version: version, markdown: markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer,
			schemaVersion: schemaVersion, taskRunStarts: starts,
		})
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

func versionInsert(artifactID, markdown string, authors []model.Actor, number int, createdAt time.Time, named bool, summary *string, docUpdateVersion int64, stamp RenderStamp, schemaVersion int, splice versionSplice, taskRunStarts map[string]int) (model.Version, WriteStep, error) {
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
		TaskRunStarts: taskRunStarts,
	}
	if splice.previous == 0 {
		statement, args, err := versions.Insert(params)
		if err != nil {
			return model.Version{}, nil, fmt.Errorf("write document version %d of %s: %w", number, artifactID, err)
		}
		return version, func(b *store.WriteBatch) error {
			restore := b.QueueStatementTimeout(versionInsertStatementTimeout)
			b.Queue("write document version", statement, args...)
			restore()
			return nil
		}, nil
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
		restore := b.QueueStatementTimeout(versionInsertStatementTimeout)
		b.Queue("write document version", statement, args...).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("write document version %d: version %d, whose markdown it splices, is gone", number, splice.previous)
			}
			return nil
		})
		restore()
		return nil
	}, nil
}

const versionInsertStatementTimeout = 150 * time.Second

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

func mergeAuthor(authors map[string]model.Actor, actor model.Actor) {
	key := actorKey(actor)
	if held, merged := authors[key]; merged {
		actor.Proven = actor.Proven && held.Proven
	}
	authors[key] = actor
}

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

type reviewedDocumentKey struct{}

// WithReviewedDocument binds a command write to the document displayed for approval.
// ApplyOps and MarkQuote compare the token on their actual write fork.
func WithReviewedDocument(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, reviewedDocumentKey{}, token)
}

func reviewedDocument(ctx context.Context) string {
	token, _ := ctx.Value(reviewedDocumentKey{}).(string)
	return token
}

func reviewedDocumentChanged(expected, current string) error {
	return &ErrPreconditionFailed{
		CurrentDocument: current,
		Mismatches: []model.EditPreconditionMismatch{{
			Scope: "document", Expected: expected, Current: &current,
		}},
	}
}

func checkReviewedDocument(ctx context.Context, tree pmdoc.ValidDocument) error {
	expected := reviewedDocument(ctx)
	if expected == "" {
		return nil
	}
	current, err := validToken(tree)
	if err != nil {
		return err
	}
	if current != expected {
		return reviewedDocumentChanged(expected, current)
	}
	return nil
}

// PreviewEdit runs the same structural operations and guard checks as ApplyOps
// on a read-only tree. It returns the canonical before and proposed renderings.
func (s *Service) PreviewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error) {
	schema := operationSchema(ctx)
	ctx = withSchemaContext(ctx, schema)
	tree, _, err := s.loadTree(ctx, artifactID, schema)
	if err != nil {
		return "", "", "", err
	}
	if tree == nil {
		return "", "", "", &ErrInvalidOp{Field: "ops", Reason: "the document has no live content"}
	}
	token, err = checkEditPreconditionSchema(schema, tree, base)
	if err != nil {
		return "", "", "", err
	}
	start := batchTreeForSchema(schema, tree)
	batch, err := applyBatch(start, ops, nil, token)
	if err != nil {
		return "", "", "", err
	}
	if _, err := requirePreconditionCoverage(start, ops, base, token); err != nil {
		return "", "", "", err
	}
	batch, err = settleBatchTree(batch)
	if err != nil {
		return "", "", "", err
	}
	before, _, err = renderTreeForSchema(schema, tree)
	if err != nil {
		return "", "", "", err
	}
	next, err := batch.tree.Whole()
	if err != nil {
		return "", "", "", err
	}
	after, _, err = renderTreeForSchema(schema, next)
	return before, after, token, err
}

// PreviewSuggestion resolves the quote and uses Accept's splice on a read-only
// tree. The mark and replacement are not written.
func (s *Service) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	schema := operationSchema(ctx)
	ctx = withSchemaContext(ctx, schema)
	tree, _, err := s.loadTree(ctx, artifactID, schema)
	if err != nil {
		return "", "", "", err
	}
	if tree == nil {
		return "", "", "", &ErrInvalidOp{Field: "quote", Reason: "the document has no live content"}
	}
	valid, err := schema.ValidateDocument(tree, "EncodeTokenJSON")
	if err != nil {
		return "", "", "", err
	}
	match, err := valid.QuoteFinder().Find(quote, occurrence, nil)
	if err != nil {
		return "", "", "", err
	}
	next, err := acceptedSuggestionTree(nil, valid, match, "", pmdoc.LineFeeds(replacement))
	if err != nil {
		return "", "", "", err
	}
	token, err = validToken(valid)
	if err != nil {
		return "", "", "", err
	}
	before, _, err = renderTreeForSchema(schema, tree)
	if err != nil {
		return "", "", "", err
	}
	after, _, err = renderTreeForSchema(schema, next)
	return before, after, token, err
}
