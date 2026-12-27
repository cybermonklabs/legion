package natsgrant

import "slices"

// HoldCensusInbox is the inbox prefix (nats.CustomInboxPrefix) of the hold's census reader, the one
// subscribe of its grant (HoldCensus). It sits under ReplyRoot.
const HoldCensusInbox = ReplyRoot + "._hold_census"

// serverRequests begins every request nats-server answers about itself.
const serverRequests = systemAccountPrefix + ".REQ.SERVER."

// The requests of the hold's census: every server's connections (CONNZ) and accounts (ACCOUNTZ),
// each sent to every server at once, and the kick of one connection from one server, which names
// that server in place of PING.
const (
	HoldCensusConnz    = serverRequests + "PING.CONNZ"
	HoldCensusAccountz = serverRequests + "PING.ACCOUNTZ"
	HoldCensusKick     = serverRequests + "*.KICK"
)

// HoldCensus is the grant of the hold's census user, which the auth service admits into the
// system account only while the hold row reads held: publish of the two PING requests and the
// KICK, and subscribe of its own inbox alone. It is the one grant of this package that names a
// system subject (NamesSystemSubject) other than LoginSubject; it names no other than these three, so
// the census reads every server's connections and accounts and kicks a connection, and reads no
// other system request or event.
func HoldCensus() Permissions {
	return built(Permissions{
		Publish:   []string{HoldCensusConnz, HoldCensusAccountz, HoldCensusKick},
		Subscribe: []string{HoldCensusInbox + ".>"},
	})
}

// IsHoldCensus reports whether p is exactly HoldCensus: the same publish and subscribe lists, in
// order, and no deny. A grant with a subject added, dropped or moved is not the census's, so a
// check that admits the census's system subjects admits no other grant by them.
func IsHoldCensus(p Permissions) bool {
	census := HoldCensus()
	return slices.Equal(p.Publish, census.Publish) && slices.Equal(p.Subscribe, census.Subscribe) &&
		len(p.PublishDeny) == 0 && len(p.SubscribeDeny) == 0
}
