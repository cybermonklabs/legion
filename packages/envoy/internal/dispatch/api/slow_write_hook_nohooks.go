//go:build !testhooks

package api

import (
	"net/http"
)

func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc { return handler }
