package idtoken

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

// TestALazyVerifierAnswersPastAnIssuerThatNeverAnswers is the case a 404 issuer does not cover: a
// partition or a black-holing proxy accepts the connection and then says nothing. A request that
// needs the issuer must not wait on it past its own deadline, so a verifier asked under a short
// deadline answers ErrIssuerUnavailable, naming the issuer, once that deadline ends; the discovery
// attempt itself runs on under its own bound (discoveryAttemptTimeout).
func TestALazyVerifierAnswersPastAnIssuerThatNeverAnswers(t *testing.T) {
	silent, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	accepted := make(chan net.Conn, 4)
	t.Cleanup(func() {
		_ = silent.Close()
		// Draining lets the accept goroutine finish even if its send is blocked.
		for conn := range accepted {
			_ = conn.Close()
		}
	})
	go func() {
		defer close(accepted)
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			accepted <- conn // held open, never written to
		}
	}()

	issuer := "http://" + silent.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	claims, err := NewLazyVerifier(issuer, "dispatch").Verify(ctx, "any-token")
	elapsed := time.Since(start)

	if !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify against a silent issuer = %#v, %v; want an error matching ErrIssuerUnavailable", claims, err)
	}
	if !strings.Contains(err.Error(), issuer) {
		t.Errorf("Verify's error %q does not name the issuer %s", err, issuer)
	}
	if elapsed > 5*time.Second {
		t.Errorf("Verify took %s to give up, want the caller's deadline to bound it", elapsed)
	}
}
