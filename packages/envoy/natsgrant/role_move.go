package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// RoleMoveInbox and RoleMoveCensusInbox are the inbox prefixes (nats.CustomInboxPrefix) of the two logins
// of the tool that moves role groups, each the one subscribe of its login's grant.
const (
	RoleMoveInbox       = ReplyRoot + ".role-move.service"
	RoleMoveCensusInbox = ReplyRoot + ".role-move.census"
)

// RoleMove is the grant of the tool that moves a role group between the listener and the role service. It
// reads and writes what a move carries: the groups' records, who holds a role on either side, role mail, and
// the kept role messages in the notification stream with the marks of their lanes. It alone writes the
// cutoffs that keep a late write of the side that stops out of each store. It tells a sender that a message
// ended unread, on the lanes of both sides, since it finishes the ends that the side had begun. Into the
// outcomes of the sends it writes the end of a copy that no server can read, so that nobody gets it later.
//
// It deletes nothing but single copies of role mail. It makes no consumer: it lists with the state of a
// stream, and each read is one that the stream's leader answers. Of the store of who took over from whom it
// gets the state alone, since the secret of the wakes lies there and a stored-message get names no key.
//
// The state of each store of the role service decides whether a move may start: a replica that finds one on
// servers where it does not belong could grant roles from it, and a role would have two holders.
func RoleMove() Permissions {
	var publish []string
	for _, bucket := range []string{
		bus.KnownSessionBucket, bus.PrivateProjectsBucket, consumernames.SessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket,
		bus.RoleClaimBucket, bus.RoleLeasesBucket, bus.RoleOutcomesBucket,
	} {
		publish = append(publish, KVRead(bucket)...)
	}
	for n := range topology.RoleMailStreams {
		publish = append(publish,
			jsAPI+"STREAM.INFO."+n.Name(), jsAPI+"STREAM.MSG.GET."+n.Name(), jsAPI+"STREAM.PURGE."+n.Name(),
			n.Prefix()+"*.*.*", n.Prefix()+contracts.RoleMailboxCutoffs,
		)
	}
	return built(Permissions{
		Publish: slices.Concat(publish, []string{
			jsAPI + "STREAM.INFO." + kvStream + bus.RoleSuccessionBucket,
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + ".*",
			kvSubjects + bus.RoleGroupsBucket + "." + bus.RoleGroupKeys,
			kvSubjects + bus.RoleGroupsCopyBucket + "." + bus.RoleGroupKeys,
			kvSubjects + bus.RoleClaimBucket + ".>",
			kvSubjects + bus.RoleLeasesBucket + ".>",
			kvSubjects + bus.RoleOutcomesBucket + ".>",
			bus.KeptRoleSubjectPrefix + ">",
			bus.KeptCursorPrefix + ">",
			bus.KeptRoleForPrefix + "*.cursor.>",
			bus.KeptTopicPrefix + roleCutoffs,
			bus.KeptExpiredSubjectPrefix + "*",
			bus.KeptExpiredSubjectPrefix + "*.*",
			bus.KeptDaemonPrefix + "*.*",
			bus.KeptDaemonPrefix + "*.*.*",
			bus.RoleNoticeSubjects,
			contracts.AgentTopicPrefix + "*",
			bus.LegionReportSubject("*"),
		}),
		Subscribe: []string{RoleMoveInbox + ".>"},
	})
}

// RoleMoveCensus is the grant of that tool's second login, which reads who is connected, so that no move
// starts while an older listener runs. The auth service places it in the system account, where a right to
// end a connection or to ask one server would reach every account: it asks all servers for their
// connections and nothing else.
func RoleMoveCensus() Permissions {
	return built(Permissions{
		Publish:   []string{HoldCensusConnz},
		Subscribe: []string{RoleMoveCensusInbox + ".>"},
	})
}

// IsRoleMoveCensus reports whether p is exactly RoleMoveCensus, as IsHoldCensus does for the census's grant.
func IsRoleMoveCensus(p Permissions) bool { return isExactly(p, RoleMoveCensus()) }
