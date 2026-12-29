// Package markstore reads and writes the store of suspended sessions' marks, the bucket
// envoy_session_marks. Package marks holds the rules on what its values mean.
//
// Store is for a program that may read the store at its leader, as fan-out, the role service and an
// operator. Owner is for a runtime that sets marks, and may read its own keys alone. Package markowner is the
// loop over it.
//
// Every write names the reading or the look that it rests on: the store refuses it once the key has
// changed, and this package once the connection has, which a reconnect changes too. After a loss of the store
// each connection from before is closed. For a Store one moment stays open: a process that stands still between this
// check and its write writes on its next connection, where the key has the same number then. A Store writes over marks
// that are there and over the complete key alone, so that is the case only in a store that was made again, and the
// owner's next pass writes the mark again. An Owner also writes where no mark is, so its connections never come back
// (Connect).
//
// # Following the marks
//
// Fan-out asks Since for each mark written after a number that it keeps itself, so no other process can
// take one from it.
//
// # A value that cannot be read
//
// A server that cannot read one stored value answers a request as if there were no more. A standing reader leaves that
// value out, and stops before a block of the store that its server cannot open.
// So a key that did not come is missing only where the leader's list of keys does not hold it: Read, Since
// and MarksOf compare with that list, and a listed key that does not come is unreadable (Value). A first
// write of a Store needs this proof too, since a store that cannot open the file of a value takes a write at
// revision 0 over it.
//
// An owner may not ask for that list, so a look never proves that a key is missing. The record tells the
// owner what the key should hold. It writes on what it found, and the store refuses the write over a
// damaged value.
package markstore
