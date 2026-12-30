package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func operatorHeldRows() []string {
	return []string{
		bus.NotificationsHoldBarrier,
		bus.MailboxHoldBarrier,
		native.AgentInputCutSubject,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
		bus.RoleLeaseAccountsMovedKey,
	}
}

func heldPublishStream(subject string) string {
	switch subject {
	case bus.NotificationsHoldBarrier, native.AgentInputCutSubject:
		return bus.Stream
	case bus.MailboxHoldBarrier:
		return native.MailboxStream
	}
	return ""
}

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
	if tokens[at] == HoldBarrierStream {
		return bus.Stream
	}
	return tokens[at]
}

// OperatorHeldIn is the part of Operator(held) that an operator user of a store account holds, for
// the streams the account stores: each entry that names one of streams (heldEntryStream), and each
// entry that names no stream (operatorHeldShared), in Operator(held)'s order. Given every stream
// Operator(held) names, it is Operator(held). An entry that names a stream of another account is
// never in it. The barrier stream is no declared store, since a hold makes it and deletes it: its
// create and delete sit with the account of the notification stream. It keeps Operator(held)'s
// denies and applies the role-lease rule with its held-row exception for every key itself
// (withRoleLeaseKeyDeny), as operatorGrant does under a hold.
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
