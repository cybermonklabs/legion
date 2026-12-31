//go:build testhooks

package envoy

import (
	"log/slog"
	"net/http"
)

// WithHTTPClient sets the HTTP client every listener call is sent through, in place of the one New
// builds on its own transport (listenerTransport), which is what a deployment runs; given it, New
// builds no transport. A test passes one whose transport sees each request's context.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.httpClient = httpClient }
}

// WithLogger names the logger the client writes its lines to, slog.Default() when none is named.
func WithLogger(logger *slog.Logger) Option {
	return func(c *Client) { c.logger = logger }
}
