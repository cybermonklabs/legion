package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The two readings of a document's stored state beside TreesAtVersions (storedorder.go): the
// parse of the stored version markdown at a cursor, which TreesAtVersions itself takes only for
// a cursor the stored history no longer folds to, and the fold of the whole stored history. The
// diagnostic of the measure of agent edits reads both, to say what the markdown of a version
// shows of a state it cannot flag and what the document holds today
// (`envoy-dispatch agent-edit-share`).
//
// Each reads one document's rows in one repeatable-read, read-only transaction, as
// TreesAtVersions does: the measurement runs as a read-only login.

// inStoredStateTx runs read in one repeatable-read, read-only transaction, the one each reading
// of a document's stored states takes. what names that reading in the refusal of a transaction
// that cannot be opened or committed.
func inStoredStateTx(ctx context.Context, db StoredOrderDB, what string, read func(tx pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin %s: %w", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := read(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s: %w", what, err)
	}
	return nil
}

// MarkdownTreesAtVersions is the state at each of cursors read back from the stored markdown of
// the earliest version recorded there, in the order the cursors were asked for: the reading
// TreesAtVersions takes for a cursor the stored history no longer folds to (treeFromStoredMarkdown),
// taken here for every cursor, whatever the fold of the stored updates would reach. Each state
// comes back marked FromMarkdown, since the parse of a rendering is not the tree that rendering
// was written from - a front matter node that is not first never parses back, and a parse can
// add what the live tree did not hold - so such a tree shows what the stored markdown says and
// proves nothing of the live one. A cursor no version stands at comes back with no tree, and
// markdown pmdoc refuses comes back carrying its refusal and no tree.
//
// The error is a failure to read the document; what the stored markdown itself breaks is in the
// states, so one cursor the parse refuses does not stop a caller reading the next.
func MarkdownTreesAtVersions(ctx context.Context, db StoredOrderDB, artifactID string, cursors []int64) ([]StoredTree, error) {
	trees := make([]StoredTree, len(cursors))
	for at, cursor := range cursors {
		trees[at].Cursor = cursor
	}
	if len(trees) == 0 {
		return trees, nil
	}
	if err := inStoredStateTx(ctx, db, "the read of the document's stored markdown", func(tx pgx.Tx) error {
		// One read of each cursor asked for, however often it is asked for: the states of two
		// equal cursors share the one tree, as the fold's own states do (foldTreesAtVersions).
		read := make(map[int64]int, len(trees))
		schema := pmdoc.CurrentSchemaContext()
		for at := range trees {
			if first, done := read[trees[at].Cursor]; done {
				trees[at] = trees[first]
				continue
			}
			if err := treeFromStoredMarkdown(ctx, tx, schema, artifactID, &trees[at]); err != nil {
				return err
			}
			read[trees[at].Cursor] = at
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return trees, nil
}

// CurrentStoredTree is the document's state as the store holds it now: the fold of its stored
// base and every update after it, at the newest stored update, which is the cursor the state
// comes back at (foldTreesAtVersions, the fold TreesAtVersions makes). It reads no version's
// markdown, whatever a compaction left below the base: the tree is the stored history's own.
//
// A document with no stored update comes back at cursor 0 with no tree, and a fold an update
// does not apply to comes back carrying that refusal and no tree.
func CurrentStoredTree(ctx context.Context, db StoredOrderDB, artifactID string) (StoredTree, error) {
	var state StoredTree
	if err := inStoredStateTx(ctx, db, "the fold of the document's current state", func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			select coalesce(max(version), 0) from doc_updates where artifact_id = $1
		`, artifactID).Scan(&state.Cursor); err != nil {
			return fmt.Errorf("read the document's newest stored update: %w", err)
		}
		if state.Cursor == 0 {
			return nil
		}
		folded := []StoredTree{{Cursor: state.Cursor}}
		if err := foldTreesAtVersions(ctx, tx, pmdoc.CurrentSchemaContext(), artifactID, map[int64][]int{state.Cursor: {0}}, folded); err != nil {
			return err
		}
		state = folded[0]
		return nil
	}); err != nil {
		return StoredTree{}, err
	}
	return state, nil
}
