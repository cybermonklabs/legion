//go:build !testhooks

package api

func (s *server) testHookRoutesOf(routeDecl) []apiRoute { return nil }
