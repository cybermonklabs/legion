//go:build !testhooks

package envoy

import (
	"net/http"

	"github.com/sjawhar/envoy/clock"
)

type clientTestHooks struct{}

func (clientTestHooks) afterTimeouts(*http.Transport, clock.Clock, clock.Deadline) {}
