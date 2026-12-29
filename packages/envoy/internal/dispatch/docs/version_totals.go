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

type heldTotals struct {
	markdown string
	schema   pmdoc.Schema
	totals   pmdoc.DocumentTotals
}

type totalsQueryer interface {
	store.Queryer
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func (s *Service) roomTotalsOf(ctx context.Context, q totalsQueryer, id string, doc *crdt.Doc, tree *pmdoc.Node, rendering *layoutRendering) (*layoutRendering, error) {
	if rendering == nil || rendering.layout == nil || rendering.layout.BlocksMeasured() || rendering.layout.HoldsDocumentTotals() {
		return rendering, nil
	}
	read, err := readLoadTotals(ctx, q, id, rendering.markdown, rendering.schema)
	if err != nil {
		return rendering, err
	}
	next := *rendering
	switch {
	case read.own != nil:
		next.layout = rendering.layout.WithDocumentTotals(*read.own)
	case !read.held || doc == nil || tree == nil:
		return rendering, nil
	case read.indexed && read.latest.totals == nil && read.mismatched && !read.ownMismatch && read.latest.state == nil:
		next.totalsCause, next.indexHeld = wholeCauseNoVersionState, true
	case read.indexed && read.latest.totals == nil && read.mismatched && !read.ownMismatch && read.latest.state.rendererVersion != pmdoc.RendererVersion:
		next.totalsCause, next.indexHeld = wholeCauseOtherRenderer, true
	case read.indexed && read.latest.totals == nil && (read.ownMismatch || read.mismatched):
		if write := joinedLiveWrite(ctx, id); write != nil {
			if !write.owedIndex {
				write.scope.countWhole(indexWholeSite, wholeCauseOwedIndex)
				write.owedIndex = true
			}
		} else {
			s.blockWork().wholeDocument(indexWholeSite, wholeCauseOwedIndex)
		}
		measured, err := rendering.schema.MeasureOwnedTotals(rendering.layout, rendering.markdown, func(index int) (*pmdoc.Node, error) {
			return tree.Children[index], nil
		})
		if err != nil {
			return rendering, err
		}
		row, err := versionTotalsRowOf(id, read.latest.number, rendering.markdown, measured)
		if err != nil {
			return rendering, err
		}
		if row == nil {
			return rendering, fmt.Errorf("document %s's owned totals did not cover its rendering", id)
		}
		if _, err := q.Exec(ctx, versionTotalsInsert, row.appendArgs(make([]any, 0, 7), id, read.latest.number)...); err != nil {
			return rendering, fmt.Errorf("initialize document %s's measured totals: %w", id, err)
		}
		next.layout = measured
	default:
		return totalsAheadOf(ctx, q, id, doc, tree, rendering, read.latest)
	}
	return &next, nil
}

func markdownSHA256(markdown string) [sha256.Size]byte {
	hash := sha256.New()
	var buffer [4096]byte
	for at := 0; at < len(markdown); at += len(buffer) {
		_, _ = hash.Write(buffer[:copy(buffer[:], markdown[at:])])
	}
	var sum [sha256.Size]byte
	hash.Sum(sum[:0])
	return sum
}

func markdownSum(markdown string) string {
	sum := markdownSHA256(markdown)
	return hex.EncodeToString(sum[:])
}

type versionTotalsRow struct {
	sum           string
	totals        []byte
	schemaVersion int
	schemaDigest  string
}

const versionTotalsInsert = `
	insert into document_version_totals (artifact_id,markdown_sha256,schema_version,schema_digest,renderer_version,version,totals)
	values ($1,$2,$3,$4,$5,$6,$7)
	on conflict (artifact_id,markdown_sha256,schema_digest,renderer_version) do update set
	totals=excluded.totals, schema_version=excluded.schema_version, version=excluded.version, written_at=excluded.written_at
	where document_version_totals.totals->>'stored_version' is distinct from '1'`

const versionRowsInsert = `with totals as (` + versionTotalsInsert + `)` + versionStateInsertAfterTotals

func (row *versionTotalsRow) appendArgs(args []any, id string, number int) []any {
	return append(args, id, row.sum, row.schemaVersion, row.schemaDigest, pmdoc.RendererVersion, number, row.totals)
}

func versionTotalsRowOf(id string, number int, markdown string, layout *pmdoc.Layout) (*versionTotalsRow, error) {
	totals, held := layout.DocumentTotals()
	if !held {
		return nil, nil
	}
	schema := layout.Schema()
	if schema.Digest() == "" {
		return nil, fmt.Errorf("document %s version %d totals have no measured schema", id, number)
	}
	raw, err := json.Marshal(totals)
	if err != nil {
		return nil, fmt.Errorf("encode document %s version %d totals: %w", id, number, err)
	}
	return &versionTotalsRow{sum: markdownSum(markdown), totals: raw, schemaVersion: schema.Version(), schemaDigest: schema.Digest()}, nil
}

func readStoredTotals(ctx context.Context, q store.Queryer, id, markdown string, schema pmdoc.Schema) (pmdoc.DocumentTotals, bool, error) {
	var raw []byte
	err := q.QueryRow(ctx, `
		select totals from document_version_totals
		where artifact_id=$1 and markdown_sha256=$2 and schema_version=$3 and schema_digest=$4 and renderer_version=$5`,
		id, markdownSum(markdown), schema.Version(), schema.Digest(), pmdoc.RendererVersion).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return pmdoc.DocumentTotals{}, false, nil
	}
	if err != nil {
		return pmdoc.DocumentTotals{}, false, fmt.Errorf("read document %s's measured totals: %w", id, err)
	}
	var totals pmdoc.DocumentTotals
	if err := json.Unmarshal(raw, &totals); err != nil {
		return totals, false, fmt.Errorf("decode document %s's measured totals: %w", id, err)
	}
	if totals.StoredVersion != 1 {
		return totals, false, nil
	}
	if !totals.Valid() {
		return totals, false, fmt.Errorf("document %s has invalid complete totals", id)
	}
	return totals, true, nil
}

func storeVersionRows(ctx context.Context, tx pgx.Tx, id string, number int, totals *versionTotalsRow, state *versionStateRow) error {
	switch {
	case totals != nil && state != nil:
		args := totals.appendArgs(make([]any, 0, 15), id, number)
		return writeExec(ctx, tx, "store a version's totals and state", versionRowsInsert, state.appendArgsAfterTotals(args)...)
	case totals != nil:
		return writeExec(ctx, tx, "store a version's totals", versionTotalsInsert, totals.appendArgs(make([]any, 0, 7), id, number)...)
	case state != nil:
		return writeExec(ctx, tx, "store a version's state", versionStateInsert, state.appendArgs(make([]any, 0, 11), id, number)...)
	}
	return nil
}

func storeVersionTotals(ctx context.Context, tx pgx.Tx, id string, number int, markdown string, layout *pmdoc.Layout) error {
	row, err := versionTotalsRowOf(id, number, markdown, layout)
	if err != nil {
		return err
	}
	return storeVersionRows(ctx, tx, id, number, row, nil)
}

func recordVersionRows(ctx context.Context, tx pgx.Tx, id string, number int, markdown string, tree *pmdoc.SparseDocument, layout *pmdoc.Layout, state *versionState) error {
	stored, measuredMarkdown, measured, err := versionTotalsForSchema(markdown, tree, layout)
	if err != nil {
		return err
	}
	totals, err := versionTotalsRowOf(id, number, measuredMarkdown, measured)
	if err != nil {
		return err
	}
	return storeVersionRows(ctx, tx, id, number, totals, versionStateRowOf(markdown, stored, state))
}

func recordVersionTotals(ctx context.Context, tx pgx.Tx, id string, number int, markdown string, tree *pmdoc.SparseDocument, layout *pmdoc.Layout) (*pmdoc.Layout, error) {
	stored, measuredMarkdown, measured, err := versionTotalsForSchema(markdown, tree, layout)
	if err != nil {
		return nil, err
	}
	return stored, storeVersionTotals(ctx, tx, id, number, measuredMarkdown, measured)
}

func versionTotalsForSchema(markdown string, sparse *pmdoc.SparseDocument, layout *pmdoc.Layout) (stored *pmdoc.Layout, measuredMarkdown string, measured *pmdoc.Layout, err error) {
	if _, held := layout.DocumentTotals(); held || sparse == nil {
		return layout, markdown, layout, nil
	}
	tree, err := sparse.Whole()
	if err != nil {
		return layout, "", nil, nil
	}
	stored = layout
	if layout == nil {
		rendered, _, own, err := pmdoc.RenderWithLayout(tree)
		if err != nil {
			return nil, "", nil, nil
		}
		if rendered == markdown {
			stored = own
		}
		markdown, layout = rendered, own
	}
	measured, err = layout.Schema().MeasureOwnedTotals(layout, markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil })
	if err != nil {
		return stored, "", nil, nil
	}
	return stored, markdown, measured, nil
}
