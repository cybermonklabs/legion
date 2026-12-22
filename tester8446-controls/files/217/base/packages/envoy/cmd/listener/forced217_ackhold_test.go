package main

// The forcing of INFRA-8446's control 217 (found-rows-md 217, #10394), added to the tree by the
// control's overlay only: it is no test of its own. The row's test connects its publisher through
// forced217AckHold, a TCP proxy to the hub's NATS server. The proxy forwards every byte both ways
// and holds, once, what the server sends the publisher: once the publisher's first publish to s1's
// agent subject (PUB or HPUB notifications.agent.ses_one_...) reaches the proxy, every byte the
// server sends back to the publisher, the stream's acknowledgement of that publish among them,
// waits until forced217Hold after that moment. The hold is armed before the publish is forwarded
// to the server, so the acknowledgement can never reach the publisher sooner.
//
// forced217Hold is past the bus's own 5 s bound on a publish (bus/nats.go publishBound), which
// the publisher at the fix's merge base arms on the real clock, so that publish fails at the
// row's assertion; and far inside the test's give-up (testwait.GiveUpAt, the binary's deadline
// less 30 s), which the publisher at the fix's head waits to (eventPublisherBounds), so that
// publish is acknowledged and the test goes on.
//
// The hold prints "FORCED 217" once, as it engages, and lines starting "forced217: " with the
// moments the hold began and ended.

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	forced217ID   = "217"
	forced217Hold = 8 * time.Second
)

// forced217Trigger is the start of the protocol line of a publish to s1's agent subject, which
// both a core publish (PUB) and a JetStream publish carrying a message id header (HPUB) end with.
var forced217Trigger = []byte("PUB notifications.agent.ses_one_")

// forced217AckHold starts the proxy and returns uri with its host replaced by the proxy's, the
// user and password kept. The proxy and every connection through it close in t's cleanup.
func forced217AckHold(t *testing.T, uri string) string {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("forced217: parse the server URL %q: %v", uri, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("forced217: listen: %v", err)
	}
	var (
		mu       sync.Mutex
		conns    []net.Conn
		stopped  bool
		wg       sync.WaitGroup
		engaged  atomic.Bool
		until    atomic.Int64 // the hold's end in Unix nanoseconds; 0 until it engages
		released atomic.Bool
	)
	done := make(chan struct{})
	// track keeps c for the cleanup's close, or closes it at once once the cleanup has begun.
	track := func(c net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			_ = c.Close()
			return false
		}
		conns = append(conns, c)
		return true
	}
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		mu.Lock()
		stopped = true
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			if !track(client) || !track(upstream) {
				_ = client.Close()
				_ = upstream.Close()
				return
			}
			closeBoth := func() {
				_ = client.Close()
				_ = upstream.Close()
			}
			wg.Add(2)
			// The publisher to the server: forwarded as read, watched for the trigger.
			go func() {
				defer wg.Done()
				defer closeBoth()
				var tail []byte
				buf := make([]byte, 32<<10)
				for {
					n, err := client.Read(buf)
					if n > 0 {
						if !engaged.Load() {
							seen := append(append([]byte(nil), tail...), buf[:n]...)
							if bytes.Contains(seen, forced217Trigger) && engaged.CompareAndSwap(false, true) {
								now := time.Now()
								until.Store(now.Add(forced217Hold).UnixNano())
								fmt.Println("FORCED " + forced217ID)
								fmt.Printf("forced217: the publisher's first publish to notifications.agent.ses_one_ passed the proxy at %s; what the server sends the publisher waits until %s\n",
									now.UTC().Format(time.RFC3339Nano), now.Add(forced217Hold).UTC().Format(time.RFC3339Nano))
							}
							keep := min(len(seen), len(forced217Trigger)-1)
							tail = seen[len(seen)-keep:]
						}
						if _, err := upstream.Write(buf[:n]); err != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
			// The server to the publisher: each read waits out the hold before it is forwarded.
			go func() {
				defer wg.Done()
				defer closeBoth()
				buf := make([]byte, 32<<10)
				for {
					n, err := upstream.Read(buf)
					if n > 0 {
						if end := until.Load(); end != 0 {
							if wait := time.Until(time.Unix(0, end)); wait > 0 {
								select {
								case <-time.After(wait):
								case <-done:
									if released.CompareAndSwap(false, true) {
										fmt.Printf("forced217: the test's cleanup cut the hold at %s; the held bytes were not forwarded\n", time.Now().UTC().Format(time.RFC3339Nano))
									}
									return
								}
								if released.CompareAndSwap(false, true) {
									fmt.Printf("forced217: the held bytes went on to the publisher at %s\n", time.Now().UTC().Format(time.RFC3339Nano))
								}
							}
						}
						if _, err := client.Write(buf[:n]); err != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	proxied := *server
	proxied.Host = listener.Addr().String()
	return proxied.String()
}
