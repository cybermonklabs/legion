package redact

import (
	"crypto/tls"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/tlsalert/tlsalerttest"
)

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
