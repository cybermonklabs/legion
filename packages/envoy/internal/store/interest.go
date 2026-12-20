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
// because of unknown, which no answer carries.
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
type Interest struct {
	SessionID string   `json:"session_id"`
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
	UpdatedAt int64    `json:"updated_at"`
	// Stopped says the row's session was gone when the interest reaper found the row past its
	// grace (listenerwire.Interest.Stopped).
	Stopped bool `json:"stopped,omitempty"`

	// unknown holds the JSON of every key a stored interest carries that Interest does not name: a
	// field a newer build writes, which encodeInterest writes back so a heartbeat through this build
	// keeps it. It is never modified once decoded, so copies of an interest may share it.
	unknown map[string]json.RawMessage
}

// Wire is item as the listener's interest routes and its registration answer carry it: every
// field Interest names, and none of the keys only a newer build names, which stay in the bucket.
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

// keepsTopic reports whether a stopped row keeps topic (keptTopics).
func keepsTopic(sessionID, topic string) bool {
	return !strings.HasPrefix(topic, contracts.AgentTopicPrefix) && bus.CanFilterOn(topic) &&
		!bus.ReachesPrivateStreamSubject(sessionID, topic, nil)
}

// keptTopics returns, in their original order, the topics that a session's consumer can filter
// on (bus.CanFilterOn), that are not agent subjects, and that reach no private stream subject
// when judged with no role. This includes deployment topics for a role (ENVOY_ROLE_TOPICS) and
// topics a controller watches, which a process registered while it held the role.
//
// The row keeps every followed topic a consumer can filter on, one no stream subject captures
// yet among them: a newer build's subject may capture it, and a message stored on it then must
// still wake the session (Registry.MatchStopped, cmd/listener's reportFollowedWakes).
//
// The row drops agent subjects because every registration's filter already includes its inbox.
// The row drops what bus.CanFilterOn refuses: a role lane or the exception lane of one
// (bus.RoleLane), which the stream never stores and which goes with the role claim, a topic
// outside bus.NotificationTopicPrefix, and a subject no consumer filter takes
// (bus.CheckFilterSubject). The row drops topics that reach a private stream subject. This
// includes a controller notice lane, which belongs to the holder only while it holds the role.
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

// oneInterest is what makes two spellings of a name one interest while every reader takes both
// forms: the old form of a topic that has one (contracts.LegacyTwin), and the topic itself
// otherwise. It is read on both sides of a removal, because the new form of an agent's name is a
// wildcard over every project (notifications.agent.*.s1), which no stored topic equals: a reading
// that compared the forms as strings would leave a record's notifications.agent._.s1 and
// notifications.role.PRIV.<role> standing after their own unsubscribe. A topic with no old form,
// one over every issue of a project among them, is its own interest.
func oneInterest(topic string) string {
	if twin, ok := contracts.LegacyTwin(topic); ok {
		return twin
	}
	return topic
}

// Remove takes topics out of item, each in every form a reader takes it in (oneInterest): the old
// and new forms of an issue's, an agent's or a role's name are one interest, and a form left
// behind would keep the session's consumer filtered on it. No topics at all removes every topic,
// leaving an empty list rather than nil, which a row stores as [] (envoy-client's parse of an
// interest refuses a null list).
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

// dropPrivateStreamTopics removes from topics every one reaching a private stream subject that is
// not sessionID's own (bus.ReachesPrivateStreamSubject): another session's inbox, a
// failed-delivery lane, a controller notice lane of a project whose controller role roles does
// not name, or a wildcard overlapping one. Registry.Match fans a stored topic out to the listener
// the row names, which delivers it to that row's session, so such a topic would hand that session
// messages meant for another session or for another project's controller. The listener refuses
// one at /v1/interests/subscribe; this drops one a row stored before that guard held, and one
// whose role the session has since lost, so every write of a row (UpsertPlanned, mergeStoredRow, Remove) cleans it.
// roles is what the session holds now, as each controller role's claim record says
// (Registry.controllerLaneRoles). sessionID is the row's key, not the session_id its stored value
// names. It filters topics in place, so callers pass a slice they own (Merge's and Remove's
// results are).
func dropPrivateStreamTopics(sessionID string, roles []string, topics []string) []string {
	return slices.DeleteFunc(topics, func(topic string) bool {
		return bus.ReachesPrivateStreamSubject(sessionID, topic, roles)
	})
}

// MergedTopics is the topic set an upsert of topics into a row of sessionID holding cur stores:
// their union (Merge), without a topic reaching a private stream subject that is not the session's
// own (dropPrivateStreamTopics), sorted. mergeForUpsert stores exactly this, less a plan's LeftOut
// (InterestPlan.LeftOut), and the listener's registration route filters the session's consumer on
// the same set before the write (cmd/listener's subscribeHandler, through Registry.PlanInterest
// and planWithoutLeftOut), so the filter and the row it stores name one set: a filter naming a
// topic the row does not would carry that topic into a session no interest of its own follows,
// and a row holding one the filter does not would say a session follows a topic its consumer
// never delivers. roles is the controller roles the session holds, each read from its claim record
// and not from the role claim copy (Registry.controllerLaneRoles), so the set keeps a controller
// notice lane exactly while the store gives the session that project's controller role.
func MergedTopics(sessionID string, roles []string, cur []string, topics []string) []string {
	merged := dropPrivateStreamTopics(sessionID, roles, Merge(Interest{Topics: cur}, topics).Topics)
	slices.Sort(merged)
	return merged
}

// InterestPlan is one registration's whole decision about a session's topics: the topics its
// interest row will hold, which are its session consumer's filter too, and the roles read to
// decide them, which name the one private stream subject a session registers beside its own agent
// subject (dropPrivateStreamTopics). Registry.PlanInterest reads the roles once and merges once;
// the listener's registration route builds the filter from the plan and hands the same plan back
// to Registry.UpsertPlanned, so no second read can decide the row differently from the filter.
// Withheld is the topics of the stored row a caller's rule of its own takes out of the row
// (cmd/listener's edge hold): they are out of Topics, and the write takes them out of the row it
// reads before it merges Topics in (mergeForUpsert).
//
// Revision is the revision of the key's newest entry the plan read (Registry.getLatest): that of
// the record it read, the row it merged its topics into among them, or of the delete or purge
// marker that ended the row; and 0 where the key holds no entry at all, and where the read answers
// 0 over an entry, among them a cache hit whose fence belongs to another epoch
// (kvwatch.Copy.FenceFor), a value stored between GetLatest's two reads (bus.KeyValue.GetLatest)
// and a marker latestStored's leader read finds. Registry.UpsertPlanned writes at that revision
// and refuses the write when another writer has stored the row since, and when the bucket holds
// any entry under a plan at 0 (ErrInterestPlanConflict), and the route then plans again from the
// topics it asked for (Registry.PlanInterestAfterConflict), filters the consumer on the new plan
// and writes that, so an unsubscribe that landed in the seconds between a plan and its write is
// not undone and the filter is never left standing for a plan the row does not hold.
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
	LeftOut  []string
	Revision uint64
	// WasStopped reports whether the stored row this plan merged was stopped.
	WasStopped bool
	// read is where the row this plan was built over was read from (interestRead): readLeader for a
	// plan PlanInterestAfterConflict made over the stream's leader, so UpsertPlanned reads the row it
	// fences the write on the same way; readCache otherwise.
	read interestRead
}
