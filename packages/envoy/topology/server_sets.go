package topology

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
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

// The sets of servers that one command or one hub is for: one of the two, or both as one.
const (
	TodaySet  = "today"
	NativeSet = "native"
	OneSet    = "one"
)

// IsSet reports whether set is one of these names.
func IsSet(set string) bool { return slices.Contains([]string{TodaySet, NativeSet, OneSet}, set) }

// SetHolds reports whether stream stands on the servers of set.
func SetHolds(set, stream string) (bool, error) {
	if set == OneSet {
		return true, nil
	}
	servers, err := ServersOf(stream)
	return (servers == NativeServers) == (set == NativeSet), err
}

// ServersOf says on which servers a stream stands in a deployment with two sets. It is the one place that says so.
// A stream that it doesn't name is an error, and its caller must not assume a side.
func ServersOf(stream string) (ServerSet, error) {
	switch stream {
	case native.MailboxStream,
		"KV_" + native.FanoutBucket,
		"KV_" + FanoutLivenessBucket,
		"KV_" + SessionRecordsBucket,
		"KV_envoy_role_leases",
		"KV_envoy_role_outcomes",
		"KV_envoy_role_succession",
		"ENVOY_ROLE_MAILBOXES_0",
		"ENVOY_ROLE_MAILBOXES_1",
		"ENVOY_ROLE_MAILBOXES_2",
		"ENVOY_ROLE_MAILBOXES_3":
		return NativeServers, nil
	case Stream,
		CICopiesStream,
		CIEventsStream,
		CIReceiptsStream,
		IntakeDeliveriesStream,
		MeasureStream,
		cievidence.RevisionsStream,
		"KV_" + CIEvidenceBucket,
		"KV_" + CIStateBucket,
		"KV_" + InterestBucket,
		"KV_" + KnownSessionBucket,
		"KV_" + LastSeenBucket,
		"ENVOY_KEPT_NOTICES",
		"KV_" + ListenerStateBucket,
		"KV_" + MergeStateBucket,
		"KV_" + PresenceBucket,
		"KV_" + PrivateProjectsBucket,
		"KV_" + RoleClaimBucket,
		"KV_" + SessionConsumersBucket,
		"KV_" + SessionBucket,
		"KV_" + DPoPProofBucket,
		"KV_" + LegionAgentBucket,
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
