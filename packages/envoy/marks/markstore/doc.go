// Package markstore reads and writes the store of suspended sessions' marks, the bucket
// envoy_session_marks. Package marks holds the rules on what its values mean.
//
// Every write names the reading that it rests on: the store refuses it once the key has changed, and
// the Store refuses it once the connection has, which a reconnect changes too. After a loss of the store
// each connection from before is closed, so no write reaches a store that its writer has not read.
//
// # Ending a mark
//
// An owner that ends a mark reads the key first, then its own record, and then writes on that reading.
// With the other order a paused process of the owner can end a mark that its successor has set since.
//
// # Following the marks
//
// Fan-out asks Since for each mark written after a number that it keeps itself, so no other process can
// take one from it.
//
// # A value that cannot be read
//
// A server that cannot read one stored value answers as if there were no more, and a reader stops there.
// So a key that did not come is missing only where the leader's list of keys does not hold it: Read, Since
// and MarksOf compare with that list, and a listed key that does not come is unreadable (Value). A first
// write needs this proof too, since the store takes a write at revision 0 also over a value that it cannot
// read.
package markstore
