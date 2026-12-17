package natscred

import (
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
)

// errProbeDialRefused is the answer of every dial of viewedDialer: the row reads which dialer was
// asked, not what a connection does.
var errProbeDialRefused = errors.New("natscred test: the dial is refused")

// viewedDialer is a connection's dialer that has a probe view (ForProbe), as internal/bus's dialer
// has. It counts the dials made through itself and through its view, and refuses each.
type viewedDialer struct {
	own, viewed atomic.Int32
}

func (d *viewedDialer) Dial(string, string) (net.Conn, error) {
	d.own.Add(1)
	return nil, errProbeDialRefused
}

func (d *viewedDialer) ForProbe() nats.CustomDialer { return probeView{dialer: d} }

// probeView is viewedDialer's probe view.
type probeView struct {
	dialer *viewedDialer
}

func (v probeView) Dial(string, string) (net.Conn, error) {
	v.dialer.viewed.Add(1)
	return nil, errProbeDialRefused
}

// The probe dials through the probe view of its connection's dialer when the dialer has one, and
// never through the dialer itself. internal/bus's dialer moves the loss epoch of the connection it
// serves at each close of a socket it handed out, so the probe's own throwaway connection, dialed
// through it, would end calls of the connection it probes for; the view dials without that. The row
// hands the probe a connection whose options name a dialer of the row's own, which counts the dials
// made through itself and through its view and refuses each, so the probe fails at its dial.
func TestAProbeDialsThroughItsConnectionsProbeView(t *testing.T) {
	t.Parallel()
	dialer := &viewedDialer{}
	nc := &nats.Conn{Opts: nats.GetDefaultOptions()}
	nc.Opts.Servers = []string{"nats://127.0.0.1:4222"}
	nc.Opts.CustomDialer = dialer
	if err := probe(nc, ServiceUser, "token"); err == nil {
		t.Fatal("the probe connected, though every dial of its dialer is refused")
	}
	if own, viewed := dialer.own.Load(), dialer.viewed.Load(); own != 0 || viewed == 0 {
		t.Fatalf("the probe dialed %d times through its connection's dialer and %d times through that dialer's probe view; want none through the dialer and at least one through the view", own, viewed)
	}
}
