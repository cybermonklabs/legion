package unansweredrelay

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The relay tells its watcher of each whole operation of either side as it passes: the dropped
// publish, which the server never reads, the one after it, and the server's refusal of that one,
// each with the connection it came on. The server is a plain TCP listener that answers a publish
// with the refusal a NATS server sends, so nothing but the relay stands between the two.
func TestTheRelayReportsEachOperationItRelaysOrDrops(t *testing.T) {
	t.Parallel()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	const refusal = `-ERR 'Permissions Violation for Publish to "keys.kept"'` + "\r\n"
	var mu sync.Mutex
	var read []string
	go func() {
		for {
			conn, err := upstream.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				lines := bufio.NewReader(conn)
				for {
					line, err := lines.ReadString('\n')
					if err != nil {
						return
					}
					mu.Lock()
					read = append(read, line)
					mu.Unlock()
					if strings.HasPrefix(line, "PUB keys.kept") {
						_, _ = io.WriteString(conn, refusal)
					}
				}
			}()
		}
	}()

	var seen []Operation
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay, err := Start(listener, "nats://user:secret@"+upstream.Addr().String(), "keys.dropped", Options{Watch: func(op Operation) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, op)
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	relay.Arm(1)
	address, err := url.Parse(relay.URL())
	if err != nil || address.User.String() != "user:secret" || address.Host != listener.Addr().String() {
		t.Fatalf("the relay's URL %q (%v), want the target's credentials at the relay's own address", relay.URL(), err)
	}

	began := time.Now()
	first, err := net.Dial("tcp", address.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if _, err := io.WriteString(first, "PING\r\n"); err != nil {
		t.Fatal(err)
	}
	operations := func(n int) []Operation {
		return testwait.Until(t, fmt.Sprintf("the relay to report %d operations", n), func() ([]Operation, bool) {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(seen), len(seen) >= n
		})
	}
	operations(1)
	second, err := net.Dial("tcp", address.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if _, err := io.WriteString(second, "PUB keys.dropped _INBOX.1 5\r\nfirst\r\nPUB keys.kept _INBOX.2 6\r\nsecond\r\n"); err != nil {
		t.Fatal(err)
	}
	var answer string
	testwait.Returns(t, "the client's read of the server's refusal", func() { answer, err = bufio.NewReader(second).ReadString('\n') })
	if err != nil || answer != refusal {
		t.Fatalf("the client read %q (%v), want the server's refusal", answer, err)
	}

	got := operations(4)
	at := began
	for i := range got {
		if got[i].At.Before(at) {
			t.Errorf("operation %d is reported at %s, before the one ahead of it at %s", i, got[i].At, at)
		}
		at, got[i].At = got[i].At, time.Time{}
	}
	want := []Operation{
		{Connection: 1, Line: "PING\r\n"},
		{Connection: 2, Line: "PUB keys.dropped _INBOX.1 5\r\n", Subject: "keys.dropped", Payload: []byte("first\r\n"), Dropped: true},
		{Connection: 2, Line: "PUB keys.kept _INBOX.2 6\r\n", Subject: "keys.kept", Payload: []byte("second\r\n")},
		{Connection: 2, Line: refusal, FromServer: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the relay reported\n%+v, want\n%+v", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.ContainsFunc(read, func(line string) bool {
		return strings.Contains(line, "keys.dropped") || strings.Contains(line, "first")
	}) {
		t.Errorf("the server read the dropped publish: %q", read)
	}
}
