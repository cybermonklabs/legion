package jsstore_test

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/mailbox"
	"github.com/sjawhar/envoy/internal/mailbox/jsstore"
	"github.com/sjawhar/envoy/internal/mailbox/mailboxtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type link struct {
	listener net.Listener
	to       *atomic.Pointer[server.Server]

	mu    sync.Mutex
	conns []net.Conn
	cut   bool
}

func (l *link) serve() {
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

func (l *link) join(from net.Conn) bool {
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

func (l *link) set(cut bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cut = cut
	if cut {
		for _, conn := range l.conns {
			_ = conn.Close()
		}
		l.conns = nil
	}
}

func startSplit(t *testing.T, stream, prefix string) mailboxtest.Split {
	t.Helper()
	const size = 3
	var servers [size]atomic.Pointer[server.Server]
	var links [size][size]*link
	host := testport.LoopbackIP().String()
	for from := range size {
		options := &server.Options{
			ServerName: fmt.Sprintf("s%d", from), Host: host, Port: server.RANDOM_PORT, NoLog: true, NoSigs: true,
			JetStream: true, StoreDir: t.TempDir(),
			Cluster: server.ClusterOpts{Name: "split", Host: host, Port: server.RANDOM_PORT, Advertise: "127.0.0.1:1"},
		}
		for to := range size {
			if to == from {
				continue
			}
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			links[from][to] = &link{listener: listener, to: &servers[to]}
			go links[from][to].serve()
			options.Routes = append(options.Routes, &url.URL{Scheme: "nats-route", Host: listener.Addr().String()})
		}
		srv, err := server.NewServer(options)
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
		servers[from].Store(srv)
	}

	conn := connect(t, servers[0].Load().ClientURL())
	testnats.CreateStreamOn(t, conn, streamConfig(stream, prefix, size))
	leader := testnats.AwaitStreamCopies(t, jetStream(t, conn), stream, size).Cluster.Leader
	on, off := -1, -1
	for i := range size {
		switch srv := servers[i].Load(); {
		case srv.Name() == leader:
			on = i
		case !srv.JetStreamIsLeader():
			off = i
		}
	}
	cutOff := connect(t, servers[off].Load().ClientURL())
	behind := jsstore.New(cutOff, stream)
	set := func(cut bool) {
		for i := range size {
			if i != off {
				links[i][off].set(cut)
				links[off][i].set(cut)
			}
		}
	}
	return mailboxtest.Split{
		Store:  jsstore.New(connect(t, servers[on].Load().ClientURL()), stream),
		Behind: func() mailbox.Store { return behind },
		Cut: func(held string) {
			set(true)
			testwait.Until(t, "the server that is cut off to have no route", func() (int, bool) {
				routes := servers[off].Load().NumRoutes()
				return routes, routes == 0
			})
			testwait.Until(t, "the server that is cut off to give the old copy to a direct get", func() (string, bool) {
				reply, err := cutOff.Request("$JS.API.DIRECT.GET."+stream+"."+held, nil, 200*time.Millisecond)
				if err != nil {
					return err.Error(), false
				}
				return fmt.Sprint(reply.Header), reply.Header.Get("Nats-Sequence") != ""
			})
		},
		Heal: func() { set(false) },
	}
}
