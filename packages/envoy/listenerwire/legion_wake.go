package listenerwire

import (
	"slices"
	"strings"
)

// LegionWakeReport is what the Legion daemons read on their wake lanes: a role or a session that has a
// message and no running agent, or a listener that has started. The listener and the role service write it.
//
// Messages names the messages kept for a role that the wake is for, by the event id under which each is
// kept. The sender was told that id, and the forward to the role's next holder carries it, so the start of
// the role's agent can carry it too. A wake names at most MaxLegionWakeMessages of them; a wake that keeps
// nothing names none.
type LegionWakeReport struct {
	Kind     string   `json:"kind"`
	Role     string   `json:"role,omitempty"`
	Session  string   `json:"session,omitempty"`
	Topic    string   `json:"topic,omitempty"`
	At       int64    `json:"at"`
	Kept     bool     `json:"kept,omitempty"`
	Messages []string `json:"messages,omitempty"`
}

// WakeKindRole is the kind of a report about a role with a message.
const WakeKindRole = "role_message"

// MaxLegionWakeMessages is the most messages one wake report names.
const MaxLegionWakeMessages = 32

// WakeMessages is ids as a report names them: the first MaxLegionWakeMessages distinct ids that are not
// empty, in their order, or nil.
func WakeMessages(ids ...string) []string {
	var named []string
	for _, id := range ids {
		if id == "" || slices.Contains(named, id) {
			continue
		}
		if len(named) == MaxLegionWakeMessages {
			break
		}
		named = append(named, strings.Clone(id))
	}
	return named
}
