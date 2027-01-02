package look

// Owed is the number from which a session is owed its mail, for a position seq that was stored under the
// log identity of. Under the present identity that is seq. A number of an earlier one can name another
// message now, so it counts only within Bound and at or below resume, the number from which the slice
// chose to go on when the present identity began, and resume stands in for a higher one. Of an identity
// that this one does not name, as after two recoveries, no number is known: the mail from before resume
// can be owed too, so the session is owed the log from its first message.
func (a Ancestry) Owed(of string, seq, resume uint64) uint64 {
	id, complete := ParseIdentity(of)
	through, known := a.Bound(id)
	switch {
	case !complete || !known:
		return 1
	case id != a.Now && seq > min(through, resume):
		return resume
	}
	return seq
}
