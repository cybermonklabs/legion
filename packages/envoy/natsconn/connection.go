// Package natsconn holds how a NATS client prints a connection's failure and the server it
// reached (ConnectionClass, ConnectionError, ServerPosition): by a class of fixed words and a
// position, never by the error's text or any part of a server's URL, for the bus, natsprobe, the
// load generator and the daemon's connection alike. It reads the NATS client's own errors, so it
// links nats.go; the URL rules every other caller needs stay in natsurl, which links no NATS
// client, so a binary that checks a URL and dials no NATS server (agent-secrets, through the
// broker's issuer rule) links none. Like natsurl and natsversion, it is a door for the daemon's
// module, which Go's internal rule keeps out of the envoy module's internal packages.
//
// ReconnectErrorInterval is in this public package, not in internal/bus, because the depguard rule
// dispatch-reaches-envoy-through-public-packages (.golangci-boundaries.yml at the module root)
// keeps Dispatch out of internal/bus.
package natsconn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
)

// ConnectionUnprinted is ConnectionClass's words for an error it has no class for.
const ConnectionUnprinted = "the connection failed (its error is not printed, since it can name the server by a piece of a credential)"

const (
	classNameResolution = "name resolution failed"
	classTimedOut       = "timed out"
	classTLS            = "TLS failed"
)

// ConnectionClass is err, an error of a connection to a NATS server, as a NATS client prints it in a
// log line or an error: fixed words naming its class, never its text. The NATS client's and the
// dialers' errors name the server they failed at by the host its URL spells - a lookup's
// (net.DNSError), a dial's through a SOCKS5 proxy, which is handed that host (net.OpError's Addr), a
// TLS certificate's name check (x509.HostnameError), a port net cannot read (net.AddrError,
// `dial tcp: address <port>: invalid port`) - and where a caller split its list on commas, a
// credential holding a comma leaves its head a URL of its own, so that host can be a piece of a
// credential: the tail rule (natsurl.Check) lets such a list through when the part after the comma
// names a NATS scheme, since a later URL that names one is one a person writes.
//
// The classes are the system's own words for a failed call (a syscall.Errno: "connection refused",
// "connection reset by peer"), EOF, a TLS alert's own words ("remote error: tls: certificate
// required"), the words a lookup, a time out and a TLS failure are named by, the reply a SOCKS5
// proxy answered (socksClass), and the NATS client's own words where they are fixed: the text of
// an error it defines (natsErrors), and a server's refusal it relays (relayed). Its refusal of a
// send while it reconnects (nats.ErrReconnectBufExceeded, which it answers every send then when
// the reconnect buffer is off), bare or under any words, prints as its words for that state,
// nats.ErrConnectionReconnecting's: the refusal's own text, "outbound buffer limit exceeded",
// reads as a client that sent too much. The NATS client's TLS error keeps its words before the
// class of what failed under it. nats.go's refusal of a root certificate file it could not parse,
// which names the file, is ConnectionRootCertificate. Any other error of the NATS client's own,
// written "nats: " and words it formatted, is ConnectionProtocolError: its parser and its CONNECT
// handshake quote the bytes the server sent (`nats: Parse Error [%d]: '%s'`, `nats: processMsgArgs
// Parse Error: '%s'`, `nats: expected 'PONG', got '%s'`), and those bytes are whatever reached the
// socket. Any other error is ConnectionUnprinted, and nil is "unknown".
func ConnectionClass(err error) string {
	if err == nil {
		return "unknown"
	}
	text := failureClass(err)
	if errors.Is(err, nats.ErrTLS) {
		if text == "" {
			return nats.ErrTLS.Error()
		}
		return nats.ErrTLS.Error() + ": " + text
	}
	if text != "" {
		return text
	}
	if relayed(err) {
		return err.Error()
	}
	if errors.Is(err, nats.ErrReconnectBufExceeded) {
		return nats.ErrConnectionReconnecting.Error()
	}
	for _, known := range natsErrors {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	_, wraps := err.(interface{ Unwrap() error })
	_, joins := err.(interface{ Unwrap() []error })
	if !wraps && !joins && strings.HasPrefix(err.Error(), rootCertificatePrefix) {
		return ConnectionRootCertificate
	}
	if !wraps && !joins && strings.HasPrefix(err.Error(), "nats: ") {
		return ConnectionProtocolError
	}
	return ConnectionUnprinted
}

// ConnectionProtocolError is ConnectionClass's words for an error of the NATS client's own whose
// text it formatted, from what the server sent among other things.
const ConnectionProtocolError = "a protocol error from the server"

// ConnectionRootCertificate is ConnectionClass's words for the NATS client's refusal of a root
// certificate file it read and could not parse (nats.go v1.55.0 nats.go:1240), a local failure
// whose text names the file.
const ConnectionRootCertificate = "a root certificate the client could not parse"

const rootCertificatePrefix = "nats: failed to parse root certificate from "

var serverRefusals = []string{
	nats.AUTHORIZATION_ERR, nats.AUTHENTICATION_EXPIRED_ERR, nats.AUTHENTICATION_REVOKED_ERR,
	nats.ACCOUNT_AUTHENTICATION_EXPIRED_ERR, nats.MAX_CONNECTIONS_ERR, nats.MAX_ACCOUNT_CONNECTIONS_ERR,
	nats.MAX_SUBSCRIPTIONS_ERR, nats.STALE_CONNECTION, "unknown protocol operation", "maximum control line exceeded",
	"authentication timeout", "maximum payload violation", "failed account registration",
	"connection throttling is active. please try again later.", "secure connection - tls required",
	"invalid subject", "invalid publish subject",
}

func relayed(err error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		return false
	case interface{ Unwrap() error }:
		server, ok := strings.CutPrefix(err.Error(), nats.ErrPermissionViolation.Error()+": ")
		return e.Unwrap() == nats.ErrPermissionViolation && ok && strings.HasPrefix(strings.ToLower(server), nats.PERMISSIONS_ERR)
	}
	words, ok := strings.CutPrefix(err.Error(), "nats: ")
	if !ok {
		return false
	}
	return slices.Contains(serverRefusals, strings.ToLower(words)) ||
		slices.ContainsFunc(natsErrors, func(known error) bool { return strings.EqualFold(err.Error(), known.Error()) })
}

// ServerPosition names the server a connection reached, connected (its ConnectedUrl, which the
// NATS client renders from the server's URL whole, its userinfo among it), by its position in urls,
// the servers the connection was configured with: "2 of 3". It prints no part of a URL: a URL's
// userinfo is a credential, and its host can be a piece of one a comma split (ConnectionClass). It
// compares the host and the port alone, and a URL that names no port by its host, since the client
// adds a default port to one; a blank entry, which the client drops, is no server; and a server
// urls does not hold is one the cluster advertised, which the client adds to the servers it dials.
// A blank connected, which the client returns whenever the connection is not connected (it has
// dropped, drains, or is closed), names no server, so the position is unknown.
func ServerPosition(urls []string, connected string) string {
	if strings.TrimSpace(connected) == "" {
		return "unknown: the client no longer reports it"
	}
	if reached, err := url.Parse(connected); err == nil && reached.Host != "" {
		for index, raw := range urls {
			if sameServer(strings.TrimSpace(raw), reached) {
				return fmt.Sprintf("%d of %d", index+1, len(urls))
			}
		}
	}
	return fmt.Sprintf("one the cluster advertised, beside the %d configured", len(urls))
}

func sameServer(raw string, reached *url.URL) bool {
	if raw == "" {
		return false
	}
	if !strings.Contains(raw, "://") {
		raw = "nats://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Hostname(), reached.Hostname()) {
		return false
	}
	return parsed.Port() == "" || parsed.Port() == reached.Port()
}

// ConnectionError is err printed as its class (ConnectionClass), with err kept beneath it for
// errors.Is and errors.As; nil is nil.
func ConnectionError(err error) error {
	if err == nil {
		return nil
	}
	return connectionError{err}
}

type connectionError struct{ err error }

func (e connectionError) Error() string { return ConnectionClass(e.err) }
func (e connectionError) Unwrap() error { return e.err }

func failureClass(err error) string {
	var dns *net.DNSError
	var address *net.AddrError
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var timeout interface{ Timeout() bool }
	var errno syscall.Errno
	var op *net.OpError
	switch {
	case errors.As(err, &dns):
		return classNameResolution
	case errors.As(err, &address):
		return "the server's address is no host and port the system can dial"
	case errors.As(err, &hostname), errors.As(err, &authority), errors.As(err, &invalid),
		errors.As(err, &verification), errors.As(err, &record):
		return classTLS
	case errors.As(err, &op) && (op.Op == "remote error" || op.Op == "local error") && op.Err != nil &&
		strings.HasPrefix(op.Err.Error(), "tls: "):
		return op.Op + ": " + op.Err.Error()
	case errors.Is(err, context.Canceled):
		return context.Canceled.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.As(err, &timeout) && timeout.Timeout():
		return classTimedOut
	case errors.As(err, &errno):
		return errno.Error()
	case errors.Is(err, io.EOF):
		return io.EOF.Error()
	case errors.Is(err, io.ErrUnexpectedEOF):
		return io.ErrUnexpectedEOF.Error()
	case errors.As(err, &op) && strings.HasPrefix(op.Op, "socks"):
		return socksClass(op.Err)
	}
	return ""
}

var socksReplies = []string{
	"general SOCKS server failure", "connection not allowed by ruleset", "network unreachable", "host unreachable",
	"connection refused", "TTL expired", "command not supported", "address type not supported",
}

func socksClass(err error) string {
	if err != nil {
		if reply, ok := strings.CutPrefix(err.Error(), "unknown error "); ok && slices.Contains(socksReplies, reply) {
			return "the SOCKS5 proxy answered " + reply
		}
	}
	return "the SOCKS5 proxy failed the connection"
}

var natsErrors = []error{
	nats.ErrConnectionClosed, nats.ErrConnectionDraining, nats.ErrDrainTimeout, nats.ErrConnectionReconnecting,
	nats.ErrSecureConnRequired, nats.ErrSecureConnWanted, nats.ErrTimeout, nats.ErrBadTimeout,
	nats.ErrAuthorization, nats.ErrAuthExpired, nats.ErrAuthRevoked, nats.ErrPermissionViolation,
	nats.ErrAccountAuthExpired, nats.ErrNoServers, nats.ErrJsonParse, nats.ErrMaxPayload,
	nats.ErrMultipleTLSConfigs, nats.ErrClientCertOrRootCAsRequired, nats.ErrNoInfoReceived, nats.ErrInvalidConnection,
	nats.ErrInvalidContext, nats.ErrNoDeadlineContext, nats.ErrNoEchoNotSupported, nats.ErrUserButNoSigCB,
	nats.ErrNkeyButNoSigCB, nats.ErrNoUserCB, nats.ErrNkeyAndUser, nats.ErrNkeysNotSupported,
	nats.ErrStaleConnection, nats.ErrTokenAlreadySet, nats.ErrUserInfoAlreadySet, nats.ErrDisconnected,
	nats.ErrHeadersNotSupported, nats.ErrMaxConnectionsExceeded, nats.ErrMaxAccountConnectionsExceeded,
	nats.ErrConnectionNotTLS, nats.ErrMaxSubscriptionsExceeded, nats.ErrWebSocketHeadersAlreadySet,
	nats.ErrServerNotInPool, nats.ErrMixingWebsocketSchemes, nats.ErrSlowConsumer,
	nats.ErrBadHeaderMsg, nats.ErrConsumerNotActive, nats.ErrNoResponders,
}

// ReconnectErrorInterval is how often one connection of the bus (internal/bus) reports a failed
// reconnect attempt. The bus has nats.go retry about once a second forever (ReconnectWait,
// MaxReconnect -1), so an outage of an hour would be thousands of identical lines; one a minute
// still names the outage in every log window that matters.
const ReconnectErrorInterval = time.Minute
