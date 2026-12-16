package gateway

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// delegated is a verified caller and the delegation it stated.
type delegated struct {
	caller     callerid.Caller
	delegation gatewaywire.Delegation
}

// identify verifies a request's projected service-account token and reads the delegation it
// carries, which only a listed delegator may state.
func (s *Server) identify(ctx context.Context, r *http.Request) (delegated, *refusal) {
	bearer, ok := callerid.Bearer(r)
	if !ok {
		return delegated{}, &refusal{gatewaywire.RefusalUnauthenticated, "the gateway takes a projected service-account token as a bearer credential"}
	}
	caller, err := s.cfg.Verifiers.Verify(ctx, bearer)
	if err != nil {
		s.log.Info("github gateway: a credential refused", "err", err)
		return delegated{}, &refusal{gatewaywire.RefusalUnauthenticated, "the bearer credential is refused"}
	}
	stated := r.Header.Values(gatewaywire.DelegationHeader)
	switch {
	case len(stated) == 0:
		return delegated{caller: caller}, &refusal{gatewaywire.RefusalDelegationRefused, "the gateway serves delegated calls alone"}
	case len(stated) > 1:
		return delegated{caller: caller}, &refusal{gatewaywire.RefusalDelegationRefused, "a call states one delegation"}
	case !s.delegates(caller):
		return delegated{caller: caller}, &refusal{gatewaywire.RefusalDelegationRefused, caller.Name() + " of " + caller.Issuer + " may not delegate"}
	}
	d, err := gatewaywire.Decode(stated[0])
	if err != nil {
		return delegated{caller: caller}, &refusal{gatewaywire.RefusalDelegationRefused, err.Error()}
	}
	who := delegated{caller: caller, delegation: d}
	if d.Source != s.cfg.AppSource {
		return who, &refusal{gatewaywire.RefusalSourceNotServed, "the gateway serves grants of " + s.cfg.AppSource + " alone"}
	}
	return who, nil
}

func (s *Server) delegates(c callerid.Caller) bool {
	for _, d := range s.cfg.Delegators {
		if d.Issuer == c.Issuer && d.Namespace == c.Namespace && d.ServiceAccount == c.ServiceAccount {
			return true
		}
	}
	return false
}

// held cuts a grant's permissions to its installation's, as the broker cuts a profile's when it
// mints a token for it: each at the lower of the two levels, and none the installation lacks.
func held(grant, installation map[string]string) map[string]string {
	out := make(map[string]string, len(grant))
	for name, level := range grant {
		has, ok := installation[name]
		if !ok {
			continue
		}
		if rank(has) < rank(level) {
			level = has
		}
		out[name] = level
	}
	return out
}

func rank(level string) int {
	switch strings.ToLower(level) {
	case "read":
		return 1
	case "write":
		return 2
	case "admin":
		return 3
	}
	return 0
}
