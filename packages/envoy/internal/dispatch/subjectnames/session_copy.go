package subjectnames

import (
	"cmp"

	"github.com/sjawhar/envoy/internal/contracts"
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

// Place names a copy that Dispatch addresses to one session through
// contracts.DispatchSessionCopyNames. With the form on, the project is the event's,
// never the session's, or contracts.NoProject where the event has none.
// A copy that the form cannot name keeps its agent subject and returns the naming error.
func (on SessionCopyForm) Place(project, session string) (SessionCopy, error) {
	named := ""
	if on {
		named = cmp.Or(project, contracts.NoProject)
	}
	subject, topic, err := contracts.DispatchSessionCopyNames(named, session)
	return SessionCopy{Subject: subject, Topic: topic}, err
}
