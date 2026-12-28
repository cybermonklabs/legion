package api

import (
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
)

type serverEventState struct {
	horizonOnce  sync.Once
	eventHorizon *events.Horizon
	bootMark     chan struct{}
	eventMarks   eventMarks
}
