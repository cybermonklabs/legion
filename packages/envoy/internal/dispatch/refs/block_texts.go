package refs

import (
	"context"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type BlockVersion struct {
	Exists         bool
	Indexed        bool
	Earliest       int
	Text           *string
	RemovedVersion int
}

func BlockTextAt(ctx context.Context, q store.Queryer, artifactID, blockID string, version int) (BlockVersion, error) {
	if version > math.MaxInt32 {
		return BlockVersion{}, nil
	}
	var read BlockVersion
	var earliest, removed *int
	if err := q.QueryRow(ctx, `
		select exists (select 1 from artifact_versions where artifact_id = $1 and number = $3),
		       asked.indexed,
		       (select min(version) from document_indexed_versions where artifact_id = $1),
		       (select text from document_block_history where artifact_id = $1 and block_id = $2 and version <= $3
		          and asked.indexed
		        order by version desc limit 1),
		       `+removedAtSQL("$1", "$2")+`
		from (select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $3) as indexed) asked
	`, artifactID, blockID, version).Scan(&read.Exists, &read.Indexed, &earliest, &read.Text, &removed); err != nil {
		return BlockVersion{}, fmt.Errorf("read block %q of %s at version %d: %w", blockID, artifactID, version, err)
	}
	if earliest != nil {
		read.Earliest = *earliest
	}
	if removed != nil {
		read.RemovedVersion = *removed
	}
	return read, nil
}

func removedAtSQL(artifact, block string) string {
	return `(select max(removal.version) from document_block_history removal
		where removal.artifact_id = ` + artifact + ` and removal.block_id = ` + block + ` and not removal.present)`
}

func CurrentBlockText(ctx context.Context, q store.Queryer, artifactID, blockID string) (string, error) {
	var current *string
	if err := q.QueryRow(ctx, `
		select (select text from document_block_history where artifact_id = $1 and block_id = $2
		        order by version desc limit 1)
	`, artifactID, blockID).Scan(&current); err != nil {
		return "", fmt.Errorf("read the text of block %q of %s: %w", blockID, artifactID, err)
	}
	if current == nil {
		return "", nil
	}
	return *current, nil
}

func RecordedBlockTextAt(ctx context.Context, q store.Queryer, artifactID, blockID string, version int) (string, error) {
	if version <= 0 || version > math.MaxInt32 {
		return "", nil
	}
	var text string
	if err := q.QueryRow(ctx, `
		select coalesce((
			select text from document_block_history where artifact_id = $1 and block_id = $2 and version = $3
			  and exists (select 1 from artifact_versions where artifact_id = $1 and number = $3)
		), '')
	`, artifactID, blockID, version).Scan(&text); err != nil {
		return "", fmt.Errorf("read recorded text of block %q of %s at version %d: %w", blockID, artifactID, version, err)
	}
	return text, nil
}

type RecordedBlock struct {
	Block   string
	Version int
}

// RecordedBlockTexts is RecordedBlockTextAt of each blocks[i] at versions[i] in one statement. A
// block with no recorded text at its version is left out.
func RecordedBlockTexts(ctx context.Context, q store.Queryer, artifactID string, blocks []string, versions []int32) (map[RecordedBlock]string, error) {
	rows, err := q.Query(ctx, `
		select held.block_id, held.version, held.text
		from unnest($2::text[], $3::integer[]) as asked (block, version)
		join document_block_history held on held.artifact_id = $1 and held.block_id = asked.block and held.version = asked.version
		where exists (select 1 from artifact_versions where artifact_id = $1 and number = asked.version)
	`, artifactID, blocks, versions)
	texts := make(map[RecordedBlock]string, len(blocks))
	var key RecordedBlock
	var text string
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&key.Block, &key.Version, &text}, func() error {
			texts[key] = text
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read the recorded texts of %d blocks of %s: %w", len(blocks), artifactID, err)
	}
	return texts, nil
}
