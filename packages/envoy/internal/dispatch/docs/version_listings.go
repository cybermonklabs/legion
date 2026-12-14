package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// A version whose write leaves its block index to the block-index reconciliation keeps the block
// listing of the tree the write rendered (document_version_listings): stored Markdown names no
// untyped block's id, and the live document, where the reconciliation otherwise reads ids, stands
// at the latest version alone. With the listings the reconciliation indexes each recorded version
// in order, one per transaction (indexRecordedVersions), so each comparison of a block's reading is
// between a version and the one before it, and a change that a later version reverts still takes
// the version that reverted it. A version with no listing, an earlier build's, is read in its own
// step instead, and only the rows whose blocks read the same in their places there are carried
// through it (refs.CarryRows); every other row takes the version that next indexes the document.
// The latest version is indexed from its listing too where its write recorded one
// (indexOwedDocument), so a live document ahead of it does not hold its index back.

// listedBlock is one block of a recorded listing: what the block index reads of a rendered block
// (offsetBlocks), and in a write's listing the sum of the block's text (refs.BlockTextSum), which
// the owed read of a block compares with the indexed row's (refs.KeepUnchangedVersion).
type listedBlock struct {
	ID         string                      `json:"id"`
	Type       string                      `json:"type"`
	From       int                         `json:"from"`
	To         int                         `json:"to"`
	Attributes []model.BlockAttributeValue `json:"attributes,omitempty"`
	Sum        string                      `json:"sum,omitempty"`
}

// recordVersionListing records blocks, the listing of version's rendering markdown, with each
// block's text sum, for the block-index reconciliation and the owed read of a block.
func recordVersionListing(ctx context.Context, tx pgx.Tx, artifactID string, version int, markdown string, blocks []model.ArtifactBlock) error {
	return writeListing(ctx, tx, artifactID, version, false, markdown, blocks)
}

// recordCarriedRows records where the reconciliation carried the index's rows through a version
// whose write recorded no listing (refs.CarryRows), for the comparison of the version after it.
// A carried row stands for a block that reads the same there, so it records no sum.
func recordCarriedRows(ctx context.Context, tx pgx.Tx, artifactID string, carried refs.CarriedRows) error {
	return writeListing(ctx, tx, artifactID, carried.Version, true, "", carried.Blocks)
}

func writeListing(ctx context.Context, tx pgx.Tx, artifactID string, version int, carried bool, markdown string, blocks []model.ArtifactBlock) error {
	listing := make([]listedBlock, len(blocks))
	for index, block := range blocks {
		listing[index] = listedBlock{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
		if markdown != "" {
			listing[index].Sum = refs.BlockTextSum(markdown[block.From:block.To])
		}
	}
	encoded, err := json.Marshal(listing)
	if err != nil {
		return fmt.Errorf("encode the block listing of %s version %d: %w", artifactID, version, err)
	}
	return writeExec(ctx, tx, fmt.Sprintf("record the block listing of %s version %d", artifactID, version), `
		insert into document_version_listings (artifact_id, version, carried, blocks) values ($1, $2, $3, $4)
		on conflict (artifact_id, version) do update set carried = excluded.carried, blocks = excluded.blocks
	`, artifactID, version, carried, encoded)
}

// listingBlocks decodes a recorded listing.
func listingBlocks(encoded []byte) ([]model.ArtifactBlock, error) {
	var listing []listedBlock
	if err := json.Unmarshal(encoded, &listing); err != nil {
		return nil, err
	}
	blocks := make([]model.ArtifactBlock, len(listing))
	for index, block := range listing {
		blocks[index] = model.ArtifactBlock{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
	}
	return blocks, nil
}

// versionListing is the listing the write of artifactID's version recorded, and whether it
// recorded one.
func versionListing(ctx context.Context, tx pgx.Tx, artifactID string, version int) ([]model.ArtifactBlock, bool, error) {
	var encoded []byte
	err := tx.QueryRow(ctx, `select blocks from document_version_listings where artifact_id = $1 and version = $2 and not carried`,
		artifactID, version).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the block listing of %s version %d: %w", artifactID, version, err)
	}
	blocks, err := listingBlocks(encoded)
	if err != nil {
		return nil, false, fmt.Errorf("decode the block listing of %s version %d: %w", artifactID, version, err)
	}
	return blocks, true, nil
}

// carriedRows is where the reconciliation carried artifactID's indexed rows through version
// (recordCarriedRows), with that version's stored text, nil where it carried none there.
func carriedRows(ctx context.Context, tx pgx.Tx, artifactID string, version int) (*refs.CarriedRows, error) {
	var encoded []byte
	var markdown *string
	err := tx.QueryRow(ctx, `
		select l.blocks, v.markdown
		from document_version_listings l
		left join artifact_versions v on v.artifact_id = l.artifact_id and v.number = l.version
		where l.artifact_id = $1 and l.version = $2 and l.carried
	`, artifactID, version).Scan(&encoded, &markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the rows carried through %s version %d: %w", artifactID, version, err)
	}
	blocks, err := listingBlocks(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode the rows carried through %s version %d: %w", artifactID, version, err)
	}
	carried := &refs.CarriedRows{Version: version, Blocks: blocks}
	if markdown != nil {
		carried.Markdown = *markdown
	}
	return carried, nil
}

// deleteListingsThrough deletes the recorded listings of document $1 up to version $2, which the
// block index holds now, and the block sums recorded of its versions up to there
// (document_version_sums), which no read reads once the index holds them.
const deleteListingsThrough = `
	with sums as (delete from document_version_sums where artifact_id = $1 and version <= $2)
	delete from document_version_listings where artifact_id = $1 and version <= $2`

// indexedThrough reports whether artifactID's block index holds version-1 or later, or no version
// at all (refs.BlockIndex.IndexedThrough), as the transaction's own queued indexing of the document
// leaves it where there is one (heldBlockIndex), else as read in tx.
func indexedThrough(ctx context.Context, tx pgx.Tx, artifactID string, version int) (bool, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if index, held := ledger.blockIndexes[artifactID]; held {
			return index.IndexedThrough(version), nil
		}
	}
	return refs.IndexedThrough(ctx, tx, artifactID, version)
}

// indexRecordedVersions moves artifactID's block index through every version below its latest
// that the index does not hold, in ascending order and each in a transaction of its own
// (advanceBlockIndex), so the pass over the latest version (indexOwedDocument) compares it with
// the version just before it.
func (s *Service) indexRecordedVersions(ctx context.Context, artifactID string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, err := s.advanceBlockIndex(ctx, artifactID)
		if err != nil || done {
			return err
		}
	}
}

// advanceBlockIndex moves artifactID's block index one version on, in a transaction of its own,
// and reports whether no version below the latest stored one was left (nextOwedVersion,
// advanceIndexTo). A document the index holds no version of has none to take: its first indexing,
// the latest version's, compares nothing. The write phase first deletes every listing of a version
// the index already holds, which no pass reads again.
func (s *Service) advanceBlockIndex(ctx context.Context, artifactID string) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	queued, ledger := queueWrites(ctx, tx)
	owner, _, err := lockArtifactOwner(queued, tx, artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if owner.Retired {
		return true, nil
	}
	if err := writeExec(queued, tx, fmt.Sprintf("delete the block listings and sums %s holds no more", artifactID), `
		with indexed as (
			select coalesce((select max(version) from document_indexed_versions where artifact_id = $1), 0) as version
		), sums as (
			delete from document_version_sums where artifact_id = $1 and version <= (select version from indexed)
		)
		delete from document_version_listings
		where artifact_id = $1 and version <= (select version from indexed)
	`, artifactID); err != nil {
		return false, err
	}
	next, latest, err := nextOwedVersion(queued, tx, artifactID)
	if err != nil {
		return false, err
	}
	if next == 0 || next >= latest {
		if err := ledger.runQueue(queued, nil); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	published, err := s.advanceIndexTo(queued, tx, owner, artifactID, next, true)
	if err != nil {
		return false, err
	}
	if !ledger.sealed {
		if err := ledger.runQueue(queued, nil); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if published.ID != 0 {
		s.events.Publish(published)
	}
	return false, nil
}

// nextOwedVersion is the version artifactID's block index takes next, read in tx: the one after
// the version the index holds, or after the version the reconciliation last carried the index's
// rows through, whichever is later; 0 where the index holds no version. latest is the document's
// latest version that holds markdown.
func nextOwedVersion(ctx context.Context, tx pgx.Tx, artifactID string) (next, latest int, err error) {
	var indexed, carriedThrough *int
	if err := tx.QueryRow(ctx, `
		select (select max(version) from document_indexed_versions where artifact_id = $1),
		       (select max(version) from document_version_listings where artifact_id = $1 and carried),
		       coalesce((select max(number) from artifact_versions where artifact_id = $1 and markdown is not null), 0)
	`, artifactID).Scan(&indexed, &carriedThrough, &latest); err != nil {
		return 0, 0, fmt.Errorf("read how far the block index of %s stands: %w", artifactID, err)
	}
	if indexed == nil {
		return 0, latest, nil
	}
	next = *indexed + 1
	if carriedThrough != nil && *carriedThrough >= next {
		next = *carriedThrough + 1
	}
	return next, latest, nil
}

// advanceIndexTo moves artifactID's block index onto version, the version nextOwedVersion names,
// in tx, which holds the document owner's lock. A version whose write recorded its listing is
// indexed with it, and where reOwe says the version is not the latest, the document is owed again
// so the versions after it are taken too. For a version with no listing, the index's rows are
// carried through it (refs.CarryRows) and where they stand there is recorded for the next version's
// comparison (recordCarriedRows), which then gives every row not carried that version; a version
// that holds no markdown carries no row. It answers the publication event an indexing appended.
func (s *Service) advanceIndexTo(ctx context.Context, tx pgx.Tx, owner artifactOwner, artifactID string, version int, reOwe bool) (model.Event, error) {
	var markdown *string
	var versionAt time.Time
	var encoded []byte
	err := tx.QueryRow(ctx, `
		select v.markdown, v.created_at, l.blocks
		from artifact_versions v
		left join document_version_listings l on l.artifact_id = v.artifact_id and l.version = v.number and not l.carried
		where v.artifact_id = $1 and v.number = $2
	`, artifactID, version).Scan(&markdown, &versionAt, &encoded)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return model.Event{}, fmt.Errorf("read version %d of %s: %w", version, artifactID, err)
	}
	if markdown != nil && encoded != nil {
		blocks, err := listingBlocks(encoded)
		if err != nil {
			return model.Event{}, fmt.Errorf("decode the block listing of %s version %d: %w", artifactID, version, err)
		}
		published, err := s.indexStoredVersion(ctx, tx, owner, artifactID, version, versionAt, *markdown, blocks, nil)
		if err != nil {
			return model.Event{}, err
		}
		if reOwe {
			if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
				return model.Event{}, err
			}
		}
		return published, writeExec(ctx, tx, fmt.Sprintf("delete the block listings of %s through version %d", artifactID, version), deleteListingsThrough, artifactID, version)
	}
	index, err := heldBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return model.Event{}, err
	}
	earlier, err := carriedRows(ctx, tx, artifactID, version-1)
	if err != nil {
		return model.Event{}, err
	}
	stored := ""
	if markdown != nil {
		stored = *markdown
	}
	carried, err := refs.CarryRows(ctx, tx, index, artifactID, version, stored, earlier)
	if err != nil {
		return model.Event{}, err
	}
	if err := recordCarriedRows(ctx, tx, artifactID, carried); err != nil {
		return model.Event{}, err
	}
	return model.Event{}, writeExec(ctx, tx, fmt.Sprintf("delete the block listings of %s below version %d", artifactID, version), `
		delete from document_version_listings where artifact_id = $1 and version < $2
	`, artifactID, version)
}

// advanceToLatest moves artifactID's block index through every version up to its latest that the
// index does not hold, in tx (advanceIndexTo), and hands each publication event to the ledger's
// event sink. A background pass that writes the document's next version in its own transaction
// (the decisions step's restore) calls it first, so that write compares its blocks with the version
// before it rather than leaving them owed.
func (s *Service) advanceToLatest(ctx context.Context, tx pgx.Tx, owner artifactOwner, artifactID string) error {
	for {
		next, latest, err := nextOwedVersion(ctx, tx, artifactID)
		if err != nil || next == 0 || next > latest {
			return err
		}
		published, err := s.advanceIndexTo(ctx, tx, owner, artifactID, next, next < latest)
		if err != nil {
			return err
		}
		if published.ID != 0 {
			eventSink(ctx)(published)
		}
	}
}
