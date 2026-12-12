package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

// A comment's mention of a Legion role of the comment's own issue that no session holds, whose
// project states no answering, is kept for the role's first holder (the API's unheldCommentRole,
// through publishForRole): its attempt is queued under the kept copy's envelope, naming no session.
// When that keep ends with no holder, the listener's notice settles the attempt failed through the
// kept delivery's expiry settlement (settleKeptDelivery), with the comment.delivery receipt the API
// writes for a failed attempt, so the person who wrote the comment sees it failed and can retry it
// (INFRA-8837, the architect's condition 3 on dispatch://INFRA-8837/comment/14ccdacd-de90-4e0c-9b15-fc3b9bf3298f).
// With the delivery branch of the expiry pass taken away, the attempt stays queued.
func TestAnUnheldRoleMentionWhoseKeepEndsWithNoHolderSettlesFailed(t *testing.T) {
	rig := newRoleRig(t)
	role := legionclaim.RoleToken("t", "T-1", "reviewer")
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDelivery(t, rig, role, post)
	queued := roleAttempt{
		attempt: 1, delivery: "steer", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	}
	seedRoleAttempts(t, rig.database, post, role, queued)
	outbox := holding(t, rig.deps())
	subscription, unsubscribe := rig.broker.Subscribe()
	defer unsubscribe()

	expire(t, rig.client, role, kept)
	passExpiries(t, outbox)

	checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(queued)}, []roleAttempt{queued})
}
