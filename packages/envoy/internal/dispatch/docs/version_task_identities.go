package docs

import (
	"context"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const planTaskBlockType = "plan_task"

func AddVersionTaskIdentities(ctx context.Context, q store.Queryer, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	starts := make(map[string]int)
	for _, block := range blocks {
		if block.Type == planTaskBlockType {
			starts[block.ID] = selected
		}
	}
	if selected > 1 && len(starts) > 0 {
		if err := extendTaskRunsFromStoredVersions(ctx, q, artifactID, selected, starts); err != nil {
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

const firstHistoryPage = 8

func extendTaskRunsFromStoredVersions(ctx context.Context, q store.Queryer, artifactID string, selected int, starts map[string]int) error {
	for highest, page := selected-1, firstHistoryPage; highest >= 1; highest, page = highest-page, page*2 {
		lowest := max(highest-page+1, 1)
		reached, err := extendTaskRunsFromPage(ctx, q, artifactID, lowest, highest, starts)
		if err != nil || reached != lowest {
			return err
		}
	}
	return nil
}

func extendTaskRunsFromPage(ctx context.Context, q store.Queryer, artifactID string, lowest, highest int, starts map[string]int) (int, error) {
	rows, err := q.Query(ctx, `
		select number, `+versions.TextOf("")+`, coalesce(`+versions.SchemaVersionOf("")+`, 0) from artifact_versions
		where artifact_id = $1 and number between $2 and $3
		order by number desc
	`, artifactID, lowest, highest)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	reached := highest + 1
	for rows.Next() {
		var number, schemaVersion int
		var text *string
		if err := rows.Scan(&number, &text, &schemaVersion); err != nil {
			return 0, err
		}
		if number != reached-1 || text == nil {
			return reached, nil
		}
		if err := (versions.Stored{Number: number, Text: *text, SchemaVersion: schemaVersion}).Admit(); err != nil {
			return 0, fmt.Errorf("admit version %d: %w", number, documentSchemaError(err))
		}
		stored, err := pmdoc.VersionSource(*text)
		if err != nil {
			return 0, fmt.Errorf("parse version %d: %w", number, documentSchemaError(err))
		}
		extended := false
		for _, block := range stored {
			if block.Type == planTaskBlockType && starts[block.SavedID] == number+1 {
				starts[block.SavedID] = number
				extended = true
			}
		}
		if !extended {
			return reached, nil
		}
		reached = number
	}
	return reached, rows.Err()
}
