package outbox

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func recordedKey(subject string) string {
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return subject
	}
	return subjectnames.OldForm(subject)
}

// recordedSet is a set of subjects a copy is done with. A published one counts under its old form
// (reach), so a copy recorded on any form of a session's or a role's name is the copy this
// build would send. A refused one (add) counts under its recordedKey: an agent subject keeps its own
// name, so a refused address never stands for the session its last token names.
type recordedSet map[string]struct{}

func recordedSetOf(published []string) recordedSet {
	set := make(recordedSet, len(published))
	for _, subject := range published {
		set.reach(subject)
	}
	return set
}

func (s recordedSet) reach(published string) {
	s[subjectnames.OldForm(published)] = struct{}{}
}

func (s recordedSet) add(refused string) {
	s[recordedKey(refused)] = struct{}{}
}

func (s recordedSet) has(subject string) bool {
	_, ok := s[recordedKey(subject)]
	return ok
}

// refusedAgentSubject is true of an agent subject the stack refuses to publish on: a session under a
// project or under NoProject, on which no build publishes a session's copy, and a session id that is
// no literal token. A fallback copy recorded on one is settled unsent.
func refusedAgentSubject(subject string) bool {
	if !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return false
	}
	session, ok := subjectnames.AgentSession(subject)
	return !ok || subjectnames.OldForm(subject) != subject || !native.ValidSubjectToken(session)
}
