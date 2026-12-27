package server

import (
	"context"
	"net"
	"net/http"
	"net/url"
)

func projectAccessHTTPClient(values Values) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	switch {
	case values.ProjectAccessSocket != "":
		dialer := &net.Dialer{}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", values.ProjectAccessSocket)
		}
		transport.DialTLSContext = nil
		transport.DialTLS = nil
	case values.ProjectAccessProxyURL != "":
		proxy, err := url.Parse(values.ProjectAccessProxyURL)
		transport.Proxy = func(*http.Request) (*url.URL, error) { return proxy, err }
	}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
