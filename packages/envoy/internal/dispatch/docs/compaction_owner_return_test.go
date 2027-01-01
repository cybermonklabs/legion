//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestACompactionLeavesADocumentWhoseOwnerReturnsDuringItsFold(t *testing.T) {
	t.Parallel()
	for _, returns := range []bool{true, false} {
		t.Run(fmt.Sprintf("returns=%t", returns), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, versioned, artifactID := newHeldCompactionDocument(t)
			owner := NewPgVersioned(database)
			if _, err := owner.takeRoom(ctx, owner.pool(), artifactID); err != nil {
				t.Fatalf("take the document for its owner: %v", err)
			}
			owned, err := roomowner.Read(ctx, database.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the owner's ownership: %v", err)
			}
			rows := storedRows(t, database, artifactID)
			pool, err := database.Pool.Compaction()
			if err != nil {
				t.Fatal(err)
			}

			gone, folds := true, 0
			versioned.owners = roomowner.New(uuid.NewString(), func(context.Context, string) error {
				if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
					t.Errorf("the ownership probe holds %d compaction connections, want none", acquired)
				}
				if gone {
					return roombus.ErrOwnerGone
				}
				return nil
			})
			versioned.beforeFold = func(string) {
				folds++
				gone = !returns
			}
			result := compactUnderTail(t, versioned, artifactID)
			if folds != 1 {
				t.Fatalf("the compaction folded the document %d times, want once, begun while its owner was gone", folds)
			}
			standing, err := roomowner.Read(ctx, database.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the ownership after the compaction: %v", err)
			}
			if !returns {
				if result.outcome != compactCompacted || standing.Fence != owned.Fence+1 {
					t.Fatalf("the compaction of a gone owner's document = %+v and left %+v, want it taken once from %+v and compacted", result, standing, owned)
				}
				return
			}
			if result.outcome != compactElsewhere {
				t.Fatalf("the compaction = %+v, want the document left to the owner that returned", result)
			}
			if standing != owned {
				t.Fatalf("the ownership is %+v, want the returned owner's %+v", standing, owned)
			}
			requireRowsAsStored(t, database, artifactID, rows)
			if result := compactUnderTail(t, owner, artifactID); result.outcome != compactCompacted {
				t.Fatalf("the returned owner's own compaction = %+v, want it compacted", result)
			}
		})
	}
}
