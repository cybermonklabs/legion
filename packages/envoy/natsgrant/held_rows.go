package natsgrant

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type barrierStore struct {
	name, barrier string
	removal       []string
}

var barrierStores = sync.OnceValue(func() []barrierStore {
	stores := []barrierStore{
		{name: bus.Stream, barrier: bus.NotificationsHoldBarrier},
		{name: native.MailboxStream, barrier: bus.MailboxHoldBarrier},
	}
	for _, bucket := range []string{
		bus.InterestBucket,
		bus.SessionBucket,
		bus.KnownSessionBucket,
		bus.LegionAgentBucket,
		bus.DPoPProofBucket,
		bus.RoleClaimBucket,
		bus.CIStateBucket,
		bus.MergeStateBucket,
		bus.PrivateProjectsBucket,
		bus.RoleLeasesBucket,
		bus.RoleSuccessionBucket,
		native.PresenceBucket,
		bus.WebhookRedeliveryBucket,
		bus.LastSeenBucket,
		bus.RefusalsBucket,
		consumernames.SessionBucket,
		bus.ConsumerRepairsBucket,
		native.MarksBucket,
		native.FanoutBucket,
		topology.FanoutLivenessBucket,
		native.PositionsBucket,
		native.ContextRecordsBucket,
		native.TransfersBucket,
		topology.SenderBudgetBucket,
		bus.ListenerStateBucket,
		legiontasks.Bucket,
	} {
		stream := kvStream + bucket
		removal := []string{jsAPI + "STREAM.PURGE." + stream}
		if topology.DeniesPurge(stream) {
			removal = []string{jsAPI + "STREAM.MSG.GET." + stream, jsAPI + "STREAM.MSG.DELETE." + stream}
		}
		stores = append(stores, barrierStore{name: stream, barrier: kvSubjects + bucket + ".hold.barrier", removal: removal})
	}
	for _, stream := range []string{
		HoldBarrierStream,
		measureStream,
		topology.CIEventsStream,
		topology.CICopiesStream,
		topology.CIReceiptsStream,
		topology.CatchupRequestsStream,
		topology.ControlStream,
		bus.IntakeDeliveriesStream,
		"OBJ_" + bus.IntakeBodiesBucket,
	} {
		stores = append(stores, barrierStore{name: stream})
	}
	return stores
})

func operatorHeldRows() []string {
	var rows []string
	for _, store := range barrierStores() {
		if store.barrier != "" {
			rows = append(append(rows, store.barrier), store.removal...)
		}
	}
	return append(rows,
		native.AgentInputCutSubject,
		jsAPI+"STREAM.MSG.GET."+bus.Stream,
		bus.RoleLeaseAccountsMovedKey,
	)
}

// HoldBarrier is the subject on which the held operator puts the writer hold's barrier on store, a stream
// by its name, with the hold's id as the message: in a bucket the key hold.barrier, the same in every
// hold, and on the notification stream and on the mailbox stream a subject of its own. The sequence of
// its acknowledgement is the store's floor. has is false for every other stream and for the object store,
// which have no such subject: a hold reads such a stream twice at its leader instead. A store that this
// release does not know is an error, never one without a barrier.
//
// Only the held operator's grant names these subjects. It also holds the calls by which the barrier
// leaves a bucket before the hold ends: STREAM.PURGE, for the barrier's key alone, or STREAM.MSG.GET and
// STREAM.MSG.DELETE where the bucket refuses a purge (topology.DeniesPurge). NATS grants a purge for a
// whole stream only, so the caller names the key. On the two streams the barrier ends by its age.
func HoldBarrier(store string) (subject string, has bool, err error) {
	stores := barrierStores()
	i := slices.IndexFunc(stores, func(s barrierStore) bool { return s.name == store })
	if i < 0 {
		return "", false, fmt.Errorf("natsgrant: %q is no store whose hold barrier this release knows", store)
	}
	return stores[i].barrier, stores[i].barrier != "", nil
}

func heldPublishStream(subject string) string {
	if subject == native.AgentInputCutSubject {
		return bus.Stream
	}
	for _, store := range barrierStores() {
		if store.barrier != "" && store.barrier == subject {
			return store.name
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

// OperatorClosedIn is what the operator user of a store account holds on a new hub that is closed
// until its stores have moved in: OperatorHeldIn of streams, the streams the account stores, with the
// create and the update of each. For each of mirrored, the ones among them that a mirror copies, it
// holds the stored-message get, by which a move finds the last message for each consumer, the reads of
// its consumers (MoveReaderRows) and the create, the reset and the delete of every one.
// A session's consumer gets its name while the old hub runs and NATS grants no beginning of a name,
// so these rows name the stream alone. No pull, acknowledgement or pause is among them.
func OperatorClosedIn(streams, mirrored []string) Permissions {
	grant := OperatorHeldIn(streams)
	for _, stream := range streams {
		grant.Publish = union(grant.Publish, []string{jsAPI + "STREAM.CREATE." + stream, jsAPI + "STREAM.UPDATE." + stream})
	}
	grant.Publish = union(grant.Publish, MoveReaderRows(mirrored))
	for _, stream := range mirrored {
		grant.Publish = union(grant.Publish, []string{
			jsAPI + "STREAM.MSG.GET." + stream,
			jsAPI + "CONSUMER.CREATE." + stream + ".>",
			jsAPI + "CONSUMER.RESET." + stream + ".*",
			jsAPI + "CONSUMER.DELETE." + stream + ".*",
		})
	}
	return grant
}

// MoveSourceRows are the rows the held operator's user needs in the account a layout step's move
// takes store, a stream by its name, out of: the store's snapshot, and the acknowledgements of the
// chunks the snapshot sends, which nats-server sends to a deliver subject its requester chooses
// (jetstream_api.go, jsStreamSnapshotRequest). No delete is among them, since a move only reads the
// stores it leaves; Operator(held)'s STREAM.DELETE.*, a row of the writer hold, admits one there.
func MoveSourceRows(store string) []string {
	return []string{
		jsAPI + "STREAM.SNAPSHOT." + store,
		"$JS.SNAPSHOT.ACK." + store + ".>",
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

// MoveReaderRows are the reads of the consumers of each of streams, the streams a mirror copies: the
// stream's info, its consumers' names and list, and each consumer's info. None reads a message.
func MoveReaderRows(streams []string) []string {
	var rows []string
	for _, stream := range streams {
		rows = append(rows,
			jsAPI+"STREAM.INFO."+stream,
			jsAPI+"CONSUMER.NAMES."+stream,
			jsAPI+"CONSUMER.LIST."+stream,
			jsAPI+"CONSUMER.INFO."+stream+".*",
		)
	}
	return rows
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
