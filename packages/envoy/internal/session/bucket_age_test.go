package session

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// If this test fails because it is brittle, delete it.
func TestANewSessionBucketOutlivesTheGoneHorizon(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	want := GoneHorizon + time.Hour

	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	if info.Config.MaxAge != want {
		t.Errorf("a new session bucket's maximum age is %s, want %s: the gone horizon (%s) plus one hour", info.Config.MaxAge, want, GoneHorizon)
	}
	if got := registry.TTL(); got != want {
		t.Errorf("the registry's TTL on a new session bucket is %s, want %s: the gone horizon (%s) plus one hour", got, want, GoneHorizon)
	}
}
