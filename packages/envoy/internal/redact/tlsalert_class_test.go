package redact

import (
	"crypto/tls"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/tlsalert/tlsalerttest"
)

// TestATLSAlertIsTheTLSClass: a request that met a real TLS alert over TCP - the server's own, or
// the one the client sent on a record it could not take - is of the class "TLS failed", which
// Go's TLS client returns as a *net.OpError and never as a tls.AlertError. Controls: QUIC's
// tls.AlertError is still that class, and a refused dial is still "connection refused".
func TestATLSAlertIsTheTLSClass(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"the server's TLS alert", tlsalerttest.Get(t, tlsalerttest.Remote(t)), "TLS failed"},
		{"the client's TLS alert on a record it could not take", tlsalerttest.Get(t, tlsalerttest.Local(t)), "TLS failed"},
		{"control: QUIC's tls.AlertError", fmt.Errorf("handshake: %w", tls.AlertError(40)), "TLS failed"},
		{"control: a refused dial", tlsalerttest.Get(t, testport.Refused(t)), "connection refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := Class(row.err).Error(); got != row.want {
				t.Fatalf("Class(%v) = %q, want %q", row.err, got, row.want)
			}
		})
	}
}
