package docs

import (
	"context"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const planTaskBlockType = "plan_task"

// AddVersionTaskIdentities sets BlockID on the plan tasks listed by VersionBlocks for selected.
// The graph address may be reused after removal, so an identity also needs the first version of
// this uninterrupted run.
func AddVersionTaskIdentities(ctx context.Context, q store.Queryer, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	starts := make(map[string]int)
	for _, block := range blocks {
		if block.Type == planTaskBlockType {
			starts[block.ID] = selected
		}
	}
	if selected > 1 && len(starts) > 0 {
		if err := extendTaskRuns(ctx, q, artifactID, selected, starts); err != nil {
			return fmt.Errorf("read task identities for document %s at version %d: %w", artifactID, selected, err)
		}
	}
	for i := range blocks {
		if block := &blocks[i]; block.Type == planTaskBlockType {
			block.BlockID = refs.BlockAddress(refKey, block.ID) + "@" + strconv.Itoa(starts[block.ID])
		}
	}
	return nil
}

func extendTaskRuns(ctx context.Context, q store.Queryer, artifactID string, selected int, starts map[string]int) error {
	// The block index can omit intermediate versions. An unchanged index entry cannot show
	// whether that slug was absent or held by a different type in a version it skipped.
	rows, err := q.Query(ctx, `
		select number, markdown from artifact_versions
		where artifact_id = $1 and number >= 1 and number < $2
		order by number desc
	`, artifactID, selected)
	if err != nil {
		return err
	}
	defer rows.Close()
	remaining := len(starts)
	for previous := selected - 1; remaining > 0 && rows.Next(); previous-- {
		var number int
		var markdown *string
		if err := rows.Scan(&number, &markdown); err != nil {
			return err
		}
		if number != previous || markdown == nil {
			break
		}
		stored, err := pmdoc.VersionSource(*markdown)
		if err != nil {
			return fmt.Errorf("parse version %d: %w", number, documentSchemaError(err))
		}
		remaining = 0
		for _, block := range stored {
			if block.Type == planTaskBlockType && starts[block.SavedID] == number+1 {
				starts[block.SavedID] = number
				remaining++
			}
		}
	}
	rows.Close()
	return rows.Err()
}
