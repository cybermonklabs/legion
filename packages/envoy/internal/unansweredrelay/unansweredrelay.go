// Package unansweredrelay is a relay in front of a NATS server that leaves chosen requests of a
// client without an answer, as a network or a server that lost them does (Relay). It holds no
// test's state, so a test kit (internal/testnats's UnansweredRelay) and a harness that runs outside
// a test both drive it.
package unansweredrelay

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Relay relays each TCP connection a client makes to a NATS server, one whole operation at a time,
// and counts the client's publishes on one subject. It drops, misdirects or holds back those it is
// told to (Arm, PassThenDrop, Misdirect, HoldNext), and forwards everything else as it came. The
// client hears nothing of a dropped publish, so a request it made with one waits out its own wait.
type Relay struct {
	subject                   string
	url                       string
	listener                  net.Listener
	options                   Options
	mu                        sync.Mutex
	pass                      int
	drops                     int
	sends                     int
	to                        string
	accepted                  int
	links                     []net.Conn
	cut                       bool
	pings, pongs, pingsAtDrop int
	release                   <-chan struct{}
	writes                    sync.Mutex
}

// Options are what a relay does beside its drops. Rewrite, when it is set, answers the data that
// goes to the server in place of a publish's on the relay's subject, or false to end the
// connection. Watch, when it is set, is told of each operation before the relay passes it on or
// drops it, from one goroutine for each side of each connection, so calls of it can overlap.
type Options struct {
	Rewrite func(data []byte) ([]byte, bool)
	Watch   func(Operation)
}

// Operation is one whole operation as the relay read it from one side of a connection at At:
// Connection numbers the connections from 1 in the order the relay accepted them, Line is the
// operation's control line, Subject the subject of a client's publish and empty for any other
// operation, and Payload what follows the line of a message, a publish's headers among it. Dropped
// says that the relay forwards nothing of it.
type Operation struct {
	Connection int
	At         time.Time
	FromServer bool
	Line       string
	Subject    string
	Payload    []byte
	Dropped    bool
}

// Start relays the connections listener accepts to the NATS server at target, a client URL such as
// nats://user:pass@host:port, and watches the publishes on subject. The relay ends with its
// listener: Close closes both it and every connection.
func Start(listener net.Listener, target, subject string, options Options) (*Relay, error) {
	server, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("read the NATS URL %q the relay relays to: %w", target, err)
	}
	if server.Host == "" {
		return nil, fmt.Errorf("read the NATS URL %q the relay relays to: it names no host", target)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	relay := &Relay{subject: subject, url: relayed.String(), listener: listener, options: options}
	go relay.serve(server.Host)
	return relay, nil
}

// URL is the NATS URL of the relay: the target's, credentials included, with the relay's host and
// port.
func (r *Relay) URL() string { return r.url }

// Subject is the subject whose publishes the relay counts.
func (r *Relay) Subject() string { return r.subject }

// Arm drops the next drops publishes on the relay's subject, and counts from 0 again.
func (r *Relay) Arm(drops int) {
	r.PassThenDrop(0, drops)
}

// PassThenDrop forwards the next pass publishes on the relay's subject, drops the drops after them,
// and counts from 0 again.
func (r *Relay) PassThenDrop(pass, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = drops
	r.sends = 0
	r.to = ""
}

// Misdirect forwards the next pass publishes on the relay's subject, sends the count after them to
// target in its place, and counts from 0 again.
func (r *Relay) Misdirect(pass, count int, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = count
	r.sends = 0
	r.to = target
}

// Sent is how many publishes on its subject the relay read since it last counted from 0.
func (r *Relay) Sent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sends
}

// HoldNext holds the next publish on the relay's subject back until release is closed, while what
// the client sends after it goes on, and counts from 0 again.
func (r *Relay) HoldNext(release <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = 0
	r.drops = 0
	r.sends = 0
	r.to = ""
	r.release = release
}

// FlushedSinceDrop reports whether the server answered a PING the client sent after the last drop:
// the client then knows that everything it sent before that PING was taken, the dropped publish as
// it believes among it.
func (r *Relay) FlushedSinceDrop() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pongs > r.pingsAtDrop
}

// Drop closes every connection the relay relays. A client may connect through it again.
func (r *Relay) Drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropLocked()
}

// Cut closes every connection the relay relays and refuses each new one until Restore.
func (r *Relay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = true
	r.dropLocked()
}

// Restore ends a Cut.
func (r *Relay) Restore() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = false
}

// Close stops listening and closes every connection. It returns the error of closing the listener.
func (r *Relay) Close() error {
	err := r.listener.Close()
	r.Cut()
	return err
}

func (r *Relay) dropLocked() {
	for _, link := range r.links {
		_ = link.Close()
	}
	r.links = nil
}

func (r *Relay) send(subject string) (dropped bool, to string, release <-chan struct{}) {
	if subject != r.subject {
		return false, "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sends++
	if r.pass > 0 {
		r.pass--
		return false, "", nil
	}
	if r.drops > 0 {
		r.drops--
		if r.to != "" {
			return false, r.to, nil
		}
		r.pingsAtDrop = r.pings
		return true, "", nil
	}
	release, r.release = r.release, nil
	return false, "", release
}

func (r *Relay) write(server net.Conn, line string, payload []byte) error {
	r.writes.Lock()
	defer r.writes.Unlock()
	if _, err := io.WriteString(server, line); err != nil {
		return err
	}
	_, err := server.Write(payload)
	return err
}

func (r *Relay) serve(target string) {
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
		r.mu.Lock()
		if r.cut {
			r.mu.Unlock()
			_ = client.Close()
			_ = server.Close()
			continue
		}
		r.links = append(r.links, client, server)
		r.accepted++
		connection := r.accepted
		r.mu.Unlock()
		go r.toServer(connection, server, client)
		go r.toClient(connection, client, server)
	}
}

func (r *Relay) seen(operation Operation) {
	if r.options.Watch != nil {
		operation.At = time.Now()
		r.options.Watch(operation)
	}
}

func (r *Relay) toServer(connection int, server, client net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || (!strings.EqualFold(fields[0], "PUB") && !strings.EqualFold(fields[0], "HPUB")) {
			r.seen(Operation{Connection: connection, Line: line})
			if err := r.write(server, line, nil); err != nil {
				return
			}
			if strings.EqualFold(strings.TrimSpace(line), "PING") {
				r.mu.Lock()
				r.pings++
				r.mu.Unlock()
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		dropped, to, release := r.send(fields[1])
		r.seen(Operation{Connection: connection, Line: line, Subject: fields[1], Payload: payload, Dropped: dropped})
		if dropped {
			continue
		}
		if r.options.Rewrite != nil && fields[1] == r.subject {
			var headerSize int
			if strings.EqualFold(fields[0], "HPUB") {
				headerSize, err = strconv.Atoi(fields[len(fields)-2])
				if err != nil || headerSize < 0 || headerSize > size {
					return
				}
			}
			data, ok := r.options.Rewrite(payload[headerSize:size])
			if !ok {
				return
			}
			payload = slices.Concat(payload[:headerSize], data, []byte("\r\n"))
			fields[len(fields)-1] = strconv.Itoa(headerSize + len(data))
			line = strings.Join(fields, " ") + "\r\n"
		}
		if to != "" {
			fields[1] = to
			line = strings.Join(fields, " ") + "\r\n"
		}
		if release != nil {
			go func() {
				<-release
				_ = r.write(server, line, payload)
			}()
			continue
		}
		if err := r.write(server, line, payload); err != nil {
			return
		}
	}
}

func (r *Relay) toClient(connection int, client, server net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(server)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		var payload []byte
		if len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG")) {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, size+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
		}
		r.seen(Operation{Connection: connection, FromServer: true, Line: line, Payload: payload})
		if _, err := io.WriteString(client, line); err != nil {
			return
		}
		if payload != nil {
			if _, err := client.Write(payload); err != nil {
				return
			}
		}
		if strings.EqualFold(strings.TrimSpace(line), "PONG") {
			r.mu.Lock()
			r.pongs++
			r.mu.Unlock()
		}
	}
}
