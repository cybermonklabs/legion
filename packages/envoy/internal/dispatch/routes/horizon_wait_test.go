package routes

import (
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitEventsStart waits through testwait.Receive for the first frame other than a heartbeat
// after the caller subscribes. The caller checks that it is events_start before reading again.
func waitEventsStart(t *testing.T, conn *gws.Conn) []byte {
	t.Helper()
	result := testwait.Receive(t, "the event feed's events_start", horizontest.ReadFirstFrame(conn))
	if result.Err != nil {
		t.Fatalf("read the event feed's events_start: %v", result.Err)
	}
	return result.Data
}
