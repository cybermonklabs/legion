package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const deferBlockIndexBlocks = 2000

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
	return s.indexDocument(ctx, tx, artifactID, version, versionAt, markdown, rendered, nil, true)
}

func (s *Service) indexDeferredVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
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
		typedSources(ctx, tx, artifactID, rendered.tree, settled))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	index, err := heldTypedIndex(ctx, tx, artifactID)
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

func (s *Service) indexDocument(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources, deferBlocks bool) (model.ReferenceChanges, graphstore.Uncaused, error) {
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
	if deferBlocks && len(rendered.offsets) > s.blockIndexBound {
		s.log().Info("dispatch: a document version left its blocks to the block-index reconciliation: it holds more blocks than a write indexes in its own request",
			"artifact", artifactID, "version", version, "blocks", len(rendered.offsets), "bound", s.blockIndexBound)
		return s.indexDeferredVersion(ctx, tx, artifactID, version, versionAt, markdown, rendered, settled)
	}
	index, err := s.indexRenderedVersion(ctx, tx, renderedVersion{
		artifactID: artifactID, number: version, at: versionAt,
		markdown: markdown, blocks: offsetBlocks(rendered.offsets), tree: rendered.tree, settled: settled,
	})
	return index.changes, index.stated, err
}

func (s *Service) owesBlockIndex(ctx context.Context, q store.Queryer, artifactID string) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from document_block_versions b
		               where b.artifact_id = $1 and (`+owedBlockIndexCondition+`))
	`, artifactID, s.markingRule).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether %s owes its block index: %w", artifactID, err)
	}
	return owed, nil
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

var wholeVersionBeginQuery = "begin; " + store.StatementTimeoutSetting(wholeVersionStatementTimeout)

const wholeVersionStatementTimeout = versionInsertStatementTimeout

func withWholeVersionBound(ctx context.Context) context.Context {
	return context.WithValue(ctx, wholeVersionBound{}, true)
}

func underWholeVersionBound(ctx context.Context) bool {
	bounded, _ := ctx.Value(wholeVersionBound{}).(bool)
	return bounded
}

type wholeVersionBound struct{}

const (
	wholeVersionReadsBefore = "dispatch.whole_version_reads_before"
	wholeVersionWriteBefore = "dispatch.whole_version_write_before"
)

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

// renderedVersion is a version with the blocks of its rendering. tree is versionTree's answer for
// it: nil where the markdown does not read back, and nothing below parses it again.
type renderedVersion struct {
	artifactID     string
	number         int
	at             time.Time
	markdown       string
	blocks         []model.ArtifactBlock
	tree           *pmdoc.Node
	settled        *askBlockSources
	publicationSeq *int64
	ages           *refs.TextAges
	// planned is versionBlocks' answer, for a caller that has read it in the same transaction.
	planned *refs.VersionBlocks
}

// renderedIndex is what the index of a version changes and states, and the number of rows and links
// of blocks that it writes.
type renderedIndex struct {
	changes model.ReferenceChanges
	stated  graphstore.Uncaused
	writes  int
}

func (s *Service) versionBlocks(ctx context.Context, tx pgx.Tx, version renderedVersion) (refs.VersionBlocks, error) {
	artifactID, blocks, tree := version.artifactID, version.blocks, version.tree
	record, err := indexedVersionOf(ctx, tx, artifactID, version.number)
	if err != nil {
		return refs.VersionBlocks{}, err
	}
	located := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins).Mentions(version.markdown)
	pointers := blockPointers(blocks, tree)
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, tree, pointers, typedSources(ctx, tx, artifactID, tree, version.settled))
	if err != nil {
		return refs.VersionBlocks{}, err
	}
	return refs.VersionBlocks{
		ArtifactID: artifactID, Record: record, Number: version.number, At: version.at,
		Markdown: version.markdown, Blocks: blocks, Located: located, Pointers: pointers,
		Origins: s.origins, Typed: facts, Beside: removalsOf(ctx, artifactID),
		PublicationSeq: version.publicationSeq, Ages: version.ages,
	}, nil
}

func (s *Service) indexRenderedVersion(ctx context.Context, tx pgx.Tx, version renderedVersion) (renderedIndex, error) {
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return renderedIndex{}, err
	}
	planned := version.planned
	if planned == nil {
		read, err := s.versionBlocks(ctx, tx, version)
		if err != nil {
			return renderedIndex{}, err
		}
		planned = &read
	}
	indexing, moved, err := planBlockIndex(ctx, tx, s.markingRule, *planned)
	if err != nil {
		return renderedIndex{}, err
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		return renderedIndex{}, err
	}
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, version.artifactID, version.number, version.at, planned.Located, moved,
		refs.MentionExcerpts(version.markdown, version.blocks, planned.Located, s.origins), indexing.Won())
	if err != nil {
		return renderedIndex{}, err
	}
	return renderedIndex{changes: changes, stated: indexing.Stated(), writes: indexing.Writes()}, endWholeVersionIndex(ctx, tx, end, clearOwed)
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

func endWholeVersionIndex(ctx context.Context, tx pgx.Tx, end func() error, clearOwed writequeue.Step) error {
	if err := end(); err != nil {
		return err
	}
	if clearOwed == nil {
		return nil
	}
	return write(ctx, tx, clearOwed)
}

func replaceVersionRefs(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, located []text.Located, moved []refs.Target, excerpts map[refs.Target]model.GraphExcerpt, blocksIndexed bool) (changes model.ReferenceChanges, clearOwed writequeue.Step, err error) {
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

// planBlockIndex answers the indexing with the targets whose panels it changes.
func planBlockIndex(ctx context.Context, tx pgx.Tx, rule int, version refs.VersionBlocks) (refs.BlockIndexing, []refs.Target, error) {
	index, err := heldBlockIndex(ctx, tx, version.ArtifactID)
	if err != nil {
		return refs.BlockIndexing{}, nil, err
	}
	now, err := transactionNow(ctx, tx)
	if err != nil {
		return refs.BlockIndexing{}, nil, err
	}
	indexing, err := refs.PlanBlocks(ctx, tx, versions.HeadForm, index, rule, now, version)
	if err != nil {
		return refs.BlockIndexing{}, nil, err
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		return refs.BlockIndexing{}, nil, err
	}
	cited, err := indexing.Cited(ctx, tx)
	if err != nil {
		return refs.BlockIndexing{}, nil, err
	}
	recordBlockIndex(ctx, tx, version.ArtifactID, indexing.Held())
	return indexing, slices.Concat(indexing.Moved(), cited), nil
}

func heldBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string) (refs.BlockIndex, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if index, held := ledger.blockIndexes[artifactID]; held {
			whole, err := index.Whole(ctx, tx, artifactID)
			if err != nil {
				return refs.BlockIndex{}, err
			}
			ledger.blockIndexes[artifactID] = whole
			return whole, nil
		}
	}
	return refs.ReadBlockIndex(ctx, tx, artifactID)
}

func heldTypedIndex(ctx context.Context, tx pgx.Tx, artifactID string) (refs.BlockIndex, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if index, held := ledger.blockIndexes[artifactID]; held {
			return index, nil
		}
	}
	return refs.ReadTypedIndex(ctx, tx, artifactID)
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
	if queued, ok := ledger.queuedReferences(source); ok {
		held, known, read = queued, true, false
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
		ledger.keepReferences(source, replacement.Held())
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
) (model.ReferenceChanges, writequeue.Step, error) {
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

func planAskPartIndex(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText, at time.Time) (refs.ItemIndexing, refs.ItemIndex, error) {
	unsent := unsentAsks(ctx, tx)
	index, err := unsent.Parts(ctx, tx, ask.ID)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	indexing, err := refs.PlanAskParts(index, r, ask, indexed, at)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, err
	}
	if unsent != nil {
		unsent.KeepParts(ask.ID, indexing.Held())
	}
	return indexing, index, nil
}

// planAskQuestionAfterParts plans the reconciliation of the ask's own references that a write of
// its parts alone queues after them, a new edge dated at, settling the forms queue in the
// statement that settles the whole grammar's (refs.Replacement.SettlingForms): the question is
// the rest of the ask's text, so with it the write has indexed the whole of it, after every
// delete that index made. It reads the text the ask's own refs rows hold, which its caller read
// through refs.AskIndexedText: its question, and nothing for an ask a document block holds, whose
// question the document indexes. It plans against the question's edges as the transaction's own
// queued reconciliation of them leaves them, when there is one, else as the read of the ask's
// part index found them (refs.ItemIndex.HeldRefs), which costs the write no read of its own, else
// as read in tx (planReplacementOver), and answers too whether it planned against that index's read.
func planAskQuestionAfterParts(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText, at time.Time, index refs.ItemIndex) (refs.Replacement, bool, error) {
	held, read := index.HeldRefs()
	found := text.Refs(r.Mentions(indexed.Question))
	replacement, fromRead, err := planReplacementOver(ctx, tx, "ask", ask.ID, found, &at, held, read)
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
	indexed refs.AskText,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, writequeue.Step, error) {
	indexing, index, err := planAskPartIndex(ctx, tx, r, ask, indexed, at)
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
	question, fromRead, err := planAskQuestionAfterParts(ctx, tx, r, ask, indexed, at, index)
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

// planAskReferences is planReplaceCounted for the ask's own references: the ones the text its
// refs rows are written from cites, which its caller read through refs.AskIndexedText and passes
// as indexed, read with the whole grammar through r (refs.Reader.Mentions). An ask a document
// block holds writes none: its question is the block's, which the document's own index holds. A
// caller that read the ask from the database asks the block index whether its block still stands
// (refs.AskBlockHeld); settlement takes the block of the tree it settles.
func planAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText) (model.ReferenceChanges, writequeue.Step, error) {
	found := text.Refs(r.Mentions(indexed.Question))
	return planReplaceCounted(ctx, tx, "ask", ask.ID, found, nil, nil)
}

func planEditedAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText, previous string) (model.ReferenceChanges, writequeue.Step, error) {
	found := text.Refs(r.Mentions(indexed.Question))
	moved := refs.EditedTargets(indexed.Before(previous), indexed.Question, r.Origins(), found)
	return planReplaceCounted(ctx, tx, "ask", ask.ID, found, nil, moved)
}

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

const ReferenceExcerptLease = "reference-excerpts"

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
	duty.RunWokenFenced(ctx, duty.WokenLoop{
		Lease:   ReferenceExcerptLease,
		Leases:  leases,
		Logger:  s.logger,
		Wake:    wake,
		MinGap:  schedule.minGap,
		Retry:   schedule.minGap,
		Clock:   s.clock,
		Waiting: s.excerptWaiting,
		Idle:    schedule.idle,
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
	documents, full, undeferred, err := s.reconcileReferenceExcerpts(ctx, schedule.retryBase)
	if documents > 0 {
		s.log().Info("dispatch: reconciled reference excerpts", "documents", documents)
	}
	switch {
	case ctx.Err() != nil:
		return time.Time{}
	case err != nil:
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return s.clock.Now().Add(schedule.retryBase)
	case full:
		return s.clock.Now()
	}
	next, err := s.nextExcerptRetry(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return s.clock.Now().Add(schedule.retryBase)
	}
	if retry := s.clock.Now().Add(schedule.retryBase); undeferred && (next.IsZero() || retry.Before(next)) {
		return retry
	}
	return next
}

func (s *Service) nextExcerptRetry(ctx context.Context) (time.Time, error) {
	tx, err := duty.BeginFenced(ctx, s.store.Pool, pgx.TxOptions{})
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var next time.Time
	if judged := s.excerptMoment(); judged == nil {
		next, err = refs.NextExcerptRetry(ctx, tx)
	} else {
		var wait time.Duration
		var owed bool
		if wait, owed, err = refs.NextExcerptRetryAt(ctx, tx, judged); err == nil && owed {
			next = s.clock.Now().Add(wait)
		}
	}
	if err != nil {
		return time.Time{}, err
	}
	return next, tx.Commit(ctx)
}

type fencedExecer struct{ db duty.Writer }

func (f fencedExecer) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return duty.ExecFenced(ctx, f.db, sql, args...)
}

func (s *Service) excerptMoment() *time.Time {
	return store.MomentOn(s.excerptClock)
}

func (s *Service) ReconcileReferenceExcerpts(ctx context.Context) (documents int, full bool, err error) {
	documents, full, _, err = s.reconcileReferenceExcerpts(ctx, referenceExcerptSchedule.retryBase)
	return documents, full, err
}

func (s *Service) reconcileReferenceExcerpts(ctx context.Context, retryBase time.Duration) (documents int, full, undeferred bool, err error) {
	drifted, err := refs.DriftedExcerptsAt(ctx, s.store.Pool, referenceExcerptBatch, s.excerptMoment())
	if err != nil {
		return 0, false, false, err
	}
	writes := fencedExecer{s.store.Pool}
	moved := 0
	deferDocument := func(document refs.ExcerptDrift) {
		if err := refs.DeferExcerptsAt(ctx, writes, document.FromID, document.Version, retryBase, referenceExcerptRetryCeiling, s.excerptMoment()); err != nil {
			undeferred = true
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
			return documents, false, undeferred, ctx.Err()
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
					return documents, false, undeferred, ctx.Err()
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
				return documents, false, undeferred, ctx.Err()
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
			if err := refs.ClearExcerptBackoff(ctx, writes, document.FromID); err != nil && ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not clear a document's backoff",
					"artifact", document.FromID, "error", err)
			}
		}
	}
	return documents, len(drifted) == referenceExcerptBatch && moved > 0, undeferred, nil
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
