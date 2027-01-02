// Package testcall marks the requests that a test writes itself. Only the testhooks build reads the
// mark: there it gives a marked request to the handler of a route that has ended, which answers every
// other request as production does.
//
// A request of httptest.NewRequest is marked already. One that goes over a network needs Header, which
// a test sets on each request that it writes. Add any other header to that request's map: a map in its
// place takes the mark off. Never set Header on a client or a transport that a program shares, such as
// http.DefaultClient: the program's requests would then pass in a test and get the 410 in production.
package testcall

import (
	"context"
	"io"
	"net/http"
)

const (
	// Header is the header that marks a request, with Value as its value.
	Header = "X-Dispatch-Test-Call"
	// Value is the one value of Header that marks a request.
	Value = "1"
)

// Sent reports whether a test wrote r. No server took a request of httptest.NewRequest off a
// connection, so its context names none, and it has the remote address that a client's request lacks.
func Sent(r *http.Request) bool {
	if r.Header.Get(Header) == Value {
		return true
	}
	return r.RemoteAddr != "" && r.Context().Value(http.ServerContextKey) == nil
}

// NewRequest is http.NewRequest with the mark.
func NewRequest(method, url string, body io.Reader) (*http.Request, error) {
	return NewRequestWithContext(context.Background(), method, url, body)
}

// NewRequestWithContext is http.NewRequestWithContext with the mark.
func NewRequestWithContext(ctx context.Context, method, url string, body io.Reader) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, body)
	if err == nil {
		request.Header.Set(Header, Value)
	}
	return request, err
}
