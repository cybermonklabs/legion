package receiver_test

import (
	"bufio"
	"bytes"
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

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeDeadline is the receiver's server's write deadline (R4), armed when net/http has read a
// request's headers, before the handler runs.
const writeDeadline = 8 * time.Second

func openReceiverServer(t *testing.T, c clock.Clock) (*receiver.Server, string) {
	t.Helper()
	var server *receiver.Server
	var address string
	require.NoError(t, testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
		server = receiver.NewServer(address, net.JoinHostPort(host, strconv.Itoa(ports[1])), metrics.New(), logger(&logtest.Buffer{}), c)
		return server.Open()
	}))
	return server, address
}

// serveOnReceiverServer serves rig on a receiver.Server of its own on clock c, its receiver
// recording net/http's header refusals, and answers the public address. The server stops when the
// test ends.
func serveOnReceiverServer(t *testing.T, rig *routeRig, c clock.Clock) string {
	t.Helper()
	server, address := openReceiverServer(t, c)
	server.Ready(rig.handler, rig.receiver.RefusedByServer, func() bool { return true }, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	})
	return address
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
//
//nolint:paralleltest // it holds the handler past the server's 8-second write deadline on the wall clock.
func TestNoTwoHundredLeavesAfterTheWriteDeadline(t *testing.T) {
	server, address := openReceiverServer(t, clock.Real())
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
	}), served.receiver.RefusedByServer, func() bool { return true }, nil)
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
	server, address := openReceiverServer(t, clock.Real())
	served := newRouteRig(t, func(c *receiver.Config) { c.BodyBudget = 1 })
	server.Ready(served.handler, served.receiver.RefusedByServer, func() bool { return true }, nil)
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
			_, err = io.ReadAll(response.Body)
			require.NoError(t, err, "the refusal was truncated")
			// A TCP half-close delivers FIN after the full response. Closing both
			// directions with unread bytes instead delivers a reset to this peer.
			_, err = reader.ReadByte()
			require.ErrorIs(t, err, io.EOF, "the receiver reset the unfinished upload instead of half-closing its response")
		})
	}
	require.Empty(t, served.store.Calls(), "a refused upload reached storage")
}

// rawGitHubRequest is a signed GitHub request from sender with the fewest head bytes beside its
// hook id: each other header the receiver reads, one byte long.
func rawGitHubRequest(sender, hook string, body []byte) []byte {
	head := "POST /webhook/github HTTP/1.1\r\nHost: a\r\nContent-Length: " + strconv.Itoa(len(body)) +
		"\r\nX-Hub-Signature-256: " + intaketest.GitHubSignature(intaketest.GitHubSecret, body) +
		"\r\nX-GitHub-Delivery: " + sender + "\r\nX-GitHub-Event: e\r\nX-GitHub-Hook-Installation-Target-Type: t" +
		"\r\nX-GitHub-Hook-ID: " + hook + "\r\n\r\n"
	return append([]byte(head), body...)
}

// exchange writes each request on one new connection to address, each after the answer to the one
// before, and answers each status: 0 where the connection gave none, as when net/http closes it on
// a sender still writing.
func exchange(t *testing.T, address string, requests ...[]byte) []int {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(20*time.Second)))
	answers := bufio.NewReader(conn)
	codes := make([]int, len(requests))
	for i, request := range requests {
		_, _ = conn.Write(request)
		answer, err := http.ReadResponse(answers, nil)
		if err != nil {
			return codes
		}
		_, _ = io.Copy(io.Discard, answer.Body)
		_ = answer.Body.Close()
		codes[i] = answer.StatusCode
	}
	return codes
}

// net/http reads a request line and headers up to a fixed count of bytes, the public server's
// bound and its 4,096 bytes of slop, on a new connection, and up to 4,096 more on a kept-alive
// one, whose next request it reads ahead before it arms the bound; it answers one byte more 431
// before any handler runs. Every request here runs on the real server and has the fewest head
// bytes beside its hook id. The largest head a new connection takes, found by search, is stored,
// and one byte more gets 431. On a kept-alive connection, the largest head net/http can read, with
// an object body and a received time of the longest form, so that the stored header block is the
// largest any request gives, is stored with its hook id whole and its block within the 65,535
// bytes nats-server stores; one byte more gets 431. Each 431 is counted and logged as a refusal:
// under github where it answers a connection's first request, whose line the receiver read whole,
// and under none where it answers a later request on a kept-alive connection.
func TestTheLargestHeadsTheServerReadsAreStoredAndOneByteMoreGets431(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil, intaketest.BodiesLimit(8<<20))
	at := time.Now().UTC().Truncate(time.Second).Add(time.Second + 123456789)
	address := serveOnReceiverServer(t, served, fixedClock{Clock: clock.Real(), at: at})
	small, large := []byte(`{}`), bytes.Repeat([]byte("b"), delivery.InlineLimit+1)
	hookOf := func(n int) string { return strings.Repeat("5", n) }
	headOf := func(n int, body []byte) int { return len(rawGitHubRequest("x", hookOf(n), body)) - len(body) }
	// Each probe's sender's id is one byte, as few head bytes as an id can take.
	const ids = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	probes := 0
	next := func() string {
		require.Less(t, probes, len(ids), "the test ran out of one-byte senders' ids")
		probes++
		return ids[probes-1 : probes]
	}
	// net/http can answer a sender still writing its headers by closing the connection, so a
	// sender with no answer is refused too.
	refused := func(code int) bool { return code == http.StatusRequestHeaderFieldsTooLarge || code == 0 }
	refusals := map[string]int{} // by the route each 431 counts under
	count := func(codes []int) []int {
		for i, code := range codes {
			if refused(code) {
				route := "github"
				if i > 0 {
					route = string(receiver.NoRoute)
				}
				refusals[route]++
			}
		}
		return codes
	}
	statuses, senders := map[int]int{}, map[int]string{}
	fresh := func(n int) int {
		senders[n] = next()
		statuses[n] = count(exchange(t, address, rawGitHubRequest(senders[n], hookOf(n), small)))[0]
		return statuses[n]
	}
	// The search runs to twice net/http's default bound, so it ends whether or not the server
	// sets one of its own.
	read, cut := 1, 2<<20
	require.False(t, refused(fresh(read)))
	require.True(t, refused(fresh(cut)))
	for cut-read > 1 {
		if n := (read + cut) / 2; refused(fresh(n)) {
			cut = n
		} else {
			read = n
		}
	}
	require.Equal(t, http.StatusOK, statuses[read], "the largest head a new connection takes, %d bytes, was not stored", headOf(read, small))
	freshSender := senders[read]
	require.Equal(t, http.StatusRequestHeaderFieldsTooLarge, fresh(read+1), "a head of %d bytes on a new connection", headOf(read+1, small))

	keptMax := headOf(read, small) + 4096
	kept := read + keptMax - headOf(read, large)
	require.Equal(t, keptMax, headOf(kept, large))
	keptSender := next()
	require.Equal(t, []int{http.StatusOK, http.StatusOK},
		count(exchange(t, address, rawGitHubRequest("primer-1", "1", small), rawGitHubRequest(keptSender, hookOf(kept), large))),
		"a head of %d bytes on a kept-alive connection", keptMax)
	require.Equal(t, []int{http.StatusOK, http.StatusRequestHeaderFieldsTooLarge},
		count(exchange(t, address, rawGitHubRequest("primer-2", "1", small), rawGitHubRequest(next(), hookOf(read+4097), small))),
		"a head of %d bytes on a kept-alive connection", keptMax+1)

	bodies, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	stored := map[string]*nats.Msg{}
	for _, msg := range intaketest.Take(t, rig.JS, delivery.GitHub, int(rig.Stored(t))) {
		d, err := delivery.Read(testnats.Context(t), msg, bodies)
		require.NoError(t, err)
		stored[d.SenderID] = msg
		switch d.SenderID {
		case freshSender:
			require.Equal(t, hookOf(read), d.Hook, "the hook id was not stored whole")
		case keptSender:
			require.Equal(t, hookOf(kept), d.Hook, "the hook id was not stored whole")
			require.Equal(t, large, d.Body)
			require.True(t, at.Equal(d.Received), "received %s, the clock read %s", d.Received, at)
		}
	}
	for _, row := range []struct {
		name, sender string
		head         int
	}{{"new", freshSender, headOf(read, small)}, {"kept-alive", keptSender, keptMax}} {
		msg, ok := stored[row.sender]
		require.True(t, ok, "the largest head on a %s connection is not in the stream", row.name)
		block := wireHeaderBlock(msg.Header)
		t.Logf("the largest head on a %s connection is %d bytes; its stored header block is %d bytes", row.name, row.head, block)
		require.LessOrEqual(t, block, 65_535)
	}
	require.NotEmpty(t, stored[keptSender].Header.Get("Envoy-Intake-Object"), "the kept-alive probe's body is not an object")

	require.Positive(t, refusals[string(receiver.NoRoute)], "no 431 answered a later request on a kept-alive connection")
	for _, route := range []string{"github", string(receiver.NoRoute)} {
		refusal := map[string]string{"route": route, "hook": receiver.UnverifiedHook, "reason": string(receiver.HeadersTooLarge)}
		require.Equal(t, int64(refusals[route]), intaketest.Count(served.registry, receiver.RefusalsMetric, refusal),
			"%s:\n%s", receiver.RefusalsMetric, served.registry.Text(receiver.RefusalsMetric))
		lines := slices.DeleteFunc(intaketest.LinesOf(t, served.logs, receiver.RefusedLine), func(line map[string]any) bool {
			return line["reason"] != string(receiver.HeadersTooLarge) || line["route"] != route
		})
		require.Len(t, lines, refusals[route], "one %q line for each 431 under %s", receiver.RefusedLine, route)
	}
}

// net/http answers a request whose Expect is not 100-continue with its own 417 before any handler
// runs, in the request's own protocol: an HTTP/1.0 request's answer begins "HTTP/1.0 417". That
// refusal is counted and logged as malformed, under the route its request line names, as an
// HTTP/1.1 request's is (TestEveryRefusalReasonIsCountedAndLogged).
func TestAnHTTP10RequestNetHTTPRefusesIsCountedAsMalformed(t *testing.T) {
	t.Parallel()
	served := newRouteRig(t, nil)
	address := serveOnReceiverServer(t, served, clock.Real())
	request := []byte("POST /webhook/github HTTP/1.0\r\nHost: a\r\nExpect: x-intake-test\r\nContent-Length: 2\r\n\r\n{}")
	require.Equal(t, []int{http.StatusExpectationFailed}, exchange(t, address, request))
	refusal := map[string]string{"route": "github", "hook": receiver.UnverifiedHook, "reason": string(receiver.Malformed)}
	require.Equal(t, int64(1), intaketest.Count(served.registry, receiver.RefusalsMetric, refusal),
		"%s:\n%s", receiver.RefusalsMetric, served.registry.Text(receiver.RefusalsMetric))
	lines := intaketest.LinesOf(t, served.logs, receiver.RefusedLine)
	require.Len(t, lines, 1, "one %q line for the 417:\n%s", receiver.RefusedLine, served.logs.String())
	require.Equal(t, string(receiver.Malformed), lines[0]["reason"])
	require.Equal(t, "github", lines[0]["route"])
}
