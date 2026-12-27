package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The parser totals each version stores (document_version_totals). An agent edit's verdicts over
// the whole document - the growth weigh, the read-back's padding budget, the stored verdict's
// guard, the task counts - read the sums of every block's record (pmdoc.DocumentTotals), which no
// edit may measure, since it reads, writes and checks only the blocks it touches. So each version
// stores the totals of its rendering, keyed by the SHA-256 of that markdown, and the edit of a
// rendering takes them: from the room's rendering, which keeps them through each commit's splice
// (pmdoc.Layout.Splice) once its load found them stored (roomTotalsOf), or read before the
// edit's batch (loadHeldTotals). It measures the blocks it reads into its own copy of the held
// layout (pmdoc.Layout.MeasureBlock), and takes every other block's share from them; the splice
// answers the new rendering's totals (the old less the blocks it replaces plus the blocks it
// renders), which the version it writes stores (storeVersionTotals).
//
// Totals are part of the document's block index. A load whose indexed rendering has totals only
// under another effective context measures and stores its current totals while it owns the tree,
// counted as owed-index whole work. A committed initialization is reused by the next load.
// Genuinely unindexed content keeps its existing edit-time owed-index path.

// wholeCauseNoTaskCounts marks the count of a version's task items read off its markdown, where
// the layout of its rendering holds neither its blocks' records nor totals (writeVersionTx).
const wholeCauseNoTaskCounts = "no task counts"

// wholeCauseVersionTotals marks the measure of every block of a version's rendering its index
// pass makes where the writer carried no totals of it (recordVersionTotals).
const wholeCauseVersionTotals = "version totals"

// heldTotals is the stored totals of one rendering, markdown, of the document a write holds.
type heldTotals struct {
	markdown string
	context  pmdoc.SchemaContext
	totals   pmdoc.DocumentTotals
}

// markdownSum is the SHA-256 of markdown, in lowercase hex, the key a version's totals are stored
// and read under.
func markdownSum(markdown string) string {
	sum := markdownSHA256(markdown)
	return hex.EncodeToString(sum[:])
}

// markdownSHA256 is the SHA-256 of markdown, read into the sum through one buffer on the stack, so
// a document of any size costs that buffer and no copy of itself.
func markdownSHA256(markdown string) [sha256.Size]byte {
	sum := sha256.New()
	var buffer [4096]byte
	for at := 0; at < len(markdown); at += len(buffer) {
		sum.Write(buffer[:copy(buffer[:], markdown[at:])])
	}
	var out [sha256.Size]byte
	sum.Sum(out[:0])
	return out
}

// loadHeldTotals reads, before the speculation of write's next batch, the totals a stored version
// holds of the rendering that batch starts from (liveWrite.spliceInto), where that rendering's
// layout holds neither its blocks' records nor totals of its own, and keeps them on write. It reads
// nothing for a write outside a transaction, for a rendering write already holds totals of, and
// for one no version stored totals of, whose block index the batch then owes (measureOwedIndexTotals).
func loadHeldTotals(ctx context.Context, artifactID string, write *liveWrite) error {
	if write == nil {
		return nil
	}
	held, _ := write.spliceInto()
	if held == nil || held.currentLayout() == nil || held.currentLayout().BlocksMeasured() || held.currentLayout().HoldsDocumentTotals() {
		return nil
	}
	schema := held.currentLayout().SchemaContext()
	if write.totals != nil && write.totals.markdown == held.markdown && write.totals.context.EqualEffective(schema) {
		return nil
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil
	}
	totals, stored, err := readStoredTotals(ctx, tx, artifactID, held.markdown, schema)
	if err != nil || !stored {
		return err
	}
	write.totals = &heldTotals{markdown: held.markdown, context: schema, totals: totals}
	return nil
}

// readStoredTotals is the totals a version of artifactID stored of its rendering markdown, and
// false where none did. Totals another parser context or renderer measured count by other parser
// facts, so only totals measured under schema and this build's renderer are read.
func readStoredTotals(ctx context.Context, q store.Queryer, artifactID, markdown string, schema pmdoc.SchemaContext) (pmdoc.DocumentTotals, bool, error) {
	var raw []byte
	identity := schema.Identity()
	err := q.QueryRow(ctx, `
		select totals from document_version_totals
		where artifact_id = $1 and markdown_sha256 = $2 and schema_version = $3 and schema_context = $4 and renderer_version = $5`,
		artifactID, markdownSum(markdown), schema.Version(), identity[:], pmdoc.RendererVersion).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return pmdoc.DocumentTotals{}, false, nil
	}
	if err != nil {
		return pmdoc.DocumentTotals{}, false, fmt.Errorf("read the stored totals of document %s's rendering: %w", artifactID, err)
	}
	var totals pmdoc.DocumentTotals
	if err := json.Unmarshal(raw, &totals); err != nil {
		return pmdoc.DocumentTotals{}, false, fmt.Errorf("decode the stored totals of document %s's rendering: %w", artifactID, err)
	}
	return totals, true, nil
}

type totalsQueryer interface {
	store.Queryer
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func (s *Service) roomTotalsOf(ctx context.Context, q totalsQueryer, artifactID string, doc *crdt.Doc, tree *pmdoc.Node, rendering *layoutRendering) (*layoutRendering, error) {
	for {
		if rendering == nil {
			return nil, nil
		}
		facts := rendering.schema.Facts()
		if facts.Layout == nil || facts.Layout.BlocksMeasured() || facts.Layout.HoldsDocumentTotals() {
			return rendering, nil
		}
		read, err := readLoadTotals(ctx, q, artifactID, rendering.markdown, facts.Context)
		if err != nil {
			return rendering, err
		}
		next := *rendering
		switch {
		case read.own != nil:
			next.schema = rendering.schema.WithLayoutForContext(facts.Context, func(layout *pmdoc.Layout) *pmdoc.Layout {
				return layout.WithDocumentTotals(*read.own)
			})
		case !read.held || doc == nil || tree == nil:
			return rendering, nil
		case read.indexed && read.latest.totals == nil && read.mismatched && !read.ownMismatch && read.latest.state == nil:
			next.totalsCause = wholeCauseNoVersionState
		case read.indexed && read.latest.totals == nil && read.mismatched && !read.ownMismatch && read.latest.state.rendererVersion != pmdoc.RendererVersion:
			next.totalsCause = wholeCauseOtherRenderer
		case read.indexed && read.latest.totals == nil && (read.ownMismatch || read.mismatched):
			if scope := currentBlockWorkScope(); scope != nil {
				scope.countWhole(indexWholeSite, wholeCauseOwedIndex)
			} else {
				s.blockWork().wholeDocument(indexWholeSite, wholeCauseOwedIndex)
			}
			measured, err := facts.Context.MeasureOwnedTotals(facts.Layout, rendering.markdown, schemaTreeReader(tree))
			if err != nil {
				return rendering, err
			}
			row, err := versionTotalsRowOf(artifactID, read.latest.number, rendering.markdown, measured)
			if err != nil {
				return rendering, err
			}
			if _, err := q.Exec(ctx, versionTotalsInsert, row.appendArgs(make([]any, 0, 7), artifactID, read.latest.number)...); err != nil {
				return rendering, fmt.Errorf("store document %s's initialized context totals: %w", artifactID, err)
			}
			next.schema = rendering.schema.WithLayoutForContext(facts.Context, func(*pmdoc.Layout) *pmdoc.Layout { return measured })
		default:
			ahead, err := totalsAheadOf(ctx, q, artifactID, doc, tree, rendering, read.latest)
			if err != nil {
				return rendering, err
			}
			next = *ahead
		}
		if next.schema.Facts().Context.EqualEffective(facts.Context) {
			return &next, nil
		}
		rendering = &next
	}
}

// heldBatchLayout is the layout write's next batch reads its verdicts from, with the markdown of
// the rendering it records, and nil where write holds no rendering: the held rendering's layout,
// as an edit's own copy (pmdoc.Layout.ForEdit), holding the totals loadHeldTotals read of that
// very rendering where its layout holds none. The operation recording the batch weighs and judges
// the document the batch started from by the same copy (beforeLayoutOf). It keeps on write the
// cause its load gave for holding no totals (layoutRendering.totalsCause).
func heldBatchLayout(write *liveWrite) (*pmdoc.Layout, string) {
	if write == nil {
		return nil, ""
	}
	held, _ := write.spliceInto()
	if held == nil {
		return nil, ""
	}
	layout := held.currentLayout().ForEdit()
	if !layout.BlocksMeasured() && !layout.HoldsDocumentTotals() && write.totals != nil && write.totals.markdown == held.markdown && write.totals.context.EqualEffective(layout.SchemaContext()) {
		layout = layout.WithDocumentTotals(write.totals.totals)
	}
	write.batchLayout, write.totalsCause = layout, held.totalsCause
	return layout, held.markdown
}

// measureOwedIndexTotals measures, once, the totals of the rendering sparse starts from where its
// layout holds neither its blocks' records nor totals and no version stored them: the version's
// block index is owed, and the edit pays it as the owed index does (indexDocument). Every block
// is read (fillAll) and measured into the batch's own copy of the layout
// (pmdoc.Layout.WithMeasuredTotals), which the version the edit writes then stores, counted as the
// edit's one whole path with the cause owed index, which its version's index does not count again
// (liveWrite.owedIndex). A rendering whose load gave a cause for holding no totals - a load ahead of
// a version that records no state, or one whose delta was not exact (totalsAheadOf) - owes no block
// index: its measure is counted with that cause instead, and its version indexes as any version
// does. A document holding content the transaction reader refuses takes the whole path and measures
// nothing. A measure that fails leaves the layout as it was: every verdict then takes its whole
// path, as it would for a layout holding nothing.
func measureOwedIndexTotals(sparse *sparseBatch, write *liveWrite) error {
	layout := sparse.layout
	if layout == nil || layout.BlocksMeasured() || layout.HoldsDocumentTotals() || layout.TransactionReaderRefused() {
		return nil
	}
	if write != nil && !write.owedIndex && !write.totalsMeasured {
		site, cause := indexWholeSite, wholeCauseOwedIndex
		if write.totalsCause != "" {
			site, cause = totalsWholeSite, write.totalsCause
			write.totalsMeasured = true
		} else {
			write.owedIndex = true
		}
		done := wholeRenderAt(site, cause)
		countWholeRead(site)
		done()
	}
	if err := sparse.fillAll(); err != nil {
		return err
	}
	measured, err := layout.WithMeasuredTotals(sparse.markdown, func(index int) (*pmdoc.Node, error) { return sparse.stand[index], nil })
	if err == nil {
		sparse.layout = measured
		if write != nil {
			write.batchLayout = measured
		}
	}
	return nil
}

// beforeLayoutOf is the layout an operation weighs and judges the document its batch started
// from by: the copy that batch read its verdicts from (heldBatchLayout, measureOwedIndexTotals),
// which holds the totals and the blocks it measured, where it records the rendering the operation
// found as the document before it, held, and held itself otherwise.
func beforeLayoutOf(write *liveWrite, held *pmdoc.Layout) *pmdoc.Layout {
	if write == nil || write.batchLayout == nil || held == nil || !write.batchLayout.SameRendering(held) {
		return held
	}
	return write.batchLayout
}

// versionTotalsRow is a document_version_totals row a version's write stores: the SHA-256 of the
// rendering's markdown (markdownSum) and its totals as JSON.
type versionTotalsRow struct {
	sum           string
	totals        []byte
	schemaVersion int
	schemaContext pmdoc.StoredTaskContext
}

// versionTotalsInsert stores a versionTotalsRow, its parameters as versionTotalsRow.appendArgs
// orders them. A rendering whose totals are stored already keeps the row it has.
const versionTotalsInsert = `
		insert into document_version_totals (artifact_id, markdown_sha256, schema_version, schema_context, renderer_version, version, totals)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (artifact_id, markdown_sha256, schema_version, schema_context, renderer_version) do nothing`

// versionRowsInsert stores a versionTotalsRow and a versionStateRow in one statement: the totals'
// insert in a data-modifying WITH of the state's, which neither reads, so each row is written as
// its own insert writes it.
const versionRowsInsert = `
		with totals as (` + versionTotalsInsert + `
		)` + versionStateInsertAfterTotals

// appendArgs appends to args the parameters of versionTotalsInsert for row, stored with version
// number of artifactID.
func (row *versionTotalsRow) appendArgs(args []any, artifactID string, number int) []any {
	return append(args, artifactID, row.sum, row.schemaVersion, row.schemaContext[:], pmdoc.RendererVersion, number, row.totals)
}

// versionTotalsRowOf is the row of the totals of version number's rendering markdown that layout
// holds (pmdoc.Layout.DocumentTotals): summed from its records where they are measured, carried by
// the splice that wrote it where it is an edit's copy. A layout holding neither has no row (nil).
func versionTotalsRowOf(artifactID string, number int, markdown string, layout *pmdoc.Layout) (*versionTotalsRow, error) {
	totals, held := layout.DocumentTotals()
	if !held {
		return nil, nil
	}
	raw, err := json.Marshal(totals)
	if err != nil {
		return nil, fmt.Errorf("encode the totals of version %d of document %s: %w", number, artifactID, err)
	}
	schema := layout.SchemaContext()
	return &versionTotalsRow{sum: markdownSum(markdown), totals: raw, schemaVersion: schema.Version(), schemaContext: schema.Identity()}, nil
}

// storeVersionTotals stores, with version number of artifactID, the totals row of its rendering
// markdown that layout holds (versionTotalsRowOf), where it holds one.
func storeVersionTotals(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, layout *pmdoc.Layout) error {
	totals, err := versionTotalsRowOf(artifactID, number, markdown, layout)
	if err != nil {
		return err
	}
	return storeVersionRows(ctx, tx, artifactID, number, totals, nil)
}

// recordVersionTotals stores the totals of version number of artifactID, whose rendering is
// markdown, as the version's index records them whoever wrote the version, so the next agent edit
// of that rendering measures none of its blocks (versionTotalsOf), and answers the layout
// versionTotalsOf answers. Its callers are the block-index pass and its backfill, which record the
// totals of a stored version; a version's own write stores them beside its state
// (recordVersionRows).
func recordVersionTotals(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, tree *pmdoc.Node, layout *pmdoc.Layout) (*pmdoc.Layout, error) {
	stored, totalsMarkdown, totalsLayout := versionTotalsForSchema(schemaContextOf(ctx), markdown, tree, layout)
	return stored, storeVersionTotals(ctx, tx, artifactID, number, totalsMarkdown, totalsLayout)
}

// recordVersionRows stores what a version's write records of version number of artifactID, whose
// text is markdown: the totals of its rendering (versionTotalsOf) and the state that text was
// rendered from, with what the render recorded of its blocks (versionStateRowOf), in one statement
// (storeVersionRows).
func recordVersionRows(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, tree *pmdoc.Node, layout *pmdoc.Layout, state *versionState) error {
	stored, totalsMarkdown, totalsLayout := versionTotalsForSchema(schemaContextOf(ctx), markdown, tree, layout)
	totals, err := versionTotalsRowOf(artifactID, number, totalsMarkdown, totalsLayout)
	if err != nil {
		return err
	}
	return storeVersionRows(ctx, tx, artifactID, number, totals, versionStateRowOf(markdown, stored, state))
}

// storeVersionRows stores, with version number of artifactID, its totals row and its state row,
// each where it is not nil, as one statement: both rows together are versionRowsInsert. A
// version's write so sends one statement for the two, on the same batch as the version's insert
// where the transaction queues its writes (write).
func storeVersionRows(ctx context.Context, tx pgx.Tx, artifactID string, number int, totals *versionTotalsRow, state *versionStateRow) error {
	switch {
	case totals != nil && state != nil:
		args := state.appendArgsAfterTotals(totals.appendArgs(make([]any, 0, 13), artifactID, number))
		return writeExec(ctx, tx, "store a version's totals and state", versionRowsInsert, args...)
	case totals != nil:
		return writeExec(ctx, tx, "store a version's totals", versionTotalsInsert, totals.appendArgs(make([]any, 0, 7), artifactID, number)...)
	case state != nil:
		return writeExec(ctx, tx, "store a version's state", versionStateInsert, state.appendArgs(make([]any, 0, 9), artifactID, number)...)
	}
	return nil
}

// versionTotalsOf is what a version's write stores of the totals of version's rendering markdown,
// with nothing stored: the totals an agent edit's splice carries, as they stand; otherwise every
// block of tree, the tree markdown was rendered from, measured (pmdoc.Layout.WithMeasuredTotals)
// over layout, the layout of that render. Where the caller holds no layout - the block-index pass
// of a stored version - tree is rendered here, and the totals are stored under that rendering: a
// room holds this build's rendering of a version's tree, which is the version's stored text only
// where this build wrote it, so a version another build or a seed wrote in another spelling is
// found by the rendering an edit of it holds. Nothing is stored where tree is nil or holds a block
// the write did not read: the version's block index then stays owed to the next edit of that
// rendering (measureOwedIndexTotals).
//
// It answers stored, the layout of markdown it measured over or was given, which the version's
// write records its blocks from (versionStateRowOf), nil where it holds none, since a render here
// that spells tree otherwise than markdown records another rendering's blocks; and the rendering
// and the layout whose totals are stored (versionTotalsRowOf), a layout holding none where nothing
// is.
func versionTotalsOf(markdown string, tree *pmdoc.Node, layout *pmdoc.Layout) (stored *pmdoc.Layout, totalsMarkdown string, totals *pmdoc.Layout) {
	return versionTotalsForSchema(pmdoc.CurrentSchemaContext(), markdown, tree, layout)
}

func versionTotalsForSchema(schema pmdoc.SchemaContext, markdown string, tree *pmdoc.Node, layout *pmdoc.Layout) (stored *pmdoc.Layout, totalsMarkdown string, totals *pmdoc.Layout) {
	if _, held := layout.DocumentTotals(); held || tree == nil {
		return layout, markdown, layout
	}
	for _, block := range tree.Children {
		if block.Unfilled() {
			// A sparse edit whose splice could not keep the totals: measuring the blocks before
			// its first unread one would be work the edit stores nothing of.
			return layout, "", nil
		}
	}
	stored = layout
	if layout == nil {
		rendered, _, own, err := schema.RenderWithLayout(tree)
		if err != nil {
			return nil, "", nil
		}
		if rendered == markdown {
			stored = own
		}
		markdown, layout = rendered, own
	}
	done := wholeRenderAt("MeasureVersionTotals", wholeCauseVersionTotals)
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*pmdoc.Node, error) {
		if index >= len(tree.Children) {
			return nil, fmt.Errorf("%w: the tree holds no block %d", pmdoc.ErrSchema, index)
		}
		return tree.Children[index], nil
	})
	done()
	if err != nil {
		return stored, "", nil
	}
	return stored, markdown, measured
}
