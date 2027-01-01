//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAMessageRowsResultSaysTheStateOfItsDelivery(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	const body = "Keep the winter times on the ferry board."
	path, client := w.Propose(t, "Tell the ferry session to keep the winter times",
		apitest.CommandCall(t, http.MethodPost, "/api/v2/agents/legion-ferry-1/messages", map[string]any{"body": body, "delivery": "aside"}))
	plan := w.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Delivery != "" {
		t.Fatalf("before approval the plan holds %+v, want one row that says nothing of a delivery", plan.Rows)
	}
	apitest.RequireCommandStatus(t, "approve the message", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	var message string
	var attempt int
	var stored string
	if err := w.Db.Pool.QueryRow(t.Context(), `select d.message_id::text, d.attempt, d.state from message_deliveries d
		join messages m on m.id = d.message_id where m.body = $1 order by d.attempt desc limit 1`, body).Scan(&message, &attempt, &stored); err != nil {
		t.Fatalf("control: the approved message has no delivery attempt: %v", err)
	}
	if row := w.ReadPlan(t, path).Rows[0]; row.State != "done" || row.Delivery != stored {
		t.Fatalf("after approval the row is %s and says its delivery is %q, want done and %q, the state of its attempt", row.State, row.Delivery, stored)
	}
	for _, state := range []string{model.DeliveryStatePending, model.DeliveryStateSent, model.DeliveryStateQueued, model.DeliveryStateFailed} {
		apitest.SeedExec(t, w.Db, "the attempt is "+state, `update message_deliveries set state = $3 where message_id = $1::uuid and attempt = $2`, message, attempt, state)
		if row := w.ReadPlan(t, path).Rows[0]; row.Delivery != state {
			t.Errorf("with its attempt %s the row says its delivery is %q", state, row.Delivery)
		}
	}
}
