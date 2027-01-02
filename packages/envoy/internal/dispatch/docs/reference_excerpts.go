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
	part := indexUnlessLarge
	if ledger.createsIssueOf(artifactID) {
		part = indexOfNewIssue
	}
	index, err := s.indexDocument(ctx, tx, artifactID, version, versionAt, markdown, rendered, nil, part)
	return index.changes, index.stated, err
}

func (s *Service) indexDeferredVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources, left leftIndex) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if err := leaveDocumentIndex(ctx, tx, artifactID, s.markingRule); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	left.countAtCommit(ctx, record.Writer)
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, rendered.offsets, rendered.tree, blockPointers(rendered.offsets, rendered.tree),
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

// indexPart says how much of the block index a write makes itself. The rest it leaves to the pass, which
// commits in batches and holds the owner's lock for each of them alone.
type indexPart int

const (
	// indexWhole is for a rebuild of the document.
	indexWhole indexPart = iota
	// indexUnlessLarge is for an upload or a settlement, which leaves the index of every large document.
	indexUnlessLarge
	// indexOfNewIssue is for the spec of an issue that the transaction creates. A large one is left too, but no
	// number of links leaves a smaller one, because nobody waits for the lock of an issue that does not exist yet.
	indexOfNewIssue
	// indexUnlessMuchChanged is for an edit, so that a block it adds to a large document can be named at once.
	indexUnlessMuchChanged
	// indexNone is for an edit of a large document whose index is owed: it would write what the versions
	// before it left.
	indexNone
)

func (part indexPart) leavesLarge() bool {
	return part == indexUnlessLarge || part == indexOfNewIssue
}

// mostIndexWrites is how many rows and links of the block index a write makes before it leaves them all.
func (s *Service) mostIndexWrites(part indexPart) int {
	switch part {
	case indexUnlessLarge:
		// The first version of a small document with a link in each block takes two for each: nobody should wait
		// for the pass to name a block of it.
		return 2 * s.blockIndexBound
	case indexUnlessMuchChanged:
		// An agent's edit is to hold the owner's lock for at most 1 s, and one that writes
		// 1,000 rows of the index can take longer. Rounded up, since 0 is no limit.
		return (s.blockIndexBound + 3) / 4
	default:
		return 0
	}
}

// mostIndexMoves is how many blocks a write gives another number before it leaves the index. An edit near the top of a
// document whose numbers have no gaps gives every block another one. Such a row takes the edit less time than one that
// it writes whole, so more of them fit into its second.
func (s *Service) mostIndexMoves(part indexPart) int {
	if part != indexUnlessMuchChanged {
		return 0
	}
	return s.blockIndexBound * 5 / 2
}

// documentIndex is what the index of a version changes and states. left says that its blocks wait for
// the pass.
type documentIndex struct {
	changes model.ReferenceChanges
	stated  graphstore.Uncaused
	left    bool
}

func (s *Service) indexDocument(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources, part indexPart) (documentIndex, error) {
	write := part.write(settled != nil)
	if rendered.tree == nil {
		if err := leaveDocumentIndex(ctx, tx, artifactID, s.markingRule); err != nil {
			return documentIndex{}, err
		}
		changes, err := s.indexUnrenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, leftIndex{write, leftUnrendered})
		if err != nil {
			return documentIndex{}, err
		}
		removals, err := queueRemovals(ctx, tx, artifactID)
		return documentIndex{changes: changes, stated: removals, left: true}, err
	}
	leave := func(reason, why string) (documentIndex, error) {
		s.log().Info("dispatch: a document version left its blocks to the block-index reconciliation: "+why,
			"artifact", artifactID, "version", version, "blocks", len(rendered.offsets), "bound", s.blockIndexBound)
		changes, stated, err := s.indexDeferredVersion(ctx, tx, artifactID, version, versionAt, markdown, rendered, settled, leftIndex{write, reason})
		return documentIndex{changes: changes, stated: stated, left: true}, err
	}
	switch {
	case part == indexNone:
		return leave(leftOwed, "it is an edit of a large document whose index was already owed")
	case part.leavesLarge() && len(rendered.offsets) > s.blockIndexBound:
		return leave(leftLarge, "it holds more blocks than a write indexes in its own request")
	}
	index, err := s.indexRenderedVersion(ctx, tx, renderedVersion{
		artifactID: artifactID, number: version, at: versionAt,
		markdown: markdown, blocks: rendered.offsets, tree: rendered.tree, settled: settled, mostWrites: s.mostIndexWrites(part), mostMoves: s.mostIndexMoves(part),
	})
	if errors.Is(err, refs.ErrTooManyBlockWrites) {
		return leave(leftMuchChanged, "it changes or moves more blocks and links than a write indexes in its own request")
	}
	return documentIndex{changes: index.changes, stated: index.stated}, err
}

func (s *Service) indexPartOfEdit(ctx context.Context, tx pgx.Tx, artifactID string, blocks []pmdoc.BlockOffset) (indexPart, error) {
	if len(blocks) <= s.blockIndexBound {
		return indexUnlessMuchChanged, nil
	}
	owed, err := s.owesBlockIndex(ctx, tx, artifactID)
	if err != nil || !owed {
		return indexUnlessMuchChanged, err
	}
	return indexNone, nil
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
	blocks         []pmdoc.BlockOffset
	tree           *pmdoc.Node
	settled        *askBlockSources
	publicationSeq *int64
	ages           *refs.TextAges
	// planned is versionBlocks' answer, for a caller that has read it in the same transaction.
	planned    *refs.VersionBlocks
	mostWrites int
	mostMoves  int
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
		PublicationSeq: version.publicationSeq, Ages: version.ages, MostWrites: version.mostWrites, MostMoves: version.mostMoves,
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
	if errors.Is(err, refs.ErrTooManyBlockWrites) {
		if ended := end(); ended != nil {
			return renderedIndex{}, ended
		}
	}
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

func versionTree(logger *slog.Logger, artifactID, markdown string, blocks []pmdoc.BlockOffset, tree *pmdoc.Node) *pmdoc.Node {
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

func blockPointers(blocks []pmdoc.BlockOffset, tree *pmdoc.Node) []refs.Pointer {
	if len(blocks) == 0 || tree == nil || !pmdoc.HasLinkKinds() {
		return nil
	}
	found := pmdoc.BlockPointers(tree)
	pointers := make([]refs.Pointer, len(found))
	for index, pointer := range found {
		pointers[index] = refs.Pointer{Block: pointer.Block, BlockType: pointer.BlockType, Kind: graphstore.SchemaLink(pointer.Attribute), Target: pointer.Target, Targets: pointer.Targets}
	}
	return pointers
}

func (s *Service) indexUnrenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, left leftIndex) (model.ReferenceChanges, error) {
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	left.countAtCommit(ctx, writer)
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
	_, queued := queueFor(ctx, tx).queuedReferences(refs.Target{Kind: "artifact", ID: artifactID})
	replacement, err := planReplacement(ctx, tx, "artifact", artifactID, text.Refs(located), &versionAt)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if blocksIndexed {
		replacement = replacement.SettlingForms()
	}
	counted := slices.Concat(replacement.Changed(), moved)
	var record refs.ExcerptRecord
	if excerpts != nil {
		var recorded []refs.Target
		recorded, record, err = refs.ExcerptsMoved(ctx, tx, artifactID, version, replacement.Held(), excerpts)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		if queued {
			record = record.Whole()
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
			record.Queue(b)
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
	ledger := queueFor(ctx, tx)
	source := refs.Target{Kind: fromKind, ID: fromID}
	if held, queued := ledger.queuedReferences(source); queued {
		replacement := refs.PlanReplaceFrom(held, fromKind, fromID, found, insertedAt)
		ledger.referenced[source] = replacement.Held()
		return replacement, nil
	}
	replacement, err := refs.PlanReplace(ctx, tx, fromKind, fromID, found, insertedAt)
	if err != nil {
		return refs.Replacement{}, err
	}
	if ledger != nil {
		ledger.keepReferences(source, replacement.Held())
	}
	return replacement, nil
}

const ExcerptsOwedChannel = "dispatch_excerpts_owed"

// referenceExcerptWrites is how many references of a document one step writes the excerpts of, so that it
// ends well within the time that it may keep its locks.
const referenceExcerptWrites = 10_000

const (
	referenceExcerptBatch        = 20
	referenceExcerptRetryCeiling = 6 * time.Hour
)

type excerptSchedule struct {
	minGap    time.Duration
	retryBase time.Duration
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
	restarted, marked := false, false
	duty.RunWokenFenced(ctx, duty.WokenLoop{
		Lease:  ReferenceExcerptLease,
		Leases: leases,
		Logger: s.logger,
		Wake:   wake,
		MinGap: schedule.minGap,
		Retry:  schedule.minGap,
		Clock:  s.clock,
		Hooks:  s.serviceSeams.excerptHooks(),
		Pass: func(ctx context.Context) time.Time {
			ctx = store.WithBackgroundPass(ctx)
			if !restarted {
				err := refs.RestartExcerptBackoffsAt(ctx, fencedExecer{s.store.Pool}, schedule.retryBase, s.excerptMoment())
				if restarted = err == nil; !restarted && ctx.Err() == nil {
					s.log().Error("dispatch: restart the waits of the deferred reference excerpts", "error", err)
				}
			}
			if !marked {
				marked = s.markStaleExcerpts(ctx)
			}
			next := s.reconcileExcerptPass(ctx, schedule)
			if retry := s.clock.Now().Add(schedule.retryBase); !(restarted && marked) && (next.IsZero() || retry.Before(next)) {
				return retry
			}
			return next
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
	documents, full, undeferred, overtaken, err := s.reconcileReferenceExcerpts(ctx, schedule.retryBase)
	if documents > 0 {
		s.log().Info("dispatch: reconciled reference excerpts", "documents", documents)
	}
	switch {
	case ctx.Err() != nil:
		return time.Time{}
	case err != nil:
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return s.clock.Now().Add(schedule.retryBase)
	case full || overtaken:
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

func (s *Service) reconcileReferenceExcerpts(ctx context.Context, retryBase time.Duration) (documents int, full, undeferred, overtaken bool, err error) {
	drifted, err := refs.DriftedExcerptsAt(ctx, s.store.Pool, referenceExcerptBatch, s.excerptMoment())
	if err != nil {
		return 0, false, false, false, err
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
		schema := pmdoc.ServedSchema()
		rendered, hasState, err := s.indexedDocument(ctx, document.FromID)
		markdown, blocks := rendered.markdown, rendered.offsets
		switch {
		case ctx.Err() != nil:
			return documents, false, undeferred, overtaken, ctx.Err()
		case err != nil && pmdoc.ServedSchema() != schema:
			overtaken = true
			continue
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
					return documents, false, undeferred, overtaken, ctx.Err()
				}
				if pmdoc.ServedSchema() != schema {
					overtaken = true
					continue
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
		s.serviceSeams.runAfterExcerptRead(document.FromID)
		outcome, err := s.recordReconciledExcerpts(ctx, document, excerpts, cut, rendered.loaded, schema)
		if err != nil && ctx.Err() != nil {
			return documents, false, undeferred, overtaken, ctx.Err()
		}
		if (err != nil || outcome == excerptReadMismatch) && pmdoc.ServedSchema() != schema {
			overtaken = true
			continue
		}
		if err != nil {
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not record",
				"artifact", document.FromID, "error", err)
			deferDocument(document)
			continue
		}
		switch outcome {
		case excerptSkipped:
			moved++
			continue
		case excerptOvertaken:
			overtaken = true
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
	return documents, len(drifted) == referenceExcerptBatch && moved > 0, undeferred, overtaken, nil
}

type excerptRecordOutcome int

const (
	excerptRecorded excerptRecordOutcome = iota
	excerptSkipped
	excerptReadMismatch
	excerptOvertaken
)

func (s *Service) recordReconciledExcerpts(ctx context.Context, document refs.ExcerptDrift, excerpts map[refs.Target]model.GraphExcerpt, cut *string, loaded DocumentStamp, schema pmdoc.Schema) (excerptRecordOutcome, error) {
	for {
		outcome, more, err := s.recordExcerptBatch(ctx, document, excerpts, cut, loaded, schema)
		if err != nil || !more {
			return outcome, err
		}
	}
}

func (s *Service) recordExcerptBatch(ctx context.Context, document refs.ExcerptDrift, excerpts map[refs.Target]model.GraphExcerpt, cut *string, loaded DocumentStamp, schema pmdoc.Schema) (outcome excerptRecordOutcome, more bool, err error) {
	outcome = excerptSkipped
	err = s.underDocumentLock(ctx, "reference-excerpts", document.FromID, func(ctx context.Context, tx pgx.Tx, owner artifactOwner, _ bool) (documentWork, error) {
		s.serviceSeams.runAfterExcerptLock(document.FromID)
		if owner.Retired {
			return documentLeft, nil
		}
		latest, err := versions.NewestNumber(ctx, tx, document.FromID)
		if err != nil || latest > document.Version {
			return documentLeft, err
		}
		stored, stamp, declared, digest, err := readVersionText(ctx, tx, document.FromID, document.Version, cut)
		if err != nil {
			return documentLeft, err
		}
		if stored == nil {
			outcome = excerptReadMismatch
			return documentLeft, nil
		}
		reading := &versionReading{Stored: versions.Stored{Number: document.Version, Text: *stored, RendererVersion: stamp, SchemaVersion: declared}, digest: digest}
		if cut != nil && !reading.holdsUnder(schema, *cut) {
			if older, err := isUnchangedOlderRendering(ctx, tx, document, reading, loaded); err != nil || !older {
				outcome = excerptReadMismatch
				return documentLeft, err
			}
		}
		_, left, err := refs.RecordExcerpts(ctx, tx, document.FromID, document.Version, excerpts, s.excerptBatchSize)
		if err != nil {
			return documentLeft, err
		}
		if s.overtaken(document.FromID, schema) {
			outcome = excerptOvertaken
			return documentLeft, nil
		}
		outcome, more = excerptRecorded, left
		if left {
			return documentPart, nil
		}
		return documentDone, nil
	})
	return outcome, more, err
}

// isUnchangedOlderRendering says that an older build wrote the text of the version in other words, and that no
// edit changed the document since.
func isUnchangedOlderRendering(ctx context.Context, tx pgx.Tx, document refs.ExcerptDrift, reading *versionReading, loaded DocumentStamp) (bool, error) {
	var cursor int64
	if err := tx.QueryRow(ctx, `
		select doc_update_version from artifact_versions where artifact_id = $1 and number = $2
	`, document.FromID, document.Version).Scan(&cursor); err != nil {
		return false, fmt.Errorf("read the stored update that version %d of %s holds: %w", document.Version, document.FromID, err)
	}
	if !olderRendering(reading, cursor, loaded) {
		return false, nil
	}
	changed, err := contentChangedSinceVersion(ctx, tx, document.FromID, cursor)
	return !changed, err
}
