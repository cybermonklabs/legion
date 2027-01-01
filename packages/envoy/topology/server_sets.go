package topology

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ServerSet is one of the two sets of NATS servers between which a deployment can divide Envoy's streams.
type ServerSet int

const (
	// LogServers hold the log and the stores of the programs that read or write it.
	LogServers ServerSet = iota + 1
	// NativeServers hold the mail and the records of the sessions on the native path, and those of their roles.
	NativeServers
)

// NativeStreams are the streams that stand on NativeServers in a deployment with two sets. No other list says so.
func NativeStreams() []string {
	return []string{
		native.MailboxStream,
		"ENVOY_ROLE_MAILBOXES_0",
		"ENVOY_ROLE_MAILBOXES_1",
		"ENVOY_ROLE_MAILBOXES_2",
		"ENVOY_ROLE_MAILBOXES_3",
		"KV_envoy_role_leases",
		"KV_envoy_role_succession",
		"KV_" + native.FanoutBucket,
		"KV_" + FanoutLivenessBucket,
		"KV_" + SessionRecordsBucket,
		"KV_envoy_role_outcomes",
	}
}

// ServersOf says on which servers a stream stands in a deployment with two sets. A stream that neither it nor
// NativeStreams names is an error, and its caller must not assume a side.
func ServersOf(stream string) (ServerSet, error) {
	if slices.Contains(NativeStreams(), stream) {
		return NativeServers, nil
	}
	switch stream {
	case consumernames.NotificationStream,
		CICopiesStream,
		CIEventsStream,
		CIReceiptsStream,
		IntakeDeliveriesStream,
		MeasureStream,
		"ENVOY_KEPT_NOTICES",
		"KV_" + ListenerStateBucket,
		"KV_" + MergeStateBucket,
		"KV_" + PresenceBucket,
		"KV_" + PrivacyAnswerBucket,
		"KV_" + PrivateProjectsBucket,
		"KV_" + WebhookHandledBucket,
		"KV_" + WebhookRedeliveryBucket,
		"KV_" + legiontasks.Bucket,
		"KV_" + native.TransfersBucket,
		"KV_envoy_role_groups",
		"KV_envoy_role_groups_copy",
		"OBJ_" + IntakeBodiesBucket:
		return LogServers, nil
	}
	return 0, fmt.Errorf("topology: no set of servers is named for the stream %q", stream)
}
