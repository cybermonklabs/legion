// Package presence holds the operations on the envoy_presence bucket: the one write of a client
// instance's presence (Write), and, for the Legion daemon, the read of a session's presence
// (ReadSession) and the conditional stop of an ended process's presence (StopIf).
//
// Every key and value is listenerwire/native's: PresenceKey names an instance's key and
// EncodePresence writes its value, so the bridge, the client libraries and the daemon read and
// write the same bytes. A reader takes an entry's revision and its age from the entry itself, its
// stream sequence and the time the server stored it, and never from a field of the value, which
// holds no time. ReadSession and StopIf read at the bucket's stream leader, never a copy of it.
//
// Each operation answers a failure as *Outage, which asking again can clear, or as *Refused, which
// asking again cannot. The package creates no bucket: the provisioning table owns the bucket and
// its settings. Write takes a NATS connection and publishes to its key's subject alone
// (internal/kvpublish), so a native session's account, which has no JetStream, can write its own
// presence; it carries no Nats-Msg-Id, since a key-value write takes no publication id, so writing
// a record the key held before is stored again rather than answered as a duplicate. ReadSession
// and StopIf take the caller's JetStream client, and StopIf's delete publishes to its key's subject
// on that client's connection as Write does.
package presence
