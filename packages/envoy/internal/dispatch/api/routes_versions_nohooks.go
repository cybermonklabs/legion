//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

func (s *server) testHookRoutesOf(core.RouteDecl) []core.ApiRoute { return nil }
