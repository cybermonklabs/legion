//go:build unix

package proctest

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
)

// WireProxy records or holds one processor's requests and their real server
// replies. Returning false from Before drops a request without answering it.
// After can delay a real reply while another connection changes the stream.
// It never fabricates a reply and keeps the processor on its original socket.
// Set changes hooks only between passes; hooks must return when the test ends.
type WireProxy struct {
	url         string
	mu          sync.Mutex
	before      func(*nats.Msg) bool
	after       func(*nats.Msg, []byte)
	links       map[net.Conn]bool
	closed      bool
	connections int
}

func StartWireProxy(t testing.TB, target string) *WireProxy {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	p := &WireProxy{links: map[net.Conn]bool{}}
	relayed := *u
	relayed.Host = listener.Addr().String()
	p.url = relayed.String()
	t.Cleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closed = true
		_ = listener.Close()
		for conn := range p.links {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", u.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				_ = client.Close()
				_ = server.Close()
				return
			}
			p.links[client], p.links[server] = true, true
			p.connections++
			p.mu.Unlock()
			var pending sync.Map
			go p.relay(client, server, true, &pending)
			go p.relay(server, client, false, &pending)
		}
	}()
	return p
}

func (p *WireProxy) URL() string { return p.url }

// Connections counts accepted client sockets, including any later reconnect.
func (p *WireProxy) Connections() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.connections
}

func (p *WireProxy) Set(before func(*nats.Msg) bool, after func(*nats.Msg, []byte)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.before, p.after = before, after
}

func (p *WireProxy) relay(from, to net.Conn, requests bool, pending *sync.Map) {
	defer func() {
		_ = from.Close()
		_ = to.Close()
		p.mu.Lock()
		delete(p.links, from)
		delete(p.links, to)
		p.mu.Unlock()
	}()
	reader := bufio.NewReader(from)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		var payload []byte
		var msg *nats.Msg
		if len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB" || fields[0] == "MSG" || fields[0] == "HMSG") {
			n, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, n+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			msg = &nats.Msg{Subject: fields[1], Data: payload[:n]}
			hasHeaders := fields[0] == "HPUB" || fields[0] == "HMSG"
			last := len(fields) - 1
			if hasHeaders {
				last--
				h, err := strconv.Atoi(fields[last])
				if err != nil || h > n {
					return
				}
				header := bufio.NewReader(bytes.NewReader(payload[:h]))
				_, _ = header.ReadString('\n')
				values, err := textproto.NewReader(header).ReadMIMEHeader()
				if err != nil {
					return
				}
				msg.Header, msg.Data = nats.Header(values), payload[h:n]
			}
			replyAt := 2
			if !requests {
				replyAt = 3
			}
			if last > replyAt {
				msg.Reply = fields[replyAt]
			}
		}
		p.mu.Lock()
		before, after := p.before, p.after
		p.mu.Unlock()
		if msg != nil && requests {
			if before != nil && !before(msg) {
				continue
			}
			if msg.Reply != "" {
				pending.Store(msg.Reply, msg)
			}
		}
		if msg != nil && !requests {
			if request, ok := pending.LoadAndDelete(msg.Subject); ok && after != nil {
				after(request.(*nats.Msg), msg.Data)
			}
		}
		if _, err := io.WriteString(to, line); err != nil {
			return
		}
		if len(payload) > 0 {
			if _, err := to.Write(payload); err != nil {
				return
			}
		}
	}
}
