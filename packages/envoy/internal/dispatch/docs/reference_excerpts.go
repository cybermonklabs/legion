package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const deferBlockIndexBlocks = 2000

// IndexDocumentReferences indexes version's markdown, which the calling transaction has just
// stored as the document's version (indexDocument): its references, each mention's excerpt and
// its blocks, all from the rendering of the tree that transaction wrote: an upload's replacement,
// or a seeded spec. A seed renders its tree once. An upload that changes the document renders it
// twice - ReplaceText's render of the replacement, which is the version's markdown, and
// applyLive's render of the fork, which the ledger records - so the excerpts and blocks are cut
// from applyLive's render only when the two agree. A document of more blocks than a write indexes
// in its own request leaves them to the block-index reconciliation (deferBlockIndexBlocks). It
// refuses a context that was not joined.
//
// The version's time, which dates its new references and blocks, is the transaction's now()
// (Ledger.Now): every writer of a version in a joined transaction dates it so, by the column's
// default or explicitly (NextVersion), and its row may not be written yet - its insert can be
// queued for the write phase like the index's own writes.
//
// Its second result is what the block index states in the node and tuple store, the removals a
// person's own write of this transaction made of answered asks' blocks of the document among it
// (removalsOf), which the caller appends under the event it goes on to queue for this version,
// right after that event (graphstore.QueueCaused), in this same write phase.
func (s *Service) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	versionAt, err := ledger.Now(ctx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	rendered := ledger.writtenRendering(artifactID)
	if rendered.tree != nil && rendered.markdown != markdown {
		s.log().Warn("dispatch: a document version left its reference excerpts and blocks to the reconciliation: the tree its transaction wrote does not render as the version's markdown",
			"artifact", artifactID, "version", version)
		rendered = renderedTree{}
	}
	if held := len(rendered.offsets); rendered.tree != nil && held > s.blockIndexBound {
		s.log().Info("dispatch: a document version left its blocks to the block-index reconciliation: it holds more blocks than a write indexes in its own request",
			"artifact", artifactID, "version", version, "blocks", held, "bound", s.blockIndexBound)
		return s.indexDeferredVersion(ctx, tx, artifactID, version, versionAt, markdown, rendered)
	}
	return s.indexDocument(ctx, tx, artifactID, version, versionAt, markdown, rendered, nil)
}

func (s *Service) indexDeferredVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	// It reads the document's whole stored index and every block's typed facts, so it runs under
	// the bound of a whole version's index (boundWholeVersionIndex).
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	blocks := offsetBlocks(rendered.offsets)
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, rendered.tree, blockPointers(blocks, rendered.tree),
		typedSources(ctx, tx, artifactID, rendered.tree, nil))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	index, err := heldBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	decisions, err := refs.PlanDecisionNodes(ctx, tx, index, artifactID, version, versionAt, facts, removalsOf(ctx, artifactID))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	recordBlockIndex(ctx, tx, artifactID, decisions.Held())
	if err := write(ctx, tx, decisions.Queue); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	reader := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins)
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, reader.Mentions(markdown), decisions.Moved(), nil, false)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	return changes, decisions.Stated(), endWholeVersionIndex(ctx, tx, end, clearOwed)
}

func (s *Service) indexDocument(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if rendered.tree == nil {
		if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		changes, err := s.indexUnrenderedVersion(ctx, tx, artifactID, version, versionAt, markdown)
		if err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		removals, err := queueRemovals(ctx, tx, artifactID)
		return changes, removals, err
	}
	return s.indexRenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, offsetBlocks(rendered.offsets), rendered.tree, settled, nil)
}

func offsetBlocks(offsets []pmdoc.BlockOffset) []model.ArtifactBlock {
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{
			ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To,
			Attributes: offset.Attributes,
		}
	}
	return blocks
}

// wholeVersionBeginQuery begins a transaction that indexes a whole version of a document and whose
// waits need not stay unbounded - a settlement's (settleRoomWithin), the block-index
// reconciliation's (indexOwedDocument) - with wholeVersionStatementTimeout in force for every
// statement of it, its reads and its write phase, before any of them runs: one query of the simple
// protocol, which pgx sends for a begin query that carries no argument (pgx.TxOptions.BeginQuery),
// so the bound takes no round trip of its own. A statement in it that keeps a bound of its own (the
// version insert, the tuple append) gives the transaction this bound back after it
// (store.WriteBatch.QueueStatementTimeout), and each of its lock waits keeps this bound
// (store.ExecLockWait), so such a transaction waits for its document's locks up to
// wholeVersionStatementTimeout, not without limit.
var wholeVersionBeginQuery = "begin; " + store.StatementTimeoutSetting(wholeVersionStatementTimeout)

// wholeVersionStatementTimeout is the statement_timeout of each statement that indexes a whole
// version of a document, past the role's default (store.RoleStatementTimeout): the index's reads
// and writes grow with the version's blocks, and a 150,000-block version's settlement measured its
// graph_nodes insert at 17.8 s and its document_blocks insert at 23.1 s alone on a build runner,
// and past 30 s under load. It is the bound of the version's insert, and more than three times the
// longest hold of a document's owner lock measured, 44 s, by a block-index pass.
const wholeVersionStatementTimeout = versionInsertStatementTimeout

// withWholeVersionBound marks ctx as the context of a transaction wholeVersionBeginQuery began,
// whose every statement runs under wholeVersionStatementTimeout already, so the index of a version
// in it sets no bound of its own (boundWholeVersionIndex).
func withWholeVersionBound(ctx context.Context) context.Context {
	return context.WithValue(ctx, wholeVersionBound{}, true)
}

// underWholeVersionBound reports whether withWholeVersionBound marked ctx.
func underWholeVersionBound(ctx context.Context) bool {
	bounded, _ := ctx.Value(wholeVersionBound{}).(bool)
	return bounded
}

type wholeVersionBound struct{}

// The settings boundWholeVersionIndex keeps the bound in force before an index in, transaction-local:
// one for the index's reads and one for its writes, since writes that run at once run inside the
// reads' bound (joinAtOnce). Neither is the one setting store.QueueStatementTimeout and the lock
// waits keep theirs in, so a statement inside that keeps a bound of its own, or waits for a lock,
// does not overwrite the bound these give back.
const (
	wholeVersionReadsBefore = "dispatch.whole_version_reads_before"
	wholeVersionWriteBefore = "dispatch.whole_version_write_before"
)

// boundWholeVersionIndex runs the index of a whole version that its caller runs next in tx, its
// reads and every write it queues, under wholeVersionStatementTimeout, where wholeVersionBeginQuery
// did not begin ctx's transaction (underWholeVersionBound): it sets that bound now for the reads, in
// one round trip, and queues a statement that sets it for the writes (write), keeping each bound in
// force before in a setting of its own. It answers end, which the caller runs once it has queued
// the index's last write: end queues the give-back of the writes' earlier bound, so the statements
// queued after them keep theirs whenever the write phase runs, and gives the reads' earlier bound
// back now, so the transaction's other statements and its lock waits keep theirs.
func boundWholeVersionIndex(ctx context.Context, tx pgx.Tx) (end func() error, err error) {
	if underWholeVersionBound(ctx) {
		return func() error { return nil }, nil
	}
	keep := func(setting string) string {
		return `select set_config('` + setting + `', current_setting('statement_timeout'), true)`
	}
	giveBack := func(setting string) string {
		return `select set_config('statement_timeout', current_setting('` + setting + `'), true)`
	}
	reads := &pgx.Batch{}
	reads.Queue(keep(wholeVersionReadsBefore))
	reads.Queue(store.StatementTimeoutConfig(wholeVersionStatementTimeout))
	if err := tx.SendBatch(ctx, reads).Close(); err != nil {
		return nil, fmt.Errorf("bound the reads of a whole version's index: %w", err)
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("bound a whole version's index", keep(wholeVersionWriteBefore))
		b.Queue("bound a whole version's index", store.StatementTimeoutConfig(wholeVersionStatementTimeout))
		return nil
	}); err != nil {
		return nil, err
	}
	return func() error {
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			b.Queue("give back the bound before a whole version's index", giveBack(wholeVersionWriteBefore))
			return nil
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, giveBack(wholeVersionReadsBefore)); err != nil {
			return fmt.Errorf("give back the bound in force before a whole version's index: %w", err)
		}
		return nil
	}, nil
}

// indexRenderedVersion indexes one document version, written at versionAt, in a transaction
// holding the document owner's lock: its references, the excerpt of each mention, and its blocks
// with the links each holds (refs.PlanBlocks), all from one reading of markdown over that
// transaction (refs.Reader.Mentions), so the document's own edges, its blocks' and their
// excerpts read the bare keys, `#id`s and short ids it writes alike. The reading resolves the
// short ids for the version's writer, the one its block index states every node and tuple as
// written by (indexedVersionOf). blocks index into markdown, the render they came from; tree, when
// the caller holds it, is the tree markdown was rendered from, and nil otherwise, for which
// markdown is read back once (versionTree). The event the caller appends names the counted
// targets the document's references and their excerpts, its blocks and its blocks' links moved
// (replaceVersionRefs), since a node is counted once for each block citing it. The reading, the
// index's plans and the counted targets are worked out where it is called; its writes go through
// write, in the order the index makes them.
//
// The typed-node pass runs beside the block index, over the facts both take (refs.DecisionFacts),
// in the one plan (refs.PlanBlocks): the index writes every block's node, part_of and block_refs
// row, those of the decisions, readings and ask blocks among them, and the typed nodes' values and
// their authors. A plan that lost the revision fence to a newer version writes neither, since what
// it would state is what that version already stated. settled is the authors a settlement read of
// the blocks it settles, nil for any other caller (typedSources).
//
// Its second result is what the pass states in the node and tuple store, the removals a person's
// own write of this transaction made of answered asks' blocks of the document among it
// (removalsOf, planned into the pass's own write whether or not it won the fence), which the
// caller appends under that same event (graphstore.QueueCaused): the pass writes the block nodes
// itself, because the foreign key on the projection rows needs them, and holds its tuples back
// because on the request path the event does not exist yet.
//
// Whether the block pass won the revision fence (refs.BlockIndexing.Won) decides what its
// reconciliation settles: only a pass that won writes the version's blocks, so only its
// reconciliation settles the document's row of the forms queue (replaceVersionRefs'
// blocksIndexed). A pass that lost - a newer version's
// blocks already stand - writes no block, and it leaves that row owed for the next pass, as it
// leaves the block index's own mark (refs.BlockIndexing.Queue writes nothing for it).
//
// Every statement of the index, its reads and every write it queues, runs under
// wholeVersionStatementTimeout, since they grow with the version's blocks
// (boundWholeVersionIndex): in a transaction wholeVersionBeginQuery began as every statement of it
// does, and in any other under the bound the index sets and then gives back, so that
// transaction's other statements and its lock waits keep theirs.
func (s *Service) indexRenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, blocks []model.ArtifactBlock, tree *pmdoc.Node, settled *askBlockSources, publicationSeq *int64) (model.ReferenceChanges, graphstore.Uncaused, error) {
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	located := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins).Mentions(markdown)
	tree = versionTree(s.logger, artifactID, markdown, blocks, tree)
	pointers := blockPointers(blocks, tree)
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, tree, pointers, typedSources(ctx, tx, artifactID, tree, settled))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	moved, indexBlocks, stated, won, err := planBlockIndex(ctx, tx, s.markingRule, refs.VersionBlocks{
		ArtifactID: artifactID, Record: record, Number: version, At: versionAt,
		Markdown: markdown, Blocks: blocks, Located: located, Pointers: pointers,
		Origins: s.origins, Typed: facts, Beside: removalsOf(ctx, artifactID),
		PublicationSeq: publicationSeq,
	})
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	if err := write(ctx, tx, indexBlocks); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, located, moved, refs.MentionExcerpts(markdown, blocks, located, s.origins), won)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	return changes, stated, endWholeVersionIndex(ctx, tx, end, clearOwed)
}

func versionTree(logger *slog.Logger, artifactID, markdown string, blocks []model.ArtifactBlock, tree *pmdoc.Node) *pmdoc.Node {
	if tree != nil || len(blocks) == 0 || (!pmdoc.HasLinkKinds() && !refs.HoldsTypedBlocks(blocks)) {
		return tree
	}
	read, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		logTo(logger).Warn("dispatch: a document version's block pointers and typed nodes are not indexed: its markdown does not read back",
			"artifact", artifactID, "error", LoggedError(err))
		return nil
	}
	return read
}

func blockPointers(blocks []model.ArtifactBlock, tree *pmdoc.Node) []refs.Pointer {
	if len(blocks) == 0 || tree == nil || !pmdoc.HasLinkKinds() {
		return nil
	}
	found := pmdoc.BlockPointers(tree)
	pointers := make([]refs.Pointer, len(found))
	for index, pointer := range found {
		pointers[index] = refs.Pointer{Block: pointer.Block, BlockType: pointer.BlockType, Kind: pointer.Attribute, Target: pointer.Target, Targets: pointer.Targets}
	}
	return pointers
}

// indexUnrenderedVersion indexes one document version with no rendering, written at versionAt, in
// a transaction holding the document owner's lock: its references alone, their short ids resolved
// for the version's writer (versionWriterOf). It indexes no blocks, so it leaves the document owed
// to the forms queue (blocksIndexed false), and owes the document's excerpts whole, in one row
// (refs.OweExcerpts, replaceVersionRefs), for the excerpt reconciliation, which reads the document
// itself, or the block-index pass, whichever records the version first. Its reads and writes grow
// with the version's mentions, so they run under the bound of a whole version's index
// (boundWholeVersionIndex).
func (s *Service) indexUnrenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string) (model.ReferenceChanges, error) {
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	reader := refs.NewReader(ctx, tx, writer, "artifact", artifactID, s.origins)
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, reader.Mentions(markdown), nil, nil, false)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, endWholeVersionIndex(ctx, tx, end, clearOwed)
}

// endWholeVersionIndex runs end, the end of a whole version's index (boundWholeVersionIndex), and
// then queues clearOwed, the excerpt clear the index's references owe where it is not nil
// (replaceVersionRefs): the clear's lock wait runs under the bound the transaction had before the
// index, so a wait the transaction's own bound lifts stays unbounded.
func endWholeVersionIndex(ctx context.Context, tx pgx.Tx, end func() error, clearOwed WriteStep) error {
	if err := end(); err != nil {
		return err
	}
	if clearOwed == nil {
		return nil
	}
	return write(ctx, tx, clearOwed)
}

// replaceVersionRefs reconciles the document's references, dated versionAt, to the mentions
// located in its version. With non-nil excerpts it inserts new mentions holding the version's cut
// or known absence (refs.Replacement.QueueWithExcerpts). It still queues refs.QueueRecordExcerpts
// afterward in the same batch to record owed or changed survivors, advance freshness and settle
// eligible excerpt debt, even when no mention needs an UPDATE. With nil excerpts new mentions
// start owed (refs.Replacement.Queue).
//
// It counts the targets moved, which its blocks and their mentions moved, as well. A document
// mention shows the block holding it as its excerpt, so a target whose served answer the record
// moves is counted beside the ones whose edges the version inserted or deleted
// (refs.ExcerptsMoved, worked out here by the record rule before the reconciliation and the
// excerpts are written, in that order, by one write). blocksIndexed says the caller queued the
// version's block index in tx first and that index won the revision fence, which is what lets the
// reconciliation, queued after it, settle the document's row of the forms queue in the statement
// that settles the whole grammar's (refs.Replacement.SettlingForms).
//
// A nil excerpts is a version whose excerpts the write cannot cut: it owes the document's excerpts
// whole, in one row (refs.OweExcerpts), writes none of its mention rows, and moves no freshness,
// so the pass that records the version writes each mention row once where its cut changed. While
// a live server process reads the owed state from each refs row alone (fleetOwesExcerptsByRow,
// read here in tx before the write), it also sets each mention row null (refs.ClearExcerpts), as
// that build's own version write does, so that build serves no excerpt of an older version and its
// reconciliation finds the document. That clear waits for the rows' locks, so it is answered as
// clearOwed, for the caller to queue after the index's bound ends (endWholeVersionIndex), and nil
// otherwise.
func replaceVersionRefs(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, located []text.Located, moved []refs.Target, excerpts map[refs.Target]model.GraphExcerpt, blocksIndexed bool) (changes model.ReferenceChanges, clearOwed WriteStep, err error) {
	replacement, err := planReplacement(ctx, tx, "artifact", artifactID, text.Refs(located), &versionAt)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if blocksIndexed {
		replacement = replacement.SettlingForms()
	}
	counted := slices.Concat(replacement.Changed(), moved)
	if excerpts != nil {
		recorded, err := refs.ExcerptsMoved(ctx, tx, artifactID, version, replacement.Held(), excerpts)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		counted = append(counted, recorded...)
	} else {
		byRow, err := fleetOwesExcerptsByRow(ctx, tx)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		if byRow {
			clearOwed = func(b *store.WriteBatch) error {
				refs.ClearExcerpts(b, artifactID)
				return nil
			}
		}
	}
	changes, err = refs.CountedChanges(ctx, tx, counted)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return changes, clearOwed, write(ctx, tx, func(b *store.WriteBatch) error {
		if excerpts != nil {
			replacement.QueueWithExcerpts(b, version, excerpts)
			refs.QueueRecordExcerpts(b, artifactID, version, excerpts)
		} else {
			replacement.Queue(b)
			refs.OweExcerpts(b, artifactID, version)
		}
		return nil
	})
}

func fleetOwesExcerptsByRow(ctx context.Context, db store.Queryer) (bool, error) {
	return processes.ExcerptsOwedByRow(ctx, db)
}

func planBlockIndex(ctx context.Context, tx pgx.Tx, rule int, version refs.VersionBlocks) ([]refs.Target, WriteStep, graphstore.Uncaused, bool, error) {
	index, err := heldBlockIndex(ctx, tx, version.ArtifactID)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	now, err := transactionNow(ctx, tx)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	indexing, err := refs.PlanBlocks(ctx, tx, versions.HeadForm, index, rule, now, version)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	cited, err := indexing.Cited(ctx, tx)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	recordBlockIndex(ctx, tx, version.ArtifactID, indexing.Held())
	indexBlocks := func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}
	return slices.Concat(indexing.Moved(), cited), indexBlocks, indexing.Stated(), indexing.Won(), nil
}

func heldBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string) (refs.BlockIndex, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if index, held := ledger.blockIndexes[artifactID]; held {
			return index, nil
		}
	}
	return refs.ReadBlockIndex(ctx, tx, artifactID)
}

func recordBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string, index refs.BlockIndex) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return
	}
	if ledger.blockIndexes == nil {
		ledger.blockIndexes = make(map[string]refs.BlockIndex)
	}
	ledger.blockIndexes[artifactID] = index
}

func indexedVersionOf(ctx context.Context, tx pgx.Tx, artifactID string, version int) (refs.IndexedVersion, error) {
	address, err := addressOfDocument(ctx, tx, artifactID)
	if err != nil {
		return refs.IndexedVersion{}, err
	}
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return refs.IndexedVersion{}, err
	}
	record := refs.IndexedVersion{RefKey: address.RefKey, Issue: address.IssueKey, Writer: writer}
	record.Project, record.Parties = graphstore.SessionScope(address.Project, address.Session)
	return record, nil
}

func versionWriterOf(ctx context.Context, tx pgx.Tx, artifactID string, version int) (model.Actor, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, queued := ledger.latest[artifactID]; queued && pending.Number == version {
			if len(pending.Authors) > 0 {
				return pending.Authors[0], nil
			}
			return model.Actor{}, nil
		}
	}
	record, err := refs.ReadIndexedVersion(ctx, tx, artifactID, version)
	if err != nil {
		return model.Actor{}, err
	}
	return record.Writer, nil
}

func planReplacement(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time) (refs.Replacement, error) {
	replacement, _, err := planReplacementOver(ctx, tx, fromKind, fromID, found, insertedAt, nil, false)
	return replacement, err
}

func planReplacementOver(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time, stored []refs.Target, read bool) (refs.Replacement, bool, error) {
	ledger := queueFor(ctx, tx)
	source := refs.Target{Kind: fromKind, ID: fromID}
	var replacement refs.Replacement
	held, known := stored, read
	if ledger != nil {
		if queued, ok := ledger.referenced[source]; ok {
			held, known, read = queued, true, false
		}
	}
	if known {
		replacement = refs.PlanReplaceFrom(held, fromKind, fromID, found, insertedAt)
	} else {
		var err error
		if replacement, err = refs.PlanReplace(ctx, tx, fromKind, fromID, found, insertedAt); err != nil {
			return refs.Replacement{}, false, err
		}
	}
	if ledger != nil {
		if ledger.referenced == nil {
			ledger.referenced = make(map[refs.Target][]refs.Target)
		}
		ledger.referenced[source] = replacement.Held()
	}
	return replacement, read, nil
}

func planReplaceCounted(
	ctx context.Context,
	tx pgx.Tx,
	fromKind, fromID string,
	found []text.Ref,
	insertedAt *time.Time,
	moved []refs.Target,
) (model.ReferenceChanges, WriteStep, error) {
	replacement, err := planReplacement(ctx, tx, fromKind, fromID, found, insertedAt)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	changes, err := refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return changes, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	}, nil
}

func planAskPartIndex(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, at time.Time) (refs.ItemIndexing, refs.ItemIndex, error) {
	ledger := queueFor(ctx, tx)
	index, held := refs.ItemIndex{}, false
	var ahead *refs.ItemIndexRead
	if ledger != nil {
		if index, held = ledger.askParts[ask.ID]; !held {
			ahead = ledger.partReads[ask.ID]
			delete(ledger.partReads, ask.ID)
		}
	}
	if !held {
		var err error
		if ahead != nil {
			index, err = ahead.Index(ctx, tx)
		} else {
			index, err = refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
		}
		if err != nil {
			return refs.ItemIndexing{}, refs.ItemIndex{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
	}
	indexing, err := refs.PlanAskParts(index, r, ask, at)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, err
	}
	if ledger != nil {
		if ledger.askParts == nil {
			ledger.askParts = make(map[string]refs.ItemIndex)
		}
		ledger.askParts[ask.ID] = indexing.Held()
	}
	return indexing, index, nil
}

func planAskQuestionAfterParts(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, at time.Time, index refs.ItemIndex) (refs.Replacement, bool, error) {
	held, read := index.HeldRefs()
	replacement, fromRead, err := planReplacementOver(ctx, tx, "ask", ask.ID, text.Refs(r.Mentions(ask.Question)), &at, held, read)
	if err != nil {
		return refs.Replacement{}, false, fmt.Errorf("index ask %s: %w", ask.ID, err)
	}
	return replacement.SettlingForms(), fromRead, nil
}

func planAskPartsCounted(
	ctx context.Context,
	tx pgx.Tx,
	r *refs.Reader,
	ask model.Ask,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, WriteStep, error) {
	indexing, index, err := planAskPartIndex(ctx, tx, r, ask, at)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if questionReconciled {
		indexing = indexing.SettlingForms()
		counted, err := refs.CountedChanges(ctx, tx, indexing.Moved())
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}, nil
	}
	question, fromRead, err := planAskQuestionAfterParts(ctx, tx, r, ask, at, index)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	counted, err := refs.CountedChanges(ctx, tx, slices.Concat(indexing.Moved(), question.Changed()))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if fromRead && len(question.Changed()) == 0 {
		indexing = indexing.SettlingForms().SettlingGrammar()
		return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}, nil
	}
	return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
		indexing.Queue(b)
		question.Queue(b)
		return nil
	}, nil
}

func planAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, askID, question string) (model.ReferenceChanges, WriteStep, error) {
	return planReplaceCounted(ctx, tx, "ask", askID, text.Refs(r.Mentions(question)), nil, nil)
}

func planEditedAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, askID, previous, question string) (model.ReferenceChanges, WriteStep, error) {
	found := text.Refs(r.Mentions(question))
	return planReplaceCounted(ctx, tx, "ask", askID, found, nil, refs.EditedTargets(previous, question, r.Origins(), found))
}

// ExcerptsOwedChannel is the Postgres notification channel every artifact mention left owed an
// excerpt announces itself on at commit (refs_excerpts_owed_notify, migration 0153), and every
// document owed its excerpts whole that holds a mention (refs.OweExcerpts): the channel whose
// pglisten.Hub wake the server passes to RunReferenceExcerptReconciliation.
const ExcerptsOwedChannel = "dispatch_excerpts_owed"

const (
	referenceExcerptBatch        = 20
	referenceExcerptRetryCeiling = 6 * time.Hour
)

type excerptSchedule struct {
	minGap    time.Duration
	retryBase time.Duration
	idle      func()
}

var referenceExcerptSchedule = excerptSchedule{minGap: 2 * time.Second, retryBase: time.Minute}

// ReferenceExcerptLease names the lease one reconciliation pass runs under. The excerpts it
// stores are the same whichever process cuts them, and a mention is owed one until some process
// does, so two processes reading the same batch of documents and writing the same rows is work
// done twice for one result - and, because each pass claims nothing, the same documents twice. It
// is exported for the two-build test of cmd/dispatch, which takes this lease itself to hold the
// reconciliation's passes while it compares the two builds' answers.
const ReferenceExcerptLease = "reference-excerpts"

// RunReferenceExcerptReconciliation stores the excerpts each document owes
// (refs.DriftedExcerptsAt), including documents owed whole (refs.OweExcerpts).
// It is a woken loop (duty.RunWoken) under ReferenceExcerptLease.
// ExcerptsOwedChannel is notified by the refs trigger and by each whole-document owe.
// Each pass takes up to referenceExcerptBatch documents. A full batch that makes progress
// runs again after referenceExcerptSchedule.minGap; otherwise refs.NextExcerptRetry
// supplies the next due time. A nil wake leaves startup and due times alone.
//
// A document the pass cannot read or record is deferred in reference_excerpt_backoff (migration
// 0152). The backoff starts at referenceExcerptSchedule.retryBase and doubles up to
// referenceExcerptRetryCeiling before jitter (refs.DeferExcerptsAt). A successful record clears
// it; a newer version starts with a first attempt. Not-yet-due rows stay out of batches so
// they do not cause continual fast passes or hide later documents. ErrDocNewerContent (the API's
// DOC_NEWER_CONTENT) is deferred the same way, leaving the excerpts owed for a build that can
// read the document.
// A cut from text other than the version the pass listed is deferred too, its mentions and
// freshness left as they were, so a later pass reads it again with no new wake. One keyed read
// under the document owner's lock compares the cut with that version's stored text
// (readVersionText). Only a document that was unreadable, or has no stored state, stands for
// that stored text with no blocks, which holds no excerpt: its mentions are stored with none,
// and the keyed read only confirms that the version holds document text. Every other read is a
// cut, an empty one included (textWithBlocksAndState).
// Each process also marks stale excerpts once, retrying a failed marking
// (refs.MarkStaleExcerpts). Builds since migration 0092 record excerpts in each version write.
// Until stored, an owed excerpt is served as the document's name. A nonzero interval, which
// only a test sets (the server's DISPATCH_TEST_LEASE_INTERVAL), replaces both
// referenceExcerptSchedule.minGap and its retryBase.
func (s *Service) RunReferenceExcerptReconciliation(ctx context.Context, leases duty.Leases, wake <-chan struct{}, interval time.Duration) {
	schedule := referenceExcerptSchedule
	if interval != 0 {
		schedule.minGap = interval
		schedule.retryBase = interval
	}
	s.runReferenceExcerptReconciliation(ctx, leases, wake, schedule)
}

func (s *Service) runReferenceExcerptReconciliation(ctx context.Context, leases duty.Leases, wake <-chan struct{}, schedule excerptSchedule) {
	ctx = poolguard.WithTransactionTracking(ctx)
	marked := false
	duty.RunWoken(ctx, duty.WokenLoop{
		Lease:  ReferenceExcerptLease,
		Leases: leases,
		Logger: s.logger,
		Wake:   wake,
		MinGap: schedule.minGap,
		Retry:  schedule.minGap,
		Idle:   schedule.idle,
		Pass: func(ctx context.Context) time.Time {
			if !marked {
				marked = s.markStaleExcerpts(ctx)
			}
			return s.reconcileExcerptPass(ctx, schedule)
		},
	})
}

func (s *Service) markStaleExcerpts(ctx context.Context) bool {
	var report refs.StaleExcerptsReport
	marked, err := refs.MarkStaleExcerpts(refs.WithStaleExcerptsReport(ctx, &report), s.store.Pool)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: mark stale reference excerpts", "error", err)
		}
		return false
	}
	switch {
	case marked > 0:
		s.log().Info("dispatch: marked stale reference excerpts owed",
			"mentions", marked, "batches", report.Batches, "longest_batch", report.LongestBatch)
	case report.Batches > 0:
		s.log().Info("dispatch: checked stale reference excerpts",
			"batches", report.Batches, "longest_batch", report.LongestBatch)
	}
	return true
}

func (s *Service) reconcileExcerptPass(ctx context.Context, schedule excerptSchedule) time.Time {
	documents, full, err := s.reconcileReferenceExcerpts(ctx, schedule.retryBase)
	if documents > 0 {
		s.log().Info("dispatch: reconciled reference excerpts", "documents", documents)
	}
	switch {
	case ctx.Err() != nil:
		return time.Time{}
	case err != nil:
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return time.Now().Add(schedule.retryBase)
	case full:
		return time.Now()
	}
	var next time.Time
	if judged := s.excerptMoment(); judged == nil {
		next, err = refs.NextExcerptRetry(ctx, s.store.Pool)
	} else {
		var wait time.Duration
		var owed bool
		if wait, owed, err = refs.NextExcerptRetryAt(ctx, s.store.Pool, judged); err == nil && owed {
			next = time.Now().Add(wait)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return time.Now().Add(schedule.retryBase)
	}
	return next
}

func (s *Service) excerptMoment() *time.Time {
	return store.MomentOn(s.excerptClock)
}

// ReconcileReferenceExcerpts runs one batch of the reconciliation at the server's pace
// (reconcileReferenceExcerpts).
func (s *Service) ReconcileReferenceExcerpts(ctx context.Context) (documents int, full bool, err error) {
	return s.reconcileReferenceExcerpts(ctx, referenceExcerptSchedule.retryBase)
}

func (s *Service) reconcileReferenceExcerpts(ctx context.Context, retryBase time.Duration) (documents int, full bool, err error) {
	drifted, err := refs.DriftedExcerptsAt(ctx, s.store.Pool, referenceExcerptBatch, s.excerptMoment())
	if err != nil {
		return 0, false, err
	}
	moved := 0
	deferDocument := func(document refs.ExcerptDrift) {
		if err := refs.DeferExcerptsAt(ctx, s.store.Pool, document.FromID, document.Version, retryBase, referenceExcerptRetryCeiling, s.excerptMoment()); err != nil {
			if ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not defer a document; the next batch reads it again",
					"artifact", document.FromID, "error", err)
			}
			return
		}
		moved++
	}
	for _, document := range drifted {
		var excerpts map[refs.Target]model.GraphExcerpt
		var cut *string
		markdown, blocks, hasState, err := s.textWithBlocksAndState(ctx, document.FromID)
		switch {
		case ctx.Err() != nil:
			return documents, false, ctx.Err()
		case errors.Is(err, ErrDocNewerContent):
			s.log().Warn("dispatch: reference excerpt reconciliation deferred a document holding an element this build cannot read; its mentions stay owed for a build that reads it",
				"artifact", document.FromID, "version", document.Version, "error", LoggedError(err))
			deferDocument(document)
			continue
		case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
			s.log().Warn("dispatch: reference excerpt reconciliation cannot read the document; its mentions keep the document's name",
				"artifact", document.FromID, "error", LoggedError(err))
		case err != nil:
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not read",
				"artifact", document.FromID, "error", LoggedError(err))
			deferDocument(document)
			continue
		default:
			record, err := refs.ReadIndexedVersion(ctx, s.store.Pool, document.FromID, document.Version)
			if err != nil {
				if ctx.Err() != nil {
					return documents, false, ctx.Err()
				}
				s.log().Error("dispatch: reference excerpt reconciliation deferred a document whose version's writer it could not read",
					"artifact", document.FromID, "version", document.Version, "error", err)
				deferDocument(document)
				continue
			}
			reader := refs.NewReader(ctx, s.store.Pool, record.Writer, "artifact", document.FromID, s.origins)
			excerpts = refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), s.origins)
			if hasState {
				cut = &markdown
			}
		}
		if s.afterExcerptRead != nil {
			s.afterExcerptRead(document.FromID)
		}
		outcome, err := s.recordReconciledExcerpts(ctx, document, excerpts, cut)
		if err != nil {
			if ctx.Err() != nil {
				return documents, false, ctx.Err()
			}
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not record",
				"artifact", document.FromID, "error", err)
			deferDocument(document)
			continue
		}
		switch outcome {
		case excerptSkipped:
			moved++
			continue
		case excerptReadMismatch:
			s.log().Warn("dispatch: reference excerpt reconciliation deferred a document whose read was not the text of the version it listed; its mentions stay as they were",
				"artifact", document.FromID, "version", document.Version)
			deferDocument(document)
			continue
		}
		documents++
		moved++
		if document.BackedOff {
			if err := refs.ClearExcerptBackoff(ctx, s.store.Pool, document.FromID); err != nil && ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not clear a document's backoff",
					"artifact", document.FromID, "error", err)
			}
		}
	}
	return documents, len(drifted) == referenceExcerptBatch && moved > 0, nil
}

type excerptRecordOutcome int

const (
	excerptRecorded excerptRecordOutcome = iota
	excerptSkipped
	excerptReadMismatch
)

func (s *Service) recordReconciledExcerpts(ctx context.Context, document refs.ExcerptDrift, excerpts map[refs.Target]model.GraphExcerpt, cut *string) (excerptRecordOutcome, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return excerptRecorded, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owner, _, err := lockArtifactOwner(ctx, tx, document.FromID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return excerptSkipped, nil
		}
		return excerptRecorded, err
	}
	if s.afterExcerptLock != nil {
		s.afterExcerptLock(document.FromID)
	}
	if owner.Retired {
		return excerptSkipped, nil
	}
	latest, err := savedVersionNumber(ctx, tx, document.FromID)
	if err != nil {
		return excerptRecorded, err
	}
	if latest > document.Version {
		return excerptSkipped, nil
	}
	stored, stamp, declared, err := readVersionText(ctx, tx, document.FromID, document.Version, cut)
	if err != nil {
		return excerptRecorded, err
	}
	if stored == nil || cut != nil && !holdsRendering(*stored, stamp, declared, *cut) {
		return excerptReadMismatch, nil
	}
	if _, err := refs.RecordExcerpts(ctx, tx, document.FromID, document.Version, excerpts); err != nil {
		return excerptRecorded, err
	}
	if err := tx.Commit(ctx); err != nil {
		return excerptRecorded, err
	}
	return excerptRecorded, nil
}
