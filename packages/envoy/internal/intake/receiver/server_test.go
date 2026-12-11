package receiver_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeDeadline is the receiver's server's write deadline (R4), armed when net/http has read a
// request's headers, before the handler runs.
const writeDeadline = 8 * time.Second

func openReceiverServer(t *testing.T) (*receiver.Server, string) {
	t.Helper()
	var server *receiver.Server
	var address string
	require.NoError(t, testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
		server = receiver.NewServer(address, net.JoinHostPort(host, strconv.Itoa(ports[1])), metrics.New(), logger(&logtest.Buffer{}), clock.Real())
		return server.Open()
	}))
	return server, address
}

// heldLine is a log handler that holds each line msg for hold before it writes it through the
// handler under it, and sends the moment the hold began on reached.
type heldLine struct {
	slog.Handler
	msg     string
	hold    time.Duration
	reached chan<- time.Time
}

func (h heldLine) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.msg {
		h.reached <- time.Now()
		time.Sleep(h.hold) // The server's write deadline runs on the wall clock, so the hold does too.
	}
	return h.Handler.Handle(ctx, record)
}

// The receiver's server sends no answer once its write deadline has passed, however late the
// handler writes it (R4): the handler stores a delivery, passes its last check of its bound and
// is then held, at the "intake stored" line it writes before its 2xx, until past the deadline. The
// sender gets no answer at all, so no 2xx.
func TestNoTwoHundredLeavesAfterTheWriteDeadline(t *testing.T) {
	// Not parallel: it holds the handler past the server's 8-second write deadline on the wall clock.
	server, address := openReceiverServer(t)
	reached := make(chan time.Time, 1)
	served := newRouteRig(t, func(c *receiver.Config) {
		// The deadline was armed before the handler ran, so it has passed once this hold, which
		// begins inside the handler, ends.
		c.Logger = slog.New(heldLine{Handler: slog.NewJSONHandler(&logtest.Buffer{}, nil), msg: "intake stored", hold: writeDeadline + 500*time.Millisecond, reached: reached})
	})
	returned := make(chan struct{})
	server.Ready(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		served.handler.ServeHTTP(w, r)
	}), func() bool { return true }, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	}()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, intaketest.GitHubRequest(t, "http://"+address+"/webhook/github", "push", "after-the-write-deadline", []byte(`{}`), nil).Write(conn))
	held := testwait.Receive(t, "the handler to reach its line before the 2xx", reached)
	// A 2xx the server let through comes when the hold ends; this read waits well past that.
	require.NoError(t, conn.SetReadDeadline(held.Add(writeDeadline+5*time.Second)))
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("the sender got %d %s after the handler's last check of its bound, past the write deadline", response.StatusCode, time.Since(held))
	}
	var timeout net.Error
	require.False(t, errors.As(err, &timeout) && timeout.Timeout(), "the server neither answered nor closed the connection: %v", err)
	testwait.Receive(t, "the handler to return", returned)
	require.Equal(t, int64(1), intaketest.Count(served.registry, receiver.DeliveriesMetric, map[string]string{"route": "github", "outcome": "stored"}),
		"the handler did not store the delivery and go on to its 2xx:\n%s", served.registry.Text(receiver.DeliveriesMetric))
	require.True(t, slices.ContainsFunc(served.store.Calls(), func(call string) bool { return strings.HasPrefix(call, "publish ") }), "the delivery never reached the store: %q", served.store.Calls())
}

func TestAReceiverRefusalReachesAnUnfinishedTCPUpload(t *testing.T) {
	// Exercise Server's connection wrapper, not httptest's direct handler path.
	server, address := openReceiverServer(t)
	served := newRouteRig(t, func(c *receiver.Config) { c.BodyBudget = 1 })
	server.Ready(served.handler, func() bool { return true }, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	}()
	for _, row := range []struct {
		name   string
		size   int
		status int
		retry  string
	}{
		{"over the route cap", 25<<20 + 1, http.StatusRequestEntityTooLarge, ""},
		{"no body room", 25 << 20, http.StatusServiceUnavailable, "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
			require.NoError(t, err)
			defer conn.Close()
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.NoError(t, conn.SetDeadline(deadline))
			// More than net/http's 256 KiB early-close drain remains unread, but
			// far less than Content-Length arrives. The client never finishes.
			upload := fmt.Sprintf("POST /webhook/github HTTP/1.1\r\nHost: test\r\nContent-Length: %d\r\n\r\n%s",
				row.size, strings.Repeat("x", 512<<10))
			_, err = io.WriteString(conn, upload)
			require.NoError(t, err)
			reader := bufio.NewReader(conn)
			response, err := http.ReadResponse(reader, nil)
			require.NoError(t, err, "the refusal was lost while closing an unread upload")
			defer response.Body.Close()
			require.Equal(t, row.status, response.StatusCode)
			require.Equal(t, row.retry, response.Header.Get("Retry-After"))
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err, "the refusal was truncated")
			require.NotEmpty(t, body)
			// A TCP half-close delivers FIN after the full response. Closing both
			// directions with unread bytes instead delivers a reset to this peer.
			_, err = reader.ReadByte()
			require.ErrorIs(t, err, io.EOF, "the receiver reset the unfinished upload instead of half-closing its response")
		})
	}
	require.Empty(t, served.store.Calls(), "a refused upload reached storage")
}
