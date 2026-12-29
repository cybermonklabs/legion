package native

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidFollowedSubject reports whether subject is a topic that a session can follow: a subject of
// the notifications, with wildcards only where NATS reads them as such.
func ValidFollowedSubject(subject string) bool {
	if !strings.HasPrefix(subject, "notifications.") || len(subject) > SubjectMaxBytes || !utf8.ValidString(subject) {
		return false
	}
	if strings.ContainsFunc(subject, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	tokens := strings.Split(subject, ".")
	for i, token := range tokens {
		switch {
		case token == "":
			return false
		case strings.Contains(token, "*") && token != "*":
			return false
		case strings.Contains(token, ">") && (token != ">" || i != len(tokens)-1):
			return false
		}
	}
	return true
}

// ListedTopicsSize is the bytes that topics take in a session's stored list, which
// ListedTopicsMaxBytes bounds: each one's JSON string and one comma. A topic that moves within the
// list, from those followed to those taken off, keeps its size.
func ListedTopicsSize(topics []string) int {
	size := 0
	var text []byte
	for _, topic := range topics {
		text = appendJSONString(text[:0], topic)
		size += len(text) + 1
	}
	return size
}

// FollowKind is what the native path does with a topic.
type FollowKind int

const (
	// Taken is a topic that the native path serves.
	Taken FollowKind = iota
	// Direct is a name of the session itself or of its own task subagent. The native path brings
	// what is sent there as the session's direct mail, so no list holds the topic.
	Direct
	// NothingToday is a refused topic that the listener's consumer does not serve either.
	NothingToday
	// OnlyOldPath is a refused topic that the listener's consumer serves, so a session that follows
	// it loses messages on the native path.
	OnlyOldPath
)

// Refusal is why the native path does not take a topic. Reason is empty for a topic that is Taken or
// Direct.
type Refusal struct {
	Kind   FollowKind
	Reason string
}

// The reasons of a Refusal, in the words that the read service gives a session's library.
const (
	RefusedNotATopic            = "not_a_topic"
	RefusedPrivateLane          = "private_lane"
	RefusedNameOfAnotherSession = "name_of_another_session"
	RefusedRawCI                = "raw_ci"
	RefusedCINotYet             = "ci_not_yet"
)

const (
	agentTopicPrefix      = "notifications.agent."
	roleTopicPrefix       = "notifications.role."
	envoyTopicPrefix      = "notifications.envoy."
	githubRateTopicPrefix = envoyTopicPrefix + "github_rate."
	rawCITopicPrefix      = "notifications.ci."
	githubTopicPrefix     = "notifications.github."
)

// FollowRefusal reports whether the native path takes topic for the session sessionID. It refuses
// a topic only where all that the topic matches is refused: notifications.> is taken, and brings
// what the session may read.
func FollowRefusal(sessionID, topic string) Refusal {
	if !ValidFollowedSubject(topic) {
		return Refusal{NothingToday, RefusedNotATopic}
	}
	tokens := strings.Split(topic, ".")
	under := func(prefix string) bool { return strings.HasPrefix(topic, prefix) }
	switch {
	case under(rawCITopicPrefix):
		return Refusal{NothingToday, RefusedRawCI}
	case under(githubTopicPrefix) && len(tokens) > 4 && tokens[4] == "ci":
		return Refusal{OnlyOldPath, RefusedCINotYet}
	case isDirectNameOf(sessionID, topic):
		return Refusal{Kind: Direct}
	case under(agentTopicPrefix) && !strings.ContainsAny(agentName(topic), ".*>"):
		return Refusal{NothingToday, RefusedNameOfAnotherSession}
	case under(githubRateTopicPrefix):
		return Refusal{OnlyOldPath, RefusedPrivateLane}
	case under(agentTopicPrefix), under(roleTopicPrefix), under(legionTopicPrefix), under(envoyTopicPrefix), under(DispatchAgentPrefix), under(GithubMergeStatePrefix):
		return Refusal{NothingToday, RefusedPrivateLane}
	}
	return Refusal{}
}

func isDirectNameOf(sessionID, topic string) bool {
	if !ValidNativeSessionID(sessionID) {
		return false
	}
	if topic == GithubMergeStatePrefix+sessionID || strings.HasPrefix(topic, GithubMergeStatePrefix+sessionID+".") {
		return true
	}
	if strings.HasPrefix(topic, agentTopicPrefix) {
		name := agentName(topic)
		parent, _ := TaskSubagentOwner(name)
		return name == sessionID || parent == sessionID
	}
	return slices.ContainsFunc([]string{NoticePrefix, DispatchAgentPrefix}, func(prefix string) bool {
		name, found := nameUnderProject(topic, prefix)
		return found && name == sessionID
	})
}

func nameUnderProject(topic, prefix string) (string, bool) {
	rest, _ := strings.CutPrefix(topic, prefix)
	project, name, found := strings.Cut(rest, ".")
	return name, found && len(rest) < len(topic) && (project == noProject || project == "*" || projectKeyPattern.MatchString(project))
}

func agentName(topic string) string {
	if name, found := nameUnderProject(topic, agentTopicPrefix); found {
		return name
	}
	return strings.TrimPrefix(topic, agentTopicPrefix)
}
