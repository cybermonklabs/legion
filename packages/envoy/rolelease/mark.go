package rolelease

// MarkState is what a read of a session's suspend mark found. The zero value is MarkUnknown.
type MarkState string

// The mark states. Unknown is a failed read, or an omission that the leader did not confirm;
// AbsentConfirmed is an absence that it did.
const (
	MarkUnknown         MarkState = ""
	MarkStanding        MarkState = "standing"
	MarkEnded           MarkState = "ended"
	MarkAbsentConfirmed MarkState = "absent_confirmed"
)

// MarkBasis is how the role service came by a mark state. The zero value is MarkUnqualified.
type MarkBasis string

// The mark bases. Fenced meets the conditions of a fenced read for a decision that takes no role.
// DecisionFence also comes from a fence that the decision's own invocation took, so it covers each
// mark write acknowledged before that invocation began. Neither follows from sequence numbers
// compared after the read.
const (
	MarkUnqualified   MarkBasis = ""
	MarkFenced        MarkBasis = "fenced"
	MarkDecisionFence MarkBasis = "decision_fence"
)

// MarkEvidence is the suspend mark of a role's holder as the role service read it: the holder
// session whose mark it read, what it found and on what basis. The decisions take it as asserted
// and check only that it names their holder and that its basis suffices: evidence that does not
// counts as unknown, which grants, removes and refuses nothing.
type MarkEvidence struct {
	Session string
	State   MarkState
	Basis   MarkBasis
}

func (m MarkEvidence) toSend(holder string) MarkState {
	known := m.State == MarkStanding || m.State == MarkEnded || m.State == MarkAbsentConfirmed
	if !known || m.Session != holder || m.Basis != MarkFenced && m.Basis != MarkDecisionFence {
		return MarkUnknown
	}
	return m.State
}

func (m MarkEvidence) toTakeRole(holder string) MarkState {
	if m.Basis != MarkDecisionFence {
		return MarkUnknown
	}
	return m.toSend(holder)
}

func (s MarkState) clear() bool { return s == MarkEnded || s == MarkAbsentConfirmed }

// ApplicabilityState is whether a holder's projects include a message's project. The zero value is
// ApplicabilityUnknown.
type ApplicabilityState string

// The applicability states.
const (
	ApplicabilityUnknown  ApplicabilityState = ""
	ApplicabilityIncluded ApplicabilityState = "included"
	ApplicabilityExcluded ApplicabilityState = "excluded"
)

// MarkApplicability is the verified answer to whether the holder's suspend mark covers a message's
// project, for one holder session and one project. An answer for another session or project counts
// as unknown. It names the holder's projects, never the sender's.
type MarkApplicability struct {
	Session string
	Project string
	State   ApplicabilityState
}

func (a MarkApplicability) of(holder, project string) ApplicabilityState {
	if a.Session != holder || a.Project != project {
		return ApplicabilityUnknown
	}
	return a.State
}

// Withheld is what an unavailable answer waits for.
type Withheld string

// The withheld admissions: a daemon's send to a lapsed holder whose suspend mark is unknown, and
// one to a marked holder whose projects are.
const (
	WithheldMark          Withheld = "mark_evidence"
	WithheldApplicability Withheld = "mark_applicability"
)

// What a withheld change of a role's holder waits for: a read of the former holder's suspend record; that
// record made again, since the lease's pair is above the record's; a newer read of the lease, since the
// record's pair is above the lease's; the links that the lease already owes; and a read of whether the
// role's project is private. All but WithheldOwedLinks end with a new attempt. That one ends only once the
// succession bucket takes links again, so the role service logs it with the role.
const (
	WithheldSuspendRecord Withheld = "suspend_record"
	WithheldSuspendRemake Withheld = "suspend_remake"
	WithheldLeaseBehind   Withheld = "lease_behind"
	WithheldOwedLinks     Withheld = "owed_links"
	WithheldRoleProject   Withheld = "role_project"
)

func (in SendAdmissionInput) markedAnswer(lapsed SelectedAnswer) (SelectedAnswer, Withheld) {
	mark := in.Mark.toSend(in.Holder.Session)
	switch {
	case mark.clear():
		return lapsed, ""
	case mark != MarkStanding:
		return SelectedAnswer{}, WithheldMark
	}
	switch in.MarkApplies.of(in.Holder.Session, in.Project) {
	case ApplicabilityIncluded:
		return SelectedAnswer{Outcome: OutcomeStored}, ""
	case ApplicabilityExcluded:
		return lapsed, ""
	}
	return SelectedAnswer{}, WithheldApplicability
}

// StoredForMark reports whether the record is a daemon's send that was stored because the holder's
// suspend mark stood: an own canonical record with an explicit stored answer, which no other daemon
// send gets. An imported record, a legacy action and a record with no selected answer do not show
// why they were stored.
func (r SendRecord) StoredForMark() bool {
	return r.SenderKind == CallerDaemon && r.Caller != nil && r.Anchor == nil && r.Path == PathCanonical && r.Answer != nil && r.Answer.Outcome == OutcomeStored
}
