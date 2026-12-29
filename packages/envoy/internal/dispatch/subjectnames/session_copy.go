package subjectnames

import (
	"cmp"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// SessionCopyForm says where Dispatch stores each copy that it addresses to one session: on its own
// per-session form (native.DispatchAgentSubject), or, where it is false, on the session's agent
// subject. One process gives every writer the same value.
type SessionCopyForm bool

// SessionCopy names a copy that Dispatch addresses to one session. The stream stores it on Subject,
// which is also the destination that Dispatch records, and its envelope carries Topic. The copy's
// message id and its order are made of neither name but of OldForm(Subject), the session's agent
// subject, so a copy sent again under another name is stored once.
type SessionCopy struct{ Subject, Topic string }

// Place is the one choice of the names of a copy that Dispatch addresses to one session: with the
// form, that of the event's project, never the session's, or of contracts.NoProject where the event
// has none. A copy that the form cannot name stays on the session's agent subject, and the error
// says what it cannot name.
func (on SessionCopyForm) Place(project, session string) (SessionCopy, error) {
	agent := contracts.LegacyAgentSubject(session)
	if !on {
		return SessionCopy{Subject: agent, Topic: agent}, nil
	}
	project = on.SendProject(project)
	form, err := native.DispatchAgentSubject(project, session)
	if err != nil {
		return SessionCopy{Subject: agent, Topic: agent}, err
	}
	return SessionCopy{Subject: form, Topic: contracts.AgentSubject(project, session)}, nil
}

// SendProject is the project that Dispatch names to the listener in a send of an event of project
// (listenerwire.SendRequest), which has the listener store the copy where Place does: with the form
// it is never empty, and without it always.
func (on SessionCopyForm) SendProject(project string) string {
	if !on {
		return ""
	}
	return cmp.Or(project, contracts.NoProject)
}
