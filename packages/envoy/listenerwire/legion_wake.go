package listenerwire

import (
	"strconv"
	"strings"
)

// LegionWakeReport is what the Legion daemons read on their wake lanes: a role or a session that has a
// message and no running agent, or a listener that has started. The listener and the role service write it.
type LegionWakeReport struct {
	Kind        string               `json:"kind"`
	Role        string               `json:"role,omitempty"`
	Session     string               `json:"session,omitempty"`
	Topic       string               `json:"topic,omitempty"`
	At          int64                `json:"at"`
	Kept        bool                 `json:"kept,omitempty"`
	Publication *KeptRolePublication `json:"publication,omitempty"`
}

// KeptRolePublication names the authenticated sender and original lifetime of one retained copy.
// It is service evidence, not a claim made by the sender or the time of the wake.
type KeptRolePublication struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	At      int64  `json:"at"`
	Until   int64  `json:"until"`
}

// WakeKindRole is the kind of a report about a role with a message.
const WakeKindRole = "role_message"

// CanCarryKeptPublication limits the wake evidence to issue architect roles.
func CanCarryKeptPublication(role string) bool {
	prefix, ok := strings.CutSuffix(role, "-architect")
	if !ok {
		return false
	}
	rest, ok := strings.CutPrefix(prefix, "legion-")
	if !ok {
		return false
	}
	project, issue, ok := strings.Cut(rest, "-")
	if !ok || project == "" {
		return false
	}
	number, ok := strings.CutPrefix(issue, project+"-")
	if !ok {
		return false
	}
	_, err := strconv.ParseUint(number, 10, 64)
	return err == nil
}
