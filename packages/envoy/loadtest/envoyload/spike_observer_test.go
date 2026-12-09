package envoyload

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// observeScript is spike/observe.py, the observer spike.sh runs. The test runs these bytes, the
// script as committed, and the test's build embeds them (go test, and Bazel's embedsrcs), so the
// run reads no file of the checkout.
//
//go:embed spike/observe.py
var observeScript string

// observerUser and observerSubjects are the identity and the subscriptions of each run, those of
// spike.sh's observer of the publish copies.
const observerUser = "capture-observer"

var observerSubjects = []string{"notifications.capture.>", "capture.stream"}

// observerConnect is the part of the observer's CONNECT that names its identity.
type observerConnect struct {
	Name    string `json:"name"`
	User    string `json:"user"`
	Pass    string `json:"pass"`
	Headers bool   `json:"headers"`
}

// observerRun is one run of observe.py, with the test as the NATS server it dials.
type observerRun struct {
	conn *net.TCPConn
	// sent is every byte the peer has written to the observer.
	sent []byte
	// recorded is the observer's standard output, its capture; stderr its standard error.
	recorded, stderr *cmdtest.LockedBuffer
	// replies is every byte the observer has written to the peer, and opening how many of them are
	// its CONNECT, SUB lines and PING.
	replies *cmdtest.LockedBuffer
	opening int
	// closed is closed once the observer has closed its side of the connection, and exited once
	// it has exited, with its end in err.
	closed, exited chan struct{}
	err            error
}

// startObserver starts observe.py against a peer of the test's, waits for its connection and
// checks its opening: a CONNECT with its identity, a SUB of each subject and a PING.
func startObserver(t *testing.T) *observerRun {
	t.Helper()
	// observe.py dials 127.0.0.1 alone, its command line naming only the port, so the peer listens
	// there rather than at an address of testport.ListenLoopback. The observer dials once, and the
	// clients other tests leave behind redial their own servers' addresses, which
	// testport.ListenLoopback puts off 127.0.0.1 on Linux.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan *net.TCPConn, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			accepted <- conn.(*net.TCPConn)
		}
	}()
	r := &observerRun{recorded: &cmdtest.LockedBuffer{}, stderr: &cmdtest.LockedBuffer{}, replies: &cmdtest.LockedBuffer{},
		closed: make(chan struct{}), exited: make(chan struct{})}
	// The observer's own deadline is the moment this test's waits give up, so each run ends at the
	// peer's close and never at that deadline; under -timeout 0 it is a day.
	seconds := "86400"
	if end, bounded := testwait.GiveUpAt(t); bounded {
		seconds = strconv.FormatFloat(time.Until(end).Seconds(), 'f', 3, 64)
	}
	// -u has the observer write each read to its standard output as the read returns, which is how
	// send knows that a read has returned; -c runs the embedded script with spike.sh's arguments.
	cmd := exec.Command("python3", "-u", "-c", observeScript,
		strconv.Itoa(listener.Addr().(*net.TCPAddr).Port), observerUser, strings.Join(observerSubjects, ","), seconds)
	cmd.Stdout, cmd.Stderr = r.recorded, r.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start observe.py: %v", err)
	}
	go func() {
		r.err = cmd.Wait()
		close(r.exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-r.exited
	})

	r.waitFor(t, "the observer to connect", func() bool {
		select {
		case r.conn = <-accepted:
		default:
		}
		return r.conn != nil
	})
	t.Cleanup(func() { _ = r.conn.Close() })
	go func() {
		_, _ = io.Copy(r.replies, r.conn)
		close(r.closed)
	}()
	lines := len(observerSubjects) + 2
	r.waitFor(t, "the observer's CONNECT, SUB lines and PING", func() bool {
		return strings.Count(r.replies.String(), "\r\n") >= lines
	})
	opening := r.replies.String()
	parts := strings.SplitN(opening, "\r\n", lines+1)
	r.opening = len(opening) - len(parts[lines])
	var identity observerConnect
	connect, ok := strings.CutPrefix(parts[0], "CONNECT ")
	ok = ok && json.Unmarshal([]byte(connect), &identity) == nil &&
		identity == observerConnect{Name: observerUser, User: observerUser, Pass: "test", Headers: true}
	for i, subject := range observerSubjects {
		ok = ok && parts[1+i] == "SUB "+subject+" "+strconv.Itoa(i+1)
	}
	if !ok || parts[lines-1] != "PING" {
		t.Fatalf("the observer opened with %q; want a CONNECT as %s with headers on, a SUB of each of %q with its own sid, and a PING",
			parts[:lines], observerUser, observerSubjects)
	}
	return r
}

// waitFor waits through the shared wait until holds, and fails at once, with what the observer
// wrote to standard error, when the observer exits before it does.
func (r *observerRun) waitFor(t *testing.T, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		if holds() {
			return "", true
		}
		select {
		case <-r.exited:
			if holds() {
				return "", true
			}
			t.Fatalf("the observer exited (%v) before %s; its standard error:\n%s", r.err, what, r.stderr.String())
		default:
		}
		return fmt.Sprintf("the observer recorded %q and wrote the peer %q", r.recorded.String(), r.replies.String()), false
	})
}

// send writes data to the observer in one write and waits until the observer has recorded it. The
// observer records each read once the read has returned, and every send but the first begins once
// the observer has recorded each byte sent before it, so no read of the observer's holds bytes of
// two sends: where one send ends, a read of the observer's ends.
func (r *observerRun) send(t *testing.T, data string) {
	t.Helper()
	if _, err := r.conn.Write([]byte(data)); err != nil {
		t.Fatalf("send %q to the observer: %v", data, err)
	}
	r.sent = append(r.sent, data...)
	r.waitFor(t, fmt.Sprintf("the observer to record %q", data), func() bool {
		return r.recorded.Len() >= len(r.sent)
	})
}

// finish closes the peer's side of the connection, as a server that closes the connection does,
// and waits for the observer to close its own side and exit. It checks that the observer recorded
// every byte sent, unchanged, and returns what the observer wrote the peer after its opening: every
// byte it would ever write the peer, since it has closed the connection.
func (r *observerRun) finish(t *testing.T) string {
	t.Helper()
	if err := r.conn.CloseWrite(); err != nil {
		t.Fatalf("close the peer's side of the connection: %v", err)
	}
	testwait.Receive(t, "the observer to close its side of the connection once the peer closed its own", r.closed)
	testwait.Receive(t, "the observer to exit once its connection closed", r.exited)
	if r.err != nil {
		t.Fatalf("the observer exited with %v; its standard error:\n%s", r.err, r.stderr.String())
	}
	if got := r.recorded.String(); got != string(r.sent) {
		t.Errorf("the observer recorded\n%q\nwant every byte the peer sent, unchanged:\n%q", got, r.sent)
	}
	return r.replies.String()[r.opening:]
}

// TestTheSpikeObserverHandlesFragmentedControlFrames: spike/observe.py, run against a peer that
// plays its NATS server and forces receive boundaries between sends, answers a server PING
// with one PONG wherever its reads split it, answers no PING text inside a MSG or HMSG frame's
// headers or payload, and records every byte the peer sent, unchanged.
func TestTheSpikeObserverHandlesFragmentedControlFrames(t *testing.T) {
	const info = `INFO {"server_id":"NDXZ4","server_name":"nats-0","version":"2.15.3","proto":1,"headers":true,"max_payload":1048576}` + "\r\n"

	t.Run("a server PING split across reads gets its PONG", func(t *testing.T) {
		r := startObserver(t)
		// Send INFO, the PONG to the observer's own PING and the start of a PING together. Only
		// send the rest once the observer has captured that fragment.
		r.send(t, info+"PONG\r\nPI")
		r.send(t, "NG\r\n")
		// A PING whose CRLF the reads split.
		r.send(t, "PING\r")
		r.send(t, "\n")
		if got, want := r.finish(t), "PONG\r\nPONG\r\n"; got != want {
			t.Errorf("the observer answered two PINGs its reads split with %q, want %q", got, want)
		}
	})

	t.Run("PING text inside a MSG or HMSG frame gets no PONG", func(t *testing.T) {
		r := startObserver(t)
		r.send(t, info+"PONG\r\n")
		// A payload that, with the frame's closing CRLF, is a PING line.
		r.send(t, "MSG capture.stream 2 4\r\nPING\r\n")
		// Send an HMSG with PING text in its headers and its binary payload in four parts.
		// Split the control line, start one send at the headers' PING, and start the last at the
		// payload's PING line. Capture acknowledgements keep these sends in separate reads.
		head, payload := "NATS/1.0\r\nX-Probe: PING\r\n\r\n", "PING\r\n\x00\xff"
		control := fmt.Sprintf("HMSG notifications.capture.one 1 _INBOX.capture.reply %d %d\r\n", len(head), len(head)+len(payload))
		ping := strings.Index(head, "PING")
		r.send(t, control[:len("HMSG notif")])
		r.send(t, control[len("HMSG notif"):]+head[:ping])
		r.send(t, head[ping:])
		r.send(t, payload+"\r\n")
		// A MSG whose payload is two PING lines, each a read of its own.
		pings := "PING\r\nPING\r\n"
		r.send(t, fmt.Sprintf("MSG capture.stream 2 _INBOX.capture.reply %d\r\n", len(pings)))
		r.send(t, pings[:len("PING\r\n")])
		r.send(t, pings[len("PING\r\n"):]+"\r\n")
		// A server PING after the frames, which their byte counts end before.
		r.send(t, "PING\r\n")
		if got, want := r.finish(t), "PONG\r\n"; got != want {
			t.Errorf("the observer answered frames that hold PING text, then one PING, with %q; want the one PONG %q", got, want)
		}
	})
}
