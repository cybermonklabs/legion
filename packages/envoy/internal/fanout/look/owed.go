package look

// Owed is the number from which a session is owed its mail, for a position seq that was stored under the
// log identity of, which has to be one that this one names. Under the present identity that is seq. A number
// of an earlier one can name another message now, so it counts only within Bound and at or below resume, the
// number from which the slice chose to go on when the present identity began, and resume stands in for a
// higher one.
func (a Ancestry) Owed(of string, seq, resume uint64) uint64 {
	id, _ := ParseIdentity(of)
	if through, _ := a.Bound(id); id != a.Now && seq > min(through, resume) {
		return resume
	}
	return seq
}
