// Package replyholdrelay is a relay in front of a NATS server that holds the answers to one
// subject's requests (Relay), built on a relay that reads both directions as NATS protocol frames
// (ProtocolRelay). It holds no test's state and fails no test: it returns errors and its caller
// closes it. So a test kit (internal/testnats's ReplyHoldRelay and UnansweredRelay) and a harness
// that runs outside a test both drive it.
package replyholdrelay

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// Relay passes publishes to the server but holds the answers to one subject's request publishes.
// Other protocol frames pass in both directions, even while an answer is held, so a caller can
// observe a committed write before releasing or dropping its reply. Requests made while holding
// is disabled pass with their replies. The caller owns its clients and closes them before Close
// stops the relay's links.
type Relay struct {
	subject string
	relay   *ProtocolRelay
	mu      sync.Mutex
	holding bool
	replies map[replyAddress]int
	held    []heldReply
}

type replyAddress struct {
	link    *Link
	subject string
}

type heldReply struct {
	link  *Link
	frame Frame
}

// Start listens at address, a host and port such as 127.0.0.1:0, with ctx bounding the listen
// alone, and relays to the NATS server at target, a client URL such as nats://user:pass@host:port,
// until Close; URL keeps target's credentials. A publish on subject reaches the server, but any
// MSG or HMSG to its reply subject stays at the relay until Release delivers it or Drop discards
// it.
func Start(ctx context.Context, address, target, subject string) (*Relay, error) {
	r := &Relay{subject: subject, holding: true, replies: make(map[replyAddress]int)}
	relay, err := StartProtocol(ctx, address, target, r.intercept, nil)
	if err != nil {
		return nil, err
	}
	r.relay = relay
	return r, nil
}

// URL is the client URL that sends traffic through the relay.
func (r *Relay) URL() string { return r.relay.URL() }

// SetHolding selects whether new requests have their replies held. It changes neither requests
// already selected nor answers already held; Release, Drop and Close keep their usual effect.
func (r *Relay) SetHolding(holding bool) {
	r.mu.Lock()
	r.holding = holding
	r.mu.Unlock()
}

// Held reports whether at least one answer is waiting at the relay.
func (r *Relay) Held() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.held) != 0
}

// Release delivers all answers currently held, leaving later answers to be held again.
// It returns any socket write errors; it does not wait for the client to read the answers.
func (r *Relay) Release() error {
	r.mu.Lock()
	held := r.held
	r.held = nil
	r.mu.Unlock()
	var err error
	for _, reply := range held {
		err = errors.Join(err, reply.link.Write(false, reply.frame))
	}
	return err
}

// Drop discards every answer currently held without cutting the client's connection.
func (r *Relay) Drop() {
	r.mu.Lock()
	r.held = nil
	r.mu.Unlock()
}

// Close stops listening and closes every link, and returns once the relay's goroutines have
// returned. It returns the error of closing the listener. Answers still held are dropped with
// their links.
func (r *Relay) Close() error { return r.relay.Close() }

// intercept counts each request publish on the subject by its link and reply subject, and holds
// one MSG or HMSG to that reply subject on that link for each publish counted.
func (r *Relay) intercept(link *Link, toServer bool, frame Frame) bool {
	if len(frame.Payload) == 0 {
		return true
	}
	fields := frame.Fields
	r.mu.Lock()
	defer r.mu.Unlock()
	if toServer {
		hasReply := (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) ||
			(strings.EqualFold(fields[0], "HPUB") && len(fields) == 5)
		if r.holding && fields[1] == r.subject && hasReply {
			r.replies[replyAddress{link, fields[2]}]++
		}
		return true
	}
	address := replyAddress{link, fields[1]}
	if r.replies[address] == 0 {
		return true
	}
	if r.replies[address] == 1 {
		delete(r.replies, address)
	} else {
		r.replies[address]--
	}
	r.held = append(r.held, heldReply{link, frame})
	return false
}
