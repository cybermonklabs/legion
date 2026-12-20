package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// statusDeliveryBody is a status delivery of context ci/x at head abc123, success, from bot-a[bot].
const statusDeliveryBody = `{"id":4242,"sha":"abc123","name":"octo-org/octo-repo","context":"ci/x","state":"success",` +
	`"created_at":"2026-12-19T05:02:00Z","target_url":"https://example.invalid/x","description":"ok","branches":[],` +
	`"sender":{"login":"bot-a[bot]","id":5},"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`

// The status messages a build with no status handler parked (W2-E1's and W2-E2's, which park each
// one no_handler) are applied once by this build's handler at its bind: the context and its
// creator's row are stored at the parked message's own position, the parked row is deleted, and a
// copy of the delivery fetched afterwards is refused as already applied (plan W2-E3, D6). Mutant: the
// status handler not registered (the parked row stays and no context is stored; fails).
func TestStatusMessagesParkedBeforeThisBuildAreAppliedOnce(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	epoch := r.streamEpoch()
	item := ciEnvelope(contracts.GithubStatusKind, "delivery-status", statusDeliveryBody)
	item.Topic = "notifications.github.octo-org.octo-repo.ci.status.success"
	r.insertParked(contracts.GithubStatusKind, item, epoch, 5, parkedPublished(5))
	r.start()
	testwait.Until(t, "the parked status to be replayed", func() (int, bool) {
		return r.parkedCount(""), r.parkedCount("") == 0
	})
	position := func() (state string, seq, stored int64, creators int) {
		t.Helper()
		if err := r.pool.QueryRow(context.Background(), `select state, stream_seq, stream_epoch,
				(select count(*) from ci_commit_status_by_creator where head_sha = 'abc123' and context = 'ci/x')
			from ci_commit_statuses where head_sha = 'abc123' and context = 'ci/x'`).Scan(&state, &seq, &stored, &creators); err != nil {
			t.Fatalf("read the replayed context: %v", err)
		}
		return state, seq, stored, creators
	}
	if state, seq, stored, creators := position(); state != "success" || seq != 5 || stored != epoch || creators != 1 {
		t.Errorf("the replayed context = %s at (%d, %d) with %d creators' rows, want success at the parked message's (%d, 5) with 1",
			state, stored, seq, creators, epoch)
	}
	again := r.publish(item)
	r.awaitAckFloor(again)
	if _, seq, _, _ := position(); seq != 5 {
		t.Errorf("a copy of the replayed delivery moved the context to sequence %d, want it refused as applied, at 5", seq)
	}
	if r.parkedCount("") != 0 {
		t.Errorf("after the replay and the copy %d rows stay parked, want none", r.parkedCount(""))
	}
}
