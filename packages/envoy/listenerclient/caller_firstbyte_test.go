package listenerclient_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// failingConn passes the first allowed bytes of its writes to the connection and then fails every
// write.
type failingConn struct {
	net.Conn
	allowed int
}

func (c *failingConn) Write(b []byte) (int, error) {
	n := min(len(b), c.allowed)
	if n > 0 {
		var err error
		n, err = c.Conn.Write(b[:n])
		c.allowed -= n
		if err != nil {
			return n, err
		}
	}
	if n < len(b) {
		return n, errors.New("the connection broke")
	}
	return n, nil
}

// firstConnectionWrites is a transport whose first connection opens and then lets only allowed
// bytes of the request out; each later connection works. It counts the dials and the connections
// that opened.
func firstConnectionWrites(t *testing.T, allowed int) (transport *http.Transport, dials, opened *atomic.Int32) {
	t.Helper()
	dials, opened = new(atomic.Int32), new(atomic.Int32)
	transport = &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		if opened.Add(1) == 1 {
			return &failingConn{Conn: conn, allowed: allowed}, nil
		}
		return conn, nil
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return transport, dials, opened
}

// Spec R13 and c-writes parts (2), (4) and (5): a write attempt begins when the first byte of its
// request goes out on an open connection, not when the connection opens. An open connection on
// which no byte went out takes a second attempt, keyed or not. After one byte went out, a keyed
// send takes a second attempt with the same key, and an unkeyed write takes none and its outcome
// is unknown. The control: a connection that works carries one request.
func TestAWriteAttemptBeginsWithItsFirstByteOnTheConnection(t *testing.T) {
	t.Parallel()
	const key = "4f1d3c2b-8a9e-4b7c-9d6e-1a2b3c4d5e6f"
	calls := retryCalls()
	send := retryCall{"a keyed send", http.MethodPost, "/v1/messages/send", true, func(ctx context.Context, c *listenerclient.Caller) error {
		_, err := c.Send(ctx, listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one", IdempotencyKey: key}})
		return err
	}, calls[0].done}
	const works = 1 << 20
	for _, tc := range []struct {
		name          string
		call          retryCall
		allowed       int
		connections   int32
		requests      int
		code, applied string
	}{
		{"no byte went out", send, 0, 2, 1, "", ""},
		{"no byte went out", calls[1], 0, 2, 1, "", ""},
		{"no byte went out", calls[2], 0, 2, 1, "", ""},
		{"one byte went out", send, 1, 2, 1, "", ""},
		{"one byte went out", calls[1], 1, 1, 0, "TRANSPORT", listenerclient.AppliedUnknown},
		{"one byte went out", calls[2], 1, 1, 0, "TRANSPORT", listenerclient.AppliedUnknown},
		{"the control, a connection that works", send, works, 1, 1, "", ""},
		{"the control, a connection that works", calls[1], works, 1, 1, "", ""},
	} {
		t.Run(tc.call.name+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(tc.call.method, tc.call.route, listenerclienttest.Answer{Body: tc.call.done})
			transport, dials, opened := firstConnectionWrites(t, tc.allowed)
			err := tc.call.call(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL(), Transport: transport}))
			if tc.code == "" && err != nil {
				t.Fatalf("call = %v; want it done", err)
			}
			if tc.code != "" {
				if e := wantError(t, err, tc.code, tc.applied); e.IdempotencyKey != "" {
					t.Fatalf("an unkeyed write's error names key %q", e.IdempotencyKey)
				}
			}
			requests := f.Requests()
			if dials.Load() != tc.connections || opened.Load() != tc.connections || len(requests) != tc.requests {
				t.Fatalf("%d dials, %d connections and %d requests at the listener; want %d connections and %d requests",
					dials.Load(), opened.Load(), len(requests), tc.connections, tc.requests)
			}
			if !tc.call.keyed {
				return
			}
			if stored := f.Effects(tc.call.route); len(stored) != 1 || idempotencyKey(t, requests[0].Body) != key {
				t.Fatalf("%d stored messages, request key %q; want one, under the call's key %s", len(stored), idempotencyKey(t, requests[0].Body), key)
			}
		})
	}
}
