//go:build testhooks

package envoy

import (
	"net/http"

	"github.com/sjawhar/envoy/clock"
)

type clientTestHooks struct{}

func (clientTestHooks) afterTimeouts(transport *http.Transport, c clock.Clock, deadline clock.Deadline) {
	if c == clock.Real() && deadline.IsZero() {
		return
	}
	defaults := http.DefaultTransport.(*http.Transport)
	transport.DialContext = defaults.DialContext
	transport.TLSHandshakeTimeout = defaults.TLSHandshakeTimeout
	transport.ResponseHeaderTimeout = defaults.ResponseHeaderTimeout
}
