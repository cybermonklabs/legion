// Package servicerelay lets a local HTTP client use its session's Cipher credential
// at one HTTPS service without receiving the token or signing key.
package servicerelay

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
)

// Config describes one relay and the session or role whose requests it signs.
type Config struct {
	Listen   string               // Loopback IP and port.
	Upstream *url.URL             // HTTPS origin, without a path, query or fragment.
	Client   *cipherclient.Client // The caller's credential source.
	Roots    *x509.CertPool       // Nil uses the system roots.
}

// Serve starts a relay. It reports configuration and bind errors before returning.
// Canceling ctx closes the listener and cancels its requests.
func Serve(ctx context.Context, cfg Config) error {
	_, err := start(ctx, cfg)
	return err
}

func start(ctx context.Context, cfg Config) (net.Addr, error) {
	host, _, err := net.SplitHostPort(cfg.Listen)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("service relay listen address must be a loopback IP and port")
	}
	if u := cfg.Upstream; u == nil || u.Scheme != "https" || !isOrigin(u) {
		return nil, errors.New("service relay upstream must be an HTTPS origin")
	}
	if cfg.Client == nil || cfg.Client.Key() == nil {
		return nil, errors.New("service relay needs a Cipher client with a signing key")
	}

	var listener net.ListenConfig
	ln, err := listener.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("listen for service relay: %w", err)
	}
	upstream := *cfg.Upstream
	base := upstreamTransport(&upstream, cfg.Roots)
	// Proxy diagnostics can include values from headers such as Upgrade.
	errorLog := log.New(io.Discard, "", 0)
	server := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    errorLog,
		Handler: &httputil.ReverseProxy{
			Director: func(r *http.Request) {
				*r.URL = url.URL{
					Scheme: upstream.Scheme, Host: upstream.Host,
					Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery,
				}
				r.Host = upstream.Host
				for _, name := range [...]string{"Authorization", "Proxy-Authorization", "X-Api-Key", "DPoP", "Cookie"} {
					r.Header.Del(name)
					r.Trailer.Del(name)
				}
			},
			Transport:     cipherclient.NewTokenTransport(cfg.Client, base),
			FlushInterval: -1,
			BufferPool:    &responseBuffers{},
			ErrorLog:      errorLog,
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				slog.Warn("service relay could not forward the request")
				http.Error(w, "service relay could not forward the request", http.StatusBadGateway)
			},
		},
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	go func() {
		defer stop()
		defer base.CloseIdleConnections()
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("service relay listener stopped")
		}
	}()
	return ln.Addr(), nil
}

const responseBufferSize = 32 << 10

type responseBuffers struct {
	free sync.Pool
}

func (b *responseBuffers) Get() []byte {
	if buf := b.free.Get(); buf != nil {
		return buf.(*[responseBufferSize]byte)[:]
	}
	return new([responseBufferSize]byte)[:]
}

func (b *responseBuffers) Put(buf []byte) {
	b.free.Put((*[responseBufferSize]byte)(buf))
}

func upstreamTransport(upstream *url.URL, roots *x509.CertPool) *http.Transport {
	host := upstream.Hostname()
	address := net.JoinHostPort(host, cmp.Or(upstream.Port(), "443"))
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != address {
				return nil, errors.New("service relay refused to dial outside its upstream")
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSClientConfig:     ClientTLS(roots, host),
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   true,
	}
}

// ClientTLS trusts only roots when supplied. The service certificate must be valid for name.
func ClientTLS(roots *x509.CertPool, name string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: name}
}

func isOrigin(u *url.URL) bool {
	if u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	path := u.EscapedPath()
	return (path == "" || path == "/") &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}
