package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// operatorHeldRows are the rows the held operator gains for the writer hold's stream barriers and
// cuts, each held only, since each writes or reads what every other client is refused while the
// hold stands: the publish of the notification stream's barrier (bus.NotificationsHoldBarrier) and
// of the mailbox stream's (bus.MailboxHoldBarrier), each a message the hold stores to mark where
// it began, and no other identity may publish (listenerGrant's deny); the publish of the
// agent-input cut (native.AgentInputCutSubject), which ends every agent's input at the hold; and
// the notification stream's stored-message get, with which the hold reads the last message of a
// family it moves. operatorHeld appends them last.
func operatorHeldRows() []string {
	return []string{
		bus.NotificationsHoldBarrier,
		bus.MailboxHoldBarrier,
		native.AgentInputCutSubject,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
	}
}

// heldPublishStream is the stream that captures subject, a notification subject of
// operatorHeldRows, and "" for any other subject: a publish goes with the stream that stores it.
func heldPublishStream(subject string) string {
	switch subject {
	case bus.NotificationsHoldBarrier, native.AgentInputCutSubject:
		return bus.Stream
	case bus.MailboxHoldBarrier:
		return native.MailboxStream
	}
	return ""
}

// operatorHeldShared are the entries of Operator(held) that name no stream: JetStream's account
// info, the stream list and names, every stream's consumer list, and the deletes of any stream and
// of any stream's consumer. An account's JetStream answers each of them for that account alone, so
// every store account's operator user keeps them all (OperatorHeldIn) and reaches no other
// account's store through them.
func operatorHeldShared() []string {
	return []string{
		jsAPI + "INFO",
		jsAPI + "STREAM.LIST",
		jsAPI + "STREAM.NAMES",
		jsAPI + "CONSUMER.LIST.*",
		jsAPI + "STREAM.DELETE.*",
		jsAPI + "CONSUMER.DELETE.*.*",
	}
}

// heldEntryStream is the stream an entry of Operator(held) names, "" for an entry that names none:
// the stream that captures a held row's notification subject (heldPublishStream), a bucket's
// stream KV_<bucket> for a key of it, and otherwise the stream token of a JetStream API, snapshot,
// acknowledgement or flow-control subject. A wildcard in the stream token names no stream.
func heldEntryStream(entry string) string {
	if stream := heldPublishStream(entry); stream != "" {
		return stream
	}
	tokens := strings.Split(entry, ".")
	at := 0
	switch {
	case strings.HasPrefix(entry, kvSubjects):
		if len(tokens) < 2 || tokens[1] == "*" || tokens[1] == ">" {
			return ""
		}
		return kvStream + tokens[1]
	case strings.HasPrefix(entry, "$JS.SNAPSHOT."):
		at = 3
	case strings.HasPrefix(entry, jsAPI+"STREAM.MSG."), strings.HasPrefix(entry, jsAPI+"CONSUMER.MSG."):
		at = 5
	case strings.HasPrefix(entry, jsAPI+"STREAM."), strings.HasPrefix(entry, jsAPI+"CONSUMER."), strings.HasPrefix(entry, jsAPI+"DIRECT."):
		at = 4
	case strings.HasPrefix(entry, jsAck), strings.HasPrefix(entry, jsFlow):
		at = 2
	default:
		return ""
	}
	if at >= len(tokens) || tokens[at] == "*" || tokens[at] == ">" {
		return ""
	}
	return tokens[at]
}

// OperatorHeldIn is the part of Operator(held) that an operator user of a store account holds, for
// the streams the account stores: each entry that names one of streams (heldEntryStream), and each
// entry that names no stream (operatorHeldShared), in Operator(held)'s order. Given every stream
// Operator(held) names, it is Operator(held). An entry that names a stream of another account is
// never in it, so the barrier stream's create and delete sit only with the account that stores
// that stream. It keeps Operator(held)'s denies and applies the role-lease rule with its held-row
// exception for every key itself (withRoleLeaseKeyDeny), as operatorGrant does under a hold.
func OperatorHeldIn(streams []string) Permissions {
	held := Operator(OperatorPhaseHeld)
	shared := operatorHeldShared()
	held.Publish = slices.DeleteFunc(held.Publish, func(entry string) bool {
		if slices.Contains(shared, entry) {
			return false
		}
		stream := heldEntryStream(entry)
		return stream == "" || !slices.Contains(streams, stream)
	})
	return withRoleLeaseKeyDeny(WithFlowControlDeny(held), RoleLeaseKeys())
}
