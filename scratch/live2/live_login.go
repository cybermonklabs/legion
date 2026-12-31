package main

import (
	"net/http"
	"os"

	"github.com/sjawhar/envoy/internal/bus"
)

type liveLogin struct{}

func (liveLogin) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+os.Getenv("LIVE_TOKEN"))
	return http.DefaultTransport.RoundTrip(r)
}

// login is the login of an acceptance run without a secrets broker. It is in no commit.
func login(string) (http.RoundTripper, []bus.DialOption, error) { return liveLogin{}, nil, nil }
