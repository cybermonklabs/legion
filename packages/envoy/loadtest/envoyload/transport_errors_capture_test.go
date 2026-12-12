package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transportErrorsCaptureCommand is the command that captures testdata/captured/transport-errors.
const transportErrorsCaptureCommand = `cd packages/envoy && go test -count=1 -run '^TestCaptureTransportErrorObservations$' ./loadtest/envoyload/ -capture`

// transportErrorSubject is the subject every row requests: a JetStream API request, which a server
// without JetStream has no responder for unless the row subscribes one.
const transportErrorSubject = "$JS.API.STREAM.INFO.CAPTURE_TRANSPORT"

// transportTimeout is the timeout row's request deadline.
const transportTimeout = time.Second

// transportErrorRows are the rows of the capture, each with the error nats.go returns for it.
var transportErrorRows = []struct {
	row, sentinel string
	err           error
}{
	{"timeout", "nats.ErrTimeout", nats.ErrTimeout},
	{"no_responders", "nats.ErrNoResponders", nats.ErrNoResponders},
	{"other", "nats.ErrConnectionClosed", nats.ErrConnectionClosed},
}

// transportErrorObservation is testdata/captured/transport-errors/<row>.json: one real request on
// a server of the row's own and the native result nats.go returned for it, never a reply made up
// for it. RequesterSent and RequesterReceived are the bytes the requester's socket carried, and
// SubscriberReceived the bytes the non-answering subscriber's socket received up to the end of the
// request's MSG: the request as a subscriber saw it. RequestedAt is just before the call,
// ReceivedAt when the subscriber's socket held the request, ClosedAt just before the requester's
// connection was closed (other) and ReturnedAt just after the call returned.
type transportErrorObservation struct {
	Row                string         `json:"row"`
	Command            string         `json:"command"`
	CapturedAt         time.Time      `json:"captured_at"`
	Server             string         `json:"server"`
	Call               string         `json:"call"`
	Subject            string         `json:"subject"`
	Payload            string         `json:"payload"`
	Timeout            string         `json:"timeout"`
	RequestedAt        time.Time      `json:"requested_at"`
	ReceivedAt         *time.Time     `json:"received_at,omitempty"`
	ClosedAt           *time.Time     `json:"closed_at,omitempty"`
	ReturnedAt         time.Time      `json:"returned_at"`
	Error              transportError `json:"error"`
	SubscriberReceived string         `json:"subscriber_received,omitempty"`
	RequesterSent      string         `json:"requester_sent"`
	RequesterReceived  string         `json:"requester_received"`
}

// transportError is the error a request returned: its text, its Go type, the nats.go sentinel it
// matches with errors.Is, and whether it is that sentinel itself.
type transportError struct {
	Text      string `json:"text"`
	Type      string `json:"type"`
	Sentinel  string `json:"sentinel"`
	Identical bool   `json:"identical"`
}

// transportErrorOf is err's transportError among the rows' sentinels.
func transportErrorOf(err error) transportError {
	e := transportError{Text: err.Error(), Type: fmt.Sprintf("%T", err)}
	for _, row := range transportErrorRows {
		if errors.Is(err, row.err) {
			e.Sentinel, e.Identical = row.sentinel, err == row.err
			break
		}
	}
	return e
}

// TestCaptureTransportErrorObservations makes three real requests, each on a NATS server of its
// own without JetStream (testnats.StartWithoutJetStream): timeout, whose subscriber
// (testnats.AnswerNothingOn) receives the request and never answers, so nats.go returns
// nats.ErrTimeout at the deadline; no_responders, which no subscriber takes, so the server answers
// its no-responder status and nats.go returns nats.ErrNoResponders; and other, whose subscriber
// receives the request before the requester's connection is closed while it still waits, so nats.go
// returns nats.ErrConnectionClosed for a request it sent. Under -capture each row's observation is
// written to testdata/captured/transport-errors/<row>.json; otherwise each committed observation is
// held to its row's shape, and the live request must return the same error.
func TestCaptureTransportErrorObservations(t *testing.T) {
	t.Parallel()
	for _, row := range transportErrorRows {
		t.Run(row.row, func(t *testing.T) {
			t.Parallel()
			live := observeTransportError(t, row.row)
			checkTransportErrorObservation(t, "the live request", live, row.row, row.sentinel, row.err)
			if t.Failed() {
				t.FailNow()
			}
			path := filepath.Join("testdata", "captured", "transport-errors", row.row+".json")
			if *captureFixtures {
				for _, stream := range []string{live.SubscriberReceived, live.RequesterSent, live.RequesterReceived} {
					if !utf8.ValidString(stream) {
						t.Fatalf("the %s row's wire holds bytes a JSON string cannot keep: %q", row.row, stream)
					}
				}
				data, err := json.MarshalIndent(live, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the committed observation (%s captures it): %v", transportErrorsCaptureCommand, err)
			}
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.DisallowUnknownFields()
			var committed transportErrorObservation
			if err := decoder.Decode(&committed); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			checkTransportErrorObservation(t, path, committed, row.row, row.sentinel, row.err)
			if live.Error != committed.Error {
				t.Errorf("the live request returned %+v, the committed observation %+v", live.Error, committed.Error)
			}
		})
	}
}

// observeTransportError makes row's request on a server of its own and returns what it observed.
func observeTransportError(t *testing.T, row string) transportErrorObservation {
	t.Helper()
	server := testnats.StartWithoutJetStream(t)
	subject, payload := transportErrorSubject, fmt.Sprintf(`{"capture":%q}`, row)
	obs := transportErrorObservation{
		Row:        row,
		Command:    transportErrorsCaptureCommand,
		CapturedAt: time.Now().UTC(),
		Server:     "testnats.StartWithoutJetStream: an in-process nats-server of this row's own, JetStream off",
		Call:       fmt.Sprintf("(*nats.Conn).Request(%q, []byte(%q), timeout)", subject, payload),
		Subject:    subject,
		Payload:    payload,
	}
	var subscriber *wireTee
	if row != "no_responders" {
		subscriber = newWireTee(t)
		testnats.AnswerNothingOn(t, connectWireTee(t, server.URL(), "transport-errors-"+row+"-subscriber", subscriber), subject)
	}
	requester := newWireTee(t)
	conn := connectWireTee(t, server.URL(), "transport-errors-"+row+"-requester", requester)
	timeout := transportTimeout
	if row != "timeout" {
		timeout = untilGiveUp(t)
	}
	obs.Timeout = timeout.String()
	type returned struct {
		err error
		at  time.Time
	}
	done := make(chan returned, 1)
	obs.RequestedAt = time.Now()
	go func() {
		_, err := conn.Request(subject, []byte(payload), timeout)
		done <- returned{err, time.Now()}
	}()
	if subscriber != nil {
		received, at := subscriber.awaitReceived(t, "the subscriber's copy of the "+row+" request", func(f WireFrame) bool {
			return f.Op == WireMsg && f.Subject == subject
		})
		obs.SubscriberReceived, obs.ReceivedAt = string(received), &at
	}
	if row == "other" {
		closed := time.Now()
		obs.ClosedAt = &closed
		conn.Close()
	}
	result := testwait.Receive(t, "the "+row+" request's return", done)
	obs.ReturnedAt = result.at
	if result.err == nil {
		t.Fatalf("the %s request was answered", row)
	}
	obs.Error = transportErrorOf(result.err)
	sent, received := requester.streams()
	obs.RequesterSent, obs.RequesterReceived = string(sent), string(received)
	return obs
}

// untilGiveUp is the span from now to the test's give-up moment (testwait.GiveUpAt): the deadline
// of a request that only a status answer or its connection's closing is to end, and no span a test
// reaches under -timeout 0.
func untilGiveUp(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return max(time.Until(end), time.Millisecond)
	}
	return time.Duration(math.MaxInt64)
}

// checkTransportErrorObservation holds an observation, live or committed, to row: the request as
// the requester sent it and, where the row has a subscriber, as that subscriber received it; no
// answer on the requester's inbox but no_responders' status from the server; the times in their
// order; and the native error, the row's sentinel itself.
func checkTransportErrorObservation(t *testing.T, what string, obs transportErrorObservation, row, sentinel string, err error) {
	t.Helper()
	if obs.Row != row || obs.Command != transportErrorsCaptureCommand || obs.Subject != transportErrorSubject || obs.Payload == "" {
		t.Errorf("%s: row %q, command %q, subject %q, payload %q; want row %q, %s and %s", what, obs.Row, obs.Command, obs.Subject, obs.Payload, row, transportErrorsCaptureCommand, transportErrorSubject)
	}
	if want := (transportError{Text: err.Error(), Type: "*errors.errorString", Sentinel: sentinel, Identical: true}); obs.Error != want {
		t.Errorf("%s: the request returned %+v, want %+v", what, obs.Error, want)
	}
	sent := wireFramesOf(t, what+" requester_sent", obs.RequesterSent)
	received := wireFramesOf(t, what+" requester_received", obs.RequesterReceived)
	if len(sent) == 0 || sent[0].Op != WireConnect || len(received) == 0 || received[0].Op != WireInfo {
		t.Fatalf("%s: the requester's socket does not open with its CONNECT and the server's INFO", what)
	}
	var requests []WireFrame
	for _, f := range sent {
		if f.Op == WirePub && f.Subject == obs.Subject {
			requests = append(requests, f)
		}
	}
	if len(requests) != 1 || !strings.HasPrefix(requests[0].Reply, "_INBOX.") || string(requests[0].Payload) != obs.Payload {
		t.Fatalf("%s: the requester sent %+v on %s, want one PUB with an inbox reply and the payload %s", what, requests, obs.Subject, obs.Payload)
	}
	request := requests[0]
	var answers []WireFrame
	for _, f := range received {
		if (f.Op == WireMsg || f.Op == WireHMsg) && f.Subject == request.Reply {
			answers = append(answers, f)
		}
	}
	if obs.ReturnedAt.Before(obs.RequestedAt) {
		t.Errorf("%s: returned at %v, before the request at %v", what, obs.ReturnedAt, obs.RequestedAt)
	}
	if row == "no_responders" {
		// The server's own no-responder status on the request's inbox (nats-server's
		// processInboundClientMsg): NATS/1.0 503, no description, no payload, naming the subject.
		if len(answers) != 1 || answers[0].Op != WireHMsg || answers[0].Header.Status != 503 || answers[0].Header.Description != "" || len(answers[0].Payload) != 0 {
			t.Errorf("%s: the requester's inbox received %+v, want the server's one 503 status", what, answers)
		} else if named, _ := answers[0].Header.Value("Nats-Subject"); named != obs.Subject {
			t.Errorf("%s: the 503 status names %q, want %s", what, named, obs.Subject)
		}
		if obs.SubscriberReceived != "" || obs.ReceivedAt != nil || obs.ClosedAt != nil {
			t.Errorf("%s: a no-responder request has a subscriber's copy, a receipt or a close", what)
		}
		return
	}
	if len(answers) != 0 {
		t.Errorf("%s: the requester's inbox received %+v, want no answer", what, answers)
	}
	copies := wireFramesOf(t, what+" subscriber_received", obs.SubscriberReceived)
	if len(copies) == 0 || copies[0].Op != WireInfo {
		t.Fatalf("%s: the subscriber's socket does not open with the server's INFO", what)
	}
	if last := copies[len(copies)-1]; last.Op != WireMsg || last.Subject != obs.Subject || last.Reply != request.Reply || string(last.Payload) != obs.Payload {
		t.Errorf("%s: the subscriber received %+v last, want the request on %s with the reply %s and its payload", what, last, obs.Subject, request.Reply)
	}
	if obs.ReceivedAt == nil || obs.ReceivedAt.Before(obs.RequestedAt) {
		t.Errorf("%s: the subscriber's receipt at %v is not after the request at %v", what, obs.ReceivedAt, obs.RequestedAt)
	}
	switch row {
	case "timeout":
		timeout, err := time.ParseDuration(obs.Timeout)
		if err != nil || obs.ReturnedAt.Sub(obs.RequestedAt) < timeout || obs.ClosedAt != nil {
			t.Errorf("%s: returned %v after the request with the deadline %q and close %v, want no close and no return before the deadline", what, obs.ReturnedAt.Sub(obs.RequestedAt), obs.Timeout, obs.ClosedAt)
		}
	case "other":
		if obs.ReceivedAt == nil || obs.ClosedAt == nil || obs.ClosedAt.Before(*obs.ReceivedAt) || obs.ReturnedAt.Before(*obs.ClosedAt) {
			t.Errorf("%s: received at %v, closed at %v, returned at %v; want the close after the receipt and the return after the close", what, obs.ReceivedAt, obs.ClosedAt, obs.ReturnedAt)
		}
	}
}

// wireFramesOf reads a whole captured stream.
func wireFramesOf(t *testing.T, what, stream string) []WireFrame {
	t.Helper()
	frames, err := ReadWire(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return frames
}

// wireTee is a nats.go dialer (nats.SetCustomDialer) whose connection keeps the bytes it sent and
// received, as its socket carried them: what a raw socket capture holds.
type wireTee struct {
	ctx      context.Context
	mu       sync.Mutex
	sent     []byte
	received []byte
	// changed is closed and replaced at each change of sent or received.
	changed chan struct{}
}

func newWireTee(t *testing.T) *wireTee {
	return &wireTee{ctx: testwait.Context(t), changed: make(chan struct{})}
}

// connectWireTee connects a plain nats.Conn named name to url through tee, closed when the test
// ends. A server without JetStream takes no testnats.Connect, which waits for JetStream to answer.
func connectWireTee(t *testing.T, url, name string, tee *wireTee) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, nats.Name(name), nats.NoReconnect(), nats.SetCustomDialer(tee))
	if err != nil {
		t.Fatalf("connect %s to %s: %v", name, url, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// Dial dials address and keeps what the connection carries.
func (w *wireTee) Dial(network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(w.ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &wireTeeConn{Conn: conn, tee: w}, nil
}

// keep adds p to stream, under the tee's lock.
func (w *wireTee) keep(stream *[]byte, p []byte) {
	if len(p) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	*stream = append(*stream, p...)
	close(w.changed)
	w.changed = make(chan struct{})
}

// streams are copies of the bytes sent and received so far.
func (w *wireTee) streams() (sent, received []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.sent), slices.Clone(w.received)
}

// awaitReceived waits until the bytes received hold a frame match takes, and returns them up to
// that frame's end with the moment they were read. A partial last frame is one still arriving; a
// malformed stream fails the test.
func (w *wireTee) awaitReceived(t *testing.T, what string, match func(WireFrame) bool) ([]byte, time.Time) {
	t.Helper()
	type reading struct {
		Received string
		Through  int64
		At       time.Time
	}
	got := testwait.UntilChanged(t, what, func() (reading, bool, <-chan struct{}) {
		w.mu.Lock()
		received, changed := slices.Clone(w.received), w.changed
		w.mu.Unlock()
		frames, err := ReadWire(bytes.NewReader(received))
		var wireErr *WireError
		if errors.As(err, &wireErr) && !wireErr.Partial {
			t.Fatalf("%s: the connection received a malformed stream: %v", what, err)
		}
		for _, f := range frames {
			if match(f) {
				return reading{Received: string(received), Through: f.Offset + f.Length, At: time.Now()}, true, changed
			}
		}
		return reading{Received: string(received)}, false, changed
	})
	return []byte(got.Received[:got.Through]), got.At
}

// wireTeeConn is a connection whose reads and writes its tee keeps.
type wireTeeConn struct {
	net.Conn
	tee *wireTee
}

func (c *wireTeeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.tee.keep(&c.tee.received, p[:max(n, 0)])
	return n, err
}

func (c *wireTeeConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.tee.keep(&c.tee.sent, p[:max(n, 0)])
	return n, err
}
