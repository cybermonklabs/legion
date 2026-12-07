package idtoken

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// TestALazyVerifierAnswersPastAnIssuerThatNeverAnswers is the case a 404 issuer does not cover: a
// partition or a black-holing proxy accepts the connection and then says nothing. A request that
// needs the issuer must not wait on it past its own deadline, so a verifier asked under a short
// deadline answers ErrIssuerUnavailable, naming the issuer, once that deadline ends; the discovery
// attempt itself runs on under its own bound (discoveryAttemptTimeout).
func TestALazyVerifierAnswersPastAnIssuerThatNeverAnswers(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	// Cleanups run LIFO, so registering the listener's Close second runs it
	// first, which is the order that lets the accept goroutine finish: Close
	// makes the blocked Accept return an error, and that path never touches the
	// channel. Nothing here synchronizes the goroutine's exit — there is no
	// WaitGroup — so this narrows the window for a send on a closed channel
	// rather than closing it. Reaching it would need a connection accepted in
	// the instant before Close and still mid-send. The discovery attempt outlives
	// this test's 300 ms wait, since it runs detached from its caller under
	// discoveryAttemptTimeout, but it dials once: its one GET is accepted and
	// then waits, and net/http does not redial a connection it holds.
	accepted := make(chan net.Conn, 4)
	t.Cleanup(func() {
		close(accepted)
		for conn := range accepted {
			_ = conn.Close()
		}
	})
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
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
