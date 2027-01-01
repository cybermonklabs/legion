package testnats

import (
	"bufio"
	"io"
	"maps"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

type ReplyHold struct {
	listener      net.Listener
	target        string
	url           string
	rewrite       map[string]func([]byte) []byte
	beforeRequest func(string)

	mu          sync.Mutex
	prefix      string
	replies     map[string]struct{}
	held        *HeldReplies
	flushPrefix string
	flush       *HeldFlush
	watchPrefix string
	watched     map[string]struct{}
	forwarded   chan struct{}
	conns       map[net.Conn]struct{}
	cut         bool
}

type HeldFlush struct {
	withheld chan struct{}
}

func (f *HeldFlush) Withheld() <-chan struct{} { return f.withheld }

type HeldReplies struct {
	withheld, flushed chan struct{}
}

func (r *HeldReplies) Withheld() <-chan struct{} { return r.withheld }

func (r *HeldReplies) Flushed() <-chan struct{} { return r.flushed }

func StartReplyHold(t testing.TB, target string) *ReplyHold {
	t.Helper()
	return startReplyHold(t, target, nil, nil)
}

// StartReplyRewrite relays real requests. The optional beforeRequest hook runs before forwarding
// a request with a matching subject. The matching reply callback may replace the body or return
// nil to preserve it. NATS headers pass through unchanged.
func StartReplyRewrite(t testing.TB, target string, rewrite map[string]func([]byte) []byte, beforeRequest func(string)) string {
	t.Helper()
	return startReplyHold(t, target, maps.Clone(rewrite), beforeRequest).URL()
}

func startReplyHold(t testing.TB, target string, rewrite map[string]func([]byte) []byte, beforeRequest func(string)) *ReplyHold {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the hold relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the reply hold: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	h := &ReplyHold{
		listener:      listener,
		target:        server.Host,
		url:           relayed.String(),
		rewrite:       rewrite,
		beforeRequest: beforeRequest,
		conns:         map[net.Conn]struct{}{},
	}
	t.Cleanup(h.close)
	go h.serve()
	return h
}

func (h *ReplyHold) URL() string { return h.url }

func (h *ReplyHold) Hold(prefix string) *HeldReplies {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prefix = prefix
	h.replies = map[string]struct{}{}
	h.held = &HeldReplies{withheld: make(chan struct{}), flushed: make(chan struct{})}
	return h.held
}

func (h *ReplyHold) HoldFlush(prefix string) *HeldFlush {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.flushPrefix = prefix
	h.flush = &HeldFlush{withheld: make(chan struct{})}
	return h.flush
}

func (h *ReplyHold) WatchReply(prefix string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watchPrefix, h.watched, h.forwarded = prefix, map[string]struct{}{}, make(chan struct{})
	return h.forwarded
}

func (h *ReplyHold) Release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.releaseLocked()
}

func (h *ReplyHold) Drop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked()
}

func (h *ReplyHold) Cut() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cut = true
	h.dropLocked()
}

func (h *ReplyHold) Restore() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cut = false
}

func (h *ReplyHold) releaseLocked() {
	h.prefix, h.replies, h.held = "", nil, nil
	h.flushPrefix, h.flush = "", nil
	h.watchPrefix, h.watched, h.forwarded = "", nil, nil
}

func (h *ReplyHold) dropLocked() {
	h.releaseLocked()
	for conn := range h.conns {
		_ = conn.Close()
		delete(h.conns, conn)
	}
}

type flushes struct {
	pings, pongs int
	due          int
	held         *HeldReplies
	kept         int
	keptFor      *HeldFlush
	rewrite      map[string]func([]byte) []byte
}

func (h *ReplyHold) request(conn *flushes, subject, reply string) {
	transform := h.rewrite[subject]
	if transform != nil && reply != "" && h.beforeRequest != nil {
		h.beforeRequest(subject)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if transform != nil && reply != "" {
		if conn.rewrite == nil {
			conn.rewrite = make(map[string]func([]byte) []byte)
		}
		conn.rewrite[reply] = transform
	}
	if h.watched != nil && reply != "" && strings.HasPrefix(subject, h.watchPrefix) {
		h.watched[reply] = struct{}{}
	}
	if h.replies != nil && reply != "" && strings.HasPrefix(subject, h.prefix) {
		h.replies[reply] = struct{}{}
		if conn.due == 0 {
			conn.due, conn.held = conn.pings+1, h.held
		}
	}
}

func (h *ReplyHold) takeRewrite(conn *flushes, reply string) func([]byte) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	transform := conn.rewrite[reply]
	delete(conn.rewrite, reply)
	return transform
}

func (h *ReplyHold) sentReply(subject string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.watched[subject]; ok && h.forwarded != nil {
		closeOnce(h.forwarded)
	}
}

func (h *ReplyHold) published(conn *flushes, subject string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.flush != nil && strings.HasPrefix(subject, h.flushPrefix) && conn.kept == 0 {
		conn.kept, conn.keptFor = conn.pings+1, h.flush
	}
}

func (h *ReplyHold) pinged(conn *flushes) {
	h.mu.Lock()
	defer h.mu.Unlock()
	conn.pings++
}

func (h *ReplyHold) withhold(subject string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.replies[subject]; !ok || h.held == nil {
		return false
	}
	closeOnce(h.held.withheld)
	return true
}

func (h *ReplyHold) keepPong(conn *flushes) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.flush == nil || conn.keptFor != h.flush || conn.kept == 0 || conn.pongs+1 != conn.kept {
		return false
	}
	conn.pongs++
	closeOnce(conn.keptFor.withheld)
	conn.kept, conn.keptFor = 0, nil
	return true
}

func (h *ReplyHold) ponged(conn *flushes) {
	h.mu.Lock()
	defer h.mu.Unlock()
	conn.pongs++
	if conn.due != 0 && conn.pongs >= conn.due {
		closeOnce(conn.held.flushed)
		conn.due, conn.held = 0, nil
	}
}

func closeOnce(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func (h *ReplyHold) serve() {
	for {
		client, err := h.listener.Accept()
		if err != nil {
			return
		}
		go h.relay(client)
	}
}

func (h *ReplyHold) relay(client net.Conn) {
	h.mu.Lock()
	cut := h.cut
	h.mu.Unlock()
	if cut {
		_ = client.Close()
		return
	}
	server, err := net.Dial("tcp", h.target)
	if err != nil {
		_ = client.Close()
		return
	}
	h.mu.Lock()
	if h.cut {
		h.mu.Unlock()
		_ = client.Close()
		_ = server.Close()
		return
	}
	h.conns[client], h.conns[server] = struct{}{}, struct{}{}
	h.mu.Unlock()
	defer func() {
		_ = client.Close()
		_ = server.Close()
		h.mu.Lock()
		delete(h.conns, client)
		delete(h.conns, server)
		h.mu.Unlock()
	}()
	conn := &flushes{}
	go h.down(conn, server, client)
	lines := bufio.NewReader(client)
	for {
		line, payload, fields, err := ReadMessage(lines, "PUB", "HPUB")
		if err != nil {
			return
		}
		isPub := strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB")
		if isPub && len(fields) >= 3 {
			h.published(conn, fields[1])
		}
		switch {
		case (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) || (strings.EqualFold(fields[0], "HPUB") && len(fields) == 5):
			h.request(conn, fields[1], fields[2])
		case len(fields) == 1 && strings.EqualFold(fields[0], "PING"):
			h.pinged(conn)
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func (h *ReplyHold) down(conn *flushes, server, client net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	lines := bufio.NewReader(server)
	for {
		line, payload, fields, err := ReadMessage(lines, "MSG", "HMSG")
		if err != nil {
			return
		}
		isMsg := len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG"))
		if isMsg && h.withhold(fields[1]) {
			continue
		}
		pong := len(fields) == 1 && strings.EqualFold(fields[0], "PONG")
		if pong && h.keepPong(conn) {
			continue
		}
		if isMsg && h.rewrite != nil {
			if transform := h.takeRewrite(conn, fields[1]); transform != nil {
				line, payload = rewriteReply(line, payload, fields, transform)
			}
		}
		if _, err := client.Write(append(line, payload...)); err != nil {
			return
		}
		if isMsg {
			h.sentReply(fields[1])
		}
		if pong {
			h.ponged(conn)
		}
	}
}

func rewriteReply(line, payload []byte, fields []string, transform func([]byte) []byte) ([]byte, []byte) {
	end := len(payload) - len("\r\n")
	header := 0
	if strings.EqualFold(fields[0], "HMSG") {
		n, err := strconv.Atoi(fields[len(fields)-2])
		if err != nil || n < 0 || n > end {
			return line, payload
		}
		header = n
	}
	body := transform(payload[header:end])
	if body == nil {
		return line, payload
	}
	fields[len(fields)-1] = strconv.Itoa(header + len(body))
	line = []byte(strings.Join(fields, " ") + "\r\n")
	payload = append(payload[:header], body...)
	return line, append(payload, '\r', '\n')
}

func ReadMessage(lines *bufio.Reader, withPayload ...string) (line, payload []byte, fields []string, err error) {
	for {
		if line, err = lines.ReadBytes('\n'); err != nil {
			return nil, nil, nil, err
		}
		if fields = strings.Fields(string(line)); len(fields) > 0 {
			break
		}
	}
	for _, verb := range withPayload {
		if !strings.EqualFold(fields[0], verb) || len(fields) < 3 {
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return nil, nil, nil, err
		}
		payload = make([]byte, size+len("\r\n"))
		if _, err := io.ReadFull(lines, payload); err != nil {
			return nil, nil, nil, err
		}
		break
	}
	return line, payload, fields, nil
}

func (h *ReplyHold) close() {
	_ = h.listener.Close()
	h.Drop()
}
