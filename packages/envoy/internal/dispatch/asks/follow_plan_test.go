package asks

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAFollowWhoseStatementDisagreesWithItsPlanIsRefusedWithoutTheSession(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	ask := seedFollowLockAsk(t, database)
	writeFollowLockNode(t, database, graphstore.AskNode(ask, "FLOCK", nil, alice, followLockAt))
	who := model.Actor{Kind: "session", ID: "follow-plan-session"}

	x := begin(t, database)
	for range 2 {
		if _, err := Follow(ctx, x.unsent, x.lock, ask, who.ID, who, followLockAt); err != nil {
			t.Fatalf("plan the follow: %v", err)
		}
	}
	err := x.writes.Commit(ctx)
	if err == nil {
		t.Fatal("the second follow ran over a row its plan did not read, want a refusal")
	}
	if !strings.Contains(err.Error(), ask) || strings.Contains(err.Error(), who.ID) {
		t.Fatalf("the refusal %q, want one naming ask %s and not the session %s", err, ask, who.ID)
	}
}
