//go:build !testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) unmountedTestRouteHooks([]core.ApiRoute) []string { return nil }

func (s *server) withTestRouteHooks(route core.ApiRoute) http.HandlerFunc { return route.Handler }
