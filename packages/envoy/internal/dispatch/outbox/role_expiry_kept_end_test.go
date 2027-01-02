package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestReleaseOneSettlesAKeptCopysEndTheBaseRecorded: a kept copy's end that a base process's
// expiry pass recorded and did not settle - a kept_delivery_expiries record of post kind comment
// whose attempt is still queued under the copy's envelope - is settled by release 1's next
// expiry pass: the attempt fails with the error model.KeptDeliveryFailure words from the record
// and its envelope cleared, and its comment.delivery receipt is appended on the post's owner and
// published. A record that carries forward_unconfirmed keeps it on the attempt's error and its
// receipt, so a card still warns that a Retry in another mode delivers the post again. The record
// stays for the prune. With no such pass the attempt stays queued for good; with the record's
// forward_unconfirmed dropped, the first row's receipt lacks the warning.
func TestReleaseOneSettlesAKeptCopysEndTheBaseRecorded(t *testing.T) {
	const role = "kept-end-the-base-recorded"
	for _, tc := range []struct {
		name           string
		forward        bool
		cause, keepFor string
		failure        string
		digest         bool
	}{
		{"the base's record carries forward_unconfirmed", true, "", "", model.KeptDeliveryFailure(role, 0, true, "", ""), false},
		{"the base's record carries no forward_unconfirmed", false, "", "", model.KeptDeliveryFailure(role, 0, false, "", ""), false},
		{"the record names the copy's cause and keep time", false, listenerwire.KeptExpiryCauseExpired, "1h0m0s", hourEndedFailure(role), false},
		{"the record names the role service's keep time", false, listenerwire.KeptExpiryCauseExpired, model.RoleServiceKeepFor.String(),
			model.KeptDeliveryFailureBy(model.DeferredByRoleService, role, 0, false, listenerwire.KeptExpiryCauseExpired, ""), false},
		{"the record stands under the role's digest", false, listenerwire.KeptExpiryCauseExpired, "1h0m0s", hourEndedFailure(role), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: "the-base-kept-copy",
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			recorded := role
			if tc.digest {
				recorded = roleDigest(role)
			}
			if _, err := rig.database.Pool.Exec(context.Background(), `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, cause, keep_for)
				values ($1, $2, 'comment', $3, $4, nullif($5, ''), nullif($6, ''))`, queued.envelope, recorded, post.ID, tc.forward, tc.cause, tc.keepFor); err != nil {
				t.Fatalf("record the copy's end as the base's pass does: %v", err)
			}
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()

			passExpiries(t, outbox)

			checkKeptDeliverySettledWith(t, rig, subscription, post, role, []roleAttempt{expiredAttemptWith(queued, tc.failure)}, []roleAttempt{queued}, tc.failure)
			want := []keptDeliveryExpiryRow{{envelope: queued.envelope, role: recorded, kind: listenerwire.DispatchPostComment, post: post.ID, forward: tc.forward, cause: tc.cause}}
			if got := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(got, want) {
				t.Fatalf("the records of kept deliveries' ends are %+v, want %+v, kept for the prune", got, want)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
				t.Fatalf("the pass left the comments %+v, want one", comments)
			}
		})
	}
}

// The copy that Envoy keeps can be the retry of a send whose answer was lost, and the session that this
// send may have reached is not the one that the copy waits for. So the copy's end does not take the cause
// of the lost answer back, whoever recorded that end.
func TestACarriedPostsKeptCopyEndsWithTheCauseOfItsLostAnswer(t *testing.T) {
	for _, intents := range [][]string{
		{model.IntentPostMessage},
		{model.IntentPostMessage, model.IntentPostComment},
	} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("intents of the kinds %v, the end recorded by an older build %t", intents, recorded), func(t *testing.T) {
				ctx := context.Background()
				rig := newRoleRig(t)
				const role = "kept-end-after-a-lost-answer"
				rig.silent(t, contracts.RoleTopicPrefix+role)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, listenerwire.DispatchPostMessage, role)
				kept := keepDelivery(t, rig, role, post)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, queued)
				for _, kind := range intents {
					if _, err := rig.database.Pool.Exec(ctx, `
						insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id,
						                              state, last_error, first_tried_at, settled_at)
						values ($1, $2, $3, 1, $4, 'direct', 'aside', $5, 'queued', $6, now(), now())
					`, kind, post.ID, "role:"+role, role, model.MessageIdempotencyKey(post.ID, "aside"), rolesend.UnconfirmedCause); err != nil {
						t.Fatalf("seed the attempt's %s intent: %v", kind, err)
					}
				}
				if recorded {
					if _, err := rig.database.Pool.Exec(ctx, `
						insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
						values ($1, $2, 'message', $3, false)`, queued.envelope, role, post.ID); err != nil {
						t.Fatalf("record the copy's end as an older build's pass does: %v", err)
					}
				} else {
					expire(t, rig.client, role, kept)
				}
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()

				passExpiries(t, outbox)

				checkKeptDeliverySettledWith(t, rig, subscription, post, role,
					[]roleAttempt{expiredAttemptWith(queued, rolesend.UnconfirmedCause)}, []roleAttempt{queued}, rolesend.UnconfirmedCause)
				comments := undeliveredRecords(t, rig.database, "T-1")
				if len(comments) != 1 || !strings.HasPrefix(comments[0].body, mayBeThere) {
					t.Fatalf("the pass left the comments %+v, want one that begins %q", comments, mayBeThere)
				}
			})
		}
	}
}
