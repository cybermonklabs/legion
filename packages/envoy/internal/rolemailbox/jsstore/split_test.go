package jsstore_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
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

func (l *link) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cut = true
	for _, conn := range l.conns {
		_ = conn.Close()
	}
}

func TestStoreContractBehind(t *testing.T) {
	t.Parallel()
	const size, stream, prefix = 3, "MAILBOXES", "notifications.envoy.mailbox.behind."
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
	store := jsstore.New(connect(t, servers[on].Load().ClientURL()), stream)
	behind := jsstore.New(cutOff, stream)
	const ended, later = prefix + "a.b.ended", prefix + "a.b.later"
	put := func(subject string) rolemailbox.Ref {
		t.Helper()
		if err := store.Put(t.Context(), subject, nil, []byte("x")); err != nil {
			t.Fatal(err)
		}
		c, err := store.Read(t.Context(), subject)
		if err != nil {
			t.Fatal(err)
		}
		return c.Ref
	}
	old := put(ended)
	testwait.Until(t, "the server to store the copy that it will hold alone", func() (string, bool) {
		state, err := servers[off].Load().Jsz(&server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Streams: true})
		if err != nil || len(state.AccountDetails) != 1 || len(state.AccountDetails[0].Streams) != 1 {
			return fmt.Sprintf("%+v, %v", state, err), false
		}
		stored := state.AccountDetails[0].Streams[0].State.LastSeq
		return fmt.Sprintf("sequence %d", stored), stored == 1
	})
	for i := range size {
		if i != off {
			links[i][off].end()
			links[off][i].end()
		}
	}
	testwait.Until(t, "the server that is cut off to have no route", func() (int, bool) {
		routes := servers[off].Load().NumRoutes()
		return routes, routes == 0
	})
	testwait.Until(t, "the server that is cut off to give the old copy to a direct get", func() (string, bool) {
		reply, err := cutOff.Request("$JS.API.DIRECT.GET."+stream+"."+ended, nil, 200*time.Millisecond)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprint(reply.Header), reply.Header.Get("Nats-Sequence") != ""
	})
	if err := store.End(t.Context(), ended, old.Sequence); err != nil {
		t.Fatal(err)
	}
	wrote := put(later)
	if got, err := behind.Read(t.Context(), later); got.Ref != wrote && !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("the copy that was stored later: %+v, %v", got, err)
	}
	if got, err := behind.Read(t.Context(), ended); !errors.Is(err, rolemailbox.ErrGone) && !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("the copy that had ended: %+v, %v", got, err)
	}
	if got, err := behind.Subjects(t.Context(), prefix+"a.b"); !slices.Equal(got, []string{later}) && !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("the list: %q, %v", got, err)
	}
}
