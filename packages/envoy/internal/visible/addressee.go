package visible

import "github.com/sjawhar/envoy/internal/contracts"

// Addressee returns the session that a message on subject is for: the one that an agent subject or a
// per-session form names, and for the topic of a subagent the session that the subagent belongs to. It is
// empty for every other subject, also for that of an instruction of the daemon.
func Addressee(subject string) string {
	if owner, ofSubagent := contracts.TaskSubagentTopicOwner(subject); ofSubagent {
		return owner
	}
	return SessionOf(subject)
}
