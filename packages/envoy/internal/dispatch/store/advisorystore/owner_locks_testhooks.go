//go:build testhooks

package advisorystore

// OwnerLocks takes the owner locks of keys (store.Owner.LockKey), of one or several kinds, in one
// statement in mode: each key is timed, held and recorded as its own kind's row.
func OwnerLocks(mode Mode, keys []string) Take {
	t := take(&OwnerIssue, mode, Transaction, "", OwnerLockNamespace, keys)
	t.keys, t.owners = keys, true
	return t
}
