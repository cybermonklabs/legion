package receiver

import (
	"testing"
	"time"
)

func SetWriteTimeout(s *Server, d time.Duration) { s.public.WriteTimeout = d }

func TestPublicReceiverKeepsConnectionsPastLoadBalancerIdleTimeout(t *testing.T) {
	t.Parallel()
	server := NewServer("", "", nil, nil, nil)
	const loadBalancerIdle = 60 * time.Second
	if got := server.public.IdleTimeout; got <= loadBalancerIdle {
		t.Fatalf("public receiver closes idle connections in %s, but the load balancer can reuse them for %s", got, loadBalancerIdle)
	}
}
