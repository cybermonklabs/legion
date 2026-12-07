package apirecord

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// clientWriteWitness runs inside net.Conn.Write, before any byte of that request head is
// handed to the real connection. Server receipt and httptrace callbacks are separate witnesses.
type clientWriteWitness struct {
	t        *testing.T
	dir      string
	late     bool
	attempts atomic.Int32
}

func newClientWriteWitness(t *testing.T, dir string) *clientWriteWitness {
	t.Helper()
	w := &clientWriteWitness{t: t, dir: dir, late: os.Getenv("API_RECORD_LATE_START_VARIANT") == "1"}
	if w.late {
		// Deliberately faulty observer: return the sequence but stage its start outside the
		// journal. Only the client Write below persists it, AFTER the real write returns.
		// Thus the before-write witness must fail, irrespective of receiver scheduling.
		probe := filepath.Join(dir, "late-start.cjs")
		source := `const fs=require('node:fs'),path=require('node:path');const append=fs.appendFileSync;
fs.appendFileSync=function(file,data,...args){
 if(file===path.join(process.env.RUNNER_TEMP,'api-record','journal.jsonl')){
  const row=JSON.parse(String(data));
  if(row.kind==='request_start'){fs.writeFileSync(path.join(process.env.RUNNER_TEMP,'api-record','late-'+row.request_seq),data);return;}
 }
 return append.call(this,file,data,...args);
};`
		if err := os.WriteFile(probe, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("NODE_OPTIONS", "--require="+probe)
	}
	return w
}

func (w *clientWriteWitness) before(attempt int32) {
	data, err := os.ReadFile(filepath.Join(w.dir, "journal.jsonl"))
	found := false
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var row struct {
			Kind string `json:"kind"`
			Seq  string `json:"request_seq"`
		}
		if json.Unmarshal(line, &row) == nil && row.Kind == "request_start" && row.Seq == fmt.Sprint(attempt) {
			found = true
		}
	}
	if err != nil || !found {
		w.t.Errorf("CLIENT-SIDE WRITE WITNESS: attempt %d has no persisted start before net.Conn.Write (read error: %v)", attempt, err)
	}
}

func (w *clientWriteWitness) after(attempt int32) {
	if !w.late {
		return
	}
	data, err := os.ReadFile(filepath.Join(w.dir, fmt.Sprint("late-", attempt)))
	if err != nil {
		w.t.Error(err)
		return
	}
	file, err := os.OpenFile(filepath.Join(w.dir, "journal.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		w.t.Error(err)
		return
	}
	_, err = file.Write(data)
	if err != nil {
		w.t.Error(err)
	}
	if err := file.Close(); err != nil {
		w.t.Error(err)
	}
}

type witnessedConn struct {
	net.Conn
	witness *clientWriteWitness
	h2      bool
}

func (c *witnessedConn) Write(data []byte) (int, error) {
	var attempt int32
	if !c.h2 {
		if bytes.HasPrefix(data, []byte("GET /repos/acme/repo ")) {
			attempt = c.witness.attempts.Add(1)
			c.witness.before(attempt)
		}
	} else {
		frames := bytes.TrimPrefix(data, []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))
		for len(frames) > 0 {
			if len(frames) < 9 {
				return 0, fmt.Errorf("cannot attest a partial HTTP/2 frame header write")
			}
			size := int(frames[0])<<16 | int(frames[1])<<8 | int(frames[2])
			if len(frames) < 9+size {
				return 0, fmt.Errorf("cannot attest a split HTTP/2 frame write")
			}
			if frames[3] == 1 {
				attempt = c.witness.attempts.Add(1)
				c.witness.before(attempt)
			}
			frames = frames[9+size:]
		}
	}
	n, err := c.Conn.Write(data)
	if attempt != 0 {
		c.witness.after(attempt)
	}
	return n, err
}

// The peer counts parsed requests independently of the caller's write trace. Neither count is
// a RoundTrip count: one RoundTrip must replay its failed wire attempt without our intervention.
func assertReplay(t *testing.T, dir string, base *http.Transport, peer *atomic.Int32, witness *clientWriteWitness) {
	t.Helper()
	var writes, connections atomic.Int32
	req, err := http.NewRequest(http.MethodGet, "http://api.github.com/repos/acme/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders: func() { writes.Add(1) },
		GotConn:      func(httptrace.GotConnInfo) { connections.Add(1) },
	}))
	resp, err := New(base).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode != 200 || resp.Request != req {
		t.Fatalf("response changed: status=%d request identity=%t error=%v", resp.StatusCode, resp.Request == req, readErr)
	}
	if writes.Load() != 2 || peer.Load() != 2 || connections.Load() != 2 || witness.attempts.Load() != 2 {
		t.Fatalf("client trace writes=%d, connection writes=%d, peer requests=%d, caller GotConn=%d; want two of each", writes.Load(), witness.attempts.Load(), peer.Load(), connections.Load())
	}
	starts, answers := observations(t, dir, "request_start"), observations(t, dir, "response")
	if len(starts) != 2 || len(answers) != 2 {
		t.Fatalf("two witnessed wire attempts: starts=%d answers=%d, want two of each", len(starts), len(answers))
	}
	for i, start := range starts {
		if start["request_seq"] != fmt.Sprint(i+1) || answers[i]["request_seq"] != start["request_seq"] {
			t.Fatalf("attempt identities: starts=%v answers=%v", starts, answers)
		}
	}
	if answers[0]["status"] != nil || answers[0]["charge_class"] != "unknown" || answers[1]["status"] != "200" {
		t.Fatalf("failed attempt must keep its unknown charge before the answer: %v", answers)
	}
}

func TestHTTP1ReusedConnectionReplayRecordsEachWireAttempt(t *testing.T) {
	dir := recorder(t)
	witness := newClientWriteWitness(t, dir)
	var peer atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/warm" {
			w.WriteHeader(204)
			return
		}
		attempt := peer.Add(1)
		if starts := len(observations(t, dir, "request_start")); starts != int(attempt) {
			t.Errorf("peer received attempt %d before its start: %d starts", attempt, starts)
		}
		if attempt == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	base := localTransport(t, server)
	dial := base.DialContext
	base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &witnessedConn{Conn: conn, witness: witness}, nil
	}
	// Return a fully consumed connection to the idle pool; the peer closes only after it reads
	// the next request, so the failed attempt went to the wire and is replayed deterministically.
	warm, _ := http.NewRequest(http.MethodGet, "http://api.github.com/warm", nil)
	resp, err := base.RoundTrip(warm)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	assertReplay(t, dir, base, &peer, witness)
}

// A minimal independent HTTP/2 peer needs no shared HTTP client or server implementation. It
// counts HEADERS frames, refuses the first stream, and answers the replay with indexed :status
// 200 (RFC 7541 static table index 8). No request field is decoded by the recorder's code.
func TestHTTP2RefusedStreamReplayRecordsEachWireAttempt(t *testing.T) {
	dir := recorder(t)
	witness := newClientWriteWitness(t, dir)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var peer atomic.Int32
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		preface := make([]byte, 24)
		if _, err := io.ReadFull(conn, preface); err != nil {
			done <- err
			return
		}
		if string(preface) != "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" {
			done <- fmt.Errorf("not an HTTP/2 preface")
			return
		}
		frame := func(kind, flags byte, stream uint32, payload []byte) error {
			header := []byte{byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)), kind, flags, 0, 0, 0, 0}
			binary.BigEndian.PutUint32(header[5:], stream)
			_, err := conn.Write(append(header, payload...))
			return err
		}
		if err := frame(4, 0, 0, nil); err != nil {
			done <- err
			return
		}
		for {
			var head [9]byte
			if _, err := io.ReadFull(conn, head[:]); err != nil {
				done <- err
				return
			}
			length := int(head[0])<<16 | int(head[1])<<8 | int(head[2])
			if length > 1<<20 {
				done <- fmt.Errorf("oversized frame")
				return
			}
			payload := make([]byte, length)
			if _, err := io.ReadFull(conn, payload); err != nil {
				done <- err
				return
			}
			stream := binary.BigEndian.Uint32(head[5:]) & 0x7fffffff
			switch {
			case head[3] == 4 && head[4]&1 == 0:
				err = frame(4, 1, 0, nil)
			case head[3] == 6 && head[4]&1 == 0:
				err = frame(6, 1, 0, payload)
			case head[3] == 1:
				attempt := peer.Add(1)
				if starts := len(observations(t, dir, "request_start")); starts != int(attempt) {
					t.Errorf("peer received stream attempt %d before its start: %d starts", attempt, starts)
				}
				if attempt == 1 {
					err = frame(3, 0, stream, []byte{0, 0, 0, 7})
				} else {
					err = frame(1, 5, stream, []byte{0x88})
					done <- err
					return
				}
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	base := &http.Transport{Protocols: protocols, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
		if err != nil {
			return nil, err
		}
		return &witnessedConn{Conn: conn, witness: witness, h2: true}, nil
	}}
	defer base.CloseIdleConnections()
	assertReplay(t, dir, base, &peer, witness)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
