package natsgrant

// ConnectionCutInbox is the inbox prefix (nats.CustomInboxPrefix) of the login that ends the hub's
// connections, the one subscribe of its grant (ConnectionCut). It sits under ReplyRoot.
const ConnectionCutInbox = ReplyRoot + "._connection_cut"

// ConnectionCut is the grant of the login by which the auth service ends connections whose right has
// ended: publish of the request for every server's connections and of the KICK of one connection from
// one server, and subscribe of its own inbox alone. The auth service places it in the system account.
func ConnectionCut() Permissions {
	return built(Permissions{
		Publish:   []string{HoldCensusConnz, HoldCensusKick},
		Subscribe: []string{ConnectionCutInbox + ".>"},
	})
}

// IsConnectionCut reports whether p is exactly ConnectionCut, as IsHoldCensus does for the census's grant.
func IsConnectionCut(p Permissions) bool { return isExactly(p, ConnectionCut()) }
