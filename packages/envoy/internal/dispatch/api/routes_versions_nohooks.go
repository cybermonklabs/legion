//go:build !testhooks

package api

// testHookRoutesOf answers no route: the production build mounts no test hook.
func (s *server) testHookRoutesOf(routeDecl) []apiRoute { return nil }
