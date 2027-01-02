package main

import (
	"bufio"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/exactwait"
)

// What a client sends at once arrives in its order, all of it the relay's time after it was sent.
// Mutant: the relay waits its time after each read (the second part is late by two times).
func TestTheRelayDelaysEachPartOnceAndKeepsTheOrder(t *testing.T) {
	t.Parallel()
	const trip, questions = 100 * time.Millisecond, 20
	client, from := net.Pipe()
	to, server := net.Pipe()
	go delayInto(exactwait.NewClock(t.Context()), to, from, trip)
	began := time.Now()
	go func() {
		for n := range questions {
			_, _ = client.Write([]byte{byte(n)})
		}
		_ = client.Close()
	}()
	for n := range questions {
		got := make([]byte, 1)
		if _, err := io.ReadFull(server, got); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); int(got[0]) != n || took < trip {
			t.Errorf("part %d arrived as number %d after %v, want in its order and not before %v", got[0], n, took, trip)
		}
	}
	if took := time.Since(began); took > questions*trip/2 {
		t.Errorf("%d parts sent at once took %v, want about %v, once for all of them", questions, took, trip)
	}
	if n, err := server.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("after the client's end the server reads %d bytes and %v, want its end", n, err)
	}
}

// An answer through the relay comes no earlier than its time after the question.
func TestTheRelayAddsItsTimeToARoundTrip(t *testing.T) {
	t.Parallel()
	const trip = 5 * time.Millisecond
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		conn, err := server.Accept()
		if err != nil {
			return
		}
		_, _ = io.Copy(conn, conn)
		_ = conn.Close()
	}()
	relayed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = serveRelay(t.Context(), relayed, server.Addr().String(), trip) }()
	client, err := net.Dial("tcp", relayed.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	answers := bufio.NewReader(client)
	for range 3 {
		began := time.Now()
		if _, err := io.WriteString(client, "select 1\n"); err != nil {
			t.Fatal(err)
		}
		if line, err := answers.ReadString('\n'); err != nil || line != "select 1\n" {
			t.Fatalf("the relay answered %q, %v", line, err)
		}
		if took := time.Since(began); took < trip {
			t.Errorf("a round trip took %v, want at least the %v that the relay adds", took, trip)
		}
	}
}

// A run counts only where the relay adds the time that it was asked for, for a relay that oversleeps
// makes the intake look slower than it is.
func TestARelayThatAddsAnotherTimeIsRefused(t *testing.T) {
	t.Parallel()
	const asked = 700 * time.Microsecond
	for added, holds := range map[time.Duration]bool{
		599 * time.Microsecond: false, 600 * time.Microsecond: true, 900 * time.Microsecond: true,
		901 * time.Microsecond: false, 2270 * time.Microsecond: false,
	} {
		if err := tripHolds(added, asked); (err == nil) != holds {
			t.Errorf("%v added where %v was asked for: %v, want it to hold: %t", added, asked, err, holds)
		}
	}
}
