package acpview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/legionacp"
)

type liveRegistry string

func (r liveRegistry) Session(ctx context.Context, sessionID string) (envoy.Session, error) {
	var session envoy.Session
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, string(r)+"/registry/"+sessionID, nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return session, err
	}
	defer func() { _ = response.Body.Close() }()
	return session, json.NewDecoder(response.Body).Decode(&session)
}

type liveDial struct {
	mu    sync.Mutex
	At    time.Time  `json:"at"`
	Error string     `json:"error,omitempty"`
	Ended *time.Time `json:"ended,omitempty"`
	Why   string     `json:"why,omitempty"`

	cancels atomic.Int64
}

type notedEnd struct {
	io.ReadWriteCloser
	dial *liveDial
}

func (n notedEnd) Read(b []byte) (int, error) {
	k, err := n.ReadWriteCloser.Read(b)
	if err != nil {
		n.dial.mu.Lock()
		if n.dial.Ended == nil {
			now := time.Now()
			n.dial.Ended, n.dial.Why = &now, err.Error()
		}
		n.dial.mu.Unlock()
	}
	return k, err
}

func (n notedEnd) Write(b []byte) (int, error) {
	n.dial.cancels.Add(int64(bytes.Count(b, []byte(`"$/cancel_request"`))))
	return n.ReadWriteCloser.Write(b)
}

type livePage struct {
	mu     sync.Mutex
	frames []json.RawMessage
	ended  int
	stop   func()
}

func openLive(source *Source, sessionID string) (*livePage, error) {
	p := &livePage{}
	stop, err := source.Subscribe(sessionID, func(frame agentstream.Frame) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if frame == nil {
			p.ended++
			return
		}
		p.frames = append(p.frames, json.RawMessage(frame))
	})
	if err != nil {
		return nil, err
	}
	p.stop = stop
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	answer, err := source.Replay(ctx, sessionID)
	if err != nil {
		stop()
		return nil, err
	}
	var whole replayFrame
	if err := json.Unmarshal(answer, &whole); err != nil {
		stop()
		return nil, err
	}
	p.mu.Lock()
	p.frames = append(whole.Frames, p.frames...)
	p.mu.Unlock()
	return p, nil
}

func (p *livePage) shows(t *testing.T) (string, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return newScreen(t).apply(p.frames).text(), p.ended
}

// liveRead is what one step of a page took: the time, the bytes from and to the agent, and the requests for
// a part of the history.
type liveRead struct {
	Ms       float64  `json:"ms"`
	In       int64    `json:"in"`
	Out      int64    `json:"out"`
	Requests int      `json:"requests"`
	Parts    []string `json:"parts,omitempty"`
	Frames   int      `json:"frames"`
	Rows     int      `json:"rows"`
	First    string   `json:"firstRow"`
	Last     string   `json:"lastRow"`
	Page     int      `json:"page"`
	Heap     float64  `json:"heapMiB"`
	Held     float64  `json:"heldMiB"`
	Error    string   `json:"error,omitempty"`
}

type liveMeasure struct {
	Session string     `json:"session"`
	Open    liveRead   `json:"open"`
	Earlier []liveRead `json:"earlier"`
	Dials   int        `json:"dials"`
}

// liveMemory is the memory of this process at its highest, in MiB: the objects on Go's heap, and what Go holds
// from the system. This process is the view with the harness around it, and not the whole of Dispatch.
type liveMemory struct {
	BeforeHeap float64 `json:"beforeHeapMiB"`
	BeforeHeld float64 `json:"beforeHeldMiB"`
	Heap       float64 `json:"heapMiB"`
	Held       float64 `json:"heldMiB"`
	Readings   int     `json:"readings"`

	mu                 sync.Mutex
	stepHeap, stepHeld float64
}

func memoryNow() (heap, held float64) {
	read := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(read)
	return float64(read[0].Value.Uint64()) / (1 << 20), float64(read[1].Value.Uint64()-read[2].Value.Uint64()) / (1 << 20)
}

func (m *liveMemory) look() {
	heap, held := memoryNow()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Readings++
	m.Heap, m.Held = max(m.Heap, heap), max(m.Held, held)
	m.stepHeap, m.stepHeld = max(m.stepHeap, heap), max(m.stepHeld, held)
}

// watch looks every two milliseconds until the end that it returns.
func (m *liveMemory) watch() (end func()) {
	debug.FreeOSMemory()
	m.BeforeHeap, m.BeforeHeld = memoryNow()
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				m.look()
				return
			case <-tick.C:
				m.look()
			}
		}
	}()
	return func() { close(quit); <-done }
}

// counts is what passed on the connections of one session.
type counts struct {
	memory *liveMemory

	mu      sync.Mutex
	in, out int64
	parts   []string
	dials   int
}

type counted struct {
	io.ReadWriteCloser
	*counts
}

func (c counted) Read(b []byte) (int, error) {
	k, err := c.ReadWriteCloser.Read(b)
	c.mu.Lock()
	c.in += int64(k)
	c.mu.Unlock()
	return k, err
}

func (c counted) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.out += int64(len(b))
	for line := range bytes.Lines(b) {
		var asked struct {
			Method string
			Params struct{ From, To int64 }
		}
		if json.Unmarshal(line, &asked) == nil && asked.Method == legionacp.MethodSessionHistory {
			c.parts = append(c.parts, fmt.Sprintf("%d-%d", asked.Params.From, asked.Params.To))
		}
	}
	c.mu.Unlock()
	return c.ReadWriteCloser.Write(b)
}

func (c *counts) step(do func() (frames []json.RawMessage, page int, err error)) liveRead {
	c.mu.Lock()
	in, out, parts := c.in, c.out, len(c.parts)
	c.mu.Unlock()
	c.memory.mu.Lock()
	c.memory.stepHeap, c.memory.stepHeld = 0, 0
	c.memory.mu.Unlock()
	began := time.Now()
	frames, page, err := do()
	took := time.Since(began)
	c.memory.look()
	c.memory.mu.Lock()
	heap, held := c.memory.stepHeap, c.memory.stepHeld
	c.memory.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	r := liveRead{Ms: float64(took.Microseconds()) / 1000, In: c.in - in, Out: c.out - out, Requests: len(c.parts) - parts, Frames: len(frames), Page: page, Heap: heap, Held: held}
	if r.Requests <= 150 {
		r.Parts = slices.Clone(c.parts[parts:])
	}
	for _, frame := range frames {
		var head struct {
			Kind    string
			Message struct{ ID string }
			Result  struct{ ToolCallID string }
		}
		if json.Unmarshal(frame, &head) == nil && (head.Kind == "message" || head.Kind == "tool-result") {
			r.Rows++
			r.Last = head.Message.ID + head.Result.ToolCallID
			if r.Rows == 1 {
				r.First = r.Last
			}
		}
	}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

// measure opens one page of each session at the same moment with one new Source, as a Dispatch that nobody
// looked at does, and then asks each page for what is earlier.
func measure(dial Dial, sessions []string, pages int) ([]liveMeasure, *liveMemory) {
	memory := &liveMemory{}
	all := map[string]*counts{}
	for _, session := range sessions {
		all[session] = &counts{memory: memory}
	}
	defer memory.watch()()
	source := New(func(ctx context.Context, session string) (io.ReadWriteCloser, error) {
		c := all[session]
		c.mu.Lock()
		c.dials++
		c.mu.Unlock()
		rw, err := dial(ctx, session)
		if err != nil {
			return nil, err
		}
		return counted{rw, c}, nil
	}, agentstream.NewMemory(), clock.Real())
	defer source.Close()
	answers := make([]liveMeasure, len(sessions))
	var wait sync.WaitGroup
	for i, session := range sessions {
		wait.Go(func() {
			c, m := all[session], &answers[i]
			m.Session = session
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			var earlier string
			stop := func() {}
			m.Open = c.step(func() ([]json.RawMessage, int, error) {
				var err error
				if stop, err = source.Subscribe(session, func(agentstream.Frame) {}); err != nil {
					return nil, 0, err
				}
				answer, err := source.Replay(ctx, session)
				if err != nil {
					return nil, 0, err
				}
				var whole struct {
					Frames  []json.RawMessage
					Earlier *string
				}
				err = json.Unmarshal(answer, &whole)
				if whole.Earlier != nil {
					earlier = *whole.Earlier
				}
				return whole.Frames, len(answer), err
			})
			for range pages {
				if earlier == "" {
					break
				}
				m.Earlier = append(m.Earlier, c.step(func() ([]json.RawMessage, int, error) {
					answer, err := source.History(ctx, session, earlier)
					earlier = ""
					if err != nil {
						return nil, 0, err
					}
					var page struct {
						Frames  []json.RawMessage
						Earlier string
					}
					err = json.Unmarshal(answer, &page)
					earlier = page.Earlier
					return page.Frames, len(answer), err
				}))
			}
			if stop != nil {
				stop()
			}
			c.mu.Lock()
			m.Dials = c.dials
			c.mu.Unlock()
		})
	}
	wait.Wait()
	return answers, memory
}

// wholePages is the first page of the session and each earlier one to the start of the conversation, as Dispatch
// answers them.
func wholePages(dial Dial, session string) (pages []json.RawMessage, err error) {
	source := New(dial, agentstream.NewMemory(), clock.Real())
	defer source.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	stop, err := source.Subscribe(session, func(agentstream.Frame) {})
	if err != nil {
		return nil, err
	}
	defer stop()
	answer, err := source.Replay(ctx, session)
	for err == nil {
		pages = append(pages, json.RawMessage(answer))
		var page struct{ Earlier *string }
		if err := json.Unmarshal(answer, &page); err != nil || page.Earlier == nil || *page.Earlier == "" {
			return pages, err
		}
		answer, err = source.History(ctx, session, *page.Earlier)
	}
	return pages, err
}

// TestDispatchForTheLiveRun is no test: it is Dispatch's side of an acceptance run with a real agent. It
// holds one page of the agent named last open, over a NATS connection that the run can cut.
func TestDispatchForTheLiveRun(t *testing.T) {
	dir := os.Getenv("LIVE_DIR")
	if dir == "" {
		t.Skip("LIVE_DIR is not set")
	}
	var beside struct{ Control, NATS string }
	for {
		said, err := os.ReadFile(filepath.Join(dir, "envoy.json"))
		if err == nil {
			if err := json.Unmarshal(said, &beside); err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	proxy := testnats.StartProxy(t, beside.NATS)
	connect := func(url string) *nats.Conn {
		conn, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(250*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	registry := liveRegistry(beside.Control)
	views := func(url string) Dial {
		dialer := &acprelay.Dialer{Connect: func() (*nats.Conn, error) { return connect(url), nil }}
		t.Cleanup(dialer.Close)
		return OverRelay(dialer.Dial, registry)
	}
	far, near := views(proxy.URL()), views(beside.NATS)
	var mu sync.Mutex
	var dials []*liveDial
	source := New(func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		dial := &liveDial{At: time.Now()}
		mu.Lock()
		dials = append(dials, dial)
		mu.Unlock()
		rw, err := far(ctx, sessionID)
		if err != nil {
			dial.mu.Lock()
			dial.Error = err.Error()
			dial.mu.Unlock()
			return nil, err
		}
		return notedEnd{rw, dial}, nil
	}, agentstream.NewMemory(), clock.Real())
	var session string
	var page *livePage
	stop := make(chan struct{})
	mux := http.NewServeMux()
	say := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("POST /open/{session}", func(w http.ResponseWriter, r *http.Request) {
		opened, err := openLive(source, r.PathValue("session"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if page != nil {
			page.stop()
		}
		session, page = r.PathValue("session"), opened
		say(w, true)
	})
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		p, s, all := page, session, slices.Clone(dials)
		mu.Unlock()
		text, ended := p.shows(t)
		v := source.view(s)
		out := []json.RawMessage{}
		for _, dial := range all {
			dial.mu.Lock()
			said, _ := json.Marshal(dial)
			dial.mu.Unlock()
			out = append(out, said)
		}
		say(w, map[string]any{"text": text, "ended": ended, "joined": v != nil && v.joined() != nil, "dials": out})
	})
	mux.HandleFunc("GET /fresh", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		s := session
		mu.Unlock()
		other := New(near, agentstream.NewMemory(), clock.Real())
		defer other.Close()
		p, err := openLive(other, s)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer p.stop()
		text, _ := p.shows(t)
		say(w, map[string]any{"text": text})
	})
	mux.HandleFunc("POST /interrupt/{turn}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		answer, err := source.Interrupt(ctx, ctx, session, r.PathValue("turn"), "person:ana@example.com")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		say(w, json.RawMessage(answer))
	})
	mux.HandleFunc("POST /set", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		err := source.Set(ctx, session, r.URL.Query().Get("setting"), r.URL.Query().Get("value"), "person:ana@example.com")
		refused := (*agentstream.Refused)(nil)
		switch {
		case errors.As(err, &refused):
			say(w, map[string]any{"refused": refused.Reason})
		case err != nil:
			say(w, map[string]any{"error": err.Error()})
		default:
			say(w, map[string]any{"set": true})
		}
	})
	mux.HandleFunc("POST /give-up", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c, all := source.view(session).joined(), slices.Clone(dials)
		mu.Unlock()
		if c == nil {
			http.Error(w, "the view is not joined", http.StatusConflict)
			return
		}
		cancels := func() (n int64) {
			for _, dial := range all {
				n += dial.cancels.Load()
			}
			return n
		}
		asked, left, before := 300, 0, cancels()
		for range asked {
			ctx, cancel := context.WithTimeout(r.Context(), 300*time.Microsecond)
			_, err := c.conn.Call(ctx, legionacp.MethodSessionHistory, legionacp.SessionHistoryParams{SessionID: c.log.root, From: 1, To: c.last})
			cancel()
			if errors.Is(err, context.DeadlineExceeded) {
				left++
			}
		}
		say(w, map[string]any{"asked": asked, "left": left, "cancels": cancels() - before})
	})
	mux.HandleFunc("POST /measure", func(w http.ResponseWriter, r *http.Request) {
		dial, q := near, r.URL.Query()
		pages, _ := strconv.Atoi(q.Get("pages"))
		if rtt, _ := strconv.Atoi(q.Get("rtt")); rtt > 0 {
			proxy.SetLatency(time.Duration(rtt) * time.Millisecond)
			defer proxy.SetLatency(0)
			dial = far
		}
		agents, memory := measure(dial, strings.Split(q.Get("sessions"), ","), pages)
		say(w, map[string]any{"agents": agents, "memory": memory})
	})
	mux.HandleFunc("POST /pages", func(w http.ResponseWriter, r *http.Request) {
		pages, err := wholePages(near, r.URL.Query().Get("session"))
		if err != nil {
			http.Error(w, fmt.Sprintf("after %d pages: %v", len(pages), err), http.StatusBadGateway)
			return
		}
		say(w, pages)
	})
	mux.HandleFunc("POST /cut", func(http.ResponseWriter, *http.Request) { proxy.Cut() })
	mux.HandleFunc("POST /restore", func(http.ResponseWriter, *http.Request) { proxy.Restore() })
	mux.HandleFunc("POST /stop", func(http.ResponseWriter, *http.Request) { close(stop) })
	at, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(at, mux) }()
	said, _ := json.Marshal(map[string]string{"control": "http://" + at.Addr().String()})
	if err := os.WriteFile(filepath.Join(dir, "dispatch.json.new"), said, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "dispatch.json.new"), filepath.Join(dir, "dispatch.json")); err != nil {
		t.Fatal(err)
	}
	<-stop
	source.Close()
}
