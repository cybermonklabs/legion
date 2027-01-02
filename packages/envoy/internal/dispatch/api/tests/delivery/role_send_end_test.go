//go:build testhooks

package delivery_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAPostThatTheRoleServiceEndedSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer rolesend.Answer
		want   string
	}{
		{"refused", rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"},
			"Dispatch did not deliver POST to the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"Envoy already holds another message under its id (`key_taken`). " +
				"To deliver it, find the session that should hold this role, and send it the work again."},
		{"stored, and no read was recorded", rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"},
			"No read of POST by the role `ROLE` was recorded. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no session confirmed it in time (`expired`). " + rolesend.MayHaveArrivedAdvice},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				rig.sender.tell(row.answer)
				requireRelayed(t, rig.server, post.ID)
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if intent.SettledAt == nil || intent.FirstTriedAt == nil {
					t.Fatalf("the intent is %+v, want it tried and ended", intent)
				}
				const minute = "2006-01-02 15:04 UTC"
				want := rig.issue + ": " + strings.NewReplacer(
					"POST", "the comment dispatch://"+rig.issue+"/comment/"+post.ID, "ROLE", servedRole,
					"FIRST", intent.FirstTriedAt.UTC().Format(minute), "STOPPED", intent.SettledAt.UTC().Format(minute),
				).Replace(row.want)
				if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 || comments[0] != want {
					t.Errorf("the undelivered comments are\n%q, want one\n%q", comments, want)
				}
			})
		}
	}
}

func TestARoleServiceRefusalWritesNoCommentWhileANewerAttemptWaits(t *testing.T) {
	t.Parallel()
	openSuccessor := func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
		t.Helper()
		rig.exec(t, `
			with attempt as (
				insert into comment_deliveries (comment_id, target, attempt, delivery, state)
				values ($1, $2, 2, 'steer', 'pending'))
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
			values ('comment', $1, $2, 2, $3, 'mention', 'steer', $4)
		`, post.ID, "role:"+servedRole, servedRole, post.ID+":newer:2")
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, kind)
			rig.sender.during = func(rolesend.Request) {
				openSuccessor(t, rig, post)
			}
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
			requireRelayed(t, rig.server, post.ID)
			if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateFailed {
				t.Errorf("the refused attempt is %+v, want it failed", got)
			}
			if got := attemptOfPost(t, rig.database, post, 2); got.state != model.DeliveryStatePending {
				t.Errorf("the newer attempt is %+v, want it pending", got)
			}
			if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
				t.Errorf("the refusal wrote the undelivered comments %q while attempt 2 waits", comments)
			}
		})
	}
	t.Run("the publisher hold changes during a message's send", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		post := rig.seed(t, listenerwire.DispatchPostMessage)
		intent := testserver.IntentOfPost(t, rig.database, post.ID)
		rig.givePublisherHold(t, firstPublisher)
		rig.sender.during = func(rolesend.Request) {
			rig.givePublisherHold(t, nextPublisher)
			openSuccessor(t, rig, post)
		}
		rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
		outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, publisherFence(firstPublisher))
		if !errors.Is(err, errPublisherHoldTaken) || outcome != (model.IntentOutcome{}) {
			t.Fatalf("the relay answered %+v (%v), want no settlement after it loses the publisher hold", outcome, err)
		}
		if requests := rig.sender.requests(); len(requests) != 1 {
			t.Fatalf("the role service took %d sends, want one refused send during the handoff", len(requests))
		}
		for _, number := range []int{1, 2} {
			if got := attemptOfPost(t, rig.database, post, number); got.state != model.DeliveryStatePending {
				t.Errorf("attempt %d is %+v, want it pending for the next publisher", number, got)
			}
		}
		if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
			t.Errorf("the relay left the undelivered comments %q after the publisher hold changed, want none", comments)
		}
	})
}
