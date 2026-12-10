package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type versionPublicationForTest struct{}

// StampLateReferencesWithVersionEventForTest makes a late pass use the indexed version's
// event as its publication position. It leaves the pass's event, rows and tuple causes intact.
func StampLateReferencesWithVersionEventForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionPublicationForTest{}, true)
}

func latePublicationSequence(ctx context.Context, versionEvent int64) int64 {
	if control, _ := ctx.Value(versionPublicationForTest{}).(bool); control {
		return versionEvent
	}
	return graphstore.LatestEvent
}

func queueLatePublication(b *store.WriteBatch, artifactID string, publicationSeq int64) {
	if publicationSeq == graphstore.LatestEvent {
		refs.QueueStamp(b, "artifact", artifactID)
	} else if publicationSeq != graphstore.NoEvent {
		refs.QueueStampAt(b, "artifact", artifactID, publicationSeq)
	}
}
