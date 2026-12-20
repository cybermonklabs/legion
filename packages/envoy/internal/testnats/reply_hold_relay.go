package testnats

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// ReplyHoldRelay passes publishes to the server but holds the answers to one subject's
// request publishes. Other protocol frames pass in both directions, even while an answer
// is held, so a test can observe a committed write before releasing or dropping its reply.
// Every request publish on the subject is held; Release and Drop affect answers already held.
// The test owns its clients and closes them before the relay's cleanup stops its links.
type ReplyHoldRelay struct {
	subject string
	relay   *protocolRelay
	mu      sync.Mutex
	replies map[replyAddress]int
	held    []heldReply
}

type replyAddress struct {
	link    *protocolLink
	subject string
}

type heldReply struct {
	link  *protocolLink
	frame protocolFrame
}

// StartReplyHoldRelay starts a loopback TCP relay to target, preserving its URL credentials.
// A publish on subject reaches the server, but any MSG or HMSG to its reply subject
// stays at the relay until Release delivers it or Drop discards it. Cleanup closes all links.
func StartReplyHoldRelay(t testing.TB, target, subject string) *ReplyHoldRelay {
	t.Helper()
	r := &ReplyHoldRelay{subject: subject, replies: make(map[replyAddress]int)}
	r.relay = startProtocolRelay(t, target, r.intercept, nil)
	return r
}

// URL is the client URL that sends traffic through the relay.
func (r *ReplyHoldRelay) URL() string { return r.relay.url }

// Held reports whether at least one answer is waiting at the relay.
func (r *ReplyHoldRelay) Held() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.held) != 0
}

// Release delivers all answers currently held, leaving later answers to be held again.
// It returns any socket write errors; it does not wait for the client to read the answers.
func (r *ReplyHoldRelay) Release() error {
	r.mu.Lock()
	held := r.held
	r.held = nil
	r.mu.Unlock()
	var err error
	for _, reply := range held {
		err = errors.Join(err, reply.link.write(false, reply.frame))
	}
	return err
}

// Drop discards every answer currently held without cutting the client's connection.
func (r *ReplyHoldRelay) Drop() {
	r.mu.Lock()
	r.held = nil
	r.mu.Unlock()
}

// HoldSubject holds, from now on, the answers to the request publishes on subject in place of the
// subject the relay held until now; an empty subject holds none. A relay started with the empty
// subject holds nothing until a test arms one, so the client's earlier requests on that subject are
// answered. Answers already held stay held until Release delivers them or Drop discards them.
func (r *ReplyHoldRelay) HoldSubject(subject string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subject = subject
}

func (r *ReplyHoldRelay) intercept(link *protocolLink, toServer bool, frame protocolFrame) bool {
	if len(frame.payload) == 0 {
		return true
	}
	fields := frame.fields
	r.mu.Lock()
	defer r.mu.Unlock()
	if toServer {
		hasReply := (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) ||
			(strings.EqualFold(fields[0], "HPUB") && len(fields) == 5)
		if fields[1] == r.subject && hasReply {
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
