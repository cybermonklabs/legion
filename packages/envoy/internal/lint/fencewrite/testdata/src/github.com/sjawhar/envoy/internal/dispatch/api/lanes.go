package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/lane"
	"github.com/sjawhar/envoy/internal/dispatch/relay"
)

// sendLane is the lane postLane sends on, which startSendLane builds at startup.
var sendLane *lane.Lane

// startSendLane runs at startup, which no route reaches.
func (s *server) startSendLane() {
	sendLane = relay.Forward(s.sendOnLane)
}

// postLane sends on the lane, which runs what relay.Forward hands lane.New.
func (s *server) postLane(w http.ResponseWriter, r *http.Request) {
	_ = sendLane.Send(r.Context())
}

// sendOnLane is reached only through the field lane.New fills.
func (s *server) sendOnLane(ctx context.Context) error {
	return s.pool.Exec(ctx, "insert into lane_sends (id) values ($1)")
}
