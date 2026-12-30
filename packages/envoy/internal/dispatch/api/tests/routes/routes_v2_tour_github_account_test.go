//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

var _ identity.PrincipalIdentity = (*apitest.OnePrincipalIdentity)(nil)
