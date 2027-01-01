package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func operatorHeldRows() []string {
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
	return []string{
		bus.NotificationsHoldBarrier,
		bus.MailboxHoldBarrier,
		bus.RoleMailboxHoldBarrier,
		native.AgentInputCutSubject,
		bus.RoleLeaseAccountsMovedKey,
=======
	rows := append([]string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}, RoleMailBarriers()...)
	for n := range topology.RoleMailStreams {
		rows = append(rows, jsAPI+"STREAM.PURGE."+n.Name())
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
	}
	return append(rows,
		native.AgentInputCutSubject,
		jsAPI+"STREAM.MSG.GET."+bus.Stream,
		bus.RoleLeaseAccountsMovedKey,
	)
}

// RoleMailBarriers is the barrier of each stream of role mail, which the held operator alone publishes.
func RoleMailBarriers() []string {
	var barriers []string
	for n := range topology.RoleMailStreams {
		barriers = append(barriers, n.HoldBarrier())
	}
	return barriers
}

func heldPublishStream(subject string) string {
	switch subject {
	case bus.NotificationsHoldBarrier, native.AgentInputCutSubject:
		return bus.Stream
	case bus.MailboxHoldBarrier:
		return native.MailboxStream
	}
	for n := range topology.RoleMailStreams {
		if subject == n.HoldBarrier() {
			return n.Name()
		}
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
	case strings.HasPrefix(entry, jsAPI+"STREAM.MSG."), strings.HasPrefix(entry, jsAPI+"STREAM.LEADER."), strings.HasPrefix(entry, jsAPI+"CONSUMER.MSG."):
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
// Operator(held) names, it is Operator(held) without CatchupOperatorCalls, which the read service
// answers in none of these accounts. An entry that names a stream of another account is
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

// OperatorReleasedIn is the grant of an operator user of a store account on the servers of natslayout's
// StepNative, which have no hold, for the streams the account stores: the state of each and of its consumers,
// and the delete of each that is the role service's (RoleServiceStores). No call of it reads a message.
func OperatorReleasedIn(streams []string) Permissions {
	publish := []string{jsAPI + "INFO"}
	for _, stream := range streams {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream, jsAPI+"CONSUMER.LIST."+stream, jsAPI+"CONSUMER.INFO."+stream+".*")
		if slices.Contains(RoleServiceStores(), stream) {
			publish = append(publish, jsAPI+"STREAM.DELETE."+stream)
		}
	}
	return operatorGrant(OperatorPhaseReleased, publish)
}

// MoveSourceRows are the rows the held operator's user needs in the account a layout step's move
// takes store, a stream by its name, out of: the store's snapshot, the acknowledgements of the
// chunks the snapshot sends, which nats-server sends to a deliver subject its requester chooses
// (jetstream_api.go, jsStreamSnapshotRequest), and the store's delete once it sits elsewhere. They
// go beside the account's own held rows (OperatorHeldIn), whose STREAM.DELETE.* already reaches
// only that account's streams.
func MoveSourceRows(store string) []string {
	return []string{
		jsAPI + "STREAM.SNAPSHOT." + store,
		"$JS.SNAPSHOT.ACK." + store + ".>",
		jsAPI + "STREAM.DELETE." + store,
	}
}

// MoveDestinationRows are the rows the held operator's user needs in the account a layout step's
// move brings store into: the store's restore, the chunks the restore takes, and the store's
// delete, for a restore that must start again.
func MoveDestinationRows(store string) []string {
	return []string{
		jsAPI + "STREAM.RESTORE." + store,
		"$JS.SNAPSHOT.RESTORE." + store + ".*",
		jsAPI + "STREAM.DELETE." + store,
	}
}

// GlobalSourceMoveRows are the source rows (MoveSourceRows) of stores, the stores a step moves
// out of the global account, each once, less every entry Operator(held) already holds: the
// additions the operator's user service, which sits in the global account with no step, holds
// under a hold beside Operator(held), since no declared account holds that account's side of the
// move.
func GlobalSourceMoveRows(stores []string) []string {
	held := operatorHeld()
	var rows []string
	for _, store := range stores {
		for _, row := range MoveSourceRows(store) {
			if !slices.Contains(held, row) && !slices.Contains(rows, row) {
				rows = append(rows, row)
			}
		}
	}
	return rows
}
