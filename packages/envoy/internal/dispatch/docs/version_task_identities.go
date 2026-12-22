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

// firstHistoryPage is how many earlier versions the walk reads first; each later page is twice the
// one before. The driver receives every row a statement selects even after the walk stops, so a
// task that began recently reads one page, and a long run reads about twice the text it needs.
const firstHistoryPage = 8

// The block index can omit intermediate versions. Read consecutive stored versions to detect
// when a slug was absent or named a block of a different type.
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

// extendTaskRunsFromPage walks versions highest down to lowest and answers the last version that
// extended a task's run, lowest when every version of the page did.
func extendTaskRunsFromPage(ctx context.Context, q store.Queryer, artifactID string, lowest, highest int, starts map[string]int) (int, error) {
	numbers := make([]int, highest-lowest+1)
	for i := range numbers {
		numbers[i] = highest - i
	}
	page, err := versions.Texts(ctx, q, artifactID, numbers)
	if err != nil {
		return 0, err
	}
	reached := highest + 1
	for _, number := range numbers {
		version, ok := page[number]
		if !ok || version.File {
			return reached, nil
		}
		if err := version.Admit(); err != nil {
			return 0, fmt.Errorf("admit version %d: %w", number, documentSchemaError(err))
		}
		stored, err := pmdoc.VersionSource(version.Text)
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
	return reached, nil
}
