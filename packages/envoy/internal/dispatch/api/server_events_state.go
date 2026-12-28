package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

type serverEventState struct {
	horizonOnce     sync.Once
	eventHorizon    *events.Horizon
	horizonObserver duty.Work
	bootMark        chan struct{}
	eventMarks      eventMarks
}
