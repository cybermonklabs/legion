package natsgrant

import "slices"

// HoldCensusInbox is the inbox prefix (nats.CustomInboxPrefix) of the hold's census reader, the one
// subscribe of its grant (HoldCensus). It sits under ReplyRoot.
const HoldCensusInbox = ReplyRoot + "._hold_census"

const serverRequests = systemAccountPrefix + ".REQ.SERVER."

// The requests of the hold's census: every server's connections (CONNZ), accounts (ACCOUNTZ) and
// JetStream state (JSZ), each sent to every server at once, and the kick of one connection from one
// server, which names that server in place of PING.
const (
	HoldCensusConnz    = serverRequests + "PING.CONNZ"
	HoldCensusAccountz = serverRequests + "PING.ACCOUNTZ"
	HoldCensusJsz      = serverRequests + "PING.JSZ"
	HoldCensusKick     = serverRequests + "*.KICK"
)

// HoldCensus is the grant of the hold's census user, which the auth service admits into the
// system account only while the hold row reads held: publish of the three PING requests and the
// KICK, and subscribe of its own inbox alone. It, ConnectionCut and RoleMoveCensus are the grants of this
// package that name a system subject (NamesSystemSubject) other than LoginSubject. It names no other than these
// four, so the census user reads every server's connections, accounts and JetStream state and kicks a
// connection, and reads no other system request or event.
func HoldCensus() Permissions {
	return built(Permissions{
		Publish:   []string{HoldCensusConnz, HoldCensusAccountz, HoldCensusJsz, HoldCensusKick},
		Subscribe: []string{HoldCensusInbox + ".>"},
	})
}

// IsHoldCensus reports whether p is exactly HoldCensus: the same publish and subscribe lists, in
// order, and no deny. A grant with a subject added, dropped or moved is not the census's, so a
// check that admits the census's system subjects admits no other grant by them.
func IsHoldCensus(p Permissions) bool { return isExactly(p, HoldCensus()) }

func isExactly(p, want Permissions) bool {
	return slices.Equal(p.Publish, want.Publish) && slices.Equal(p.Subscribe, want.Subscribe) &&
		len(p.PublishDeny) == 0 && len(p.SubscribeDeny) == 0
}
