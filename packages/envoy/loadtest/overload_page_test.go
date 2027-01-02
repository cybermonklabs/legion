package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

func pgStartup(fields ...string) []byte {
	body := binary.BigEndian.AppendUint32(nil, pgProtocolMajor<<16)
	for _, f := range append([]string{"user", "postgres"}, fields...) {
		body = append(append(body, f...), 0)
	}
	body = append(body, 0)
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...)
}

func TestAProxyHoldsTheConnectionsOfTheNamedPoolsAlone(t *testing.T) {
	t.Parallel()
	address, hold, dialed := startHeldProxy(t)
	control := httptest.NewServer(hold.handler())
	defer control.Close()
	echoes := func(conn net.Conn, words []byte, within time.Duration) error {
		if _, err := conn.Write(words); err != nil {
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(within))
		_, err := io.ReadFull(conn, make([]byte, len(words)))
		return err
	}
	open := func() net.Conn {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	const process = " 8b3d66aa-d8f4-4f2e-b050-ee4067937ac4"
	rows := []struct {
		name    string
		startup []byte
		held    bool
		conn    net.Conn
	}{
		{"no name", pgStartup(), true, nil},
		{"an empty name", pgStartup("application_name", ""), true, nil},
		{"the process alone", pgStartup("application_name", process[1:]), true, nil},
		{"a named pool", pgStartup("application_name", "dispatch-horizon"), true, nil},
		{"a named pool of a process", pgStartup("application_name", "dispatch-horizon"+process), true, nil},
		{"another pool", pgStartup("application_name", "dispatch-live"+process), false, nil},
		{"a longer name", pgStartup("application_name", "dispatch-horizon-2"), false, nil},
	}
	for i := range rows {
		rows[i].conn = open()
		if err := echoes(rows[i].conn, rows[i].startup, 5*time.Second); err != nil {
			t.Fatalf("%s, before the hold: %v", rows[i].name, err)
		}
	}
	pools := heldPools(control.URL, []string{poolShared, "dispatch-horizon"}, time.Minute)
	if err := pools.begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		within := 5 * time.Second
		if row.held {
			within = 200 * time.Millisecond
		}
		for what, err := range map[string]error{"open": echoes(row.conn, []byte("statement"), within), "new": echoes(open(), row.startup, within)} {
			if silent := errors.Is(err, os.ErrDeadlineExceeded); silent != row.held || !silent && err != nil {
				t.Errorf("%s, a connection that is %s: %v, want it held: %t", row.name, what, err, row.held)
			}
		}
	}
	if n, want := dialed.Load(), int64(len(rows)+2); n != want {
		t.Errorf("the proxy opened %d connections to the server, want %d: each new one of a held pool would take a place there", n, want)
	}
	if err := pools.end(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		_ = row.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(row.conn, make([]byte, len("statement"))); row.held && err != nil {
			t.Errorf("%s, after the hold: %v", row.name, err)
		}
	}
}

// fakeLive is a server with live pages and the server beside it. While its pools are held, its reads
// wait, and its live reads wait with them where shared is set.
type fakeLive struct {
	shared, leaks, closes bool

	mu     sync.Mutex
	events []string
	pages  []func(id int, body string)
	hold   chan struct{}
}

func (f *fakeLive) wait() {
	f.mu.Lock()
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
}

func (f *fakeLive) page(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	var writing sync.Mutex
	send := func(frame map[string]any) {
		writing.Lock()
		defer writing.Unlock()
		_ = conn.WriteJSON(frame)
	}
	for {
		var ask struct {
			Sub  string `json:"sub"`
			View struct {
				Kind  string `json:"kind"`
				Issue string `json:"issue"`
			} `json:"view"`
			Resume struct {
				Since string `json:"since"`
			} `json:"resume"`
		}
		if conn.ReadJSON(&ask) != nil {
			return
		}
		if f.closes && ask.Resume.Since != "" {
			return
		}
		go func() {
			if f.shared {
				f.wait()
			}
			if ask.View.Kind == "legion_issue" {
				send(map[string]any{"type": "snapshot", "sub": ask.Sub, "seq": "1", "data": map[string]string{"issue": ask.View.Issue}})
				return
			}
			event := func(id int, body string) {
				if f.shared {
					f.wait()
				}
				send(map[string]any{"type": "event", "sub": ask.Sub, "id": strconv.Itoa(id), "event": map[string]string{"body": body}})
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			send(map[string]any{"type": "events_start", "sub": ask.Sub, "since": "0", "replay_complete": true})
			if since, err := strconv.Atoi(ask.Resume.Since); err == nil {
				for id, body := range f.events[since:] {
					send(map[string]any{"type": "event", "sub": ask.Sub, "id": strconv.Itoa(since + id + 1), "event": map[string]string{"body": body}})
				}
			}
			f.pages = append(f.pages, func(id int, body string) { go event(id, body) })
		}()
	}
}

// document serves one document's socket, which closes during a hold where the page's server closes its
// sockets.
func (f *fakeLive) document(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	room := r.PathValue("room")
	go func() {
		for f.closes && r.Context().Err() == nil {
			time.Sleep(5 * time.Millisecond)
			f.mu.Lock()
			held := f.hold != nil
			f.mu.Unlock()
			if held {
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4412, "credential check unanswered"), time.Now().Add(time.Second))
				return
			}
		}
	}()
	for content := crdt.New(); ; {
		_, message, err := conn.ReadMessage()
		if err != nil {
			return
		}
		decoder := encoding.NewDecoder(message)
		_, _ = decoder.ReadVarString()
		if tag, err := decoder.ReadVarUint(); err != nil || tag != hocuspocusSync {
			continue
		}
		if reply, err := ygsync.ApplySyncMessage(content, decoder.RemainingBytes(), nil); err == nil && reply != nil {
			_ = conn.WriteMessage(websocket.BinaryMessage, hocuspocusFrame(room, hocuspocusSync, reply))
		}
	}
}

func TestAPageGetsItsEventsWhileThePoolsOfRequestsAreHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		live  *fakeLive
		fails []string
	}{
		{"live pages with connections of their own", &fakeLive{}, nil},
		{"live reads on the pools of requests", &fakeLive{shared: true}, []string{"the earlier event, resumed", "the new event", "the Legion view, asked for in the hold"}},
		{"a pool that answers requests during the hold", &fakeLive{leaks: true}, []string{"the pools that requests use"}},
		{"a server that closes the sockets", &fakeLive{shared: true, closes: true},
			[]string{"the earlier event, resumed", "the new event", "the Legion view, asked for in the hold", "the socket", "a document's socket"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := row.live
			mux := http.NewServeMux()
			mux.HandleFunc("GET /ws/live", f.page)
			mux.HandleFunc("GET /ws/doc/{room}", f.document)
			mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
				if !f.leaks {
					f.wait()
				}
				_, _ = io.WriteString(w, "{}")
			})
			mux.HandleFunc("POST /freeze", func(http.ResponseWriter, *http.Request) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.hold = make(chan struct{})
			})
			mux.HandleFunc("POST /thaw", func(http.ResponseWriter, *http.Request) {
				f.mu.Lock()
				defer f.mu.Unlock()
				close(f.hold)
				f.hold = nil
			})
			mux.HandleFunc("POST /api/v1/issues/ACME-1/comments", func(w http.ResponseWriter, r *http.Request) {
				var comment struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&comment)
				f.mu.Lock()
				defer f.mu.Unlock()
				f.events = append(f.events, comment.Body)
				for _, tell := range f.pages {
					tell(len(f.events), comment.Body)
				}
				_, _ = fmt.Fprint(w, "{}")
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			r, err := pageHold{page: server.URL, write: server.URL, control: server.URL, token: "token", issue: "ACME-1", document: "ab5fcf6e-e3cd-4c6a-8a41-9b9ac4d7a1b0", pools: []string{poolShared},
				span: 600 * time.Millisecond, askAfter: 50 * time.Millisecond, late: time.Second}.run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var failed []string
			for _, l := range r.lines() {
				if !l.Pass {
					failed = append(failed, l.Step)
				}
			}
			if !strings.HasPrefix(r.Another, "an open socket after ") {
				t.Errorf("a second page in the hold got %q, want an open socket", r.Another)
			}
			if !slices.Equal(failed, row.fails) {
				t.Errorf("the lines that fail are %q, want %q: %+v", failed, row.fails, r.lines())
			}
		})
	}
}
