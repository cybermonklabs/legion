package envoy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerconn/listenerconntest"
)

func TestTheListenerClientKeepsMoreThanTwoIdleConnections(t *testing.T) {
	const atOnce = 10
	var opened atomic.Int32
	arrived, done := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	release := make(chan struct{})
	listener := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			t.Errorf("the stand-in listener was asked %s %s, want GET /v1/sessions alone", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		held := release
		mu.Unlock()
		select {
		case arrived <- struct{}{}:
		case <-done:
			return
		}
		select {
		case <-held:
		case <-done:
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	listener.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	listener.Start()
	t.Cleanup(listener.Close)
	t.Cleanup(func() { close(done) })
	client := New(listener.URL)
	t.Cleanup(client.httpClient.CloseIdleConnections)

	round := func(name string) int32 {
		t.Helper()
		before := opened.Load()
		answered := make(chan error, atOnce)
		for range atOnce {
			go func() {
				_, err := client.Sessions(context.Background())
				answered <- err
			}()
		}
		for i := range atOnce {
			testwait.Receive(t, fmt.Sprintf("read %d of the %s round to reach the stand-in listener", i+1, name), arrived)
		}
		mu.Lock()
		close(release)
		release = make(chan struct{})
		mu.Unlock()
		for i := range atOnce {
			if err := testwait.Receive(t, fmt.Sprintf("answer %d of the %s round", i+1, name), answered); err != nil {
				t.Fatalf("a read of the %s round = %v, want the stand-in's empty list", name, err)
			}
		}
		return opened.Load() - before
	}

	if first := round("first"); first != atOnce {
		t.Fatalf("the first round opened %d connections, want %d: the stand-in holds each read until all have arrived", first, atOnce)
	}
	if second := round("second"); second != 0 {
		t.Fatalf("the second round opened %d new connections, want none: the first round's %d, idle again, carry it", second, atOnce)
	}
}

func TestTheListenerClientClosesAnUnusedConnectionBeforeTheListenerDoes(t *testing.T) {
	listenerconntest.RequireUnusedConnectionClosed(t, func(baseURL string) (*http.Client, func(context.Context) error) {
		client := New(baseURL)
		return client.httpClient, func(ctx context.Context) error {
			_, err := client.Sessions(ctx)
			return err
		}
	})
}

func namedWindow(err error) (string, bool) {
	fields := apirefusal.LogFields(err)
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == "call_window" {
			window, ok := fields[i+1].(string)
			return window, ok
		}
	}
	return "", false
}

func TestAReadItsWindowEndsNamesTheWindowInItsLogFields(t *testing.T) {
	const reads, window = 20, 20 * time.Millisecond
	for _, row := range []struct {
		name   string
		answer func(w http.ResponseWriter)
	}{
		{"a listener that answers nothing", func(http.ResponseWriter) {}},
		{"a listener that stops inside its answer", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, "[")
			w.(http.Flusher).Flush()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				row.answer(w)
				<-r.Context().Done()
			}))
			t.Cleanup(listener.Close)
			client := New(listener.URL, WithTimeout(window))
			t.Cleanup(client.httpClient.CloseIdleConnections)
			for read := range reads {
				_, err := client.Sessions(context.Background())
				if named, ok := namedWindow(err); !errors.Is(err, ErrUnavailable) || !ok || named != window.String() {
					t.Fatalf("read %d, which its %v window ended, = %v, whose log fields name the window %q, %v; want %q, true", read+1, window, err, named, ok, window)
				}
			}
		})
	}
}

func TestTheDefaultListenerClientBoundsEachTransportStepAtFiveSeconds(t *testing.T) {
	client := New("http://listener.invalid")
	transport, ok := client.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the default client's transport is a %T, want *http.Transport", client.httpClient.Transport)
	}
	for _, step := range []struct {
		name string
		got  time.Duration
	}{
		{"dial", client.listenerDialer().Timeout},
		{"TLS handshake", transport.TLSHandshakeTimeout},
		{"response header", transport.ResponseHeaderTimeout},
	} {
		if step.got != 5*time.Second {
			t.Errorf("the default client's %s timeout is %v, want 5s", step.name, step.got)
		}
	}
}

type cancelledOnItsNextCheck struct {
	context.Context
	cancel context.CancelFunc
	armed  atomic.Bool
}

func (c *cancelledOnItsNextCheck) Err() error {
	err := c.Context.Err()
	if c.armed.CompareAndSwap(true, false) {
		c.cancel()
	}
	return err
}

type parentCancellingTransport struct {
	parent        *cancelledOnItsNextCheck
	beforeItsFail bool
}

func (f parentCancellingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.WroteRequest != nil {
		trace.WroteRequest(httptrace.WroteRequestInfo{})
	}
	if f.beforeItsFail {
		f.parent.cancel()
	} else {
		f.parent.armed.Store(true)
	}
	return nil, syscall.ECONNRESET
}

func TestAWrittenSendWhoseCallerEndedItIsNoWindowEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		beforeItsFail bool
	}{
		{"the caller's context ended before the transport failed", true},
		{"the caller's context ended while the client judged the failure", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			parent := &cancelledOnItsNextCheck{Context: base, cancel: cancel}
			client := New("http://listener.invalid", sendIdentity(t), withLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
				withHTTPClient(&http.Client{Transport: parentCancellingTransport{parent: parent, beforeItsFail: row.beforeItsFail}}))
			_, err := client.Send(parent, SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k"})
			if err == nil || errors.Is(err, ErrReceiptTimeout) || errors.Is(err, ErrCallWindow) || !errors.Is(err, ErrUnreachable) {
				t.Fatalf("a written send whose caller ended it = %v, want ErrUnreachable and neither ErrReceiptTimeout nor ErrCallWindow", err)
			}
			if window, ended := namedWindow(err); ended {
				t.Fatalf("the log fields name the window %q of a send whose caller ended it: %v", window, err)
			}
		})
	}
}
