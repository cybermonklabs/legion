// Package roundtrip turns a function into an http.RoundTripper.
package roundtrip

import "net/http"

// Func is an http.RoundTripper that answers each request by calling itself.
type Func func(*http.Request) (*http.Response, error)

// RoundTrip calls f with r.
func (f Func) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
