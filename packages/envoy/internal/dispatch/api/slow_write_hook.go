//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
)

func slowWriteLayerCodes() []apicode.Code { return []apicode.Code{apicode.SlowWriteCutOff} }

func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc {
	if !s.Deps.TestHooks.Enabled {
		return handler
	}
	return (&platform.Server{Server: s.Server}).SlowedByTestHook(handler)
}
