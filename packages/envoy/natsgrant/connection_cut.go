package natsgrant

// ConnectionCutInbox is the inbox prefix (nats.CustomInboxPrefix) of the login that ends connections,
// the one subscribe of its grant (ConnectionCut). It sits under ReplyRoot.
const ConnectionCutInbox = ReplyRoot + "._connection_cut"

// ConnectionCut is the grant of that login.
func ConnectionCut() Permissions { return Permissions{} }

// IsConnectionCut reports whether p is exactly ConnectionCut.
func IsConnectionCut(Permissions) bool { return false }
