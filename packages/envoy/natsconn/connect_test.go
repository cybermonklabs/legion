package natsconn_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

func TestConnectEndsATLSHandshakeTheServerNeverAnswersAtItsTimeout(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	seen := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			_, err = io.Copy(io.Discard, conn)
		}
		seen <- err
	}()
	ended := make(chan error, 1)
	go func() {
		_, err := natsconn.Connect("wss://"+listener.Addr().String(), nats.Timeout(time.Second))
		ended <- err
	}()
	if err := testwait.Receive(t, "the connect to end at its timeout", ended); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the connect ended with %v, want its timeout", err)
	}
	if err := testwait.Receive(t, "the server to see the connection end", seen); err != nil {
		t.Fatalf("the server's read of the connection ended with %v, want its end", err)
	}
}

type recordedConn struct {
	net.Conn
	deadlines *[]time.Time
}

func (c recordedConn) SetDeadline(at time.Time) error {
	*c.deadlines = append(*c.deadlines, at)
	return nil
}

type ownHandshakeDialer struct{ natsconn.DialFunc }

func (ownHandshakeDialer) SkipTLSHandshake() bool { return true }

type ownHandshakeClientDialer struct{ *natsconn.ClientDialer }

func (ownHandshakeClientDialer) SkipTLSHandshake() bool { return true }

// The peer has hung up before the handshake, so each connect ends at once and the first deadline
// of its connection is the one it began the handshake with.
func TestConnectBeginsAHandshakeWithItsTimeoutOnTheCallersOwnDialer(t *testing.T) {
	t.Parallel()
	inURLAlone := func(o *nats.Options) error {
		o.Url, o.Servers = "wss://nats.example.test", nil
		return nil
	}
	for _, row := range []struct {
		name    string
		server  nats.Option
		timeout time.Duration
		want    time.Duration
	}{
		{"its timeout", nil, time.Hour, time.Hour},
		{"nats.go's default for no timeout", nil, 0, nats.DefaultTimeout},
		{"a server that Options.Url alone names", inURLAlone, time.Hour, time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var deadlines []time.Time
			dialer := natsconn.DialFunc(func(context.Context, string, string) (net.Conn, error) {
				conn, peer := net.Pipe()
				return recordedConn{Conn: conn, deadlines: &deadlines}, peer.Close()
			})
			asked := time.Now()
			conn, err := natsconn.Connect("wss://nats.example.test", nats.SetCustomDialer(dialer), nats.SkipHostLookup(), nats.Timeout(row.timeout), row.server)
			ended := time.Now()
			if err == nil {
				conn.Close()
				t.Fatal("the connect to a peer that had hung up succeeded")
			}
			if len(deadlines) == 0 {
				t.Fatalf("the caller's dialer was asked for no connection, or its connection was given no deadline: %v", err)
			}
			if first := deadlines[0]; first.Before(asked.Add(row.want)) || first.After(ended.Add(row.want)) {
				t.Fatalf("the handshake's deadline is %s after the connect was asked for, want %s", first.Sub(asked), row.want)
			}
		})
	}
}

func TestConnectLeavesTheDialerOfAServerWithoutAWebSocket(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	own := ownHandshakeDialer{natsconn.DialFunc((&net.Dialer{}).DialContext)}
	for _, row := range []struct {
		name    string
		options []nats.Option
		kept    func(*nats.Options) bool
	}{
		{"nats.go's own", nil, func(o *nats.Options) bool { return o.CustomDialer == nil && !o.SkipHostLookup }},
		{"the caller's, which makes the handshake itself", []nats.Option{nats.SetCustomDialer(own)}, func(o *nats.Options) bool {
			_, kept := o.CustomDialer.(ownHandshakeDialer)
			return kept
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, err := natsconn.Connect("nats://"+refused, append(row.options, nats.RetryOnFailedConnect(true), nats.ReconnectWait(time.Hour))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if !row.kept(&conn.Opts) {
				t.Fatalf("the connect dials with %T, host lookup skipped: %t", conn.Opts.CustomDialer, conn.Opts.SkipHostLookup)
			}
		})
	}
}

func TestConnectRefusesAWSSServerForADialerThatMakesTheHandshakeItself(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		own  func(natsconn.DialFunc) nats.CustomDialer
	}{
		{"a dialer of its own", func(dial natsconn.DialFunc) nats.CustomDialer { return ownHandshakeDialer{dial} }},
		{"a dialer that embeds a ClientDialer", func(dial natsconn.DialFunc) nats.CustomDialer {
			return ownHandshakeClientDialer{natsconn.NewClientDialer(dial)}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dialled := false
			own := row.own(func(context.Context, string, string) (net.Conn, error) {
				dialled = true
				return nil, errors.New("no server")
			})
			conn, err := natsconn.Connect("wss://nats.example.test", nats.SetCustomDialer(own), nats.SkipHostLookup(), nats.RetryOnFailedConnect(true), nats.ReconnectWait(time.Hour))
			if err == nil {
				conn.Close()
				t.Fatal("the connect was taken, want it refused")
			}
			if dialled {
				t.Fatalf("the connect dialled the server before it ended with %v", err)
			}
		})
	}
}

func TestConnectDialsAWSSServerWithTheCallersNetDialer(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	var dialled []string
	dialer := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		dialled = append(dialled, address)
		return nil
	}}
	if conn, err := natsconn.Connect("wss://"+refused, nats.Dialer(dialer)); err == nil {
		conn.Close()
		t.Fatal("the connect to a refused port succeeded")
	}
	if len(dialled) != 1 || dialled[0] != refused {
		t.Fatalf("the caller's dialer dialled %q, want %q once", dialled, refused)
	}
}
