//go:build testhooks

package measure_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
)

func TestMeasureDeliverySweep(t *testing.T) {
	tracer := &holdmeasure.Tracer{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: tracer})
	rig := testserver.SweepRig{T: t, Database: database}
	issue := testserver.CreateTestIssue(t, handler, "MENT", "A comment with many targets")
	sections := []holdmeasure.Starter{{Name: "settle the attempt", Contains: "update comment_deliveries"}, {Name: "commit", Contains: "=commit"}}
	for _, c := range []struct{ targets, body int }{{10, 200}, {1000, 1 << 20}, {20000, 1 << 20}} {
		var slowest holdmeasure.Hold
		label := fmt.Sprintf("%d targets, body of %d B", c.targets, c.body)
		for round := range measureRounds {
			comment := rig.StrandMentions(issue, 1, "10 minutes", false)[0]
			holdmeasure.Seed(t, database.Pool, `update comments set body = $2 where id = $1::uuid`, comment, strings.Repeat("@s1 look ", c.body/9))
			holdmeasure.Seed(t, database.Pool, `insert into comment_mentions (comment_id, target, delivery)
				select $1::uuid, 'session:x' || n, 'steer' from generate_series(1, $2) n`, comment, c.targets)
			holdmeasure.Seed(t, database.Pool, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
				select $1::uuid, 'session:x' || n, 1, 'steer', 'x' || n, 'sent', now() - interval '10 minutes', now() - interval '10 minutes' from generate_series(1, $2) n`, comment, c.targets)
			holdmeasure.Settle(t, database.Pool)
			owed, _, err := api.ServerUndeliverableDeliveriesForTest(served, context.Background())
			if err != nil || len(owed) != 1 {
				t.Fatalf("the pass reads %v (%v), want the one attempt whose mention is gone", owed, err)
			}
			tracer.Reset()
			settled, err := api.ServerSettleUndeliverableMentionForTest(served, context.Background(), owed[0])
			if err != nil || !settled {
				t.Fatalf("settle the attempt: %t, %v", settled, err)
			}
			holds := tracer.Holds()
			if len(holds) == 0 {
				t.Fatal("the settle took no owner lock")
			}
			t.Logf("MEASURE sweep | %s | round %d | ms %s | trips %d | statements %d", label, round+1, holdmeasure.Millis(holds[0].Held()), holds[0].Trips(), holds[0].Queued())
			if holds[0].Held() > slowest.Held() {
				slowest = holds[0]
			}
		}
		slowest.Report(t, "delivery-sweep, "+label, sections)
		slowest.List(t, "delivery-sweep", 12)
	}
}
