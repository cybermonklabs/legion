//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAnOldBuildSendsNoIntentOfANewBuildAgain: while an older build and this one serve one
// database, nothing of the older build sends a delivery this build committed as an intent, and
// neither does this build's delivery sweep (dispatch://INFRA-7343, R3; plan v9, Decision 1 and
// W6). This build writes a mention, a direct message and a broadcast's copy, each committing its
// intent, and its relay takes each and holds it at the listener stand-in, its attempt aged past
// the claim lease so that only the claim the relay holds keeps the older build off it. Against
// each intent, while the relay holds it and again once the relay has settled it, the older
// build's paths take nothing - those paths are the model package's predicates, which this issue
// leaves as they were, so reading them here reads what the older build reads:
//   - the sweep's selection (model.OwedMentionAttemptSQL, owedMessageAttempt) selects nothing;
//   - the claim of a message's Retry and of a keyed repeat (model.DeliveryClaimFreeSQL, which
//     recordPendingMessageDelivery reads) takes nothing;
//   - the outbox's reading of the mention (oldOutboxMentionState) is never abandoned and reads
//     sent once the relay settled it, which is a reading its fallback pass publishes no copy
//     beside;
//
// and this build's settleOwedDeliveries sends nothing. The stand-in takes one send of each
// delivery, under the intent's dedupe id. The older binary itself is W7's two-build case.
func TestAnOldBuildSendsNoIntentOfANewBuildAgain(t *testing.T) {
	t.Parallel()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-old-mention":   {title: "old mention", capabilities: steer},
		"s-old-message":   {title: "old message", capabilities: steer},
		"s-old-broadcast": {title: "old broadcast", capabilities: steer},
	}, nil)
	rig := newIntentRig(t, "OLD", listener, nil, testserver.TestServerOptions{})
	run := uuid.NewString()
	mention := oldBuildDelivery{name: "the mention", body: "A mention an older build must not send again (" + run + ")", target: "session:s-old-mention"}
	message := oldBuildDelivery{name: "the direct message", body: "A direct message an older build must not send again (" + run + ")"}
	copied := oldBuildDelivery{name: "the broadcast's copy", body: "A broadcast an older build must not send again (" + run + ")"}
	releases := map[string]func(){}
	for _, delivery := range []oldBuildDelivery{mention, message, copied} {
		releases[delivery.name] = listener.Stall(t, delivery.body, 0)
	}

	mention.post, _ = rig.Mention(t, mention.body, mention.target)
	answered := rig.inBackground(t, http.MethodPost, "/api/v1/agents/s-old-message/messages", map[string]any{
		"body": message.body, "delivery": "steer",
	})
	broadcast := apitest.PostBroadcast(t, rig.handler, map[string]any{
		"body": copied.body, "delivery": "steer", "session_ids": []string{"s-old-broadcast"},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("the broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	recipients := apitest.DecodeBody[broadcastAnswer](t, broadcast).Recipients
	if len(recipients) != 1 {
		t.Fatalf("the broadcast answered %d recipients, want s-old-broadcast: %s", len(recipients), broadcast.Body.String())
	}
	copied.post = recipients[0].Message.ID
	for _, delivery := range []*oldBuildDelivery{&mention, &copied} {
		intents := testserver.IntentsOf(t, rig.database, delivery.post)
		if len(intents) != 1 || intents[0].State != model.IntentPending {
			t.Fatalf("%s committed the intents %+v, want one, pending (dispatch://INFRA-7343's W3)", delivery.name, intents)
		}
		delivery.intent = intents[0]
	}
	var intents []model.DeliveryIntent
	message.post, intents = awaitIntentOfMessage(t, rig.database, message.body)
	if len(intents) != 1 {
		t.Fatalf("the direct message committed the intents %+v, want one (dispatch://INFRA-7343's W3)", intents)
	}
	message.intent = intents[0]
	deliveries := []oldBuildDelivery{mention, message, copied}

	for _, delivery := range deliveries {
		delivery.Age(t, rig)
	}
	for _, delivery := range deliveries {
		delivery.requireOldBuildTakesNothing(t, rig, "before any relay has run", false)
	}
	requireSweepSendsNothing(t, rig, "before any relay has run", deliveries)

	testserver.RequireRelay(t, rig.served)
	testserver.RunRelayBeside(t, rig.served)
	for _, delivery := range deliveries {
		rig.listened.awaitSendOf(t, delivery.body)
	}
	for _, delivery := range deliveries {
		delivery.requireOldBuildTakesNothing(t, rig, "while this build's relay holds it", false)
	}
	requireSweepSendsNothing(t, rig, "while this build's relay holds them", deliveries)

	for _, delivery := range deliveries {
		releases[delivery.name]()
	}
	testserver.AwaitIntentsSettled(t, rig.database, mention.post, message.post, copied.post)
	for _, delivery := range deliveries {
		delivery.requireOldBuildTakesNothing(t, rig, "once this build's relay settled it", true)
	}
	requireSweepSendsNothing(t, rig, "once this build's relay settled them", deliveries)

	for _, delivery := range deliveries {
		sends := rig.listened.sendsOf(delivery.body)
		if len(sends) != 1 || sends[0].idempotencyKey != delivery.intent.DedupeID {
			t.Errorf("the stand-in took %q of %s, want one send under the intent's dedupe id %q", sends, delivery.name, delivery.intent.DedupeID)
		}
	}
	rig.requireMessageCreated(t, message.body, message.post, testwait.Receive(t, "the direct message to answer", answered))
}

type oldBuildDelivery struct {
	name, body   string
	post, target string
	intent       model.DeliveryIntent
}

const oldBuildAge = 2 * model.DeliveryClaimLapse

func (d oldBuildDelivery) Age(t *testing.T, rig *intentRig) {
	t.Helper()
	statement := `update message_deliveries set created_at = created_at - make_interval(secs => $3) where message_id = $1 and attempt = $2`
	args := []any{d.post, d.intent.Attempt, oldBuildAge.Seconds()}
	if d.target != "" {
		statement = `update comment_deliveries set created_at = created_at - make_interval(secs => $4) where comment_id = $1 and target = $2 and attempt = $3`
		args = []any{d.post, d.target, d.intent.Attempt, oldBuildAge.Seconds()}
	}
	tag, err := rig.database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the attempt of %s past the claim lease: %v (%d rows)", d.name, err, tag.RowsAffected())
	}
}

func (d oldBuildDelivery) requireOldBuildTakesNothing(t *testing.T, rig *intentRig, when string, settled bool) {
	t.Helper()
	ctx := context.Background()
	if state := attemptStateOf(t, rig, d); (state == "pending") == settled {
		t.Fatalf("%s, the attempt of %s reads %s", when, d.name, state)
	}
	count := func(what, statement string, args ...any) {
		t.Helper()
		var n int
		if err := rig.database.Pool.QueryRow(ctx, statement, args...).Scan(&n); err != nil {
			t.Fatalf("%s, read %s of %s: %v", when, what, d.name, err)
		}
		if n != 0 {
			t.Errorf("%s, %s takes the attempt of %s (%d rows): an older build would send it again", when, what, d.name, n)
		}
	}
	if d.target != "" {
		count("the older build's sweep (model.OwedMentionAttemptSQL)", `
			select count(*) from comment_deliveries d
			where d.comment_id = $1 and d.target = $2 and d.state = 'pending' and `+model.OwedMentionAttemptSQL("d"), d.post, d.target)
		count("the claim of an older build's Retry and keyed repeat (model.DeliveryClaimFreeSQL)", `
			select count(*) from comment_deliveries
			where comment_id = $1 and target = $2 and state = 'pending' and `+model.DeliveryClaimFreeSQL, d.post, d.target)
		switch state := oldOutboxMentionState(t, rig, d.post, d.target); {
		case state == "abandoned" || state == "failed":
			t.Errorf("%s, the older build's outbox reads the mention of %s %s, and its fallback pass publishes the session's copy beside it", when, d.name, state)
		case settled && state != "sent":
			t.Errorf("%s, the older build's outbox reads the mention of %s %s, want sent, which its fallback pass publishes no copy beside", when, d.name, state)
		}
		return
	}
	count("the older build's sweep (model.OwedMessageAttemptSQL)", `
		select count(*) from message_deliveries d
		where `+model.OwedMessageAttemptSQL("d", "$1")+` and d.message_id = $2`, contracts.DeliveryDuplicateWindow.Seconds(), d.post)
	count("the claim of an older build's Retry and keyed repeat (recordPendingMessageDelivery's model.DeliveryClaimFreeSQL)", `
		select count(*) from message_deliveries
		where message_id = $1 and state = 'pending' and `+model.DeliveryClaimFreeSQL, d.post)
}

func attemptStateOf(t *testing.T, rig *intentRig, d oldBuildDelivery) string {
	t.Helper()
	var state string
	var err error
	if d.target != "" {
		err = rig.database.Pool.QueryRow(context.Background(), `
			select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
		`, d.post, d.target, d.intent.Attempt).Scan(&state)
	} else {
		err = rig.database.Pool.QueryRow(context.Background(), `
			select state from message_deliveries where message_id = $1 and attempt = $2
		`, d.post, d.intent.Attempt).Scan(&state)
	}
	if err != nil {
		t.Fatalf("read the attempt of %s: %v", d.name, err)
	}
	return state
}

// oldOutboxMentionState reads the mention as an older build's outbox does, which waited out the send
// of an attempt for a lease and then held the session's copy as a fallback row.
func oldOutboxMentionState(t *testing.T, rig *intentRig, comment, target string) string {
	t.Helper()
	abandoned := model.MentionAbandonedSQL("d")
	pastLease := `d.created_at < now() - ` + model.DeliveryClaimLapseInterval
	var taken, resending, sending, isAbandoned bool
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce(bool_or(d.state in `+model.DeliveryTakenStatesSQL+`), false),
		       coalesce(bool_or(d.state = 'pending' and `+pastLease+` and not `+abandoned+`), false),
		       coalesce(bool_or(d.state = 'pending' and not (`+pastLease+`) and not `+abandoned+`), false),
		       coalesce(bool_or(d.state = 'pending' and `+abandoned+`), false)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2
	`, comment, target).Scan(&taken, &resending, &sending, &isAbandoned); err != nil {
		t.Fatalf("read the older build's outbox's reading of the mention of %s by %s: %v", target, comment, err)
	}
	switch {
	case taken:
		return "sent"
	case resending:
		return "resending"
	case sending:
		return "sending"
	case isAbandoned:
		return "abandoned"
	}
	return "failed"
}

func requireSweepSendsNothing(t *testing.T, rig *intentRig, when string, deliveries []oldBuildDelivery) {
	t.Helper()
	requireSentOnce := func() {
		for _, delivery := range deliveries {
			if sends := rig.listened.sendsOf(delivery.body); len(sends) > 1 {
				t.Fatalf("%s, this build's delivery sweep sent %s again: the stand-in took %q", when, delivery.name, sends)
			}
		}
	}
	done := make(chan error, 1)
	go func() { done <- api.ServerSettleOwedDeliveriesForTest(rig.served, context.Background()) }()
	testwait.Until(t, "this build's delivery sweep to end "+when, func() (string, bool) {
		requireSentOnce()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s, this build's delivery sweep: %v", when, err)
			}
			return "ended", true
		default:
			return "running", false
		}
	})
	requireSentOnce()
}
