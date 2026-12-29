package natsconn_test

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"
)

func TestConnectEndsATLSHandshakeTheServerNeverAnswersAtItsTimeout(t *testing.T) {
	t.Parallel()
	silent := tlstimeouttest.Silent(t)
	ended := make(chan error, 1)
	go func() {
		_, err := natsconn.Connect("wss://"+silent, nats.Timeout(time.Second))
		ended <- err
	}()
	if err := testwait.Receive(t, "the connect to end at its timeout", ended); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the connect ended with %v, want its timeout", err)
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

func TestConnectLeavesADialerNatsGoMakesNoHandshakeOn(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	own := ownHandshakeDialer{natsconn.DialFunc((&net.Dialer{}).DialContext)}
	for _, row := range []struct {
		name, scheme string
		options      []nats.Option
		kept         func(*nats.Options) bool
	}{
		{"nats.go's own, for a nats:// server", "nats://", nil, func(o *nats.Options) bool { return o.CustomDialer == nil && !o.SkipHostLookup }},
		{"the caller's, which does the handshake itself", "wss://", []nats.Option{nats.SetCustomDialer(own)}, func(o *nats.Options) bool {
			_, kept := o.CustomDialer.(ownHandshakeDialer)
			return kept
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, err := natsconn.Connect(row.scheme+refused, append(row.options, nats.RetryOnFailedConnect(true), nats.ReconnectWait(time.Hour))...)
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
