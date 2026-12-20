package api

import "github.com/sjawhar/envoy/internal/metrics"

type serverAgentsState struct {
	// agentFrameRelayLatency measures how long a session's published output took to reach the
	// Dispatch live socket writer.
	agentFrameRelayLatency *metrics.Histogram
}

const agentFrameRelaySeconds = "envoy_dispatch_agent_frame_relay_seconds"

func registerAgentsState(s *server, deps Deps) {
	if deps.Metrics == nil {
		return
	}
	s.agentFrameRelayLatency = deps.Metrics.NewHistogram(
		agentFrameRelaySeconds, "Seconds from a session publishing live output to Dispatch relaying it over a live socket.",
		[]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
}
