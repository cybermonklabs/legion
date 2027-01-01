package rolestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const zzRole, zzThird = "ACME.reviewer", "ACME.architect"

func zzLease(holder string) []byte {
	return []byte(fmt.Sprintf(`{"v":1,"holder":%q,"session":%q,"epoch":1}`, holder, holder))
}

// zzSkips passes each record of the watch on but those that carry holder, as a server does that passes over a record it cannot load.
type zzSkips struct {
	*heldLeases
	holder string
	mu     sync.Mutex
	on     bool
	count  int
}

func (s *zzSkips) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	s.mu.Lock()
	skip := s.on && strings.Contains(string(entry.Value), s.holder)
	if skip {
		s.count++
	}
	s.mu.Unlock()
	if !skip {
		s.heldLeases.Apply(entry, read)
	}
}

func zzFollow(t *testing.T, conn *nats.Conn, holder string) (*heldLeases, *zzSkips) {
	t.Helper()
	leases, err := OpenBucket(testwait.Context(t), conn, bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	seen := NewSeen(time.Now)
	leases.memory = seen
	h := &heldLeases{bucket: leases, seen: seen, leases: kvwatch.NewCopy(kvwatch.Rows[lease]{
		Decode: func(entry kvwatch.Entry) (lease, bool, error) { return lease{entry.Value, entry.Revision}, true, nil },
	})}
	skips := &zzSkips{heldLeases: h, holder: holder}
	h.watcher = kvwatch.New("role leases", leases.kv, skips, kvwatch.WithLogger(slog.New(slog.DiscardHandler)))
	if err := h.watcher.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.end)
	return h, skips
}

func zzName(value []byte, there bool, err error) string {
	switch {
	case err != nil:
		return "an error"
	case !there:
		return "LEFT OUT"
	case value == nil:
		return "no value"
	case strings.Contains(string(value), "holder-1"):
		return "HOLDER 1"
	case strings.Contains(string(value), "holder-2"):
		return "holder 2"
	}
	return string(value)
}

func zzAsk(t *testing.T, h *heldLeases) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer cancel()
	all, err := h.All(ctx)
	value, there := all[zzRole]
	return zzName(value, there, err)
}

func zzBucket(t *testing.T) (*testnats.Server, string, *nats.Conn, nats.JetStreamContext) {
	t.Helper()
	server, address := testnats.Start(t)
	conn, err := nats.Connect(address, nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleLeasesBucket, Storage: nats.FileStorage})
	if err != nil {
		t.Fatal(err)
	}
	return server, address, conn, js
}

func zzPut(t *testing.T, kv nats.JetStreamContext, key string, value []byte) {
	t.Helper()
	subject := "$KV." + bus.RoleLeasesBucket + "." + key
	testwait.Until(t, "the write of "+key, func() (error, bool) {
		last := uint64(0)
		newest, err := kv.GetLastMsg("KV_"+bus.RoleLeasesBucket, subject)
		if err == nil {
			last = newest.Sequence
		} else if !errors.Is(err, nats.ErrMsgNotFound) {
			return err, false
		}
		_, err = kv.PublishMsg(&nats.Msg{Subject: subject, Data: value, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(last, 10)}}})
		return err, err == nil
	})
}

func zzKnows(t *testing.T, h *heldLeases) {
	t.Helper()
	testwait.Until(t, "the copy to have holder 1", func() (string, bool) { got := zzAsk(t, h); return got, got == "HOLDER 1" })
	if got := zzAsk(t, h); got != "HOLDER 1" {
		t.Fatalf("before the change the copy has %s", got)
	}
}

func zzTally(t *testing.T, name string, got map[string]int) {
	t.Helper()
	t.Logf("ZZ D %s: %v", name, got)
	if got["HOLDER 1"] > 0 || got["LEFT OUT"] > 0 {
		t.Errorf("%s: the copy is whole and says %v", name, got)
	}
}

// The watch passes over holder 2's record and brings a later lease. The leader can read holder 2's record.
func TestZZDTheWatchPassesOverTheNewHolder(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("a later lease %t", later), func(t *testing.T) {
			_, _, conn, kv := zzBucket(t)
			zzPut(t, kv, zzRole, zzLease("holder-1"))
			h, skips := zzFollow(t, conn, "holder-2")
			zzKnows(t, h)
			skips.mu.Lock()
			skips.on = true
			skips.mu.Unlock()
			zzPut(t, kv, zzRole, zzLease("holder-2"))
			if later {
				zzPut(t, kv, zzThird, zzLease("holder-3"))
			}
			got := map[string]int{}
			for range 20 {
				got[zzAsk(t, h)]++
				time.Sleep(50 * time.Millisecond)
			}
			zzTally(t, fmt.Sprintf("model, a later lease %t, passed over %d", later, skips.count), got)
		})
	}
}

type zzProxy struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	shut     bool
	conns    []net.Conn
}

func zzStartProxy(t *testing.T, address string) *zzProxy {
	t.Helper()
	target, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &zzProxy{listener: listener, target: target.Host}
	t.Cleanup(func() { _ = listener.Close(); p.cut() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			if p.shut {
				p.mu.Unlock()
				_ = client.Close()
				continue
			}
			server, err := net.Dial("tcp", p.target)
			if err != nil {
				p.mu.Unlock()
				_ = client.Close()
				continue
			}
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			go func() { _, _ = io.Copy(client, server); _ = client.Close() }()
		}
	}()
	return p
}

func (p *zzProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shut = true
	for _, conn := range p.conns {
		_ = conn.Close()
	}
	p.conns = nil
}

func (p *zzProxy) open() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shut = false
}

// A real damaged record: holder 2 is written and damaged while the copy's connection is away, and a later lease comes.
func TestZZDTheNewHolderIsDamagedOnDisk(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("a later lease %t", later), func(t *testing.T) {
			server, address, _, kv := zzBucket(t)
			zzPut(t, kv, zzRole, zzLease("holder-1"))
			proxy := zzStartProxy(t, address)
			conn, err := nats.Connect("nats://"+proxy.listener.Addr().String(), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond), nats.IgnoreDiscoveredServers())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			h, _ := zzFollow(t, conn, "nobody")
			zzKnows(t, h)
			proxy.cut()
			zzPut(t, kv, zzRole, zzLease("holder-2"))
			server.FlipStored(t, "KV_"+bus.RoleLeasesBucket, zzLease("holder-2"))
			if later {
				zzPut(t, kv, zzThird, zzLease("holder-3"))
			}
			proxy.open()
			got := map[string]int{}
			for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				got[zzAsk(t, h)]++
			}
			zzPut(t, kv, zzThird, zzLease("holder-4"))
			for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				got[zzAsk(t, h)]++
			}
			zzTally(t, fmt.Sprintf("damaged on disk, a later lease %t", later), got)
		})
	}
}
