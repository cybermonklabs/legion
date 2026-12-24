package docs

import (
	"context"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const planTaskBlockType = "plan_task"

// AddVersionTaskIdentities sets BlockID on the plan tasks listed by VersionBlocks for selected.
// The graph address may be reused after removal, so an identity also needs the first version of
// this uninterrupted run.
func AddVersionTaskIdentities(ctx context.Context, q store.Queryer, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	var previous map[string]int
	loaded := selected <= 1
	for i := range blocks {
		block := &blocks[i]
		if block.Type != planTaskBlockType {
			continue
		}
		if !loaded {
			var err error
			previous, _, err = versions.ReadTaskRunStarts(ctx, q, artifactID, selected-1)
			if err != nil {
				return fmt.Errorf("read task identities for document %s at version %d: %w", artifactID, selected, err)
			}
			loaded = true
		}
		start := previous[block.ID]
		if start == 0 {
			start = selected
		}
		block.BlockID = refs.BlockAddress(refKey, block.ID) + "@" + strconv.Itoa(start)
	}
	return nil
}
