// Package servicerelay lets a local HTTP client use its session's Cipher credential
// at one HTTPS service without receiving the token or signing key.
package servicerelay

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	tokenclient "github.com/sjawhar/envoy/internal/cipherclient"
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
	transport := tokenclient.NewTokenTransportWithOptions(cfg.Client, base, tokenclient.TokenTransportOptions{
		AdditionalInactiveRefusal: gatewayInactiveRefusal,
		MarkAcquisitionErrors:     true,
	})
	// Proxy diagnostics can include values from headers such as Upgrade.
	errorLog := log.New(io.Discard, "", 0)
	server := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    errorLog,
		Handler:     newRelayProxy(upstream, transport, errorLog),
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

func newRelayProxy(upstream url.URL, transport http.RoundTripper, errorLog *log.Logger) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			in, out := pr.In.URL, pr.Out
			*out.URL = url.URL{
				Scheme: upstream.Scheme, Host: upstream.Host,
				Path: in.Path, RawPath: in.RawPath, RawQuery: in.RawQuery, ForceQuery: in.ForceQuery,
			}
			out.Host = upstream.Host
			for _, name := range [...]string{
				"Authorization", "Proxy-Authorization", "X-Api-Key", "DPoP", "Cookie",
				"X-Litellm-Api-Key", "Api-Key", "X-Goog-Api-Key", "Ocp-Apim-Subscription-Key",
			} {
				out.Header.Del(name)
				out.Trailer.Del(name)
			}
		},
		Transport:     transport,
		FlushInterval: -1,
		BufferPool:    &responseBuffers{},
		ErrorLog:      errorLog,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			const message = "service relay could not forward the request"
			if r.Context().Err() != nil {
				panic(http.ErrAbortHandler)
			}
			code := forwardFailureCode(err)
			slog.WarnContext(r.Context(), message, "upstream", upstream.Host, "code", code)
			http.Error(w, message+": "+code, http.StatusBadGateway)
		},
	}
}

// LiteLLM puts the hook's refusal in error.message, as a string or a detail object.
func gatewayInactiveRefusal(body []byte) bool {
	var gateway struct {
		Error struct {
			Message json.RawMessage `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &gateway) != nil {
		return false
	}
	message := bytes.TrimSpace(gateway.Error.Message)
	if len(message) == 0 {
		return false
	}
	if message[0] == '{' {
		var detail struct {
			Code string `json:"code"`
		}
		return json.Unmarshal(message, &detail) == nil && detail.Code == oauthwire.TokenNotActiveCode
	}
	var detail string
	return json.Unmarshal(message, &detail) == nil &&
		(detail == oauthwire.TokenNotActiveCode || strings.HasPrefix(detail, oauthwire.TokenNotActiveCode+":"))
}

var errOutsideUpstream = errors.New("service relay refused to dial outside its upstream")

func forwardFailureCode(err error) string {
	// A broker refusal's code and description come from its response body.
	if refused, ok := errors.AsType[*cipherclient.RefusedError](err); ok {
		switch refused.Code {
		case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type",
			"invalid_scope", "invalid_dpop_proof", "use_dpop_nonce", oauthwire.MembershipHeld:
			return "cipher_trade_refused:" + refused.Code
		}
		return "cipher_trade_refused"
	}
	_, acquiring := errors.AsType[*tokenclient.TokenAcquisitionError](err)
	source := "upstream"
	if acquiring {
		source = "cipher"
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return source + "_certificate_invalid"
	}
	if errors.Is(err, errOutsideUpstream) {
		return "upstream_dial_refused"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if acquiring {
			return "cipher_trade_timed_out"
		}
		return "forwarding_timed_out"
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return source + "_unreachable"
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return source + "_unreachable"
	}
	if acquiring {
		return "cipher_trade_failed"
	}
	return "forwarding_failed"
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
				return nil, errOutsideUpstream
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
