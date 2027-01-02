package rolesend_test

import (
	"cmp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const (
	settled = rolesend.Settled
	ended   = rolesend.Ended
	again   = rolesend.TryAgain
)

func TestARoleSendsDecisionFollowsItsAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		outcome                    rolesend.Outcome
		reason                     string
		post, event, connectedOnly rolesend.Decision
		why                        string
	}{
		{"delivered", "", settled, settled, settled, ""},
		{"stored", "", settled, settled, settled, ""},

		{"refused", "session_stopped", ended, ended, again, "no running session holds this role (`session_stopped`)"},
		{"refused", "unclaimed", ended, ended, ended, "no session holds this role, and Envoy kept nothing (`unclaimed`)"},
		{"refused", "holder_lapsed", ended, ended, ended, "the session that holds this role does not answer, and Envoy kept nothing (`holder_lapsed`)"},
		{"refused", "sender_mismatch", ended, ended, ended, "it names another sender than Dispatch (`sender_mismatch`)"},
		{"refused", "forbidden_caller", again, again, again, "Envoy did not let Dispatch send to this role (`forbidden_caller`)"},
		{"refused", "topic_not_in_project", again, again, again, "Envoy did not let Dispatch send to this role's project (`topic_not_in_project`)"},
		{"refused", "forbidden_mode", ended, ended, ended, "the session that holds this role does not take this kind of message (`forbidden_mode`)"},
		{"refused", "no_source_session", ended, ended, ended, "no session took it, and Envoy keeps nothing that names no sender (`no_source_session`)"},
		{"refused", "too_large", ended, ended, ended, "it is too large for Envoy (`too_large`)"},
		{"refused", "key_taken", ended, ended, ended, "Envoy already holds another message under its id (`key_taken`)"},
		{"refused", "bad_request", ended, ended, ended, "Envoy found a fault in Dispatch's request (`bad_request`)"},
		{"refused", "a_later_word", ended, ended, ended, "`a_later_word`"},

		{"unavailable", "", again, again, again, "Envoy could not take it"},
		{"unavailable", "sender_rate_limited", again, again, again, "Envoy had reached its limit for messages from Dispatch (`sender_rate_limited`)"},
		{"unavailable", "maybe_stored", again, again, again, "Envoy did not confirm it, so it may have arrived (`maybe_stored`)"},
		{"unavailable", "a_later_word", again, again, again, "`a_later_word`"},

		{"ended", "expired", ended, ended, ended, "no session confirmed it in time (`expired`)"},
		{"ended", "recipient_refused", ended, ended, ended, "the session that held the role could not take it (`recipient_refused`)"},
		{"ended", "a_later_word", ended, ended, ended, "`a_later_word`"},

		{"", "", again, again, again, "Envoy could not take it"},
	} {
		t.Run(cmp.Or(string(row.outcome), "no outcome")+", "+cmp.Or(row.reason, "no reason"), func(t *testing.T) {
			t.Parallel()
			answer := rolesend.Answer{Outcome: row.outcome, Reason: row.reason}
			if got := rolesend.DecidePost(answer); got != row.post {
				t.Errorf("a post is %s, want %s", got, row.post)
			}
			if got := rolesend.DecideEvent(answer, false); got != row.event {
				t.Errorf("an event's copy is %s, want %s", got, row.event)
			}
			if got := rolesend.DecideEvent(answer, true); got != row.connectedOnly {
				t.Errorf("an event's copy for a running session alone is %s, want %s", got, row.connectedOnly)
			}
			if row.why == "" {
				return
			}
			if got := rolesend.TellAnswer("", answer).Why; got != row.why {
				t.Errorf("a person reads %q, want %q", got, row.why)
			}
		})
	}

	for _, row := range []struct {
		name     string
		status   int
		decision rolesend.Decision
		why      string
	}{
		{"a bare 400", 400, ended, "Envoy found a fault in Dispatch's request (`bad_request`)"},
		{"a bare 403", 403, again, "Envoy could not take it"},
		{"a bare 409", 409, ended, "Envoy already holds another message under its id (`key_taken`)"},
		{"a bare 500", 500, again, "Envoy did not confirm it, so it may have arrived (`maybe_stored`)"},
		{"a bare 503", 503, again, "Envoy could not take it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answer := rolesend.StatusAnswer(row.status)
			if got := rolesend.DecidePost(answer); got != row.decision {
				t.Errorf("a post is %s, want %s", got, row.decision)
			}
			if got := rolesend.DecideEvent(answer, true); got != row.decision {
				t.Errorf("an event's copy is %s, want %s", got, row.decision)
			}
			if got := rolesend.TellAnswer("", answer).Why; got != row.why {
				t.Errorf("a person reads %q, want %q", got, row.why)
			}
		})
	}

	const (
		roleSend = rolesend.UnconfirmedCause
		timeout  = contracts.ReceiptTimeoutCause
		store    = contracts.StoreUnconfirmedCause
		forward  = contracts.KeptForwardUnconfirmedCause
		unread   = rolesend.UnreadCause
		kept     = "The listener deferred the message, and its forward to the holder of role:planner was not confirmed. " + forward

		expiredNotice = "no session took it in time (`expired`)"
		couldNotTake  = "the session that held the role could not take it (`recipient_refused`)"
		keyTaken      = "Envoy already holds another message under its id (`key_taken`)"
		unconfirmed   = "Envoy did not confirm it, so it may have arrived (`maybe_stored`)"
		lacksMode     = "the session that holds this role does not take this kind of message (`forbidden_mode`)"
		nobodyHolds   = "no session holds this role, and Envoy kept nothing (`unclaimed`)"
		modeEnd       = "the session that holds this role does not take this kind of message (`delivery_mode`)"
		keyEnd        = "Envoy already holds another message under its id (`key_conflict`)"
		sizeEnd       = "it is too large for Envoy (`too_large`)"

		notStored     = "envoy listener: listener returned 504: role r: event e was not stored for its holder s within 5s (delivery_failed)"
		tokenRefused  = "envoy listener: a send for role r to s: the listener refused Dispatch's identity token"
		heldElsewhere = "no holder for role r; a role of this name is held as notifications.role.other.r"
		undated       = "the role's holder s has no session record and nothing dates it"
	)
	for _, row := range []struct {
		name      string
		got, want rolesend.Account
	}{
		{"ended as expired", rolesend.TellAnswer("", rolesend.Answer{Outcome: "ended", Reason: "expired"}),
			rolesend.Account{Failure: unread, Arrival: rolesend.NoReadRecorded, Why: "no session confirmed it in time (`expired`)", Own: true}},
		{"ended by the recipient", rolesend.TellAnswer("", rolesend.Answer{Outcome: "ended", Reason: "recipient_refused"}),
			rolesend.Account{Failure: couldNotTake, Arrival: rolesend.NotDelivered, Why: couldNotTake, Own: true}},
		{"ended for a later reason", rolesend.TellAnswer("", rolesend.Answer{Outcome: "ended", Reason: "a_later_word"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: "`a_later_word`"}},
		{"maybe_stored, then ended as expired", rolesend.TellAnswer(roleSend, rolesend.Answer{Outcome: "ended", Reason: "expired"}),
			rolesend.Account{Failure: unread, Arrival: rolesend.NoReadRecorded, Why: "no session confirmed it in time (`expired`)", Own: true}},
		{"maybe_stored, then ended by the recipient", rolesend.TellAnswer(roleSend, rolesend.Answer{Outcome: "ended", Reason: "recipient_refused"}),
			rolesend.Account{Failure: couldNotTake, Arrival: rolesend.NotDelivered, Why: couldNotTake, Own: true}},
		{"maybe_stored, then ended for a later reason", rolesend.TellAnswer(roleSend, rolesend.Answer{Outcome: "ended", Reason: "a_later_word"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: "`a_later_word`"}},
		{"a receipt timeout, then ended for a later reason", rolesend.TellAnswer(timeout, rolesend.Answer{Outcome: "ended", Reason: "a_later_word"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: "`a_later_word`"}},
		{"ended as expired, read again from its text", rolesend.Tell("", unread),
			rolesend.Account{Failure: unread, Arrival: rolesend.NoReadRecorded, Why: "no session confirmed it in time (`expired`)", Own: true}},

		{"a refusal", rolesend.TellAnswer("", rolesend.Answer{Outcome: "refused", Reason: "key_taken"}),
			rolesend.Account{Failure: keyTaken, Arrival: rolesend.NotDelivered, Why: keyTaken, Own: true}},
		{"another text, then a refusal", rolesend.TellAnswer("Envoy could not take it", rolesend.Answer{Outcome: "refused", Reason: "key_taken"}),
			rolesend.Account{Failure: keyTaken, Arrival: rolesend.NotDelivered, Why: keyTaken, Own: true}},
		{"maybe_stored", rolesend.TellAnswer("", rolesend.Answer{Outcome: "unavailable", Reason: "maybe_stored"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: unconfirmed, Own: true}},
		{"maybe_stored, then unavailable", rolesend.TellAnswer(roleSend, rolesend.Answer{Outcome: "unavailable"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: "Envoy could not take it, but an earlier try may have arrived", Own: true}},
		{"maybe_stored, then a refusal", rolesend.TellAnswer(roleSend, rolesend.Answer{Outcome: "refused", Reason: "key_taken"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: keyTaken + ", but an earlier try may have arrived", Own: true}},
		{"maybe_stored, then the end by age", rolesend.Tell("", roleSend),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: unconfirmed, Own: true}},
		{"a receipt timeout, then a refusal of the listener", rolesend.Tell(timeout, "session s does not advertise btw"),
			rolesend.Account{Failure: timeout, Arrival: rolesend.MayHaveArrived, Why: lacksMode + ", but an earlier try may have arrived", Own: true}},
		{"a holder that does not take the mode", rolesend.Tell("", "session s (A title) does not advertise btw"),
			rolesend.Account{Failure: "session s (A title) does not advertise btw", Arrival: rolesend.NotDelivered, Why: lacksMode, Own: true}},
		{"a holder that stopped", rolesend.Tell("", "no live session s"),
			rolesend.Account{Failure: "no live session s", Arrival: rolesend.NotDelivered, Why: "the session that it went to has ended", Own: true}},
		{"another refusal of the listener that names a session", rolesend.Tell("", "envoy listener answered: session s is not followed"),
			rolesend.Account{Failure: "envoy listener answered: session s is not followed", Arrival: rolesend.NotDelivered, Why: "envoy listener answered: session s is not followed"}},
		{"a holder that did not store it in time", rolesend.Tell("", notStored),
			rolesend.Account{Failure: notStored, Arrival: rolesend.NotDelivered, Why: notStored}},
		{"a holder whose listener refused Dispatch", rolesend.Tell("", tokenRefused),
			rolesend.Account{Failure: tokenRefused, Arrival: rolesend.NotDelivered, Why: tokenRefused}},
		{"a holder that lapsed", rolesend.Tell("", "role r holder s lapsed; claim retained (last seen unavailable)"),
			rolesend.Account{Failure: "role r holder s lapsed; claim retained (last seen unavailable)", Arrival: rolesend.NotDelivered,
				Why: "the session that holds this role does not answer, and Envoy kept nothing (`holder_lapsed`)", Own: true}},
		{"a role that nobody holds", rolesend.Tell("", "no holder for role r"),
			rolesend.Account{Failure: "no holder for role r", Arrival: rolesend.NotDelivered, Why: nobodyHolds, Own: true}},
		{"a role that nobody holds under this name alone", rolesend.Tell("", heldElsewhere),
			rolesend.Account{Failure: heldElsewhere, Arrival: rolesend.NotDelivered, Why: nobodyHolds, Own: true}},
		{"an unconfirmed store, then maybe_stored", rolesend.TellAnswer(store, rolesend.Answer{Outcome: "unavailable", Reason: "maybe_stored"}),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: unconfirmed, Own: true}},
		{"maybe_stored, then an unconfirmed store", rolesend.Tell(roleSend, store),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: "Envoy did not confirm it, so it may have arrived", Own: true}},
		{"an expiry notice", rolesend.TellExpiry("", false),
			rolesend.Account{Failure: expiredNotice, Arrival: rolesend.NotDelivered, Why: expiredNotice, Own: true}},
		{"an expiry notice after a try that may have arrived", rolesend.TellExpiry(roleSend, false),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: expiredNotice + ", but an earlier try may have arrived", Own: true}},
		{"an expiry notice with an unconfirmed forward", rolesend.TellExpiry("", true),
			rolesend.Account{Failure: forward, Arrival: rolesend.MayHaveArrived, Why: "Envoy did not confirm it, so it may have arrived", Own: true}},
		{"the notice of a post that was sent to a session", rolesend.KeptEnd{Sent: true}.Tell(""),
			rolesend.Account{Failure: unread, Arrival: rolesend.NoReadRecorded, Why: "no session confirmed it in time (`expired`)", Own: true}},
		{"the notice of a post that was sent to a session, with an unconfirmed forward", rolesend.KeptEnd{Sent: true, ForwardUnconfirmed: true}.Tell(""),
			rolesend.Account{Failure: unread, Arrival: rolesend.NoReadRecorded, Why: "no session confirmed it in time (`expired`)", Own: true}},
		{"the notice of a post that no session was sent", rolesend.KeptEnd{}.Tell(roleSend), rolesend.TellExpiry(roleSend, false)},
		{"an event's copy past its limit", rolesend.TellCopyPastLimit(false, "forbidden_caller"),
			rolesend.Account{Arrival: rolesend.NotDelivered, Why: "Envoy did not let Dispatch send to this role (`forbidden_caller`)", Own: true}},
		{"an event's copy past its limit, with no reason", rolesend.TellCopyPastLimit(false, ""),
			rolesend.Account{Arrival: rolesend.NotDelivered, Why: "no session took it within 72 hours of its first try (`hold_expired`)", Own: true}},
		{"an event's copy past its limit, whose last try names the holder", rolesend.TellCopyPastLimit(false, undated),
			rolesend.Account{Arrival: rolesend.NotDelivered, Why: "`" + undated + "`"}},
		{"an event's copy past its limit, with a doubt", rolesend.TellCopyPastLimit(true, "forbidden_caller"),
			rolesend.Account{Arrival: rolesend.MayHaveArrived, Why: "Envoy did not confirm whether a copy arrived (`maybe_stored`)", Own: true}},
		{"an event's copy refused after a doubt", rolesend.TellCopyAnswer(true, rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"}),
			rolesend.Account{Arrival: rolesend.MayHaveArrived,
				Why: "Envoy already holds another message under its id (`key_taken`), and Envoy did not confirm whether a copy arrived", Own: true}},
		{"an event's copy that Envoy ended after a doubt", rolesend.TellCopyAnswer(true, rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "recipient_refused"}),
			rolesend.TellAnswer("", rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "recipient_refused"})},
		{"a kept forward's failure that names its role", rolesend.Tell("", kept),
			rolesend.Account{Failure: kept, Arrival: rolesend.MayHaveArrived, Why: "Envoy did not confirm it, so it may have arrived", Own: true}},
		{"a text that runs into a cause with no sentence before it", rolesend.Tell("", "role:planner"+forward),
			rolesend.Account{Failure: "role:planner" + forward, Arrival: rolesend.NotDelivered, Why: "role:planner" + forward}},
		{"a kept copy that expired", rolesend.TellKeptEnd("", false, "expired"),
			rolesend.Account{Failure: expiredNotice, Arrival: rolesend.NotDelivered, Why: expiredNotice, Own: true}},
		{"a kept copy whose holder does not take its delivery mode", rolesend.TellKeptEnd("", false, "delivery_mode"),
			rolesend.Account{Failure: modeEnd, Arrival: rolesend.NotDelivered, Why: modeEnd, Own: true}},
		{"a kept copy whose holder does not take its delivery mode, after a try that may have arrived", rolesend.TellKeptEnd(roleSend, false, "delivery_mode"),
			rolesend.Account{Failure: roleSend, Arrival: rolesend.MayHaveArrived, Why: modeEnd + ", but an earlier try may have arrived", Own: true}},
		{"a kept copy whose id the hub holds for another message", rolesend.TellKeptEnd("", false, "key_conflict"),
			rolesend.Account{Failure: keyEnd, Arrival: rolesend.NotDelivered, Why: keyEnd, Own: true}},
		{"a kept copy too large for the bus with its header", rolesend.TellKeptEnd("", false, "too_large"),
			rolesend.Account{Failure: sizeEnd, Arrival: rolesend.NotDelivered, Why: sizeEnd, Own: true}},
		{"a kept copy ended for a cause Dispatch does not know", rolesend.TellKeptEnd("", false, "a_later_word"),
			rolesend.Account{Failure: expiredNotice, Arrival: rolesend.NotDelivered, Why: expiredNotice, Own: true}},
		{"a kept copy ended after a forward nobody confirmed", rolesend.TellKeptEnd("", true, "delivery_mode"),
			rolesend.Account{Failure: forward, Arrival: rolesend.MayHaveArrived, Why: "Envoy did not confirm it, so it may have arrived", Own: true}},
		{"the notice of a post that was sent to a session, whatever its cause", rolesend.KeptEnd{Sent: true, Cause: "delivery_mode", Mode: "aside"}.Tell(""),
			rolesend.Account{Failure: unread, Arrival: rolesend.NoReadRecorded, Why: "no session confirmed it in time (`expired`)", Own: true}},
		{"the notice of a post that no session was sent, with its cause", rolesend.KeptEnd{Cause: "delivery_mode"}.Tell(""),
			rolesend.TellKeptEnd("", false, "delivery_mode")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.got != row.want {
				t.Errorf("Dispatch tells\n%+v, want\n%+v", row.got, row.want)
			}
		})
	}
}

func TestTheEndOfAKeptCopyLeavesItsCause(t *testing.T) {
	t.Parallel()
	for end, want := range map[rolesend.KeptEnd]string{
		{Role: "planner", KeptFor: time.Hour}: "The listener deferred the message for one hour, and no live session was the holder of role:planner in that time.",
		{Role: "planner", ForwardUnconfirmed: true}: "The listener deferred the message, and its forward to the holder of role:planner was not confirmed. " +
			contracts.KeptForwardUnconfirmedCause,
		{Role: "planner", Cause: "delivery_mode", Mode: "aside"}: "The listener deferred the message, and the session that is now the holder of role:planner " +
			"does not advertise the delivery mode aside.",
		{Sent: true}:                           rolesend.UnreadCause,
		{Sent: true, ForwardUnconfirmed: true}: rolesend.UnreadCause,
		{Sent: true, Role: "planner", Cause: "delivery_mode", Mode: "aside", KeptFor: time.Hour}: rolesend.UnreadCause,
	} {
		if got := end.Failure(); got != want {
			t.Errorf("the end %+v leaves the cause %q, want %q", end, got, want)
		}
	}
}

// TestEachTextOfAPostThatMayHaveArrivedSaysSo holds rolesend.SaysPossiblyDelivered, by which the end of a later
// attempt knows that an earlier one may have arrived, to each text that Dispatch keeps of such an attempt: one that
// holds rolesend.PossiblyDeliveredWords, each of rolesend.PossiblyDeliveredCauses, and the failure of a kept copy
// whose forward was not confirmed, whatever its cause, which ends with contracts.KeptForwardUnconfirmedCause and
// holds no such words. The failure of a kept copy that no session was sent, for each other cause, says no such
// thing, and neither does a text that holds that cause before its end.
func TestEachTextOfAPostThatMayHaveArrivedSaysSo(t *testing.T) {
	t.Parallel()
	mayHaveArrived := append([]string{model.MessageSupersededByModeChange}, rolesend.PossiblyDeliveredCauses...)
	for _, cause := range []string{"", "expired", "delivery_mode", "key_conflict", "too_large", "a_later_cause"} {
		end := rolesend.KeptEnd{Role: "planner", KeptFor: time.Hour, ForwardUnconfirmed: true, Cause: cause, Mode: "aside"}
		mayHaveArrived = append(mayHaveArrived, end.Failure())
	}
	for _, text := range mayHaveArrived {
		if !rolesend.SaysPossiblyDelivered(text) {
			t.Errorf("the text %q does not say that the post may have arrived, by which the end of a later attempt knows it", text)
		}
	}
	for _, text := range []string{
		"",
		rolesend.KeptEnd{Role: "planner", KeptFor: time.Hour}.Failure(),
		rolesend.KeptEnd{Role: "planner", Cause: "delivery_mode", Mode: "aside"}.Failure(),
		rolesend.KeptEnd{Role: "planner", Cause: "key_conflict"}.Failure(),
		rolesend.KeptEnd{Role: "planner", Cause: "too_large"}.Failure(),
		rolesend.Words("expired"),
		contracts.KeptForwardUnconfirmedCause + " It was sent again.",
	} {
		if rolesend.SaysPossiblyDelivered(text) {
			t.Errorf("the text %q says that the post may have arrived, want it not to", text)
		}
	}
}
