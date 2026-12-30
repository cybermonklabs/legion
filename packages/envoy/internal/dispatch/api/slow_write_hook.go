//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
)

func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc {
	if !s.Deps.TestHooks.Enabled {
		return handler
	}
	return (&platform.Server{Server: s.Server}).SlowedByTestHook(handler)
}
