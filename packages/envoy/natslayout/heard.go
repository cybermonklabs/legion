package natslayout

import (
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func storesHeardWithTheNotifications() []string {
	deliveries, bodies, _ := intakeStores()
	held := []string{
		bus.Stream, topology.MeasureStream, topology.CIEventsStream, topology.CICopiesStream, topology.CIReceiptsStream,
		deliveries, bodies,
	}
	for _, bucket := range []string{
		bus.InterestBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.LegionAgentBucket, bus.DPoPProofBucket,
		bus.RoleClaimBucket, bus.CIStateBucket, bus.MergeStateBucket, bus.PrivateProjectsBucket,
		bus.WebhookRedeliveryBucket, bus.ListenerStateBucket, legiontasks.Bucket, bus.LastSeenBucket,
		bus.PrivacyAnswerBucket, native.PresenceBucket,
	} {
		held = append(held, kvStream+bucket)
	}
	return held
}

// AccountOfStore is the account whose word (AccountWord) a reader of stream takes its messages
// under. The server that holds stream delivers to a reader in another account over the crossing of
// that word alone, so a reader under another word hears nothing and is told nothing. A stream that
// no row declares is an error.
func AccountOfStore(stream string) (string, error) {
	if slices.Contains(storesHeardWithTheNotifications(), stream) {
		return JetStreamAccount, nil
	}
	for _, st := range stores() {
		if st.stream == stream {
			return st.containment, nil
		}
	}
	return "", fmt.Errorf("natslayout: %q is no declared store, so no account's word names its readers' replies", stream)
}

// SharedReplies is the reply prefix, without its last dot, of a reader of stream whose grant
// subscribes to all of _INBOX.: Dispatch and a host's listener.
func SharedReplies(stream string) (string, error) {
	account, err := AccountOfStore(stream)
	if err != nil {
		return "", err
	}
	return nats.InboxPrefix + AccountWord(account), nil
}

// ListenerReplies answers, for a stream, the reply prefix, without its last dot, of a reader of it
// on a connection of the listener that serves machineID.
func ListenerReplies(machineID string) func(stream string) (string, error) {
	return func(stream string) (string, error) {
		account, err := AccountOfStore(stream)
		if err != nil {
			return "", err
		}
		return natsgrant.ListenerAccountReplyPrefix(machineID, AccountWord(account)), nil
	}
}
