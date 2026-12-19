//go:build !testhooks

package api

import "net/http"

// slowed answers handler: the production build has no slow-write hook to delay a keyed run.
func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc { return handler }
