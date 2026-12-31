package cistore

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func droppingDeliveries(t *testing.T, target string) string {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the relay relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	track := func(conn net.Conn) {
		mu.Lock()
		defer mu.Unlock()
		conns = append(conns, conn)
	}
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			track(client)
			go relayDroppingDeliveries(client, server.Host, track)
		}
	}()
	relayed := *server
	relayed.Host = listener.Addr().String()
	return relayed.String()
}

func relayDroppingDeliveries(client net.Conn, target string, track func(net.Conn)) {
	server, err := net.Dial("tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	track(server)
	defer func() {
		_ = server.Close()
		_ = client.Close()
	}()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	from := bufio.NewReader(server)
	for {
		line, err := from.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := bytes.Fields(line)
		if len(fields) < 2 || !(bytes.Equal(fields[0], []byte("MSG")) || bytes.Equal(fields[0], []byte("HMSG"))) {
			if _, err := client.Write(line); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(string(fields[len(fields)-1]))
		if err != nil {
			return
		}
		body := make([]byte, size+2)
		if _, err := io.ReadFull(from, body); err != nil {
			return
		}
		if consumerSent(fields) {
			continue
		}
		if _, err := client.Write(append(line, body...)); err != nil {
			return
		}
	}
}

func consumerSent(fields [][]byte) bool {
	if inbox, ok := bytes.CutPrefix(fields[1], []byte(natsgo.InboxPrefix)); ok && !bytes.Contains(inbox, []byte(".")) {
		return true
	}
	withReply := 5
	if bytes.Equal(fields[0], []byte("HMSG")) {
		withReply = 6
	}
	return len(fields) == withReply && bytes.HasPrefix(fields[3], []byte("$JS.ACK."))
}

var stalledRequestSHA = strings.Repeat("a", 40)

func TestAListingRepairsAWatchWhoseConnectionClosedWhileItsRereadWaited(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), stalledRequestSHA)
	relayed := testnats.Connect(t, droppingDeliveries(t, testnats.URL(t)))
	t.Cleanup(relayed.Close)
	waits := &fakeWaits{}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	requests := newVerifyWatch(t)
	requests.options = append(waits.options(), kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0))

	timedOut := listWhileStalled(t, requests, dispatchWriter(t, relayed).store.kv(), waits)
	clock.advance(timedOut.d)
	timedOut.fire()
	waits.reread(t, 1)
	relayed.Close()

	listed, err := requests.list(testwait.Context(t), dispatchWriter(t, conn).store.kv())
	if err != nil {
		t.Fatalf("a listing through a writer on another connection, once the watch's connection closed while its re-read waited: %v; want the watch made again there", err)
	}
	if len(listed) != 1 || listed[0].Head.SHA != stalledRequestSHA {
		t.Fatalf("the listing on the new connection answered %+v, want the one request the bucket holds", listed)
	}
}
