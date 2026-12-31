//go:build !testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc { return handler }

func slowWriteLayerCodes() []apicode.Code { return nil }
