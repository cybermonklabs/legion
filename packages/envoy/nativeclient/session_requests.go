package nativeclient

import (
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A Session's requests: the catch-up service's verbs on native.SessionServiceSubject. Each request
// goes out on a reply subject of its own under the context's reply prefix, <prefix>.<token>, whose
// token is 128 random bits drawn for that one send. A reply is taken only on the token of a request
// in flight, only when it decodes as the answer that request expects, and only when it names the
// request's id (a context change's bare answer, its change id): anything else under the prefix is
// dropped and counted. The machine then takes one answer per attempt, the first that names it.
//
// A context has at most one request of each kind in flight: a new send of a kind ends the token of
// the request before it, and a late answer there is dropped and counted as one that names no
// request. A lost connection ends every token of its context, and so does a return to it: the
// machine asks again once the context is subscribed.

// requestKind is what a request in flight asks.
type requestKind int

const (
	requestTail requestKind = iota
	requestCatchup
	requestInherited
	requestRegister
	requestDeadLetter
	requestRetire
	requestFollow
	requestUnfollow
)

// pendingRequest is one request in flight: its kind, catch-up verb and request id, and a change's
// change id and staged bodies; dropped says the machine ended the change while it was in flight
// (DropChange).
type pendingRequest struct {
	kind      requestKind
	verb      listenerwire.CatchupVerb
	requestID string
	change    string
	staged    *stagedChange
	dropped   bool
}

// request sends the request effect e asks for on context c's connection.
func (s *Session) request(c *contextLink, e Effect) {
	var (
		p       *pendingRequest
		subject string
		body    []byte
		err     error
	)
	catchup := func(kind requestKind, verb listenerwire.CatchupVerb, id string, encode func() ([]byte, error)) {
		p = &pendingRequest{kind: kind, verb: verb, requestID: id}
		if subject, err = native.SessionServiceSubject(string(verb), s.sid, c.id); err == nil {
			body, err = encode()
		}
	}
	switch e := e.(type) {
	case SendTail:
		catchup(requestTail, listenerwire.CatchupVerbTail, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendCatchup:
		catchup(requestCatchup, listenerwire.CatchupVerbCatchup, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendInherited:
		catchup(requestInherited, listenerwire.CatchupVerbInherited, e.Request.Request, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendRegistration:
		catchup(requestRegister, listenerwire.CatchupVerbRegister, e.Request.RequestID, func() ([]byte, error) { return s.stageChange(c, p, e) })
	case SendDeadLetter:
		catchup(requestDeadLetter, listenerwire.CatchupVerbDeadLetter, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendRetirement:
		catchup(requestRetire, listenerwire.CatchupVerbRetire, e.Request.RequestID, func() ([]byte, error) {
			p.change = e.Request.Change
			return listenerwire.EncodeCatchup(e.Request)
		})
	case SendFollow:
		catchup(requestFollow, listenerwire.CatchupVerbFollow, e.Request.RequestID, func() ([]byte, error) { return s.stageChange(c, p, e) })
	case SendUnfollow:
		catchup(requestUnfollow, listenerwire.CatchupVerbUnfollow, e.Request.RequestID, func() ([]byte, error) { return s.stageChange(c, p, e) })
	default:
		panic(fmt.Sprintf("nativeclient: %T is no request", e))
	}
	if err != nil {
		s.unsent(c, p, err)
		return
	}
	if c.link == nil {
		s.unsent(c, p, errNotConnected)
		return
	}
	if p.staged != nil {
		s.publishRequest(c, p, body)
		return
	}
	token := id.New()
	if old, ok := c.sent[p.kind]; ok {
		delete(c.pending, old)
	}
	c.pending[token] = p
	c.sent[p.kind] = token
	if err := c.link.Publish(&nats.Msg{Subject: subject, Reply: c.replyStem + token, Data: body}); err != nil {
		c.endRequest(token, p)
		s.unsent(c, p, err)
	}
}

// unsent takes a request that did not go out: it is counted and reported failed, so the machine
// asks again after Periods.Retry.
func (s *Session) unsent(c *contextLink, p *pendingRequest, err error) {
	s.count(c.id, CountRequestUnsent, string(p.verb)+": "+err.Error())
	s.step(RequestFailed{Now: s.now(), Context: c.id, Verb: p.verb, RequestID: p.requestID})
}

// endRequest ends the request in flight under token.
func (c *contextLink) endRequest(token string, p *pendingRequest) {
	delete(c.pending, token)
	if c.sent[p.kind] == token {
		delete(c.sent, p.kind)
	}
}

// endRequests ends every request in flight of the context's run: its connection is gone, or the
// context starts again on it.
func (c *contextLink) endRequests() {
	clear(c.pending)
	clear(c.sent)
}

// reply takes msg, a message under context c's reply prefix.
func (s *Session) reply(c *contextLink, msg *nats.Msg) {
	token, _ := strings.CutPrefix(msg.Subject, c.replyStem)
	p := c.pending[token]
	if p == nil {
		s.count(c.id, CountReplyUnmatched, msg.Subject)
		return
	}
	if len(msg.Data) == 0 && msg.Header.Get(statusHeader) == noRespondersCode {
		// No responder took the request: nothing will answer this token.
		c.endRequest(token, p)
		s.count(c.id, CountNoResponders, string(p.verb))
		s.step(RequestFailed{Now: s.now(), Context: c.id, Verb: p.verb, RequestID: p.requestID})
		return
	}
	var in Input
	var err error
	if p.change != "" {
		in, err = s.contextAnswer(c, p, msg)
	} else {
		in, err = s.answer(c, p, msg.Data)
	}
	if err != nil {
		s.count(c.id, CountReplyRefused, string(p.verb)+": "+err.Error())
		return
	}
	if in == nil {
		return
	}
	c.endRequest(token, p)
	s.step(in)
}

// answer is data as the input that answers request p of context c, or why it is none: data does
// not decode as the answer p expects, or names another request.
func (s *Session) answer(c *contextLink, p *pendingRequest, data []byte) (Input, error) {
	now := s.now()
	named := func(id string) error {
		if id != p.requestID {
			return fmt.Errorf("the answer names request %q", id)
		}
		return nil
	}
	switch p.kind {
	case requestTail:
		a, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](data)
		if err == nil {
			err = named(a.RequestID)
		}
		var restored *uint64
		if a.Result != nil {
			restored = a.Result.RestoredThrough
		}
		return TailAnswer{Now: now, Context: c.id, Answer: a, RestoredThrough: restored}, err
	case requestCatchup:
		a, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](data)
		if err == nil {
			err = named(a.RequestID)
		}
		return CatchupAnswer{Now: now, Context: c.id, Answer: a}, err
	case requestInherited:
		a, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](data)
		if err == nil {
			err = named(a.RequestID)
		}
		return InheritedAnswer{Now: now, Context: c.id, Answer: a}, err
	default:
		a, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterAnswer](data)
		if err == nil {
			err = named(a.RequestID)
		}
		return DeadLetterAnswer{Now: now, Context: c.id, Answer: a}, err
	}
}
