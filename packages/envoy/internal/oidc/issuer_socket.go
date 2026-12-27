package oidc

import (
	"context"
	"maps"
	"net"
	"net/http"
	"net/url"
)

// WithIssuerSockets reads each issuer that sockets names, by its exact configured URL, through the
// Unix socket at that path alone: its discovery document and every read of its key set. The
// issuer's URL stays the one its discovery document, its tokens and its TLS certificate name. Such
// a read uses no proxy, follows no redirect and never dials the URL's own address, and a jwks_uri
// outside the URL's origin fails the discovery. An issuer that sockets does not name is read as
// without this option, so the caller refuses a URL that is no issuer of its own and a path that is
// not absolute. The option changes no token request of a CodeFlow, and no read of NewKeysAt, which
// is given a key set's URL and no issuer.
func WithIssuerSockets(sockets map[string]string) LazyOption {
	sockets = maps.Clone(sockets)
	return func(d *lazyOptions) {
		d.sockets = sockets
	}
}

func (o lazyOptions) socketClient(issuer string) *http.Client {
	socket, ok := o.sockets[issuer]
	if !ok {
		return nil
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", socket)
			},
			TLSHandshakeTimeout: discoveryAttemptTimeout,
			DisableKeepAlives:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func sameOrigin(issuer, other string) bool {
	own, err := url.Parse(issuer)
	if err != nil {
		return false
	}
	named, err := url.Parse(other)
	return err == nil && named.Scheme == own.Scheme && named.Host == own.Host
}
