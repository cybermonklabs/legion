package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// roundTripFunc lets a func serve as an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// installTransport sends every call through http.DefaultTransport to a module RoundTripper, so a
// function from outside the module that uses it can return a module error. No route reaches it.
// corpus: sink/default-transport-assigned
func installTransport() {
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errorf(apicode.IssueClaimed, "the transport is locked")
	})
}

// dropDefaultClient sets a package variable of net/http to nil, which hands net/http no module
// code. No route reaches it.
// corpus: sink/admitted-default-client-nil
func dropDefaultClient() {
	http.DefaultClient = nil
}

func (s *server) handleGlobal(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, "written")
}

func (s *server) judgeGlobal(input string) (*ruleAtCall, error) { return nil, nil }
