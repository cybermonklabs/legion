package session

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	LiveWindow     = contracts.SessionLiveWindow
	GoneHorizon    = time.Hour
	LastSeenMemory = 2 * time.Hour
)

type State = listenerwire.SessionState

const (
	Live         State = listenerwire.SessionLive
	Unresponsive State = listenerwire.SessionUnresponsive
	Gone         State = listenerwire.SessionGone
)

func StateOf(entry SessionEntry, now time.Time, live, horizon time.Duration) State {
	if entry.UpdatedAt <= 0 {
		return Gone
	}
	switch age := now.Sub(time.UnixMilli(entry.UpdatedAt)); {
	case age <= live:
		return Live
	case age <= horizon:
		return Unresponsive
	}
	return Gone
}
