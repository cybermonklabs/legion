package envoy

import "github.com/sjawhar/envoy/listenerwire"

// Session states, as the age of a session's newest presence record gives them (presence.SessionPresence).
// An unresponsive session is stalled and not dead: it keeps its role and its issue claims, a message sent to
// it is stored for it, and nothing starts a replacement for it. Only SessionIncludingStopped answers StateStopped.
const (
	StateLive         = listenerwire.SessionLive
	StateUnresponsive = listenerwire.SessionUnresponsive
	StateGone         = listenerwire.SessionGone
	StateStopped      = listenerwire.SendStopped
)

// Session is Dispatch's reading of one session of Envoy's. Its JSON names are Dispatch's: its route roster
// stores the rows, and GET /api/v1/agents answers them. HolderEpoch is the epoch of the role's claim in an answer
// of Role, 0 where that answer told none, and no part of the JSON.
type Session struct {
	SessionID    string                  `json:"session_id"`
	Title        string                  `json:"title"`
	Dir          string                  `json:"dir"`
	MachineID    string                  `json:"machine_id"`
	Host         string                  `json:"host"`
	MachineLabel string                  `json:"machine_label,omitempty"`
	TmuxPlace    *listenerwire.TmuxPlace `json:"tmux_place,omitempty"`
	Roles        []string                `json:"roles"`
	Capabilities []string                `json:"capabilities"`
	LastSeen     int64                   `json:"last_seen"`
	State        string                  `json:"state"`
	FromRecord   bool                    `json:"from_record,omitempty"`
	HolderEpoch  uint64                  `json:"-"`
}

func (s *Session) normalize(sessionID string) {
	if s.SessionID == "" {
		s.SessionID = sessionID
	}
	if s.Roles == nil {
		s.Roles = []string{}
	}
	if s.Capabilities == nil {
		s.Capabilities = []string{}
	}
	if s.State == "" {
		s.State = StateLive
	}
}
