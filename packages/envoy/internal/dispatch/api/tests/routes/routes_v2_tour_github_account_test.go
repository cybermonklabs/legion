//go:build testhooks

package routes_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

var _ identity.PrincipalIdentity = (*apitest.OnePrincipalIdentity)(nil)
