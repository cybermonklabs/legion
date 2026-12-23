package outbox

import (
	"context"
	crand "crypto/rand"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestADeliveredRoleIsLeftOutPastTheAddressBound is this change's R2 at the bound for the
// outbox: a role name carries no length bound, and a role of 1,400 bytes once failed
// graph_tuples_once with "index row size ... exceeds ... 2704" inside recordBatch's one statement,
// so the issue's outbox never drained again. deliveredGraph now leaves out every node, page and
// tuple whose address is past graphstore.MaxAddressBytes, so the record commits and the stream
// drains.
//
// Three targeted messages share one issue's batch: a role of exactly the bound, whose node is
// written (its page, role/<name>, is five bytes longer and past the bound, so it is left out), a
// role a byte over, whose node and page are both left out, and the 1,400-byte role, left out
// whole. All three publish, the store then holds no node and no tuple end past the bound, and a
// record after them publishes too.
func TestADeliveredRoleIsLeftOutPastTheAddressBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	issueKey := "RB-1"
	seedIssue(t, database, issueKey, nil)

	atBound := strings.Repeat("r", graphstore.MaxAddressBytes)
	pastBound := strings.Repeat("r", graphstore.MaxAddressBytes+1)
	blowsBound := randRole(1400)
	atTarget := "role:" + atBound
	overTarget := "role:" + pastBound
	blowsTarget := "role:" + blowsBound

	atMsg := appendEvent(t, database, broker, model.Event{
		IssueKey: &issueKey, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f30", IssueKey: &issueKey, Body: "At the bound.", Target: &atTarget,
		}},
	})
	overMsg := appendEvent(t, database, broker, model.Event{
		IssueKey: &issueKey, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", IssueKey: &issueKey, Body: "One byte over.", Target: &overTarget,
		}},
	})
	blowsMsg := appendEvent(t, database, broker, model.Event{
		IssueKey: &issueKey, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f", IssueKey: &issueKey, Body: "The role the bug met.", Target: &blowsTarget,
		}},
	})

	holding(t, Deps{Store: database, Publisher: &recordingPublisher{}, Broker: broker}).scan(ctx, unfenced{})
	requirePublished(t, database, atMsg, true)
	requirePublished(t, database, overMsg, true)
	requirePublished(t, database, blowsMsg, true)

	var longNodes, longTuples int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where octet_length(id) > $1`,
		graphstore.MaxAddressBytes).Scan(&longNodes); err != nil {
		t.Fatalf("count the nodes past the bound: %v", err)
	}
	if longNodes != 0 {
		t.Errorf("the store holds %d node(s) whose id is past the %d-byte bound, want none", longNodes, graphstore.MaxAddressBytes)
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples
		where octet_length(from_id) > $1 or (to_kind <> 'value' and octet_length(to_id) > $1)
	`, graphstore.MaxAddressBytes).Scan(&longTuples); err != nil {
		t.Fatalf("count the tuples with an end past the bound: %v", err)
	}
	if longTuples != 0 {
		t.Errorf("the store holds %d tuple(s) with an end past the %d-byte bound, want none", longTuples, graphstore.MaxAddressBytes)
	}

	requireLiveNode(t, database, graphstore.KindRole, atBound)
	requireNoNode(t, database, graphstore.KindPage, graphstore.RolePageID(atBound))
	requireNoNode(t, database, graphstore.KindRole, pastBound)
	requireNoNode(t, database, graphstore.KindPage, graphstore.RolePageID(pastBound))
	requireNoNode(t, database, graphstore.KindRole, blowsBound)
	requireNoNode(t, database, graphstore.KindPage, graphstore.RolePageID(blowsBound))

	nextMsg := appendEvent(t, database, broker, model.Event{
		IssueKey: &issueKey, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e", IssueKey: &issueKey, Body: "The next record.",
		}},
	})
	holding(t, Deps{Store: database, Publisher: &recordingPublisher{}, Broker: broker}).scan(ctx, unfenced{})
	requirePublished(t, database, nextMsg, true)
}

func randRole(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	if _, err := crand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}
