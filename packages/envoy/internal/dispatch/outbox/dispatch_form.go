package outbox

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func sessionOfSubject(subject string) (string, bool) {
	return subjectnames.AgentSession(subject)
}

func recordedKey(subject string) string {
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return subject
	}
	return subjectnames.OldForm(subject)
}

// recordedSet is a set of subjects a copy is done with. A published one counts under its old form
// (recordedSetOf), so a copy recorded on any form of a session's or a role's name is the copy this
// build would send. A refused one (add) counts under its recordedKey: an agent subject keeps its own
// name, so a refused address never stands for the session its last token names.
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
