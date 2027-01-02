//go:build natslive

package records_test

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// slowMessages brings a stored message from a server that much later. The questions about streams and their names, which
// each slice asks one after another before its pass, have their answers at once, so the passes run beside each other.
type slowMessages time.Duration

func (by slowMessages) Dial(network, address string) (net.Conn, error) {
	server, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	near, far := net.Pipe()
	type read struct {
		bytes []byte
		due   time.Time
	}
	reads := make(chan read, 1<<14)
	go func() {
		defer close(reads)
		for {
			bytes := make([]byte, 64<<10)
			n, err := server.Read(bytes)
			if n > 0 {
				due := time.Now()
				if strings.Contains(string(bytes[:n]), "stream_msg_get_response") {
					due = due.Add(time.Duration(by))
				}
				reads <- read{bytes[:n], due}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { _ = far.Close() }()
		for next := range reads {
			time.Sleep(time.Until(next.due))
			if _, err := far.Write(next.bytes); err != nil {
				return
			}
		}
	}()
	go func() {
		_, _ = io.Copy(server, far)
		_ = server.Close()
	}()
	return near, nil
}

func TestLiveEverySliceOfAProcessReadsItsSessionsFromASlowStore(t *testing.T) {
	const sessions = 32
	r := newRig(t)
	for of := range native.FanoutSlices {
		name := named(of, true)
		for range sessions {
			session := name()
			r.list(session)
			r.record(session)
		}
	}
	slow := testnats.Connect(t, r.conn.ConnectedUrl(), nats.ReconnectBufSize(-1), nats.SetCustomDialer(slowMessages(600*time.Millisecond)))
	t.Cleanup(slow.Close)
	places, cfg := stores.NewPlaces(), r.cfg
	cfg.Records = func() (*stores.Store, error) {
		return stores.New(stores.Conns{Log: r.conn, Native: slow}, places, stores.SignIn, new(bus.LeaderAsks))
	}
	cfg.Handovers = records.NewHandovers()
	began := time.Now()
	var slices errgroup.Group
	for of := range native.FanoutSlices {
		slices.Go(func() error {
			lists, err := records.New(cfg).Entries(r.ctx, of, r.logID, 1<<40)
			if err != nil || len(lists) != sessions {
				t.Errorf("slice %d starts from %d lists after %s (%v), want %d", of, len(lists), time.Since(began).Round(time.Millisecond), err, sessions)
			}
			return nil
		})
	}
	_ = slices.Wait()
	t.Logf("eight slices read %d sessions in %s", native.FanoutSlices*sessions, time.Since(began).Round(time.Millisecond))
}
