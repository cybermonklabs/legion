//go:build natslive

package natsdial

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/nats-io/nats.go"
)

// A pass dials again only after a failure a later dial can cure: its bound, a lookup's failure, a
// failed call of the system's on the socket, the server's close and a time out. A TLS failure is
// never cured, an EOF beneath it included, and nor is a refusal the server sent, an error of the
// client's own, a URL nats.go cannot read, a protocol error or the caller's end: each of them the
// next dial meets again.
func TestOnlyAFailureADialCanCureIsDialledAgain(t *testing.T) {
	t.Parallel()
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	read := func(err error) error { return &net.OpError{Op: "read", Net: "tcp", Err: err} }
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"the dial's bound", ErrBound, true},
		{"a refusal of the TCP connection", errors.Join(dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), nats.ErrNoServers), true},
		{"a reset", read(os.NewSyscallError("read", syscall.ECONNRESET)), true},
		{"an unreachable network", dial(os.NewSyscallError("connect", syscall.ENETUNREACH)), true},
		{"a lookup's failure", dial(&net.DNSError{Err: "no such host", Name: "nats.natsdial.test", IsNotFound: true}), true},
		{"the server's close", io.EOF, true},
		{"a close in the middle of a line", io.ErrUnexpectedEOF, true},
		{"a time out", read(os.ErrDeadlineExceeded), true},
		{"a refused credential", nats.ErrAuthorization, false},
		{"an expired credential", nats.ErrAuthExpired, false},
		{"a TLS failure", fmt.Errorf("%w: %w", nats.ErrTLS, x509.UnknownAuthorityError{}), false},
		{"a close after the TLS handshake", fmt.Errorf("%w: connection closed by remote after TLS handshake: %w", nats.ErrTLS, io.EOF), false},
		{"a URL nats.go cannot read", &url.Error{Op: "parse", URL: "nats://user:pa/ss@host", Err: errors.New("invalid port")}, false},
		{"websocket and plain URLs mixed", nats.ErrMixingWebsocketSchemes, false},
		{"a protocol error", errors.New("nats: expected 'PONG', got 'HELLO'"), false},
		{"no INFO first", nats.ErrNoInfoReceived, false},
		{"the caller's end", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := curable(tc.err); got != tc.want {
				t.Errorf("curable(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
