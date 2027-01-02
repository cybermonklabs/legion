//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

func (s *server) unmountedTestRouteHooks([]core.ApiRoute) []string { return nil }
