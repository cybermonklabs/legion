// Package markstore reads and writes the store of suspended sessions' marks, the bucket
// envoy_session_marks. Package marks holds the rules on what its values mean.
//
// Store is for a program that may read the store at its leader, as fan-out, the role service and an
// operator. Owner is for a runtime that sets marks, and may read its own keys alone.
//
// Every write names the reading or the look that it rests on: the store refuses it once the key has
// changed, and this package once the connection has, which a reconnect changes too. After a loss of the store
// each connection from before is closed. One moment stays open: a process that stands still between this
// check and its write, until the store is made again, writes into the new store on its next connection
// where the key has the same number there. The owner's next pass then writes the mark again. A connection
// that never comes back by itself (nats.NoReconnect) does not have this moment.
//
// # One pass of an owner
//
// An owner makes a pass when it starts and every 30 seconds, and judges what its reader brings in between
// (Changes) in the same way:
//
//  1. It asks which store this is (Owner.Store). Where its record names another one, it has lost its marks:
//     it writes each again under a new id, ends every other one under its name, writes the complete key
//     (SetComplete) and then the store's identity into its record. Each of these agents is started.
//  2. It looks at the complete key, and writes it again where it does not name the store.
//  3. It reads all its marks from the first one (Restart, then Changes), which finds those that no record
//     expects.
//  4. It looks at the mark and at both answers of each agent that does not run.
//
// It looks at a key first, then reads its own record, and then does what marks.Agent says about the two. With
// the other order a paused process of the owner can end a mark that its successor has set since.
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
// write of a Store needs this proof too, since a store that cannot open the file of a value takes a write at
// revision 0 over it.
//
// An owner may not ask for that list, so a look never proves that a key is missing. The record tells the
// owner what the key should hold. It writes on what it found, and the store refuses the write over a
// damaged value.
package markstore
