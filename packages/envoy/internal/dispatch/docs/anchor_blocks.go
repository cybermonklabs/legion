package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// AnchorBlockBackfill reports how many legacy anchor rows gained their stable block identity.
type AnchorBlockBackfill struct {
	Asks     int
	Comments int
	Skipped  int
}

// BackfillAnchorBlocks pins the block of each legacy anchor row that names none: the block
// holding the row's own mark, found in the document's tree. A row whose mark the document no
// longer holds - an orphaned row among them - stays unpinned and is counted skipped, and no row
// is ever pinned to a copy of its quote, so the command never places an anchor on text that is
// not the anchor's own. It writes nothing of a row that already names a block, so a second run
// is a no-op.
//
// It writes comment and ask rows while the server serves them, so it takes each row's owner
// lock before it writes that row, as every other serving writer of an item row does
// (refs.LockItemOwner, api's item-writer census): one transaction per row, the lock first and
// the update last (backfillAnchorBlock).
func (s *Service) BackfillAnchorBlocks(ctx context.Context) (AnchorBlockBackfill, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	var result AnchorBlockBackfill
	for _, target := range []struct {
		table string
		kind  refs.ItemKind
		count *int
	}{
		{table: "asks", kind: refs.ItemAsk, count: &result.Asks},
		{table: "comments", kind: refs.ItemComment, count: &result.Comments},
	} {
		updated, skipped, err := s.backfillAnchorBlocks(ctx, target.table, target.kind)
		if err != nil {
			return AnchorBlockBackfill{}, err
		}
		*target.count = updated
		result.Skipped += skipped
	}
	return result, nil
}

func (s *Service) backfillAnchorBlocks(ctx context.Context, table string, kind refs.ItemKind) (int, int, error) {
	candidates, err := s.anchorBlockCandidates(ctx, table)
	if err != nil {
		return 0, 0, err
	}
	updated := 0
	skipped := 0
	for _, id := range candidates {
		rowUpdated, rowSkipped, err := s.backfillAnchorBlock(ctx, table, kind, id)
		if err != nil {
			return 0, 0, err
		}
		if rowUpdated {
			updated++
		}
		if rowSkipped {
			skipped++
		}
	}
	return updated, skipped, nil
}

// anchorBlockCandidates lists the rows of table whose anchor names no block and holds no record
// of a block a refresh took off it, in id order, as the rows stood when the command started. It
// takes no lock and decides nothing: each row is read again under its own owner's lock before
// anything is written of it (backfillAnchorBlock). The cursor is this function's whole body, so
// it is closed before the first of those transactions opens, which is what keeps the command to
// one pooled connection at a time (poolguard.ErrNestedAcquire).
//
// A row holding cleared_block_id is left out: a refresh took that row's block id off because it
// could no longer name the row's block (refreshAnchors), and this command is for the rows a
// release before the block identity existed left with no block at all. The stored orphaned flag
// filters nothing, since a legacy row can say orphaned while its own mark is live again, and the
// mark lookup below is what decides.
func (s *Service) anchorBlockCandidates(ctx context.Context, table string) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, fmt.Sprintf(`
		select id::text
		from %s
		where anchor is not null and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
		order by id
	`, table))
	if err != nil {
		return nil, fmt.Errorf("list %s anchor blocks: %w", table, err)
	}
	defer rows.Close()

	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan %s anchor block: %w", table, err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s anchor blocks: %w", table, err)
	}
	return candidates, nil
}

// backfillAnchorBlock pins the block of one legacy anchor in a transaction of its own, and
// reports whether it updated the row and whether it skipped it.
//
// The order of the transaction's statements is this command's requirement, not its style, and a
// window test declares it (TestXidWindowAnchorBlockBackfill):
//
//   - the row's owner lock, which every writer of a comment or an ask row takes before it
//     writes that row (refs.LockItemOwner). It is advisory, so it assigns no transaction id;
//   - the re-read of that row's anchor under the lock, so the decision is made on the row as the
//     lock froze it: a row another writer pinned, cleared or deleted while this waited for the
//     lock is left alone, and the mark looked for below is the mark the row names now;
//   - the mark's block, which is document work: it reads the document through this transaction,
//     as a write route's document work reads through its own (Service.Join), and the reads it
//     runs are reads, so the transaction still holds no transaction id when they are done;
//   - the update, the first and only statement that gives this transaction a transaction id;
//   - the commit.
//
// The guard the update carries,
//
//	where id = $1 and nullif(anchor->>'block_id', '') is null and not anchor ? 'cleared_block_id'
//
// is there for idempotence: a second run of the command writes nothing, and neither does a row
// another writer pinned, or a refresh cleared, between the re-read and the update. It is not
// what holds a writer of this row off while the mark is looked for - the owner lock above it is
// - and it does not stand in for that lock.
func (s *Service) backfillAnchorBlock(ctx context.Context, table string, kind refs.ItemKind, id string) (bool, bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, false, fmt.Errorf("begin the %s anchor %s backfill: %w", table, id, err)
	}
	defer tx.Rollback(ctx)

	switch found, err := refs.LockItemOwner(ctx, tx, kind, id); {
	case err != nil:
		return false, false, fmt.Errorf("lock the owner of %s anchor %s: %w", table, id, err)
	case !found:
		return false, false, nil
	}

	var encoded []byte
	var markType string
	switch err := tx.QueryRow(ctx, fmt.Sprintf(`
		select anchor, %s
		from %s
		where id = $1 and anchor is not null and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
	`, commentMarkType(table), table), id).Scan(&encoded, &markType); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, false, nil
	case err != nil:
		return false, false, fmt.Errorf("read %s anchor %s under its owner: %w", table, id, err)
	}
	var anchor model.Anchor
	if err := model.DecodeAnchor(encoded, &anchor); err != nil {
		return false, false, fmt.Errorf("decode %s anchor block: %w", table, err)
	}

	// The mark is looked for through this transaction, as every document read made while one of
	// this pool's transactions is open is (Service.Join, queryFrom): a document read that took a
	// second pooled connection under the open one is what deadlocks the pool
	// (poolguard.ErrNestedAcquire). The reads it runs here take no transaction id, so the window
	// still opens at the update below. Nothing is written under this ledger, so none of it is
	// queued and there is nothing of it to commit; it is discarded as every joiner discards its
	// own, which hands back whatever live-write handle a read of the document took.
	joined, ledger := s.Join(ctx, tx)
	defer ledger.Discard()
	blockID, err := s.blockOfTheRowsMark(joined, anchor.ArtifactID, pmdoc.MarkRef{Type: markType, ID: anchor.MarkID})
	if err != nil {
		return false, false, fmt.Errorf("find the mark of %s anchor %s: %w", table, id, err)
	}
	if blockID == "" {
		return false, true, nil
	}

	command, err := tx.Exec(ctx, fmt.Sprintf(`
		update %s
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
	`, table), id, blockID)
	if err != nil {
		return false, false, fmt.Errorf("update %s anchor %s: %w", table, id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("commit the %s anchor %s backfill: %w", table, id, err)
	}
	return command.RowsAffected() > 0, false, nil
}

// blockOfTheRowsMark is the block an anchored row is pinned to: the block holding the row's own
// mark in artifactID's live tree, where a read of that block's id reaches that very block, and
// the empty string where the row is left unpinned.
//
// It is the refresh's own rule for an anchor whose mark is found (blockOfTheFoundMark), with the
// refresh's one allowance left out: a refresh may keep the block id a row already holds, and a
// row this command reads holds none. So it answers nothing where the tree holds no mark of the
// row, where the mark lies across top-level blocks or in a block carrying no id yet, and where
// another block holds that id and comes first in document order - a peer's split that left one
// id on both halves until the settlement repairs it, which a read resolves to the other half.
// The row then stays unpinned, and the settlement's own refresh writes the id the repair leaves.
func (s *Service) blockOfTheRowsMark(ctx context.Context, artifactID string, ref pmdoc.MarkRef) (string, error) {
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	hit, found := pmdoc.FindMarks(tree, []pmdoc.MarkRef{ref})[ref]
	if !found {
		return "", nil
	}
	blocks, _, err := pmdoc.BlockIDsForRanges(tree, []pmdoc.Range{hit.Range})
	if err != nil {
		return "", err
	}
	if !blocks[0].FirstHolder {
		return "", nil
	}
	return blocks[0].ID, nil
}

// ErrAnchorArtifactSpellingFillGone is the rewrite's record not being there to read: the one row
// of anchor_artifact_spelling_fill gone, or the table it lives in gone. Nothing in this release
// removes either - migration 20261218172019 creates the table and inserts the row, and no
// statement takes either away - so a database without them is one somebody repaired by hand, one
// restored from a dump taken before that migration, or one somebody is in the middle of moving.
// Waiting brings neither back, so the loop around the pass says so once and stops
// (api's runLeasedFill).
var ErrAnchorArtifactSpellingFillGone = errors.New("the anchor artifact spelling fill has no record to keep its counts in")

// anchorSpellingRecordGone marks err as ErrAnchorArtifactSpellingFillGone where it is the record
// row gone (no rows) or its table gone (SQLSTATE 42P01), as the store marks the other two fills'
// (store's progressRowGone), and answers err unchanged otherwise.
func anchorSpellingRecordGone(err error) error {
	var pgErr *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == "42P01") {
		return fmt.Errorf("%w: %w", ErrAnchorArtifactSpellingFillGone, err)
	}
	return err
}

// AnchorArtifactSpellingFillDone is whether the one rewrite of the legacy document spellings has
// recorded itself finished, which is how a process that found the lease held learns it has
// nothing left to try for (api's runLeasedFill).
func (s *Service) AnchorArtifactSpellingFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.store.Pool.QueryRow(ctx, `select done from anchor_artifact_spelling_fill`).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the anchor artifact spelling fill is finished: %w",
			anchorSpellingRecordGone(err))
	}
	return done, nil
}

// FillAnchorArtifactSpellings rewrites, in the anchor of every comment and every ask that holds
// one, a document id spelled as only a release before migration 0148_asks_anchor_artifact_id
// spelled it - upper case, braced, unhyphenated - into the canonical spelling of the same id,
// and answers how many rows this pass rewrote.
//
// Why it exists. Every reader of a document's anchors finds its rows by comparing the anchor's
// artifact_id with the document's id as text (anchoredOn), so a row holding another spelling of
// that very id is outside all of them: the refresh never gives its mark a block, an upload never
// carries it, and the settlement's sweep never sees its mark. Once the rewrite has reached a
// row, every one of those reads is the placement the ask reader gives it (store.CastableUUID).
// It rewrites a spelling and nothing else: no reader changes for the time it runs, and the row
// names the document it already named, so no event is appended.
//
// How it runs. One row at a time, each in a transaction of its own with backfillAnchorBlock's
// order - the row's owner lock, the re-read of the row under that lock, the update - so no write
// of this pass races a refresh of the same row, and a row that no longer needs the rewrite is
// left as it is. Each such transaction also adds its row to the record's count of its table, so
// the counts are the whole rewrite's across a restart and not one pass's, which is why the one
// line this logs at the end reports the rewrite entire. A pass that finds the record done reads
// nothing else.
func (s *Service) FillAnchorArtifactSpellings(ctx context.Context) (int64, error) {
	var done bool
	if err := s.store.Pool.QueryRow(ctx, `select done from anchor_artifact_spelling_fill`).Scan(&done); err != nil {
		return 0, fmt.Errorf("read the anchor artifact spelling fill's record: %w", anchorSpellingRecordGone(err))
	}
	if done {
		slog.Info("dispatch: the anchor artifact spelling fill has nothing to do: every anchor names its document in the canonical spelling")
		return 0, nil
	}
	// The moment the whole rewrite began, kept on the record so that the line below reports how
	// long it took whatever restarts it took, and written once: a later pass finds it set.
	if _, err := s.store.Pool.Exec(ctx, `
		update anchor_artifact_spelling_fill set started_at = coalesce(started_at, now())
	`); err != nil {
		return 0, fmt.Errorf("record the start of the anchor artifact spelling fill: %w", anchorSpellingRecordGone(err))
	}

	var rewritten int64
	for _, target := range []struct {
		table string
		kind  refs.ItemKind
	}{
		{table: "asks", kind: refs.ItemAsk},
		{table: "comments", kind: refs.ItemComment},
	} {
		candidates, err := s.anchorSpellingCandidates(ctx, target.table)
		if err != nil {
			return rewritten, err
		}
		for _, id := range candidates {
			written, err := s.respellAnchorArtifact(ctx, target.table, target.kind, id)
			if err != nil {
				return rewritten, err
			}
			if written {
				rewritten++
			}
		}
	}

	var comments, asks int64
	var seconds float64
	if err := s.store.Pool.QueryRow(ctx, `
		update anchor_artifact_spelling_fill set done = true
		returning comments, asks, coalesce(extract(epoch from now() - started_at), 0)
	`).Scan(&comments, &asks, &seconds); err != nil {
		return rewritten, fmt.Errorf("record the anchor artifact spelling fill finished: %w",
			anchorSpellingRecordGone(err))
	}
	slog.Info("dispatch: the anchor artifact spelling fill finished",
		"comments", comments, "asks", asks,
		"duration", time.Duration(seconds*float64(time.Second)).Round(time.Millisecond))
	return rewritten, nil
}

// anchorSpellingCandidates lists the rows of table whose anchor names its document in a spelling
// the rewrite gives the canonical form of (store.LegacyAnchorSpelling), in id order, as the rows
// stood when the pass started. It takes no lock and decides nothing: each row is read again
// under its own owner's lock before anything is written of it (respellAnchorArtifact). The
// cursor is this function's whole body, so it is closed before the first of those transactions
// opens, which is what keeps the pass to one pooled connection at a time
// (poolguard.ErrNestedAcquire), as the block backfill beside it is held.
func (s *Service) anchorSpellingCandidates(ctx context.Context, table string) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, fmt.Sprintf(`
		select id::text from %s where %s order by id
	`, table, store.LegacyAnchorSpelling("anchor")))
	if err != nil {
		return nil, fmt.Errorf("list the %s anchors spelled in a legacy form: %w", table, err)
	}
	defer rows.Close()

	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a %s anchor spelled in a legacy form: %w", table, err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the %s anchors spelled in a legacy form: %w", table, err)
	}
	return candidates, nil
}

// respellAnchorArtifact rewrites one row's anchor artifact_id into the canonical spelling of the
// document it names, in a transaction of its own, and reports whether it wrote the row.
//
// The order of the transaction's statements is backfillAnchorBlock's, for its reasons: the row's
// owner lock, which every writer of a comment or an ask row takes before it writes that row; the
// re-read of that row under the lock, which carries the same condition the candidate list did,
// so a row another writer rewrote, re-anchored or deleted while this waited is left alone and
// the spelling written is read off the row as the lock froze it; then the update, guarded by
// that same condition; then the count of this row on the record, so a pass stopped after this
// commit leaves the next one a count that already holds this row; then the commit.
//
// A comment's row is written through refs.CommentAnchorSpelling, which states the comment's
// anchored_to tuple beside it: the projection census reads a write of a comment's anchor
// artifact_id as a write of that tuple. An ask's is a plain update, asks holding no column the
// store projects (graphcensus's censustest.ProjectedColumns).
func (s *Service) respellAnchorArtifact(ctx context.Context, table string, kind refs.ItemKind, id string) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin the %s anchor %s spelling: %w", table, id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	switch found, err := refs.LockItemOwner(ctx, tx, kind, id); {
	case err != nil:
		return false, fmt.Errorf("lock the owner of %s anchor %s: %w", table, id, err)
	case !found:
		return false, nil
	}

	if table == "comments" {
		write, needed, err := refs.RespellCommentAnchor(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if !needed {
			return false, nil
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			write.Queue(b)
			return nil
		}); err != nil {
			return false, fmt.Errorf("write the canonical spelling of comment anchor %s: %w", id, err)
		}
	} else {
		var spelling string
		switch err := tx.QueryRow(ctx, `
			select (anchor->>'artifact_id')::uuid::text from asks
			where id = $1 and `+store.LegacyAnchorSpelling("anchor"), id).Scan(&spelling); {
		case errors.Is(err, pgx.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("read ask anchor %s under its owner: %w", id, err)
		}
		if _, err := tx.Exec(ctx, `
			update asks set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
			where id = $1 and `+store.LegacyAnchorSpelling("anchor"), id, spelling); err != nil {
			return false, fmt.Errorf("write the canonical spelling of ask anchor %s: %w", id, err)
		}
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		update anchor_artifact_spelling_fill set %s = %s + 1
	`, table, table)); err != nil {
		return false, fmt.Errorf("count the %s anchor %s on the spelling fill's record: %w", table, id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the %s anchor %s spelling: %w", table, id, err)
	}
	return true, nil
}
