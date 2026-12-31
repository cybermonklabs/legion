//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAnEditKeepsTheOffsetsOfAWholeRender(t *testing.T) {
	t.Parallel()
	for _, stored := range []struct {
		name   string
		append func(t *testing.T, first string) func(*pmdoc.Node) *pmdoc.Node
	}{
		{"a block without an id", func(t *testing.T, _ string) func(*pmdoc.Node) *pmdoc.Node {
			return appendUnidentifiedBlocks(t, "The block to repair.\n")
		}},
		{"a repeated id", func(t *testing.T, first string) func(*pmdoc.Node) *pmdoc.Node {
			return appendBlockWithCraftedID(t, "The block to repair.\n", first)
		}},
	} {
		for _, opened := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, opened=%t", stored.name, opened), func(t *testing.T) {
				t.Parallel()
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				holdRoomsResident(t, service)
				seedServiceText(t, service, artifactID, "First paragraph.\n\nSecond paragraph.\n\nThird paragraph.\n")
				first := persistedProofTree(t, service.store, artifactID).Children[0].ID()
				editLiveTree(t, service, artifactID, stored.append(t, first))
				waitForLandedAppends(t, service, artifactID)
				if !opened {
					closeDocumentRoom(t, service, artifactID)
				}
				if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != 1 {
					t.Fatalf("the stored document has %d ids to repair, want the one of its last block", repairs)
				}

				var version int
				if err := joinedWrite(service, func(ctx context.Context) error {
					if err := applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Second", With: "Changed"})(ctx); err != nil {
						return err
					}
					write := joinedLiveWrite(ctx, artifactID)
					if write.cold == opened {
						t.Errorf("the write forked the stored document: %t, want %t", write.cold, !opened)
					}
					fresh, err := service.readForkTree(ctx, write)
					if err != nil {
						return fmt.Errorf("read what the write holds: %w", err)
					}
					markdown, offsets, err := documentMarkdownWithOffsets(fresh.Node())
					if err != nil {
						return fmt.Errorf("render what the write holds: %w", err)
					}
					captured, _, err := service.captureLiveTextAndAuthors(ctx, artifactID, nil)
					if err != nil {
						return fmt.Errorf("read what a version stores: %w", err)
					}
					if captured.markdown != markdown {
						t.Errorf("a version stores %q, want the whole render %q", captured.markdown, markdown)
					}
					if !slices.EqualFunc(captured.offsets, offsets, sameBlockOffset) {
						t.Errorf("a version stores the blocks %+v, want those of a whole render, %+v", captured.offsets, offsets)
					}
					snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAgent)
					version = snapshot.Version.Number
					return err
				}); err != nil {
					t.Fatalf("commit the write: %v", err)
				}
				requireVersionIsTheCommittedDocument(t, service, artifactID, version)
			})
		}
	}
}
