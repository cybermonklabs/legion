// Package roundtrip turns a function or an http.Handler into an http.RoundTripper.
package roundtrip

import (
	"net/http"
	"net/http/httptest"
)

// Func is an http.RoundTripper that answers each request by calling itself.
type Func func(*http.Request) (*http.Response, error)

// RoundTrip calls f with r.
func (f Func) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Handler is an http.RoundTripper that answers each request with h in this process, with no
// connection. As a transport does, it closes the request's body and sets the answer's Request.
func Handler(h http.Handler) Func {
	return func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if r.Body != nil {
			_ = r.Body.Close()
		}
		response := w.Result()
		response.Request = r
		return response, nil
	}
}
