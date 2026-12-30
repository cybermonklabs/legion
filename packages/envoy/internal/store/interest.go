package store

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Interest is one session's persisted interest record, the value the interest bucket stores. The
// listener's interest routes answer it as the listener's wire package declares it
// (listenerwire.Interest, which Wire builds), and the two name the same JSON keys
// (TestAnInterestAnswersEveryKeyTheWireDeclares). It is a type of its own rather than that one
// because of Unrecorded and unknown, which no answer carries.
//
// A row is the session's subscriptions for the session's life, not for one of its processes. A
// session whose process ends keeps them: the interest reaper stops the row of a session gone past
// its grace (Registry.Reap) if it has subscriptions to keep (keptTopics) or a scope that its
// known-session record did not hold when the row was written (Unrecorded). The session's next
// registration merges into the stopped row as into any other (mergeForUpsert), so a process
// that resumes the session follows them again without naming them. A session that unsubscribes
// the last of them or is deregistered (Registry.Remove) keeps its row with no topics. The reaper
// deletes the row of a gone session that has nothing to keep, and a stopped row once the
// session's life has passed: StoppedInterestRetention plus InterestRefreshAge after the later of
// the row's last write and the session's last heartbeat, the time the stop writes as the row's
// UpdatedAt (the stop's own time where the listener knew no heartbeat). An unsubscribe from a
// stopped row does not restart that clock.
type Interest struct {
	SessionID string   `json:"session_id"`
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
	UpdatedAt int64    `json:"updated_at"`
	Stopped   bool     `json:"stopped,omitempty"`

	Unrecorded *InterestScope `json:"unrecorded_scope,omitempty"`

	unknown map[string]json.RawMessage
}

// InterestScope is the projects that the session's last registration or role claim named in its
// token, where the session's known-session record did not hold them when the row was written. The
// session is judged by them, and by its record if it has one, once it stopped. A registration whose
// projects the record already holds clears them.
type InterestScope struct {
	Projects []string `json:"projects"`
	Refused  []string `json:"refused_projects,omitempty"`
}

func (item Interest) Wire() listenerwire.Interest {
	return listenerwire.Interest{
		SessionID: item.SessionID,
		MachineID: item.MachineID,
		Dir:       item.Dir,
		Topics:    item.Topics,
		UpdatedAt: item.UpdatedAt,
		Stopped:   item.Stopped,
	}
}

// Owner is the listener whose durable decides the messages on the session's agent subject: the
// one the session last registered through (mergeForUpsert), or none. A stopped row names no
// listener, and a row with no topics names none either: every registration stores the session's
// agent subject in its row, so such a row is one an emptying removal left (Registry.Remove), a
// session that follows nothing, which every reader takes as it takes a session with no row.
func (item Interest) Owner() string {
	if len(item.Topics) == 0 {
		return ""
	}
	return item.MachineID
}

func keepsTopic(sessionID, topic string) bool {
	return !strings.HasPrefix(topic, contracts.AgentTopicPrefix) && bus.CanFilterOn(topic) &&
		!bus.ReachesPrivateStreamSubject(sessionID, topic, nil)
}

func keptTopics(sessionID string, topics []string) []string {
	var kept []string
	for _, topic := range topics {
		if keepsTopic(sessionID, topic) {
			kept = append(kept, topic)
		}
	}
	return kept
}

func Merge(item Interest, topics []string) Interest {
	seen := map[string]bool{}
	out := make([]string, 0, len(item.Topics)+len(topics))
	for _, topic := range item.Topics {
		if seen[topic] {
			continue
		}
		seen[topic] = true
		out = append(out, topic)
	}
	for _, topic := range topics {
		if seen[topic] {
			continue
		}
		seen[topic] = true
		out = append(out, topic)
	}
	item.Topics = out
	return item
}

func oneInterest(topic string) string {
	if role, ok := roleOfTopic(topic); ok {
		return contracts.RoleTopicPrefix + role
	}
	if twin, ok := contracts.LegacyTwin(topic); ok {
		return twin
	}
	return topic
}

func Remove(item Interest, topics []string) Interest {
	if len(topics) == 0 {
		item.Topics = []string{}
		return item
	}
	cut := map[string]bool{}
	for _, topic := range topics {
		cut[oneInterest(topic)] = true
	}
	out := make([]string, 0, len(item.Topics))
	for _, topic := range item.Topics {
		if cut[oneInterest(topic)] {
			continue
		}
		out = append(out, topic)
	}
	item.Topics = out
	return item
}

func dropPrivateStreamTopics(sessionID string, roles []string, topics []string) []string {
	return slices.DeleteFunc(topics, func(topic string) bool {
		return bus.ReachesPrivateStreamSubject(sessionID, topic, roles)
	})
}

func MergedTopics(sessionID string, roles []string, cur []string, topics []string) []string {
	merged := dropPrivateStreamTopics(sessionID, roles, Merge(Interest{Topics: cur}, topics).Topics)
	slices.Sort(merged)
	return merged
}

type InterestPlan struct {
	Roles    []string
	Topics   []string
	Withheld []string
	// LeftOut is topics the plan keeps out of the row although the merge holds them. The
	// listener's registration route lists there each topic the session's consumer filter leaves
	// out as no topic it can follow, one that does not begin with the literal notifications. and
	// a wildcard that fed a merge of the filter reaching another session's subjects (cmd/listener's
	// planWithoutLeftOut), and names each in its answer, so the row holds no topic the session's
	// consumer never delivers and no publish counts the session as a recipient for one. The write
	// takes each out of the row it merges (mergeForUpsert), an earlier build's row that holds one
	// included. A plan with none leaves the merge as it is. A row or a known-session record that
	// still holds one, until the session's next registration, counts the session as no recipient
	// for it (cmd/listener's recipientCounts).
	LeftOut []string
	// Unrecorded replaces the row's scope of that name where it is not nil, or where Recorded says
	// that the session's known-session record already held the scope of the registration that plans.
	Unrecorded *InterestScope
	Recorded   bool
	Revision   uint64
	WasStopped bool
	read       interestRead
}
