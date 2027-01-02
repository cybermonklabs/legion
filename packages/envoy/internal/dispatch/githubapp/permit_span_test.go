package githubapp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

// A charged send goes on the call's own bound, which its permit's window ends only before the send
// has written its headers (permitSpan.gate): a send that began within its window gets an answer
// that comes after the window's end, and a send whose connection is not made within its window is
// ended when the window ends, long before the call's own end, and reaches GitHub not at all
// (INFRA-3663).
func TestThePermitSpanEndsOnlyASendThatHasNotBegun(t *testing.T) {
	t.Parallel()
	const window, answer, call = 300 * time.Millisecond, time.Second, time.Minute
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		time.Sleep(answer)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	send := func(t *testing.T, transport *http.Transport) error {
		t.Helper()
		t.Cleanup(transport.CloseIdleConnections)
		bounded, end := context.WithTimeout(t.Context(), call)
		defer end()
		span := newPermitSpan()
		span.open(window)
		gated, stop := span.gate(bounded)
		defer stop()
		request, err := http.NewRequestWithContext(gated, http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := transport.RoundTrip(request)
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	}
	t.Run("a send that began within its window", func(t *testing.T) {
		if err := send(t, http.DefaultTransport.(*http.Transport).Clone()); err != nil {
			t.Fatalf("a send that began within its %s window, answered %s after it came, answered %v, want its answer", window, answer, err)
		}
	})
	t.Run("a send whose connection is not made within its window", func(t *testing.T) {
		before := received.Load()
		released := make(chan struct{})
		t.Cleanup(func() { close(released) })
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-released:
				return nil, net.ErrClosed
			}
		}
		began := time.Now()
		err := send(t, transport)
		if err == nil {
			t.Fatal("a send whose connection was not made within its window answered no error, want the window's end")
		}
		if took := time.Since(began); took >= call/2 {
			t.Fatalf("the send ended %s after it began, want about its %s window, long before the call's %s", took, window, call)
		}
		if sent := received.Load() - before; sent != 0 {
			t.Fatalf("GitHub received %d sends whose connection was not made within the window, want 0", sent)
		}
	})
}

// spanTestRead is a commit-pulls read of a client whose charged sends ask permit while slow is set
// and each go on a connection of their own, which takes dial to make while slow is set. sent counts
// the reads GitHub received.
type spanTestRead struct {
	list          func() error
	sent          atomic.Int32
	slow          atomic.Bool
	slowConnEnded chan struct{}
}

type reportedConn struct {
	net.Conn
	ended func()
}

func (c reportedConn) Close() error {
	defer c.ended()
	return c.Conn.Close()
}

// newSpanTestRead is a spanTestRead whose first read, which looks up the installation and mints its
// token, has gone.
func newSpanTestRead(t *testing.T, dial time.Duration, permit func(context.Context, int64) error) *spanTestRead {
	t.Helper()
	const sha = "abababababababababababababababababababab"
	read := &spanTestRead{slowConnEnded: make(chan struct{}, 1)}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"pull_requests":"read"}}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"span-test-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/repos/acme/widgets/commits/" + sha + "/pulls":
			read.sent.Add(1)
			_, _ = fmt.Fprint(w, `[]`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if !read.slow.Load() {
			return dialer.DialContext(ctx, network, address)
		}
		time.Sleep(dial)
		ended := func() {
			select {
			case read.slowConnEnded <- struct{}{}:
			default:
			}
		}
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			ended()
			return nil, err
		}
		return reportedConn{Conn: conn, ended: ended}, nil
	}
	t.Cleanup(transport.CloseIdleConnections)
	client := pageTestClient(t, base, WithHTTPClient(&http.Client{Transport: transport}), WithRequestTimeout(time.Minute))
	charged := WithRESTInstallationPermit(t.Context(), func(ctx context.Context, installation int64) error {
		if !read.slow.Load() {
			return nil
		}
		return permit(ctx, installation)
	})
	read.list = func() error {
		return client.ListCommitPullRequests(charged, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	}
	if err := read.list(); err != nil || read.sent.Load() != 1 {
		t.Fatalf("the read that looks up the installation and mints its token answered %v after %d sends, want its one send", err, read.sent.Load())
	}
	return read
}

// shortenPermitSpan makes each ask for a permit and each send window of the package span long until
// t ends. A test that calls it is not parallel, so it runs while none of the package's parallel
// tests does.
func shortenPermitSpan(t *testing.T, span time.Duration) {
	t.Helper()
	was := installationPermitSpan
	installationPermitSpan = span
	t.Cleanup(func() { installationPermitSpan = was })
}

// The client sends each charged request on its permit's window: where the connection of a
// commit-pulls send is made only a second after its permit opened a 300 ms window, the send ends
// at the window's end, as a timeout a page read asks again, and GitHub receives nothing, though the
// call's own minute runs on. Without the gate, the send would go on that connection once it is made
// (INFRA-3663).
func TestAChargedSendWhoseSpanEndsBeforeItsConnectionIsNotSent(t *testing.T) {
	// Not parallel: shortenPermitSpan.
	const window, dial = 300 * time.Millisecond, time.Second
	read := newSpanTestRead(t, dial, func(context.Context, int64) error { return nil })
	shortenPermitSpan(t, window)
	read.slow.Store(true)
	began := time.Now()
	err := read.list()
	took := time.Since(began)
	testwait.Receive(t, "the end of the connection made after the window", read.slowConnEnded)
	if late := read.sent.Load() - 1; late != 0 {
		t.Fatalf("GitHub received %d sends whose connection came %s into their %s window, want 0", late, dial, window)
	}
	if err == nil || took >= dial {
		t.Fatalf("the send whose connection came after its window answered %v after %s, want the window's end after about %s", err, took, window)
	}
	if !nettimeout.InChain(err) {
		t.Fatalf("the send whose window ended answered %v, want a timeout, which a page read asks again", err)
	}
}

// A permit granted near the end of its ask's span leaves its send a whole window from the grant:
// where the permit takes 800 ms of a 1 s span and the send's connection takes 600 ms more, the send
// goes 1.4 s after the ask and GitHub answers it. A window from the ask would have ended the send
// 400 ms before its connection was made (INFRA-3663).
func TestASlowPermitLeavesItsSendAWholeWindow(t *testing.T) {
	// Not parallel: shortenPermitSpan.
	const window, granted, dial = time.Second, 800 * time.Millisecond, 600 * time.Millisecond
	read := newSpanTestRead(t, dial, func(context.Context, int64) error {
		time.Sleep(granted)
		return nil
	})
	shortenPermitSpan(t, window)
	read.slow.Store(true)
	if err := read.list(); err != nil {
		t.Fatalf("the read whose permit took %s of its %s span and whose connection took %s more answered %v, want GitHub's answer", granted, window, dial, err)
	}
	if sent := read.sent.Load() - 1; sent != 1 {
		t.Fatalf("GitHub received %d sends of the read whose permit was slow, want 1", sent)
	}
}

// A permit whose ask runs out and that answers nil still sends its request, as a budget that
// refuses no send of a read under way answers once it could not write the send's count: the ask
// ends 300 ms after it began, the permit answers then, and the send goes on a window of its own from
// that answer, and GitHub answers it (INFRA-3663).
func TestAPermitWhoseAskRunsOutStillSendsItsRequest(t *testing.T) {
	// Not parallel: shortenPermitSpan.
	const window = 300 * time.Millisecond
	asks := make(chan time.Duration, 1)
	read := newSpanTestRead(t, 0, func(ctx context.Context, _ int64) error {
		began := time.Now()
		<-ctx.Done()
		asks <- time.Since(began)
		return nil
	})
	shortenPermitSpan(t, window)
	read.slow.Store(true)
	err := read.list()
	asked := testwait.Receive(t, "the permit's ask", asks)
	if err != nil {
		t.Fatalf("the read whose permit answered nil once its %s ask ran out answered %v, want GitHub's answer", window, err)
	}
	if sent := read.sent.Load() - 1; sent != 1 {
		t.Fatalf("GitHub received %d sends of the read whose permit's ask ran out, want 1", sent)
	}
	if asked >= 10*window {
		t.Fatalf("the permit's ask ran %s, want about its %s span", asked, window)
	}
}

// A send net/http makes again of a call's first request asks its permit within the call's own
// bound, not the caller's context: net/http asks the request for its body again (rewindBody, which
// calls GetBody) before its retry loop looks at the request's context, so a send that failed as
// the call's bound ended asks for its body after that end. Where the stand-in transport fails the
// first send at the call's 300 ms bound and then asks for the body again, as net/http's loop does,
// no second permit is asked and the call answers the bound's end as a timeout. Asked on the
// caller's context, the send again would take a permit, waiting up to InstallationPermitSpan on a
// budget, for a send net/http then drops at its context check (INFRA-3663).
func TestASendAgainAfterTheCallsBoundAsksNoPermit(t *testing.T) {
	t.Parallel()
	const sha, bound = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd", 300 * time.Millisecond
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"pull_requests":"read"}}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"resend-test-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	network := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(network.CloseIdleConnections)
	var sends atomic.Int32
	standIn := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(req.URL.Path, "/pulls") {
			return network.RoundTrip(req)
		}
		sends.Add(1)
		<-req.Context().Done()
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		_ = body.Close()
		return nil, context.Cause(req.Context())
	})
	client := pageTestClient(t, base, WithHTTPClient(&http.Client{Transport: standIn}), WithRequestTimeout(bound))
	var asks atomic.Int32
	charged := WithRESTInstallationPermit(t.Context(), func(context.Context, int64) error {
		asks.Add(1)
		return nil
	})
	began := time.Now()
	err := client.ListCommitPullRequests(charged, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	took := time.Since(began)
	if sent := sends.Load(); sent != 1 {
		t.Fatalf("the stand-in transport got %d sends of the read, want 1", sent)
	}
	if asked := asks.Load(); asked != 1 {
		t.Fatalf("the call whose send was asked again after its %s bound ended asked %d permits, want 1: its first send's", bound, asked)
	}
	if !nettimeout.InChain(err) || took >= InstallationPermitSpan/10 {
		t.Fatalf("the call whose send was asked again after its %s bound ended answered %v after %s, want a timeout at its bound", bound, err, took)
	}
}
