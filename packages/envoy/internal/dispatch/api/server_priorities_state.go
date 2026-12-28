package api

import "sync/atomic"

type serverPrioritiesState struct {
	priorityPageOff bool
	priorityShares  priorityShareRead
	prioritySide    prioritySide
	issueOrderReady atomic.Bool
}
