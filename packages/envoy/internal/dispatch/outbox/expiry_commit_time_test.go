package outbox

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestAnExpiredCopysReceiptAndCommentShareOneCommitTime(t *testing.T) {
	rig := newRoleRig(t)
	kind, role := keptDeliveryKinds[0], "kept-delivery-timed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, kind.post, role)
	kept := keepDelivery(t, rig, role, post)
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{
		attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	expire(t, rig.client, role, kept)
	lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

	var second atomic.Int64
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	delivery := events.NewLiveDelivery(metrics.New(), clocktest.WithNow(clocktest.New(start), func() time.Time {
		return start.Add(time.Duration(second.Add(1)) * time.Second)
	}))
	rig.broker.TimeDeliveries(delivery)
	passExpiries(t, outbox)

	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	distinct := map[time.Time]bool{}
	for _, at := range times {
		distinct[at] = true
	}
	if len(times) < 2 || len(distinct) != 1 {
		t.Errorf("the attempt's receipt and the comment of one commit are timed %v, want at least two events at one time", times)
	}
}
