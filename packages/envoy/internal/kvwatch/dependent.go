package kvwatch

// Dependent is a Cache whose entries can need other keys of the bucket. Before applying the
// leader's answers at the end of a read, the watcher asks which keys each entry needs the cache to
// hold first and does not hold now. Needs returns a cursor that names one needed key per call,
// or nil when none is needed; more false ends it. Both Needs and its cursor run with the same hook
// locking as Cache's methods. A cursor must release every cache lock before it returns.
//
// The watcher pulls at most unmarkedReads keys from a cursor before it reads them from the stream's
// leader, resolves the needs of what it reads too, and applies every answer in stream sequence
// order. A needed key the leader holds no record of stops the cursor, and the entry is read again
// as kvchunk.Read reads a record whose chunk it could not find: the same revision is applied as it
// is (damaged), another revision is resolved in its place up to RewrittenReadAttempts, and past
// that the read fails without applying anything. A cursor must not allocate or enumerate in advance
// by an entry's unverified claim of its needs.
type Dependent interface {
	Needs(entry Entry) func() (key string, more bool)
}
