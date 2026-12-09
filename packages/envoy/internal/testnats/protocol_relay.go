package testnats

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

// protocolRelay shares the framing and link lifetime of the request and reply relays.
// intercept returns false for a frame it drops or holds; passed observes only completed writes.
type protocolRelay struct {
	url       string
	listener  net.Listener
	intercept func(*protocolLink, bool, protocolFrame) bool
	passed    func(bool, protocolFrame)
	mu        sync.Mutex
	links     map[*protocolLink]struct{}
	closed    bool
	work      sync.WaitGroup
}

type protocolFrame struct {
	line    string
	fields  []string
	payload []byte
}

type protocolLink struct {
	client, server net.Conn
	toClient       sync.Mutex
	toServer       sync.Mutex
	done           chan struct{}
	closeOnce      sync.Once
}

func startProtocolRelay(t testing.TB, target string, intercept func(*protocolLink, bool, protocolFrame) bool, passed func(bool, protocolFrame)) *protocolRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the relay relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &protocolRelay{
		url: relayed.String(), listener: listener, intercept: intercept, passed: passed,
		links: make(map[*protocolLink]struct{}),
	}
	r.work.Go(func() { r.serve(server.Host) })
	t.Cleanup(func() {
		r.mu.Lock()
		r.closed = true
		_ = r.listener.Close()
		r.mu.Unlock()
		r.drop()
		r.work.Wait()
	})
	return r
}

func (r *protocolRelay) serve(target string) {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", target)
		if err != nil {
			_ = client.Close()
			continue
		}
		link := &protocolLink{client: client, server: server, done: make(chan struct{})}
		r.mu.Lock()
		if r.closed {
			link.close()
			r.mu.Unlock()
			return
		}
		r.links[link] = struct{}{}
		r.mu.Unlock()
		r.work.Go(func() { r.pump(link, true) })
		r.work.Go(func() { r.pump(link, false) })
	}
}

func (r *protocolRelay) drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for link := range r.links {
		link.close()
	}
}

func (link *protocolLink) close() {
	link.closeOnce.Do(func() {
		close(link.done)
		_ = link.client.Close()
		_ = link.server.Close()
	})
}

func (link *protocolLink) write(toServer bool, frame protocolFrame) error {
	dest, lock := link.client, &link.toClient
	if toServer {
		dest, lock = link.server, &link.toServer
	}
	lock.Lock()
	defer lock.Unlock()
	if _, err := io.WriteString(dest, frame.line); err != nil {
		return err
	}
	if len(frame.payload) != 0 {
		_, err := dest.Write(frame.payload)
		return err
	}
	return nil
}

func (r *protocolRelay) pump(link *protocolLink, toServer bool) {
	defer func() {
		link.close()
		r.mu.Lock()
		delete(r.links, link)
		r.mu.Unlock()
	}()
	source := link.server
	if toServer {
		source = link.client
	}
	reader := bufio.NewReader(source)
	for {
		frame, err := readProtocolFrame(reader, toServer)
		if err != nil {
			return
		}
		if !r.intercept(link, toServer, frame) {
			continue
		}
		if err := link.write(toServer, frame); err != nil {
			return
		}
		if r.passed != nil {
			r.passed(toServer, frame)
		}
	}
}

// readProtocolFrame keeps payload bytes out of the line parser in both directions.
func readProtocolFrame(reader *bufio.Reader, toServer bool) (protocolFrame, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return protocolFrame{}, err
	}
	frame := protocolFrame{line: line, fields: strings.Fields(line)}
	fields := frame.fields
	publish := len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB"))
	message := len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG"))
	if (toServer && publish) || (!toServer && message) {
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || size < 0 || size > int(^uint(0)>>1)-2 {
			return protocolFrame{}, fmt.Errorf("invalid NATS payload size %q", fields[len(fields)-1])
		}
		frame.payload = make([]byte, size+2)
		if _, err := io.ReadFull(reader, frame.payload); err != nil {
			return protocolFrame{}, err
		}
	}
	return frame, nil
}
