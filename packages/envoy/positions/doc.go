// Package positions holds the writes of a session's positions in the envoy_session_positions
// bucket: the legacy path's under <sid>.legacy and each native context's under <sid>.<ctx>, each
// key built and each value encoded by listenerwire/native, so the writers and every reader share
// one codec.
//
// Each write takes a NATS connection and publishes to its key's subject alone,
// $KV.envoy_session_positions.<key>, as a request (internal/kvpublish): it opens no bucket handle
// and sends no $JS.API subject, so a native session's account, which has no JetStream and imports
// the bucket's key subjects as a service, writes its own positions. A write takes the position
// record alone: no parameter takes a role receipt or a client's resume hint, neither of which
// moves a session's position. Where the caller read the key first, as the move tool reads
// <sid>.legacy, it writes or deletes by compare-and-set on the revision it read, and a key that
// moved since answers a *Refused for which errors.Is(err, jetstream.ErrKeyRevisionMismatch) holds,
// never an *Outage. Every other failure is an *Outage, which asking again can clear, or a
// *Refused, which asking again cannot. The package creates no bucket: the provisioning table owns
// the bucket and its settings.
package positions
