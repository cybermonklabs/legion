package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	agentFrameRelaySeconds       = "envoy_dispatch_agent_frame_relay_seconds"
	agentReplaySeconds           = "envoy_dispatch_agent_replay_seconds"
	agentReplaysUnansweredMetric = "envoy_dispatch_agent_replays_unanswered_total"
)

func registerAgentsState(s *server, deps core.Deps) {
	if deps.Metrics == nil {
		return
	}
	s.AgentFrameRelayLatency = deps.Metrics.NewHistogram(
		agentFrameRelaySeconds, "Seconds from a session publishing live output to Dispatch relaying it over a live socket.",
		[]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
	s.AgentReplayLatency = deps.Metrics.NewHistogram(
		agentReplaySeconds, "Seconds from an agent view's first replay request to the moment the view takes a replay. After a reply that nobody listens for the session, the view's next request counts as its first. A view that ends without a replay is not in it.",
		[]float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 16, 30, 60})
	s.AgentReplaysUnanswered = deps.Metrics.NewCounter(
		agentReplaysUnansweredMetric, "Replay requests of agent views for which neither a replay nor a reply that nobody listens for the session had come when the view's next request was due.")
	s.AgentReplaysUnanswered.Declare()
}
