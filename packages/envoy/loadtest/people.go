package main

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// people is how this process names a person to Dispatch, read once from its environment
// (signin.FromEnv): the X-Dispatch-User header, or a sign-in through the stand-in issuer.
var people = sync.OnceValues(signin.FromEnv)

// setPerson puts into header what a request of the person name to the Dispatch at base carries
// (signin.People.Set), with base's origin where origin is set: a write's, a websocket upgrade's or
// a stream's, which a browser sends with its own origin.
func setPerson(ctx context.Context, header http.Header, base, name string, origin bool) error {
	p, err := people()
	if err != nil {
		return err
	}
	return p.Set(ctx, header, base, name, origin)
}

// personHeader is a header naming the person name to the Dispatch at base, with base's origin, for
// a websocket's upgrade, a stream's read or every request of a client that keeps one header.
func personHeader(ctx context.Context, base, name string) (http.Header, error) {
	header := http.Header{}
	if err := setPerson(ctx, header, base, name, true); err != nil {
		return nil, err
	}
	return header, nil
}

// isWrite reports whether method is one a browser sends its Origin with and the server holds a
// session cookie's request of to that origin.
func isWrite(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}
