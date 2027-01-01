package route

import (
	"maps"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Begin lets each loaded entry count whose number is at or below seq, where the log's next message is not
// read yet or has ended by its age.
func (s *State) Begin(seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.promote(seq, "")
	s.at = seq
}

// At is the number of the log that the entries in force stand at. It can be asked beside every other call.
func (s *State) At() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at
}

// Follower is a session whose list follows a subject, by Topics as the list writes them and in its order.
type Follower struct {
	Session string
	Topics  []string
	Rights  Rights
}

// Followers gives the owned sessions to whom a message on subject comes by a topic of their list in force at
// the time at, in the order of their names, and the number of the log that the lists stand at. Nobody follows
// a name that is a session's own. It can be asked beside every other call, and no later message changes what
// it gives.
func (s *State) Followers(subject string, at int64) (seq uint64, followers []Follower) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if namesSession(subject) {
		return s.at, nil
	}
	matched := s.index.topics(subject)
	for _, id := range slices.Sorted(maps.Keys(matched)) {
		e := s.inForce(id, at)
		if e == nil || !s.owned(id) {
			continue
		}
		follower := Follower{Session: id, Rights: e.Rights}
		slices.Sort(matched[id])
		for _, topic := range slices.Compact(matched[id]) {
			follower.Topics = append(follower.Topics, e.Topics[topic])
		}
		followers = append(followers, follower)
	}
	return s.at, followers
}

func namesSession(subject string) bool {
	return strings.HasPrefix(subject, contracts.AgentTopicPrefix) || contracts.UnderPerSessionFormPrefix(subject) ||
		native.ParseAgentInputSubject(subject).Class != native.AgentInputOutside
}
