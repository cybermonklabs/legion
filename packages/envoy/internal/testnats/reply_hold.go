package testnats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ReplyHold struct {
	listener      net.Listener
	target        string
	url           string
	rewrite       map[string]func([]byte) []byte
	beforeRequest func(string)
	routeStats    *RouteStatsHold
	routeDeadline time.Time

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
	return startReplyHold(t, target, nil, nil, nil)
}

// StartReplyRewrite relays real requests. The optional beforeRequest hook runs before forwarding
// a request with a matching subject. The matching reply callback may replace the body or return
// nil to preserve it. NATS headers pass through unchanged.
func StartReplyRewrite(t testing.TB, target string, rewrite map[string]func([]byte) []byte, beforeRequest func(string)) string {
	t.Helper()
	return startReplyHold(t, target, maps.Clone(rewrite), beforeRequest, nil).URL()
}

func startReplyHold(t testing.TB, target string, rewrite map[string]func([]byte) []byte, beforeRequest func(string), routeStats *RouteStatsHold) *ReplyHold {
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
		routeStats:    routeStats,
		conns:         map[net.Conn]struct{}{},
	}
	if routeStats != nil {
		h.routeDeadline, _ = testwait.GiveUpAt(t)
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
	if cut || (h.routeStats != nil && h.routeStats.draining.Load()) {
		_ = client.Close()
		return
	}
	dialer := net.Dialer{Deadline: h.routeDeadline}
	server, err := dialer.Dial("tcp", h.target)
	if err != nil {
		_ = client.Close()
		return
	}
	h.mu.Lock()
	if h.cut || (h.routeStats != nil && h.routeStats.draining.Load()) {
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
	if h.routeStats != nil {
		_ = client.SetDeadline(h.routeDeadline)
		_ = server.SetDeadline(h.routeDeadline)
		h.routeStats.relay(client, server)
		return
	}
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
	h.Cut()
}

// RouteStatsHold keeps the latest real STATSZ from one NATS server on each route while
// letting the other traffic through. The cluster must advertise the relayed addresses
// and disable route compression so ReadMessage can read complete operations.
type RouteStatsHold struct {
	draining atomic.Bool

	mu        sync.Mutex
	subject   string
	held      map[net.Conn]heldRouteStats
	forwarded map[string]struct{}
}

type heldRouteStats struct {
	peer  string
	frame []byte
}

func StartRouteStatsRelay(t testing.TB, target string, stats *RouteStatsHold) string {
	t.Helper()
	return startReplyHold(t, target, nil, nil, stats).URL()
}

func (h *RouteStatsHold) Hold(serverID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subject = "$SYS.SERVER." + serverID + ".STATSZ"
	h.held = make(map[net.Conn]heldRouteStats)
	h.draining.Store(true)
}

// AllowRoutes lets new sockets register after the surviving brokers report that
// the old pools drained. The pinned system routes still carry metadata traffic.
func (h *RouteStatsHold) AllowRoutes() {
	h.draining.Store(false)
}

func (h *RouteStatsHold) Held() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	peers := make(map[string]struct{}, len(h.held))
	for _, frame := range h.held {
		if frame.peer != "" {
			peers[frame.peer] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(peers))
}

func (h *RouteStatsHold) Forwarded() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Sorted(maps.Keys(h.forwarded))
}

func (h *RouteStatsHold) Release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		return
	}
	h.forwarded = make(map[string]struct{})
	for dst, frame := range h.held {
		if _, err := dst.Write(frame.frame); err != nil {
			_ = dst.Close()
		} else if frame.peer != "" {
			h.forwarded[frame.peer] = struct{}{}
		}
	}
	h.held = nil
}

func (h *RouteStatsHold) relay(client, server net.Conn) {
	var dialing, listening atomic.Pointer[string]
	var wg sync.WaitGroup
	wg.Go(func() {
		h.copyRoute(server, client, "CONNECT", &dialing, &listening)
		_ = server.Close()
	})
	h.copyRoute(client, server, "INFO", &listening, &dialing)
	_ = client.Close()
	wg.Wait()
}

func (h *RouteStatsHold) copyRoute(dst, src net.Conn, handshake string, own, other *atomic.Pointer[string]) {
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.held, dst)
	}()
	reader := bufio.NewReader(src)
	for {
		line, payload, fields, err := ReadMessage(reader, "RMSG", "HMSG", "LMSG")
		if err != nil {
			return
		}
		if own.Load() == nil && fields[0] == handshake {
			_, body, _ := bytes.Cut(bytes.TrimSpace(line), []byte(" "))
			var info struct {
				Dialing   string `json:"name"`
				Listening string `json:"server_id"`
			}
			if json.Unmarshal(body, &info) == nil {
				id := info.Listening
				if handshake == "CONNECT" {
					id = info.Dialing
				}
				if id != "" {
					own.Store(&id)
				}
			}
		}
		if err := h.writeRouteFrame(dst, other.Load(), fields, line, payload); err != nil {
			return
		}
	}
}

func (h *RouteStatsHold) writeRouteFrame(dst net.Conn, peer *string, fields []string, line, payload []byte) error {
	frame := append(line, payload...)
	if len(payload) == 0 {
		_, err := dst.Write(frame)
		return err
	}
	// A pooled route includes the account in the operation. A route pinned to the
	// system account carries the subject as its first argument.
	subject := fields[1]
	if subject == "$SYS" {
		subject = fields[2]
	}
	if !strings.HasPrefix(subject, "$SYS.SERVER.") || !strings.HasSuffix(subject, ".STATSZ") {
		_, err := dst.Write(frame)
		return err
	}
	// Once Hold returns, any earlier write of a STATSZ has finished.
	h.mu.Lock()
	defer h.mu.Unlock()
	if subject != h.subject {
		_, err := dst.Write(frame)
		return err
	}
	if h.held == nil {
		// A pinned route that closed during the outage carries the next real
		// STATSZ on its replacement after the member resumes.
		_, err := dst.Write(frame)
		if err == nil && peer != nil {
			h.forwarded[*peer] = struct{}{}
		}
		return err
	}
	held := heldRouteStats{frame: frame}
	if peer != nil {
		held.peer = *peer
	}
	h.held[dst] = held
	return nil
}
