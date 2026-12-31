package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// StoredTree is a document's state at one stored update, Cursor. Tree is nil where the document has
// no state there, and where the state was refused, which Refused then says. A state is folded from
// the stored updates, or, FromMarkdown, parsed from the stored markdown of the earliest version at
// the cursor: that parse is not the tree the markdown was written from, so it proves nothing of what
// the live tree held. Markdown is then the text the version stores, and OtherRenderer says that
// another renderer than this build's, or none, stamped it, so that its spelling can differ with no
// misread behind it.
type StoredTree struct {
	Cursor        int64
	Tree          *pmdoc.Node
	FromMarkdown  bool
	Refused       string
	Markdown      string
	OtherRenderer bool
}

// TreesAtVersions is the document's state at each of cursors, in the order they were asked for. A
// cursor below the stored base, which a compaction folded away, is read from the stored markdown of a
// version. The error is a failure to read the document: a state that the document's own history
// refuses says so in its Refused, and the others stand.
func TreesAtVersions(ctx context.Context, db StoredOrderDB, artifactID string, cursors []int64) ([]StoredTree, error) {
	return readStoredTrees(ctx, db, cursors, func(tx pgx.Tx, trees []StoredTree) error {
		var base int64
		if err := tx.QueryRow(ctx, `
			select coalesce(min(version), 0) from doc_updates where artifact_id = $1
		`, artifactID).Scan(&base); err != nil {
			return fmt.Errorf("read the document's stored base: %w", err)
		}
		folded := make(map[int64][]int, len(trees))
		for at := range trees {
			if base > 0 && trees[at].Cursor >= base {
				folded[trees[at].Cursor] = append(folded[trees[at].Cursor], at)
				continue
			}
			if err := treeFromStoredMarkdown(ctx, tx, artifactID, &trees[at]); err != nil {
				return err
			}
		}
		return foldTreesAtVersions(ctx, tx, artifactID, folded, trees)
	})
}

// MarkdownTreesAtVersions is the state at each of cursors, in the order they were asked for, parsed
// from the stored markdown of the earliest version there, whether or not the stored updates still
// reach the cursor.
func MarkdownTreesAtVersions(ctx context.Context, db StoredOrderDB, artifactID string, cursors []int64) ([]StoredTree, error) {
	return readStoredTrees(ctx, db, cursors, func(tx pgx.Tx, trees []StoredTree) error {
		for at := range trees {
			if err := treeFromStoredMarkdown(ctx, tx, artifactID, &trees[at]); err != nil {
				return err
			}
		}
		return nil
	})
}

// CurrentStoredTree is the document's state at its newest stored update, folded from the whole stored
// history. A document with no stored update has the state of cursor 0, with no tree.
func CurrentStoredTree(ctx context.Context, db StoredOrderDB, artifactID string) (StoredTree, error) {
	states, err := readStoredTrees(ctx, db, []int64{0}, func(tx pgx.Tx, trees []StoredTree) error {
		if err := tx.QueryRow(ctx, `
			select coalesce(max(version), 0) from doc_updates where artifact_id = $1
		`, artifactID).Scan(&trees[0].Cursor); err != nil {
			return fmt.Errorf("read the document's newest stored update: %w", err)
		}
		if trees[0].Cursor == 0 {
			return nil
		}
		return foldTreesAtVersions(ctx, tx, artifactID, map[int64][]int{trees[0].Cursor: {0}}, trees)
	})
	if err != nil {
		return StoredTree{}, err
	}
	return states[0], nil
}

func readStoredTrees(ctx context.Context, db StoredOrderDB, cursors []int64, read func(tx pgx.Tx, trees []StoredTree) error) ([]StoredTree, error) {
	trees := make([]StoredTree, len(cursors))
	for at, cursor := range cursors {
		trees[at].Cursor = cursor
	}
	if len(trees) == 0 {
		return trees, nil
	}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the read of the document's stored states: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.AllowIdle(ctx, tx, store.CommandReadIdle); err != nil {
		return nil, err
	}
	if err := read(tx, trees); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the read of the document's stored states: %w", err)
	}
	return trees, nil
}

var errStoredFoldRefused = errors.New("a stored update does not apply to the fold before it")

func foldTreesAtVersions(ctx context.Context, tx pgx.Tx, artifactID string, folded map[int64][]int, trees []StoredTree) error {
	var highest int64
	for cursor := range folded {
		highest = max(highest, cursor)
	}
	if highest == 0 {
		return nil
	}
	cuts, err := readGuardedCuts(ctx, tx, artifactID, highest)
	if err != nil {
		return err
	}
	doc := newDocumentCopy()
	defer doc.Destroy()
	err = replayStoredRange(ctx, tx, artifactID, 0, highest, cuts, func(version int64, kept, guarded []byte) error {
		err := decodeStoredState(doc, kept)
		if err == nil {
			err = restoreGuardedScratch(doc, guarded)
		}
		if err != nil {
			for cursor, wanted := range folded {
				if cursor >= version {
					refuseStoredTrees(trees, wanted, fmt.Errorf("update %d does not apply to the fold before it: %w", version, err))
				}
			}
			return errStoredFoldRefused
		}
		wanted := folded[version]
		if len(wanted) == 0 {
			return nil
		}
		tree, err := treeOf(doc)
		if err != nil {
			refuseStoredTrees(trees, wanted, err)
			return nil
		}
		for _, at := range wanted {
			trees[at].Tree = tree
		}
		return nil
	})
	if errors.Is(err, errStoredFoldRefused) {
		return nil
	}
	return err
}

func refuseStoredTrees(trees []StoredTree, wanted []int, refusal error) {
	for _, at := range wanted {
		trees[at].Refused = refusal.Error()
	}
}

func treeFromStoredMarkdown(ctx context.Context, tx pgx.Tx, artifactID string, state *StoredTree) error {
	var stamp *int
	switch err := tx.QueryRow(ctx, `
		select coalesce(case when `+versions.IsWhole("v")+` then `+versions.TextOf("v")+` end, ''), v.renderer_version
		from artifact_versions v
		where v.artifact_id = $1 and v.doc_update_version = $2 order by v.number limit 1
	`, artifactID, state.Cursor).Scan(&state.Markdown, &stamp); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the version stored at update %d: %w", state.Cursor, err)
	}
	state.FromMarkdown, state.OtherRenderer = true, pmdoc.OtherRenderer(stamp)
	tree, err := pmdoc.ParseRendering(state.Markdown)
	if err != nil {
		state.Refused = err.Error()
		return nil
	}
	state.Tree = tree
	return nil
}
