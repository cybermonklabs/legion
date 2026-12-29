//go:build testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

func init() {
	routeTourTestHooks = true
	routeTourAgentStream = func() agentstream.Source {
		stream := agentstream.NewMemory()
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		return stream
	}
}

func (tour *routeTour) walking(table []apiRoute) *routeTour {
	tour.routes = v2BoundRoutes(table)
	return tour
}
