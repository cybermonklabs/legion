package replyholdrelay

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// ProtocolRelay relays each TCP connection a client makes to a NATS server and reads both
// directions as NATS protocol frames, so a caller can drop, hold or count whole frames. The reply
// hold relay (Relay) is one; internal/testnats's UnansweredRelay, which drops or holds one
// subject's requests, is another, so both share one framing and one lifetime of links.
//
// For each frame, intercept is called first: it returns true for a frame the relay writes on at
// once, and false for one it drops or holds. A held frame is the caller's to write later
// (Link.Write). passed, when not nil, is called after each frame the relay wrote on whole, never
// for one intercept kept back or one whose write failed.
type ProtocolRelay struct {
	url       string
	listener  net.Listener
	intercept func(*Link, bool, Frame) bool
	passed    func(bool, Frame)
	mu        sync.Mutex
	links     map[*Link]struct{}
	closed    bool
	work      sync.WaitGroup
}

// Frame is one NATS protocol frame as the relay read it: a control line and, for a message,
// the bytes that follow it.
type Frame struct {
	// Line is the control line, its CRLF included, as the sender wrote it.
	Line string

	// Fields are the fields of Line, split on white space. The first, when there is one, is the
	// operation, such as PUB or MSG, in the case the sender wrote it.
	Fields []string

	// Payload is the message and its CRLF that follow a PUB or HPUB line a client sends, or a MSG
	// or HMSG line the server sends. It is empty for every other frame.
	Payload []byte
}

// Link is one client's connection the relay relays, and the connection the relay dialed to the
// server for it.
type Link struct {
	client, server net.Conn
	toClient       sync.Mutex
	toServer       sync.Mutex
	done           chan struct{}
	closeOnce      sync.Once
}

// StartProtocol listens at address, a host and port such as 127.0.0.1:0, with ctx bounding the
// listen alone, and relays each connection a client makes there to the NATS server at target, a
// client URL such as nats://user:pass@host:port, until Close. URL is target with the relay's own
// host and port, credentials included. intercept and passed are called as ProtocolRelay says, from
// the goroutine that reads the frame's direction of its link, so they see each direction's frames
// in order.
func StartProtocol(ctx context.Context, address, target string, intercept func(link *Link, toServer bool, frame Frame) bool, passed func(toServer bool, frame Frame)) (*ProtocolRelay, error) {
	server, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("read the NATS URL %q the relay relays to: %w", target, err)
	}
	if server.Host == "" {
		return nil, fmt.Errorf("read the NATS URL %q the relay relays to: it names no host", target)
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for the relay: %w", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &ProtocolRelay{
		url: relayed.String(), listener: listener, intercept: intercept, passed: passed,
		links: make(map[*Link]struct{}),
	}
	r.work.Go(func() { r.serve(server.Host) })
	return r, nil
}

// URL is the NATS URL of the relay: the target's, credentials included, with the relay's host and
// port.
func (r *ProtocolRelay) URL() string { return r.url }

// Go runs f on a goroutine of its own that Close waits for, such as one that writes a held frame
// once its caller releases it. intercept and passed call it, while the link they were handed is
// relayed. f must return once that link's Done is closed, since Close closes it before it waits.
func (r *ProtocolRelay) Go(f func()) { r.work.Go(f) }

// Drop closes both ends of every link the relay has joined so far: a real cut of the client's
// connection, which a client reads as EOF. The relay goes on accepting, so a client that
// reconnects through it gets a new link.
func (r *ProtocolRelay) Drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for link := range r.links {
		link.Close()
	}
}

// Close stops listening, closes every link and waits until every goroutine of the relay has
// returned, those Go started included. It returns the error of closing the listener.
func (r *ProtocolRelay) Close() error {
	r.mu.Lock()
	r.closed = true
	err := r.listener.Close()
	r.mu.Unlock()
	r.Drop()
	r.work.Wait()
	return err
}

func (r *ProtocolRelay) serve(target string) {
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
		link := &Link{client: client, server: server, done: make(chan struct{})}
		r.mu.Lock()
		if r.closed {
			link.Close()
			r.mu.Unlock()
			return
		}
		r.links[link] = struct{}{}
		r.mu.Unlock()
		r.work.Go(func() { r.pump(link, true) })
		r.work.Go(func() { r.pump(link, false) })
	}
}

// Done is closed once the relay has closed the link: when either end ended or refused a write, at
// Drop, or at Close.
func (link *Link) Done() <-chan struct{} { return link.done }

// Close closes both ends of the link, as Drop does for every link: the client reads EOF and can
// reconnect through the relay.
func (link *Link) Close() {
	link.closeOnce.Do(func() {
		close(link.done)
		_ = link.client.Close()
		_ = link.server.Close()
	})
}

// Write writes frame whole to the server when toServer is true, and to the client otherwise. A
// frame written here goes out between two frames the relay writes in the same direction, never
// inside one. It returns the socket's write error.
func (link *Link) Write(toServer bool, frame Frame) error {
	dest, lock := link.client, &link.toClient
	if toServer {
		dest, lock = link.server, &link.toServer
	}
	lock.Lock()
	defer lock.Unlock()
	if _, err := io.WriteString(dest, frame.Line); err != nil {
		return err
	}
	if len(frame.Payload) != 0 {
		_, err := dest.Write(frame.Payload)
		return err
	}
	return nil
}

func (r *ProtocolRelay) pump(link *Link, toServer bool) {
	defer func() {
		link.Close()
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
		frame, err := readFrame(reader, toServer)
		if err != nil {
			return
		}
		if !r.intercept(link, toServer, frame) {
			continue
		}
		if err := link.Write(toServer, frame); err != nil {
			return
		}
		if r.passed != nil {
			r.passed(toServer, frame)
		}
	}
}

// readFrame keeps payload bytes out of the line parser in both directions.
func readFrame(reader *bufio.Reader, toServer bool) (Frame, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return Frame{}, err
	}
	frame := Frame{Line: line, Fields: strings.Fields(line)}
	fields := frame.Fields
	publish := len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB"))
	message := len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG"))
	if (toServer && publish) || (!toServer && message) {
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || size < 0 || size > int(^uint(0)>>1)-2 {
			return Frame{}, fmt.Errorf("invalid NATS payload size %q", fields[len(fields)-1])
		}
		frame.Payload = make([]byte, size+2)
		if _, err := io.ReadFull(reader, frame.Payload); err != nil {
			return Frame{}, err
		}
	}
	return frame, nil
}
