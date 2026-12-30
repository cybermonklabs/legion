package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Interest is one session's persisted interest record, the value the interest bucket stores. The
// listener's interest routes answer it as the listener's wire package declares it
// (listenerwire.Interest, which Wire builds), and the two name the same JSON keys
// (TestAnInterestAnswersEveryKeyTheWireDeclares) save InterestOrder, which Wire leaves out. The
// POST /v1/roles/set answer embeds Interest itself, so it carries InterestOrder where the row
// stores one. It is a type of its own rather than that one because of unknown and InterestOrder.
//
// A row is the session's subscriptions for the session's life, not for one of its processes. A
// session whose process ends keeps them: the interest reaper stops the row of a session gone past
// its grace (Registry.Reap) if it has subscriptions to keep (keptTopics). The session's next
// registration merges into the stopped row as into any other (mergeForUpsert), so a process
// that resumes the session follows them again without naming them. A session that unsubscribes
// the last of them or is deregistered (Registry.Remove) keeps its row with no topics. The reaper
// deletes the row of a gone session that has nothing to keep, and a stopped row once the
// session's life has passed: StoppedInterestRetention plus InterestRefreshAge after the later of
// the row's last write and the session's last heartbeat, the time the stop writes as the row's
// UpdatedAt (the stop's own time where the listener knew no heartbeat). An unsubscribe from a
// stopped row does not restart that clock.
//
// InterestOrder is the newest interest order of a subscribe or unsubscribe the row applied
// (listenerwire.SubscribeRequest.InterestOrder), written in the compare-and-swap that writes its
// topics, and a call below it changes nothing (SupersededOrder). Every write that rewrites the
// row from the row it read keeps it, and a write that carries an order stores the larger of the
// two.
type Interest struct {
	SessionID     string   `json:"session_id"`
	MachineID     string   `json:"machine_id"`
	Dir           string   `json:"dir"`
	Topics        []string `json:"topics"`
	UpdatedAt     int64    `json:"updated_at"`
	Stopped       bool     `json:"stopped,omitempty"`
	InterestOrder uint64   `json:"interest_order,omitempty"`

	unknown map[string]json.RawMessage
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
	LeftOut    []string
	Revision   uint64
	WasStopped bool
	// Order is the interest order the row the plan read stores (Interest.InterestOrder), which
	// the registration route judges its own order against before it acts on the plan
	// (SupersededOrder). UpsertPlanned writes only over the revision the plan read, so a row
	// whose order rose since refuses the write as a plan conflict.
	Order uint64
	read  interestRead
}

// InterestOrderSuperseded is the refusal of a subscribe or unsubscribe whose interest order is
// below the one the session's interest row stores: a newer call of the session is already
// applied, so this one changes nothing.
type InterestOrderSuperseded struct {
	SessionID string
	Stored    uint64
	Requested uint64
}

func (e *InterestOrderSuperseded) Error() string {
	return fmt.Sprintf("%s's interest record stores interest order %d, above this call's %d: a newer subscribe or unsubscribe of the session is already applied",
		e.SessionID, e.Stored, e.Requested)
}

// SupersededOrder is the refusal of a call at interest order requested against a row that stores
// stored: an *InterestOrderSuperseded where requested is above 0 and below stored, and nil
// otherwise, since an equal order is a retry of the same call and a call with no order orders
// nothing.
func SupersededOrder(sessionID string, stored, requested uint64) error {
	if requested == 0 || requested >= stored {
		return nil
	}
	return &InterestOrderSuperseded{SessionID: sessionID, Stored: stored, Requested: requested}
}
