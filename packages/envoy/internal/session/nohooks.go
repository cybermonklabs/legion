//go:build !testhooks

package session

// storedByWriterSeam is empty: the production build installs no override of StoredByWriter's
// leader read (SetStoredByWriterSeamForTest is the testhooks build's alone).
type storedByWriterSeam struct{}

// lookup finds no override: the zero entry, not written, no error, and false, so StoredByWriter
// and readForClear answer the leader read.
func (*storedByWriterSeam) lookup(string) (entry SessionEntry, written bool, err error, ok bool) {
	return SessionEntry{}, false, nil, false
}
