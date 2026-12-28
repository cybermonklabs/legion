package outbox

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func sessionOfSubject(subject string) (string, bool) {
	return subjectnames.AgentSession(subject)
}

func recordedKey(subject string) string {
	if refusedAgentSubject(subject) {
		return subject
	}
	return subjectnames.OldForm(subject)
}

func refusedAgentSubject(subject string) bool {
	if !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return false
	}
	session, ok := subjectnames.AgentSession(subject)
	return !ok || subjectnames.OldForm(subject) != subject || !native.ValidSubjectToken(session)
}

// recordedSet is a set of subjects a copy is done with. A published one counts under its old form
// (recordedSetOf), so a copy recorded on any form of a session's or a role's name is the copy this
// build would send. A refused one (add) counts under its recordedKey: an agent subject the outbox
// refuses to send to keeps its own name, and never stands for the session its last token names.
type recordedSet map[string]struct{}

func recordedSetOf(published []string) recordedSet {
	set := make(recordedSet, len(published))
	for _, subject := range published {
		set[subjectnames.OldForm(subject)] = struct{}{}
	}
	return set
}

func (s recordedSet) add(refused string) {
	s[recordedKey(refused)] = struct{}{}
}

func (s recordedSet) has(subject string) bool {
	_, ok := s[recordedKey(subject)]
	return ok
}
