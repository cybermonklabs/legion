//go:build testhooks

package envoy

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func (c *Client) afterTimeouts(transport *http.Transport) {
	if c.clock == clock.Real() && c.callDeadline.IsZero() {
		return
	}
	defaults := http.DefaultTransport.(*http.Transport)
	transport.DialContext = defaults.DialContext
	transport.TLSHandshakeTimeout = defaults.TLSHandshakeTimeout
	transport.ResponseHeaderTimeout = defaults.ResponseHeaderTimeout
}
