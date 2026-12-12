// Package positions holds the writes of a session's positions in the envoy_session_positions
// bucket: the legacy path's under <sid>.legacy and each native context's under <sid>.<ctx>, each
// key built and each value encoded by listenerwire/native, so the writers and every reader share
// one codec.
//
// A write takes the position record alone: no parameter takes a role receipt or a client's resume
// hint, neither of which moves a session's position. Where the caller read the key first, as the
// move tool reads <sid>.legacy, it writes or deletes by compare-and-set on the revision it read,
// and a key that moved since answers an error for which errors.Is(err,
// jetstream.ErrKeyRevisionMismatch) holds. The package creates no bucket: the provisioning table
// owns the bucket and its settings, and the caller opens it.
package positions
