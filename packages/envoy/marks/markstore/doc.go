// Package markstore reads and writes the store of suspended sessions' marks, the bucket
// envoy_session_marks. Package marks holds the rules on what its values mean.
//
// Every write names the reading that it rests on: the store refuses it once the key has changed, and
// the Store refuses it once the connection has. After a loss of the store each connection from before
// is closed, so no write reaches a store that its writer has not read.
//
// # Ending a mark
//
// An owner that ends a mark reads the key first, then its own record, and then writes on that reading.
// With the other order a paused process of the owner can end a mark that its successor has set since.
//
// # Following the marks
//
// Fan-out asks Since for each mark written after a number that it keeps itself, so no other process can
// take one from it. An owner may read its own keys alone, and reads them through a fixed reader that the
// former process of the owner can still pull from: it reads all of them again in each pass (Owner).
//
// # A value that cannot be read
//
// A server that cannot read one stored value answers as if there were no more, and a reader stops there.
// So neither form takes a key that it did not get for a missing one: Since compares with the leader's
// list of keys, and Owner with the number of keys that its reader counts, before it asks for each missing
// one by itself. A first write needs that proof, since the store takes a write at revision 0 also over a
// value that it cannot read. An owner freezes no agent while OwnMarks.Unread is not 0, writes on no key that is
// unknown, and starts the agent behind it.
package markstore
