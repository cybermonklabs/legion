package refs

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type BlockVersion struct {
	Exists bool
	// Indexed is whether a block-aware build indexed the version, so its blocks' texts are on
	// record; Earliest is the document's earliest indexed version, or 0 when none is.
	Indexed  bool
	Earliest int
	// Text is the block's whole text at the version: the latest text recorded at or before it.
	// It is nil when the version does not hold the block.
	Text *string
	// TextMath is the grammar Text is written in: pmdoc.StampReadsMath of the renderer stamp of
	// the version the text's row records, which is the version its bytes were cut from and can be
	// older than the one asked for. It is false where Text is nil.
	TextMath bool
	// RemovedVersion is the latest version that recorded the block deleted, or 0.
	RemovedVersion int
}

// BlockTextAt reads block blockID of document artifactID as version records it. The text is
// read only from a version the index recorded: a version an older build wrote and no
// block-aware build indexed is not Indexed, and its Text is nil. The text's grammar (TextMath) is
// read in the same statement, from the renderer stamp of the version its row records, so the
// stamp is the one of the version the bytes were cut from, whatever later version is asked for.
// Version numbers are stored as Postgres integer, so a version past math.MaxInt32 is one no
// document has: BlockTextAt answers it with a zero BlockVersion (Exists false) without querying.
func BlockTextAt(ctx context.Context, q store.Queryer, artifactID, blockID string, version int) (BlockVersion, error) {
	if version > math.MaxInt32 {
		return BlockVersion{}, nil
	}
	var read BlockVersion
	var earliest, removed, stamp *int
	if err := q.QueryRow(ctx, `
		select exists (select 1 from artifact_versions where artifact_id = $1 and number = $3),
		       exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $3),
		       (select min(version) from document_indexed_versions where artifact_id = $1),
		       held.text, v.renderer_version,
		       `+removedAtSQL("$1", "$2")+`
		from (select 1) one
		left join (
			select t.text, t.version from document_block_texts t
			where t.artifact_id = $1 and t.block_id = $2 and t.version <= $3
			order by t.version desc limit 1
		) held on true
		left join artifact_versions v on v.artifact_id = $1 and v.number = held.version
	`, artifactID, blockID, version).Scan(&read.Exists, &read.Indexed, &earliest, &read.Text, &stamp, &removed); err != nil {
		return BlockVersion{}, fmt.Errorf("read block %q of %s at version %d: %w", blockID, artifactID, version, err)
	}
	if !read.Indexed {
		read.Text = nil
	}
	if read.Text != nil {
		read.TextMath = pmdoc.StampReadsMath(stamp)
	}
	if earliest != nil {
		read.Earliest = *earliest
	}
	if removed != nil {
		read.RemovedVersion = *removed
	}
	return read, nil
}

// removedAtSQL is the latest version of document artifact that recorded block block deleted, as
// a scalar expression over the SQL artifact and block, null where none did: BlockVersion's
// RemovedVersion, and the version below which a lens on a block no current version holds names
// it (pinnedParentSQL).
func removedAtSQL(artifact, block string) string {
	return `(select max(removal.version) from document_block_texts removal
		where removal.artifact_id = ` + artifact + ` and removal.block_id = ` + block + ` and removal.text is null)`
}

// CurrentBlockText is the whole text of block blockID of document artifactID as its latest
// recorded version holds it, or "" when that version deleted it or none recorded it, and the
// grammar that text is written in: pmdoc.StampReadsMath of the renderer stamp of the version the
// text's row records, the version its bytes were cut from. The stamp is read in the statement that
// reads the text, so the two are of one row; the grammar is false where the text is "".
func CurrentBlockText(ctx context.Context, q store.Queryer, artifactID, blockID string) (string, bool, error) {
	var current *string
	var stamp *int
	if err := q.QueryRow(ctx, `
		select t.text, v.renderer_version from document_block_texts t
		left join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.version
		where t.artifact_id = $1 and t.block_id = $2
		order by t.version desc limit 1
	`, artifactID, blockID).Scan(&current, &stamp); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read the text of block %q of %s: %w", blockID, artifactID, err)
	}
	if current == nil {
		return "", false, nil
	}
	return *current, pmdoc.StampReadsMath(stamp), nil
}
