package mergebotgithub_test

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

// brokerGrants is the broker's session as LandWrites sees it: each profile's grant carries the
// placeholder placeholder(profile), and asked keeps each profile asked for, in order.
type brokerGrants struct {
	mu    sync.Mutex
	asked []string
}

func (g *brokerGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, profile)
	return brokertokens.Grant{Profile: profile, Placeholder: placeholder(profile)}, nil
}

func placeholder(profile string) string { return "agent-secrets-placeholder-" + profile }
