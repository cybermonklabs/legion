package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The parser totals each version stores (document_version_totals). An agent edit's verdicts over
// the whole document - the growth weigh, the read-back's padding budget, the stored verdict's
// guard, the task counts - read the sums of every block's record (pmdoc.DocumentTotals), which no
// edit may measure, since it reads, writes and checks only the blocks it touches. So each version
// stores the totals of its rendering, keyed by the SHA-256 of that markdown, and the next edit of
// that rendering reads them before its batch (loadHeldTotals), measures the blocks it reads into
// its own copy of the held layout (pmdoc.Layout.MeasureBlock), and takes every other block's
// share from them; the splice answers the new rendering's totals (the old less the blocks it
// replaces plus the blocks it renders), which the version it writes stores (storeVersionTotals).
// A rendering no version stored totals of - one written before the totals were kept, or a room's
// rendering of browser changes no version has taken yet - is measured once by the edit that
// meets it (measureOwedTotals), and the version it writes stores what it measured.

// wholeCauseOwedTotals marks the measure of every block an edit makes where no stored version
// holds the totals of the rendering it starts from (measureOwedTotals).
const wholeCauseOwedTotals = "owed totals"

// wholeCauseNoTaskCounts marks the count of a version's task items read off its markdown, where
// the layout of its rendering holds neither its blocks' records nor totals (writeVersionTx).
const wholeCauseNoTaskCounts = "no task counts"

// wholeCauseVersionTotals marks the measure of every block of a version's rendering its index
// pass makes where the writer carried no totals of it (recordVersionTotals).
const wholeCauseVersionTotals = "version totals"

// heldTotals is the stored totals of one rendering, markdown, of the document a write holds.
type heldTotals struct {
	markdown string
	totals   pmdoc.DocumentTotals
}

// markdownSum is the SHA-256 of markdown, in lowercase hex, the key a version's totals are stored
// and read under.
func markdownSum(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(sum[:])
}

// loadHeldTotals reads, before the speculation of write's next batch, the totals a stored version
// holds of the rendering that batch starts from (liveWrite.spliceInto), where that rendering's
// layout holds neither its blocks' records nor totals of its own, and keeps them on write. It reads
// nothing for a write outside a transaction, for a rendering write already holds totals of, and
// for one no version stored totals of, which the batch then measures once (measureOwedTotals).
func loadHeldTotals(ctx context.Context, artifactID string, write *liveWrite) error {
	if write == nil {
		return nil
	}
	held, _ := write.spliceInto()
	if held == nil || held.layout == nil || held.layout.BlocksMeasured() || held.layout.HoldsDocumentTotals() {
		return nil
	}
	if write.totals != nil && write.totals.markdown == held.markdown {
		return nil
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil
	}
	// Totals another build measured count by its own schema and parser, so only this build's are
	// read (the table's schema_version and renderer_version).
	var raw []byte
	err := tx.QueryRow(ctx, `
		select totals from document_version_totals
		where artifact_id = $1 and markdown_sha256 = $2 and schema_version = $3 and renderer_version = $4`,
		artifactID, markdownSum(held.markdown), pmdoc.SchemaVersion(), pmdoc.RendererVersion).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the stored totals of document %s's rendering: %w", artifactID, err)
	}
	var totals pmdoc.DocumentTotals
	if err := json.Unmarshal(raw, &totals); err != nil {
		return fmt.Errorf("decode the stored totals of document %s's rendering: %w", artifactID, err)
	}
	write.totals = &heldTotals{markdown: held.markdown, totals: totals}
	return nil
}

// heldBatchLayout is the layout write's next batch reads its verdicts from, with the markdown of
// the rendering it records, and nil where write holds no rendering: the held rendering's layout,
// as an edit's own copy (pmdoc.Layout.ForEdit), holding the totals loadHeldTotals read of that
// very rendering where its layout holds none. The operation recording the batch weighs and judges
// the document the batch started from by the same copy (beforeLayoutOf).
func heldBatchLayout(write *liveWrite) (*pmdoc.Layout, string) {
	if write == nil {
		return nil, ""
	}
	held, _ := write.spliceInto()
	if held == nil {
		return nil, ""
	}
	layout := held.layout.ForEdit()
	if !layout.BlocksMeasured() && !layout.HoldsDocumentTotals() && write.totals != nil && write.totals.markdown == held.markdown {
		layout = layout.WithDocumentTotals(write.totals.totals)
	}
	write.batchLayout = layout
	return layout, held.markdown
}

// measureOwedTotals measures, once, the totals of the rendering sparse starts from where its
// layout holds neither its blocks' records nor totals - no version stored them - into the batch's
// own copy of that layout, every block measured into it (pmdoc.Layout.WithMeasuredTotals), which
// the version the edit writes then stores: every block is read (fillAll) and measured, counted as
// a whole read with the cause owed totals. A document holding content the transaction reader
// refuses takes the whole path and measures nothing. A measure that fails leaves the layout as it
// was: every verdict then takes its whole path, as it would for a layout holding nothing.
func measureOwedTotals(sparse *sparseBatch, write *liveWrite) error {
	layout := sparse.layout
	if layout == nil || layout.BlocksMeasured() || layout.HoldsDocumentTotals() || layout.TransactionReaderRefused() {
		return nil
	}
	done := wholeRenderAt("MeasureTotals", wholeCauseOwedTotals)
	defer done()
	countWholeRead("MeasureTotals")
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
// from by: the copy that batch read its verdicts from (heldBatchLayout, measureOwedTotals), which
// holds the totals and the blocks it measured, where it records the rendering the operation found
// as the document before it, held, and held itself otherwise.
func beforeLayoutOf(write *liveWrite, held *pmdoc.Layout) *pmdoc.Layout {
	if write == nil || write.batchLayout == nil || held == nil || !write.batchLayout.SameRendering(held) {
		return held
	}
	return write.batchLayout
}

// storeVersionTotals stores, with version number of artifactID, the totals of its rendering
// markdown that layout holds (pmdoc.Layout.DocumentTotals): summed from its records where they
// are measured, carried by the splice that wrote it where it is an edit's copy. A layout holding
// neither stores nothing, and a rendering whose totals are stored already keeps the row it has.
func storeVersionTotals(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, layout *pmdoc.Layout) error {
	totals, held := layout.DocumentTotals()
	if !held {
		return nil
	}
	raw, err := json.Marshal(totals)
	if err != nil {
		return fmt.Errorf("encode the totals of version %d of document %s: %w", number, artifactID, err)
	}
	return writeExec(ctx, tx, "store a version's totals", `
		insert into document_version_totals (artifact_id, markdown_sha256, schema_version, renderer_version, version, totals)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (artifact_id, markdown_sha256, schema_version, renderer_version) do nothing`,
		artifactID, markdownSum(markdown), pmdoc.SchemaVersion(), pmdoc.RendererVersion, number, raw)
}

// recordVersionTotals stores the totals of version number of artifactID, whose rendering is
// markdown, as the version's index pass records them whoever wrote the version - an agent edit, a
// browser's settlement, a cold write or a seed - so the next agent edit of that rendering measures
// none of its blocks (Main's decision on INFRA-7430, dispatch://INFRA-7430/comment/fd6a045d-2de2-452a-b5c6-6ba6a3a18c99).
// The totals an agent edit's splice carries are stored as they stand (storeVersionTotals).
// Otherwise every block of tree, the tree markdown was rendered from, is measured
// (pmdoc.Layout.WithMeasuredTotals) over layout, the layout of that render. Where the caller holds
// no layout - the index pass of a stored version - tree is rendered here, and the totals are
// stored under that rendering: a room holds this build's rendering of a version's tree, which is
// the version's stored text only where this build wrote it, so a version another build or a seed
// wrote in another spelling is found by the rendering an edit of it holds. Nothing is stored where
// tree is nil or holds a block the write did not read: the next edit of that rendering then
// measures it once (measureOwedTotals).
func recordVersionTotals(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, tree *pmdoc.Node, layout *pmdoc.Layout) error {
	if _, held := layout.DocumentTotals(); held || tree == nil {
		return storeVersionTotals(ctx, tx, artifactID, number, markdown, layout)
	}
	for _, block := range tree.Children {
		if block.Unfilled() {
			// A sparse edit whose splice could not keep the totals: measuring the blocks before
			// its first unread one would be work the edit stores nothing of.
			return nil
		}
	}
	if layout == nil {
		rendered, _, own, err := pmdoc.RenderWithLayout(tree)
		if err != nil {
			return nil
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
		return nil
	}
	return storeVersionTotals(ctx, tx, artifactID, number, markdown, measured)
}
