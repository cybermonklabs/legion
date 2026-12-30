package subjectnames

import "github.com/sjawhar/envoy/internal/contracts"

// SessionCopyForm says where Dispatch stores each copy that it addresses to one session: on its own
// per-session form (native.DispatchAgentSubject), or, where it is false, on the session's agent
// subject. One process gives every writer the same value.
//
// The form is under notifications.dispatch., which readers of Dispatch's public events take whole, so
// only a copy known to be about a public project goes on it. Every other copy stays on the session's
// agent subject: one about a private project, one written while its project was private, one of no
// project, and one whose project's visibility could not be read.
type SessionCopyForm bool

// SessionCopy names a copy that Dispatch addresses to one session. The stream stores it on Subject,
// which is also the destination that Dispatch records, and its envelope carries Topic. The copy's
// message id and its order are made of neither name but of OldForm(Subject), the session's agent
// subject, so a copy sent again under another name is stored once.
type SessionCopy struct{ Subject, Topic string }

// Place names a copy that Dispatch addresses to one session through
// contracts.DispatchSessionCopyNames. The project is the event's, never the session's, and public is
// that the copy is known to be about a public project (access.ProjectPrivacy.PublicFor).
// A copy that the form cannot name keeps its agent subject and returns the naming error.
func (on SessionCopyForm) Place(project, session string, public bool) (SessionCopy, error) {
	subject, topic, err := contracts.DispatchSessionCopyNames(on.SendProject(project, public), session)
	return SessionCopy{Subject: subject, Topic: topic}, err
}

// SendProject is the project that Dispatch names to the listener in a send of an event of project
// (listenerwire.SendRequest), which has the listener store the copy where Place does. It is empty for
// every copy that stays on the session's agent subject.
func (on SessionCopyForm) SendProject(project string, public bool) string {
	if !bool(on) || !public {
		return ""
	}
	return project
}
