package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	agentFrameRelaySeconds       = "envoy_dispatch_agent_frame_relay_seconds"
	agentReplaysUnansweredMetric = "envoy_dispatch_agent_replays_unanswered_total"
)

func registerAgentsState(s *server, deps core.Deps) {
	if deps.Metrics == nil {
		return
	}
	s.AgentFrameRelayLatency = deps.Metrics.NewHistogram(
		agentFrameRelaySeconds, "Seconds from a session publishing live output to Dispatch relaying it over a live socket.",
		[]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
	s.AgentReplaysUnanswered = deps.Metrics.NewCounter(
		agentReplaysUnansweredMetric, "Replay requests of open agent views that the session did not answer within the request's limit. The view holds the session's live output until one is answered.")
	s.AgentReplaysUnanswered.Declare()
}
