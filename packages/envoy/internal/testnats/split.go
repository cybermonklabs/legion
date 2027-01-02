//go:build unix

package testnats

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const splitSize = 3

// Split is a stream with a copy on each of three servers. Every client may do everything there.
type Split struct {
	// Leader is connected to the server that leads the stream, and Behind to the server that Cut cuts off.
	Leader, Behind *natsgo.Conn

	stream  string
	servers [splitSize]atomic.Pointer[natsserver.Server]
	links   [splitSize][splitSize]*splitLink
	off     int
}

// StartSplit starts three servers and makes the stream on them.
func StartSplit(t testing.TB, stream natsgo.StreamConfig) *Split {
	t.Helper()
	s := &Split{stream: stream.Name, off: -1}
	host := testport.LoopbackIP().String()
	cluster := &Cluster{interest: map[int]*heldInterest{}}
	for from := range splitSize {
		options := &natsserver.Options{
			ServerName: fmt.Sprintf("s%d", from), Host: host, Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true,
			JetStream: true, StoreDir: t.TempDir(),
			Cluster: natsserver.ClusterOpts{Name: "split", Host: host, Port: natsserver.RANDOM_PORT, Advertise: "127.0.0.1:1"},
		}
		for to := range splitSize {
			if to == from {
				continue
			}
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			s.links[from][to] = &splitLink{listener: listener, to: &s.servers[to]}
			go s.links[from][to].serve()
			options.Routes = append(options.Routes, &url.URL{Scheme: "nats-route", Host: listener.Addr().String()})
		}
		srv, err := natsserver.NewServer(options)
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		t.Cleanup(func() {
			srv.Shutdown()
			srv.WaitForShutdown()
		})
		testwait.Until(t, fmt.Sprintf("server %d to listen", from), func() (bool, bool) {
			ready := srv.ReadyForConnections(time.Second)
			return ready, ready
		})
		s.servers[from].Store(srv)
		cluster.Servers = append(cluster.Servers, &Server{name: srv.Name(), url: srv.ClientURL(), srv: srv, started: time.Now(), routing: routeOptionsOf(options)})
	}
	t.Cleanup(cluster.dropInterest)
	var asked string
	cluster.awaitMeta(t, boundOf(t), &asked, false)

	conn := Connect(t, s.servers[0].Load().ClientURL())
	defer conn.Close()
	stream.Replicas = splitSize
	CreateStreamOn(t, conn, stream)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	leader := AwaitStreamCopies(t, js, stream.Name, splitSize).Cluster.Leader
	for i := range splitSize {
		switch srv := s.servers[i].Load(); {
		case srv.Name() == leader:
			s.Leader = Connect(t, srv.ClientURL())
			t.Cleanup(s.Leader.Close)
		case s.off < 0 && !srv.JetStreamIsLeader():
			s.off = i
			s.Behind = Connect(t, srv.ClientURL())
			t.Cleanup(s.Behind.Close)
		}
	}
	return s
}

// Cut cuts the server of Behind off from both others once it holds all that the stream holds now. Its
// clients stay connected. It takes in nothing more, and goes on to answer direct gets.
func (s *Split) Cut(t testing.TB) {
	t.Helper()
	js, err := s.Leader.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(s.stream)
	if err != nil {
		t.Fatal(err)
	}
	last, off := info.State.LastSeq, s.servers[s.off].Load()
	testwait.Until(t, fmt.Sprintf("the server that is to be cut off to store sequence %d", last), func() (string, bool) {
		state, err := off.Jsz(&natsserver.JSzOptions{Account: natsserver.DEFAULT_GLOBAL_ACCOUNT, Streams: true})
		if err != nil || len(state.AccountDetails) != 1 || len(state.AccountDetails[0].Streams) != 1 {
			return fmt.Sprintf("%+v, %v", state, err), false
		}
		stored := state.AccountDetails[0].Streams[0].State.LastSeq
		return fmt.Sprintf("sequence %d", stored), stored == last
	})
	for i := range splitSize {
		if i != s.off {
			s.links[i][s.off].end()
			s.links[s.off][i].end()
		}
	}
	testwait.Until(t, "the server that is cut off to have no route", func() (int, bool) {
		routes := off.NumRoutes()
		return routes, routes == 0
	})
	get, err := json.Marshal(map[string]uint64{"seq": last})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the server that is cut off to answer a direct get", func() (string, bool) {
		reply, err := s.Behind.Request("$JS.API.DIRECT.GET."+s.stream, get, 200*time.Millisecond)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprint(reply.Header), reply.Header.Get(natsgo.JSSequence) != ""
	})
}

type splitLink struct {
	listener net.Listener
	to       *atomic.Pointer[natsserver.Server]

	mu    sync.Mutex
	conns []net.Conn
	cut   bool
}

func (l *splitLink) serve() {
	for {
		from, err := l.listener.Accept()
		if err != nil {
			return
		}
		if !l.join(from) {
			_ = from.Close()
		}
	}
}

func (l *splitLink) join(from net.Conn) bool {
	srv := l.to.Load()
	if srv == nil {
		return false
	}
	to, err := net.Dial("tcp", srv.ClusterAddr().String())
	if err != nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cut {
		_ = to.Close()
		return false
	}
	l.conns = append(l.conns, from, to)
	pass := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		_, _ = to.Close(), from.Close()
	}
	go pass(to, from)
	go pass(from, to)
	return true
}

func (l *splitLink) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cut = true
	for _, conn := range l.conns {
		_ = conn.Close()
	}
}
