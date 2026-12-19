package github

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
)

// HoldForTest makes grantID, with transport and its end at expiresAt, the Keeper's held grant, as
// a served grant of its own would be.
func (k *Keeper) HoldForTest(grantID string, transport http.RoundTripper, expiresAt time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.held = &heldGrant{grantID: grantID, transport: transport, expiresAt: expiresAt}
}

// ServeAgainForTest serves the held grant again with its end at expiresAt, as an answer naming the
// grant the Keeper already holds would.
func (k *Keeper) ServeAgainForTest(expiresAt time.Time) error {
	return k.serve(cipherclient.GrantAnswer{GrantID: k.current().grantID, ExpiresAt: &expiresAt})
}
