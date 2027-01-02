package natsgrant

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

// RoleMoveInbox and RoleMoveCensusInbox are the inbox prefixes (nats.CustomInboxPrefix) of the two logins
// of the tool that moves role groups, each the one subscribe of its login's grant.
const (
	RoleMoveInbox       = ReplyRoot + ".role-move.service"
	RoleMoveCensusInbox = ReplyRoot + ".role-move.census"
)

// RoleMove is the grant of the tool that moves a role group between the listener and the role service. It
// asks for the state of the streams that decide whether a move may start: the known sessions, and each
// store of the role service that belongs on the new servers. A replica that finds one of those on today's
// servers could grant roles from it, and a role would have two holders.
func RoleMove() Permissions {
	var publish []string
	for _, bucket := range []string{bus.KnownSessionBucket, bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket} {
		publish = append(publish, jsAPI+"STREAM.INFO."+kvStream+bucket)
	}
	for n := range topology.RoleMailStreams {
		publish = append(publish, jsAPI+"STREAM.INFO."+n.Name())
	}
	return built(Permissions{Publish: publish, Subscribe: []string{RoleMoveInbox + ".>"}})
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
