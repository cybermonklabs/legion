//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheSweepStatesAnEarlierBuildsOrphanGoneAndLeavesADeletedDocumentsNode(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "SWP", "A document each build takes away", "The spec.\n")

	here := apitest.EmptyDocument(t, handler, issue.Key, "Deleted here.md")
	apitest.MarkDeleted(t, database, here.ID, 1)
	hereCreated := artifactEvent(t, database, "artifact.created", here.ID)
	if err := graphcensus.StateOrphanedGone(ctx, database, here.RefKey); !errors.Is(err, graphcensus.ErrNotOrphaned) {
		t.Fatalf("sweep the node of the deleted %s = %v, want %v: its row stands", here.RefKey, err, graphcensus.ErrNotOrphaned)
	}

	there := apitest.EmptyDocument(t, handler, issue.Key, "Removed there.md")
	thereRemoval := apitest.RemoveAsTheReleaseBefore(t, database, there)
	if err := graphcensus.StateOrphanedGone(ctx, database, there.RefKey); err != nil {
		t.Fatalf("sweep the orphaned node of %s: %v", there.RefKey, err)
	}

	deleted, swept := readDocumentNode(t, database, here.RefKey), readDocumentNode(t, database, there.RefKey)
	if deleted.Supertag != swept.Supertag || deleted.Visibility != swept.Visibility ||
		deleted.Project != swept.Project || !slices.Equal(deleted.Parties, swept.Parties) || deleted.MadeBy != swept.MadeBy ||
		deleted.State != graphstore.StateLive || swept.State != graphstore.StateGone {
		t.Errorf("the deleted node is %+v and the swept one %+v, want them alike but for their address, the first live and the second gone", deleted, swept)
	}
	requireDocumentNode(t, database, here.RefKey, graphstore.StateLive, hereCreated)
	if history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, here.RefKey, graphstore.AttributeState); err != nil || len(history) != 1 {
		t.Errorf("the state history of the deleted %s is %+v (%v), want the one live statement its create made", here.RefKey, history, err)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, there.RefKey, graphstore.AttributeState)
	if err != nil || len(history) != 2 || history[0].ToID != graphstore.StateLive || history[1].ToID != graphstore.StateGone {
		t.Fatalf("the state history of %s is %+v (%v), want live then gone", there.RefKey, history, err)
	}
	sweeper := model.Actor{Kind: "system", ID: "dispatch-block-index"}
	if gone := history[1]; gone.SourceEvent != thereRemoval || gone.Who.Kind != sweeper.Kind || gone.Who.ID != sweeper.ID || !gone.Asserted {
		t.Errorf("the gone statement of %s is %+v, want it asserted, caused by its removal %d and stated by %+v", there.RefKey, gone, thereRemoval, sweeper)
	}
	requireProjectsComplete(t, database)
}

func readDocumentNode(t *testing.T, database *store.Store, ref string) graphstore.Node {
	t.Helper()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindArtifact, ref)
	if err != nil || !held {
		t.Fatalf("read the node of %s: held %t, %v", ref, held, err)
	}
	return node
}
