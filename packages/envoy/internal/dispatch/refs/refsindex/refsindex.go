// Package refsindex indexes the blocks of a stored version or of a comment and writes a document's windows at once, for a
// writer with no write phase to queue them on: the seeds, and a test that indexes a version itself.
package refsindex

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// IndexBlocks indexes version's blocks of artifactID in tx at this build's marking rule
// (refs.BlockIndexMarkingRule), as docs' planBlockIndex plans them, and sends the index's
// statements as a batch of their own. form is the database's form, as refs.PlanBlocks takes it. It
// answers the targets the indexing moves, the cited blocks among them, whether it won the revision
// fence, and what it states in the node and tuple store, for the caller to append under its cause
// (graphstore.Caused).
func IndexBlocks(
	ctx context.Context,
	tx pgx.Tx,
	form versions.Form,
	artifactID string,
	version int,
	versionAt time.Time,
	markdown string,
	blocks []pmdoc.BlockOffset,
	located []text.Located,
	pointers []refs.Pointer,
	origins text.Origins,
	typed refs.TypedFacts,
) ([]refs.Target, bool, graphstore.Uncaused, error) {
	index, err := refs.ReadBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	record, err := refs.ReadIndexedVersion(ctx, tx, artifactID, version)
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return nil, false, graphstore.Uncaused{}, fmt.Errorf("read the transaction's time: %w", err)
	}
	indexing, err := refs.PlanBlocks(ctx, tx, form, index, refs.BlockIndexMarkingRule, now, refs.VersionBlocks{
		ArtifactID: artifactID, Record: record, Number: version, At: versionAt,
		Markdown: markdown, Blocks: blocks, Located: located, Pointers: pointers, Origins: origins, Typed: typed,
	})
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	cited, err := indexing.Cited(ctx, tx)
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	return slices.Concat(indexing.Moved(), cited), indexing.Won(), indexing.Stated(), nil
}

// WriteDocumentWindows writes all the windows of a document in tx, which holds the document's owner.
func WriteDocumentWindows(ctx context.Context, tx pgx.Tx, artifactID, markdown string, blocks []pmdoc.BlockOffset) error {
	windows := refs.NewDocumentWindows(artifactID, markdown, blocks)
	for {
		if last, err := windows.Write(ctx, tx); err != nil || last {
			return err
		}
	}
}

// IndexItem indexes the blocks of the words body of a comment or an ask in tx, as refs.PlanItemIndex plans
// them, and sends the index's statements as a batch of their own. It answers the targets of the block
// mentions that it moved.
func IndexItem(
	ctx context.Context,
	tx pgx.Tx,
	kind refs.ItemKind,
	itemID, body string,
	origins text.Origins,
	at time.Time,
	located []text.Located,
	carried *refs.CarriedEdit,
) ([]refs.Target, error) {
	index, err := refs.ReadItemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return nil, err
	}
	indexing, err := refs.PlanItemIndex(index, kind, itemID, body, origins, at, located, carried)
	if err != nil {
		return nil, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		return nil, err
	}
	return indexing.Moved(), nil
}
