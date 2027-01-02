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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openReceiverServer(t *testing.T, c clock.Clock, configure ...func(*receiver.Server)) (*receiver.Server, string) {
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
		for _, change := range configure {
			change(server)
		}
		return server.Open()
	}))
	return server, address
}

func serveOnReceiverServer(t *testing.T, rig *routeRig, c clock.Clock) string {
	t.Helper()
	server, address := openReceiverServer(t, c)
	server.Ready(rig.handler, rig.receiver.RefusedByServer, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	})
	return address
}

type refusalLogGate struct {
	entered chan<- string
	release <-chan struct{}
}

func (g refusalLogGate) Write(p []byte) (int, error) {
	g.entered <- string(p)
	<-g.release
	return len(p), nil
}

func TestCompleteSignedRefusalWithBlockedDiagnostic(t *testing.T) {
	_, restore := eventline.InstallForTest(eventline.IntakeReceiver, "refusal-test", io.Discard, eventline.AwaitRolesHeld())
	t.Cleanup(restore)
	for proto, name := range []string{"HTTP1", "HTTP2"} {
		t.Run(name, func(t *testing.T) {
			entered := make(chan string, 1)
			unblock := make(chan struct{})
			release := sync.OnceFunc(func() { close(unblock) })
			served := newRouteRig(t, func(c *receiver.Config) {
				c.Logger = slog.New(slog.NewJSONHandler(refusalLogGate{entered, unblock}, nil))
				c.SlackBound = time.Second
			})
			served.store.put = func(ctx context.Context, _ delivery.Message) error {
				<-ctx.Done()
				return ctx.Err()
			}
			address := serveOnReceiverServer(t, served, clock.Real())
			defer release()

			protocols := new(http.Protocols)
			protocols.SetHTTP1(proto == 0)
			protocols.SetUnencryptedHTTP2(proto == 1)
			transport := &http.Transport{Protocols: protocols}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			request := intaketest.SlackRequest(t, "http://"+address+"/webhook/slack",
				[]byte(`{"type":"event_callback","event_id":"blocked-refusal-log","event":{"type":"app_mention"}}`), time.Now())
			type reply struct {
				status, proto int
				body          string
				err           error
			}
			answered := make(chan reply, 1)
			go func() {
				response, err := client.Do(request.WithContext(ctx))
				if err != nil {
					answered <- reply{err: err}
					return
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				answered <- reply{response.StatusCode, response.ProtoMajor, string(body), err}
			}()

			select {
			case line := <-entered:
				require.Contains(t, line, `"msg":"intake refused"`)
				require.Contains(t, line, `"reason":"store_timeout"`)
			case <-ctx.Done():
				t.Fatal("the signed refusal did not reach the diagnostic writer")
			}
			require.Len(t, served.store.Calls(), 1, "the signed request must reach the queue")

			var got reply
			waited := false
			select {
			case got = <-answered:
			case <-time.After(time.Second):
				waited = true
				release()
				got = testwait.Receive(t, "the response after releasing the diagnostic writer", answered)
			}
			require.NoError(t, got.err)
			require.Equal(t, proto+1, got.proto)
			require.Equal(t, http.StatusServiceUnavailable, got.status)
			require.Equal(t, "intake refused: store_timeout\n", got.body)
			if waited {
				t.Error("complete 503 response arrived only after releasing the refusal diagnostic writer")
			}
		})
	}
}

func TestNoTwoHundredLeavesAfterTheWriteDeadline(t *testing.T) {
	t.Parallel()
	server, address := openReceiverServer(t, clock.Real(), func(s *receiver.Server) {
		receiver.SetWriteTimeout(s, time.Nanosecond)
	})
	served := newRouteRig(t, nil)
	returned := make(chan struct{})
	server.Ready(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		served.handler.ServeHTTP(w, r)
	}), served.receiver.RefusedByServer, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	}()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, intaketest.GitHubRequest(t, "http://"+address+"/webhook/github", "push", "after-the-write-deadline", []byte(`{}`), nil).Write(conn))
	testwait.Receive(t, "the handler to return", returned)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("the sender got %d after the handler's last check of its bound, past the write deadline", response.StatusCode)
	}
	var timeout net.Error
	require.False(t, errors.As(err, &timeout) && timeout.Timeout(), "the server neither answered nor closed the connection: %v", err)
	require.Equal(t, int64(1), intaketest.Count(served.registry, receiver.DeliveriesMetric, map[string]string{"route": "github", "outcome": "stored"}),
		"the handler did not store the delivery and go on to its 2xx:\n%s", served.registry.Text(receiver.DeliveriesMetric))
	require.Len(t, served.store.Calls(), 1, "the delivery must reach the queue")
}

func TestAReceiverRefusalReachesAnUnfinishedTCPUpload(t *testing.T) {
	server, address := openReceiverServer(t, clock.Real())
	served := newRouteRig(t, func(c *receiver.Config) { c.BodyBudget = 1 })
	server.Ready(served.handler, served.receiver.RefusedByServer, nil)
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
			if deadline, bounded := testwait.GiveUpAt(t); bounded {
				require.NoError(t, conn.SetDeadline(deadline))
			}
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
			_, err = reader.ReadByte()
			require.ErrorIs(t, err, io.EOF, "the receiver reset the unfinished upload instead of half-closing its response")
		})
	}
	require.Empty(t, served.store.Calls(), "a refused upload reached storage")
}

func TestSlackBodyAdmissionDeadlineOnUnfinishedHTTP1Uploads(t *testing.T) {
	t.Parallel()
	rig, held, release := holdSlackBodyMemory(t, 2*time.Second)
	defer release()
	address := serveOnReceiverServer(t, rig, clock.Real())
	request := signedRequest(t, delivery.Slack, "/webhook/slack", paddedBody(6000))
	var upload bytes.Buffer
	require.NoError(t, request.Write(&upload))
	prefix := upload.Bytes()[:upload.Len()-1000]

	ctx := testwait.Context(t)
	var connections []net.Conn
	for range 24 {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		if deadline, bounded := ctx.Deadline(); bounded {
			require.NoError(t, conn.SetDeadline(deadline))
		}
		_, err = conn.Write(prefix)
		require.NoError(t, err)
		connections = append(connections, conn)
	}
	for i, conn := range connections {
		response, err := http.ReadResponse(bufio.NewReader(conn), request)
		require.NoError(t, err, "upload %d", i)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, 1, response.ProtoMajor)
		require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
		require.Equal(t, "1", response.Header.Get("Retry-After"), "upload %d got %s", i, body)
		require.Equal(t, "intake refused: no_room\n", string(body))
	}
	require.Len(t, held.Calls(), 1, "only the request holding body memory reached storage")
}

func TestOpeningIntakeQueuesTellsSlackWhenToRetry(t *testing.T) {
	t.Parallel()
	server, address := openReceiverServer(t, clock.Real())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	})
	for _, row := range []struct {
		path  string
		retry string
	}{
		{"/webhook/github", ""},
		{"/webhook/slack", "1"},
	} {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://"+address+row.path, nil)
		require.NoError(t, err)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
		require.Equal(t, row.retry, response.Header.Get("Retry-After"), row.path)
	}
}

func rawGitHubRequest(sender, hook string, body []byte) []byte {
	head := "POST /webhook/github HTTP/1.1\r\nHost: a\r\nContent-Length: " + strconv.Itoa(len(body)) +
		"\r\nX-Hub-Signature-256: " + intaketest.GitHubSignature(intaketest.GitHubSecret, body) +
		"\r\nX-GitHub-Delivery: " + sender + "\r\nX-GitHub-Event: e\r\nX-GitHub-Hook-Installation-Target-Type: t" +
		"\r\nX-GitHub-Hook-ID: " + hook + "\r\n\r\n"
	return append([]byte(head), body...)
}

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

func TestTheLargestHeadsTheServerReadsAreStoredAndOneByteMoreGets431(t *testing.T) {
	t.Parallel()
	served := newRouteRig(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(time.Second + 123456789)
	address := serveOnReceiverServer(t, served, fixedClock{Clock: clock.Real(), at: at})
	small, large := []byte(`{}`), bytes.Repeat([]byte("b"), 512<<10+1)
	hookOf := func(n int) string { return strings.Repeat("5", n) }
	headOf := func(n int, body []byte) int { return len(rawGitHubRequest("x", hookOf(n), body)) - len(body) }
	const ids = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	probes := 0
	next := func() string {
		require.Less(t, probes, len(ids), "the test ran out of one-byte senders' ids")
		probes++
		return ids[probes-1 : probes]
	}
	refused := func(code int) bool { return code == http.StatusRequestHeaderFieldsTooLarge || code == 0 }
	refusals := map[string]int{}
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

	const keptMax = (48 + 8) << 10
	kept := keptMax - headOf(1, large) + 1
	require.Equal(t, keptMax, headOf(kept, large))
	keptSender := next()
	require.Equal(t, []int{http.StatusOK, http.StatusOK},
		count(exchange(t, address, rawGitHubRequest("primer-1", "1", small), rawGitHubRequest(keptSender, hookOf(kept), large))),
		"a head of %d bytes on a kept-alive connection", keptMax)
	require.Equal(t, []int{http.StatusOK, http.StatusRequestHeaderFieldsTooLarge},
		count(exchange(t, address, rawGitHubRequest("primer-2", "1", small), rawGitHubRequest(next(), hookOf(keptMax-headOf(1, small)+2), small))),
		"a head of %d bytes on a kept-alive connection", keptMax+1)

	stored := map[string]delivery.Stored{}
	for _, msg := range served.store.Calls() {
		d, err := delivery.Read(msg)
		require.NoError(t, err)
		stored[d.ID()] = d
	}
	freshDelivery, ok := stored[freshSender]
	require.True(t, ok, "the largest head on a fresh connection is absent")
	require.Equal(t, hookOf(read), freshDelivery.Header.Get("X-GitHub-Hook-ID"))
	require.Equal(t, small, freshDelivery.Body)
	keptDelivery, ok := stored[keptSender]
	require.True(t, ok, "the largest head on a kept-alive connection is absent")
	require.Equal(t, hookOf(kept), keptDelivery.Header.Get("X-GitHub-Hook-ID"))
	require.Equal(t, large, keptDelivery.Body)
	require.True(t, at.Equal(keptDelivery.Received), "received %s, the clock read %s", keptDelivery.Received, at)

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
