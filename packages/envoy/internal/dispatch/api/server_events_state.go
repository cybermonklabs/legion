package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

type serverEventState struct {
	horizonOnce     sync.Once
	eventHorizon    *events.Horizon
	horizonObserver sync.WaitGroup
	bootMark        chan struct{}
	eventMarks      eventMarks
}
