//go:build !testhooks

package store

// attemptFaults is empty: the production build arms no conflict fault on an attempt
// (SetConflictFault is the testhooks build's alone).
type attemptFaults struct{}

// hasFault answers false: no fault is armed.
func (*Attempt) hasFault() bool { return false }

// takeFault answers no SQLSTATE: no fault is armed, so no operation is refused by one.
func (*Attempt) takeFault(ConflictPlace, int, string) string { return "" }
