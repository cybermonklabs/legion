package rolelease

// GuardOutcome is what a decision whose write expects an empty subject concludes from the answer of
// the guard of such writes. The role service's adapters run the guard and give its answer to the
// core as Bucket.Absent's answer, with ErrUnreadableSubject for a subject that the stream's leader
// lists but cannot read.
type GuardOutcome string

// The guard outcomes. Only GuardEmpty lets a write that expects an empty subject go ahead.
// GuardStored sends the decision to read the stored value. GuardUnavailable makes the decision
// answer unavailable: it writes nothing and answers no absence, no no_lease and no holder.
const (
	GuardEmpty       GuardOutcome = "empty"
	GuardStored      GuardOutcome = "stored"
	GuardUnavailable GuardOutcome = "unavailable"
)

// DecideGuardAnswer maps the guard's answer, absent and err as Bucket.Absent returns them, to its
// outcome. Every error is GuardUnavailable: the stored but unreadable answer, a request that got no
// answer, a no-responders answer and any other.
func DecideGuardAnswer(absent bool, err error) GuardOutcome {
	switch {
	case err != nil:
		return GuardUnavailable
	case absent:
		return GuardEmpty
	}
	return GuardStored
}
