package outbox

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func recordedKey(subject string) string {
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return subject
	}
	return subjectnames.OldForm(subject)
}

// recordedSet is a set of subjects a copy is done with. A published one counts under its old form
// (recordedSetOf), so a copy recorded on any form of a session's or a role's name is the copy this
// build would send. A private issue event's one copy counts as both copies of a public one, since
// each follower of either has it, and a private record's copy as the public record's. A refused one
// (add) counts under its recordedKey: an agent subject keeps its own name, so a refused address never
// stands for the session its last token names.
type recordedSet map[string]struct{}

func recordedSetOf(published []string) recordedSet {
	set := make(recordedSet, len(published))
	for _, subject := range published {
		set[subjectnames.OldForm(subject)] = struct{}{}
		if _, issue, kind, private := contracts.PrivateDispatchIssueSubjectParts(subject); private {
			set[contracts.LegacyDispatchIssueSubject(issue, kind)] = struct{}{}
		}
		if _, _, _, record := contracts.DispatchRecordSubjectParts(subject); record {
			set[contracts.PublicForm(subject)] = struct{}{}
		}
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
