package outbox

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func dispatchFormSession(subject string) (string, bool) {
	form, ok := contracts.PerSessionFormOf(subject)
	if !ok || form.Kind != contracts.PerSessionFormDispatch {
		return "", false
	}
	return form.Session, true
}

func sessionOfSubject(subject string) (string, bool) {
	if session, ok := dispatchFormSession(subject); ok {
		return session, true
	}
	session, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !ok || session == "" {
		return "", false
	}
	return session, true
}

func recordedKey(subject string) string {
	if key, ok := dispatchFormKey(subject); ok {
		return key
	}
	return subject
}

// recordedSet is a set of subjects held by their recordedKey, so a subject on Dispatch's form of a
// session's copy and that session's own topic are one member.
type recordedSet map[string]struct{}

func recordedSetOf(subjects []string) recordedSet {
	set := make(recordedSet, len(subjects))
	for _, subject := range subjects {
		set.add(subject)
	}
	return set
}

func (s recordedSet) add(subject string) {
	s[recordedKey(subject)] = struct{}{}
}

func (s recordedSet) has(subject string) bool {
	_, ok := s[recordedKey(subject)]
	return ok
}

func dispatchFormKey(subject string) (string, bool) {
	session, ok := dispatchFormSession(subject)
	if !ok {
		return "", false
	}
	return contracts.LegacyAgentSubject(session), true
}
