package parttest

import (
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// ServerGrant is grant as a test's server enforces it.
func ServerGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}
