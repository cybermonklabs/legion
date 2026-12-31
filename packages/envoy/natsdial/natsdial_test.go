//go:build natslive

package natsdial_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natsdial"
)

const (
	bound     = time.Hour
	firstStep = 20 * time.Minute
)

type network struct {
	lookUp func(ctx context.Context, host string) ([]string, error)
	reach  func(ctx context.Context, address string) (net.Conn, error)
}

func (n network) LookupHost(ctx context.Context, host string) ([]string, error) {
	return n.lookUp(ctx, host)
}

func (n network) DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	return n.reach(ctx, address)
}

type outcome struct {
	conn  *nats.Conn
	err   error
	after time.Duration
}

func connect(t *testing.T, ctx context.Context, servers []string, n network, options ...nats.Option) outcome {
	t.Helper()
	ended := make(chan outcome, 1)
	begun := time.Now()
	go func() {
		conn, err := natsdial.Connect(ctx, servers, natsdial.Options{Resolver: n, Dialer: n, NATS: append(options, nats.DontRandomize())})
		ended <- outcome{conn, err, time.Since(begun)}
	}()
	select {
	case got := <-ended:
		if got.conn != nil {
			t.Cleanup(got.conn.Close)
		}
		return got
	case <-time.After(2 * bound):
		t.Fatalf("the dial still runs %s after its start", 2*bound)
		return outcome{}
	}
}

func wantFailure(t *testing.T, got outcome, after time.Duration, servers int, cause error) {
	t.Helper()
	if got.err == nil {
		t.Fatal("Connect connected, want it to fail")
	}
	if got.after != after {
		t.Errorf("Connect failed after %s, want %s", got.after, after)
	}
	if !errors.Is(got.err, cause) {
		t.Errorf("Connect's error is %v, want %v beneath it", got.err, cause)
	}
	at := "the server"
	if servers > 1 {
		at = fmt.Sprintf("the %d servers", servers)
	}
	if want := "could not connect to NATS at " + at + ": " + natsconn.ConnectionClass(cause); !strings.EqualFold(got.err.Error(), want) {
		t.Errorf("Connect's error reads %q, want %q", got.err, want)
	}
}

func hang(t *testing.T, ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-t.Context().Done():
	}
	return context.Canceled
}

func wait(t *testing.T, d time.Duration) {
	select {
	case <-time.After(d):
	case <-t.Context().Done():
	}
}

const infoLine = `INFO {"server_id":"NATSDIALTEST","server_name":"natsdial-test","version":"2.15.1","proto":1,"headers":true,"max_payload":1048576}` + "\r\n"

func serve(pongs int) net.Conn {
	near, far := net.Pipe()
	go func() {
		defer far.Close()
		if _, err := io.WriteString(far, infoLine); err != nil {
			return
		}
		for lines := bufio.NewScanner(far); lines.Scan(); {
			if lines.Text() != "PING" {
				continue
			}
			if pongs == 0 {
				return
			}
			pongs--
			if _, err := io.WriteString(far, "PONG\r\n"); err != nil {
				return
			}
		}
	}()
	return near
}

func TestOneBoundCoversTheLookupEveryAddressAndEveryServer(t *testing.T) {
	t.Parallel()
	type step func(ctx context.Context) error
	finds := func(context.Context, string) ([]string, error) { return []string{"192.0.2.1", "192.0.2.2"}, nil }
	handshakes := func(t *testing.T, next step) network {
		return network{reach: func(context.Context, string) (net.Conn, error) {
			near, far := net.Pipe()
			open, closed := context.WithCancel(t.Context())
			go func() {
				defer closed()
				_, _ = io.Copy(io.Discard, far)
			}()
			go func() {
				defer far.Close()
				_ = next(open)
			}()
			return near, nil
		}}
	}
	for _, run := range []struct {
		name    string
		servers []string
		network func(t *testing.T, next step) network
	}{
		{"the lookup of every server", []string{"nats://a.example:4222", "nats://b.example:4222"}, func(_ *testing.T, next step) network {
			return network{lookUp: func(ctx context.Context, _ string) ([]string, error) { return nil, next(ctx) }}
		}},
		{"every address of a host", []string{"nats://a.example:4222"}, func(_ *testing.T, next step) network {
			return network{lookUp: finds, reach: func(ctx context.Context, _ string) (net.Conn, error) { return nil, next(ctx) }}
		}},
		{"the handshake of every server", []string{"nats://192.0.2.1:4222", "nats://192.0.2.2:4222"}, handshakes},
		{"the websocket handshake of every server", []string{"ws://192.0.2.1:80", "ws://192.0.2.2:80"}, handshakes},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), bound)
				defer cancel()
				var steps []context.Context
				got := connect(t, ctx, run.servers, run.network(t, func(ctx context.Context) error {
					steps = append(steps, ctx)
					if len(steps) > 1 {
						return hang(t, ctx)
					}
					wait(t, firstStep)
					return errors.New("the first step failed")
				}))
				wantFailure(t, got, bound, len(run.servers), context.DeadlineExceeded)
				synctest.Wait()
				if len(steps) != 2 {
					t.Fatalf("the dial took %d steps, want the first, which fails, and the second, which hangs", len(steps))
				}
				if steps[1].Err() == nil {
					t.Error("the second step goes on after the dial has ended")
				}
			})
		})
	}
}

func TestAConnectionMadeAfterTheBoundIsClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), bound)
		defer cancel()
		late, far := net.Pipe()
		defer far.Close()
		got := connect(t, ctx, []string{"nats://192.0.2.1:4222"}, network{reach: func(context.Context, string) (net.Conn, error) {
			wait(t, bound+firstStep)
			return late, nil
		}})
		wantFailure(t, got, bound, 1, context.DeadlineExceeded)
		time.Sleep(firstStep)
		synctest.Wait()
		_ = far.SetReadDeadline(time.Now())
		if _, err := far.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("a connection that comes after the bound stays open: its other end reads %v, want io.EOF", err)
		}
	})
}

func TestTheCallersContextEndsTheDialAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(firstStep, cancel)
		got := connect(t, ctx, []string{"nats://192.0.2.1:4222"}, network{reach: func(ctx context.Context, _ string) (net.Conn, error) {
			return nil, hang(t, ctx)
		}})
		wantFailure(t, got, firstStep, 1, context.Canceled)
	})
}

func TestAServerThatClosesAfterItsInfoFailsTheDialAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		got := connect(t, t.Context(), []string{"nats://192.0.2.1:4222"}, network{reach: func(context.Context, string) (net.Conn, error) { return serve(0), nil }})
		wantFailure(t, got, 0, 1, io.EOF)
	})
}

func TestAnEarlyCloseMovesTheDialOnToTheNextServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const closes, stands = "192.0.2.1:4222", "192.0.2.2:4222"
		got := connect(t, t.Context(), []string{"nats://" + closes, "nats://" + stands}, network{reach: func(_ context.Context, address string) (net.Conn, error) {
			if address == closes {
				return serve(0), nil
			}
			return serve(math.MaxInt), nil
		}})
		if got.err != nil || got.after != 0 {
			t.Fatalf("Connect ended after %s with the error %v, want a connection at once", got.after, got.err)
		}
		if url := got.conn.ConnectedUrl(); url != "nats://"+stands {
			t.Errorf("the connection reached %q, want the second server", url)
		}
	})
}

func TestASupersededWebsocketClosesWithoutClosingTheSelectedConnection(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	ended := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		if _, err = http.ReadRequest(reader); err == nil {
			_, err = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: keep-alive\r\n\r\n")
		}
		if err == nil {
			_, err = io.Copy(io.Discard, reader)
		}
		ended <- err
	}()
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(host, fmt.Sprint(ports[0]))
	testnats.StartConfig(t, fmt.Sprintf("websocket { listen: %q, no_tls: true }\n", address), nil, true)
	conn, err := natsdial.Connect(testwait.Context(t), []string{"ws://" + listener.Addr().String(), "ws://" + address},
		natsdial.Options{NATS: []nats.Option{nats.DontRandomize()}})
	if err != nil {
		t.Fatalf("Connect after the first websocket rejected its handshake: %v", err)
	}
	t.Cleanup(conn.Close)
	if err := testwait.Receive(t, "the close of the superseded websocket's socket", ended); err != nil {
		t.Errorf("the superseded websocket's socket ended with %v, want its close", err)
	}
	if got := conn.ConnectedUrl(); got != "ws://"+address {
		t.Errorf("Connect selected %q, want the second server", got)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Errorf("the selected connection does not answer: %v", err)
	}
}

func TestARefusedCredentialIsNamedInTheError(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "authorization {\n  user: natsdial\n  password: right\n}\n", nil, false)
	_, err := natsdial.Connect(testwait.Context(t), []string{server}, natsdial.Options{NATS: []nats.Option{nats.UserInfo("natsdial", "wrong")}})
	wantFailure(t, outcome{err: err}, 0, 1, nats.ErrAuthorization)
}

func TestConnectReturnsAConnectionThatOutlivesTheContext(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "", nil, true)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	conn, err := natsdial.Connect(ctx, []string{server}, natsdial.Options{NATS: []nats.Option{nats.Name("natsdial-test")}})
	cancel()
	if err != nil {
		t.Fatalf("Connect to a live server: %v", err)
	}
	t.Cleanup(conn.Close)
	if conn.Opts.Name != "natsdial-test" {
		t.Errorf("the connection is named %q, want the caller's %q", conn.Opts.Name, "natsdial-test")
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Errorf("the connection does not answer after the end of the dial's context: %v", err)
	}
}

func TestTheConnectionNeverReconnects(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		pongs int
		loses func(context.Context, *nats.Conn) error
		why   error
	}{
		{"the server closes it", 1, func(ctx context.Context, conn *nats.Conn) error { _ = conn.FlushWithContext(ctx); return nil }, io.EOF},
		{"a reconnect is forced on it", math.MaxInt, func(_ context.Context, conn *nats.Conn) error { return conn.ForceReconnect() }, nats.ErrNoServers},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), bound)
				defer cancel()
				dials := 0
				got := connect(t, ctx, []string{"nats://192.0.2.1:4222"}, network{reach: func(context.Context, string) (net.Conn, error) {
					dials++
					return serve(run.pongs), nil
				}}, func(o *nats.Options) error {
					o.AllowReconnect, o.MaxReconnect = true, -1
					return nil
				})
				if got.err != nil {
					t.Fatalf("Connect: %v", got.err)
				}
				if err := run.loses(ctx, got.conn); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if !got.conn.IsClosed() || dials != 1 {
					t.Errorf("the connection is %s after %d dials, want it closed after one", got.conn.Status(), dials)
				}
				if err := got.conn.LastError(); !errors.Is(err, run.why) {
					t.Errorf("the connection ended with %v, want %v", err, run.why)
				}
			})
		})
	}
}

func TestTheErrorNamesNATSAndTheServersByTheirCountAlone(t *testing.T) {
	t.Parallel()
	refused := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 4222}, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	unknown := &net.DNSError{Err: "no such host", Name: "hub.example", IsNotFound: true}
	for _, run := range []struct {
		name    string
		servers []string
		cause   error
	}{
		{"one server refuses", []string{"nats://user:secret@192.0.2.1:4222"}, refused},
		{"two servers refuse", []string{"nats://user:secret@192.0.2.1:4222", "nats://user:secret@192.0.2.1:4223"}, refused},
		{"no lookup finds the host", []string{"nats://user:secret@hub.example:4222"}, unknown},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got := connect(t, t.Context(), run.servers, network{
					lookUp: func(context.Context, string) ([]string, error) { return nil, run.cause },
					reach:  func(context.Context, string) (net.Conn, error) { return nil, run.cause },
				})
				wantFailure(t, got, 0, len(run.servers), run.cause)
				for _, part := range []string{"nats://", "user", "secret", "192.0.2.1", "hub.example", ":422"} {
					if strings.Contains(got.err.Error(), part) {
						t.Errorf("Connect's error %q holds %q, a part of a URL", got.err, part)
					}
				}
			})
		})
	}
}

func TestConnectRefusesAListItCannotDial(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		servers []string
		want    string
	}{
		{"no server", nil, "no NATS server URL"},
		{"blank servers", []string{"", " "}, "no NATS server URL"},
		{"a URL nats.go reads other than as written", []string{"nats://user:pa/ss@192.0.2.1:4222"}, "NATS server URL 1 of 1 cannot be read"},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got := connect(t, t.Context(), run.servers, network{reach: func(_ context.Context, address string) (net.Conn, error) {
					t.Errorf("Connect dials %s before it refuses", address)
					return serve(0), nil
				}})
				if got.err == nil || !strings.Contains(got.err.Error(), run.want) {
					t.Fatalf("Connect's refusal is %v, want it to name %q", got.err, run.want)
				}
				if strings.Contains(got.err.Error(), "pa/ss") || strings.Contains(got.err.Error(), "user") {
					t.Errorf("Connect's refusal %q holds a part of a URL", got.err)
				}
			})
		})
	}
}
