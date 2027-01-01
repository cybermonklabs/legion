//go:build !testhooks

package envoy

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type clientTestHooks struct{}

func (clientTestHooks) afterTimeouts(*http.Transport, clock.Clock, clock.Deadline) {}
