package nativeclient

import (
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A Session's requests: the catch-up service's verbs on native.SessionServiceSubject, the ordered
// role read on native.RoleCatchupSubject, and the role service's receipt and lease read on
// native.RoleSessionSubject. Each request goes out on a reply subject of its own under the
// context's reply prefix, <prefix>.<token>, whose token is 128 random bits drawn for that one
// send. A reply is taken only on the token of a request in flight, only when it decodes as the
// answer that request expects, and, for a catch-up or role read answer, only when it names the
// request's id (a context change's bare answer, its change id; a receipt answer, its
// receipt_seq): anything else under the prefix is dropped and counted. The machine then takes one
// answer per attempt, the first that names it.
//
// A context has at most one request of each kind in flight, and one role read, one receipt and
// one lease read for each role mailbox, so each kind holds a slot: a new send in a slot ends the
// token of the request before it, and a late answer there is dropped and counted as one that names
// no request. A lost connection ends every token of its context: the machine asks again on the
// next one.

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
	requestRoleCatchup
	requestReceipt
	requestLease
)

// slot is the place of a request in flight among its context's: its kind, and the role mailbox
// of a role read, a receipt or a lease read.
type slot struct {
	kind    requestKind
	mailbox string
}

// pendingRequest is one request in flight: its slot, the catch-up verb and request id of a
// catch-up request or a role read, the role read's request, and the attempt and request of a role
// service request.
type pendingRequest struct {
	slot      slot
	verb      listenerwire.CatchupVerb
	requestID string
	roleRead  native.RoleCatchupRequest
	attempt   uint64
	receipt   native.RoleReceiptRequest
	change    string
	staged    *stagedChange
}

// what names the request in a count's detail: its catch-up verb, "role", "receipt" or "lease".
func (p *pendingRequest) what() string {
	switch p.slot.kind {
	case requestRoleCatchup:
		return native.RoleCatchupVerb
	case requestReceipt:
		return "receipt"
	case requestLease:
		return "lease"
	}
	return string(p.verb)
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
		p = &pendingRequest{slot: slot{kind: kind}, verb: verb, requestID: id}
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
		catchup(requestRegister, listenerwire.CatchupVerbRegister, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendDeadLetter:
		catchup(requestDeadLetter, listenerwire.CatchupVerbDeadLetter, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendRetirement:
		catchup(requestRetire, listenerwire.CatchupVerbRetire, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendFollow:
		catchup(requestFollow, listenerwire.CatchupVerbFollow, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendUnfollow:
		catchup(requestUnfollow, listenerwire.CatchupVerbUnfollow, e.Request.RequestID, func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) })
	case SendRoleCatchup:
		var mailbox string
		mailbox, err = native.RoleMailboxSubject(e.Request.Project, e.Request.Role)
		p = &pendingRequest{slot: slot{kind: requestRoleCatchup, mailbox: mailbox}, verb: listenerwire.CatchupVerbCatchup, requestID: e.Request.Request, roleRead: e.Request}
		if err == nil {
			subject, err = native.RoleCatchupSubject(s.sid, c.id)
		}
		if err == nil {
			body, err = native.EncodeRoleCatchupRequest(e.Request)
		}
	case SendReceipt:
		var mailbox string
		mailbox, err = e.Request.MailboxSubject()
		p = &pendingRequest{slot: slot{kind: requestReceipt, mailbox: mailbox}, attempt: e.Attempt, receipt: e.Request}
		if err == nil {
			subject, err = native.RoleSessionSubject(native.RoleSessionVerbReceipt, s.sid, c.id)
		}
		if err == nil {
			body, err = native.EncodeRoleReceiptRequest(e.Request)
		}
	case ReadLease:
		var mailbox string
		mailbox, err = e.Request.MailboxSubject()
		p = &pendingRequest{slot: slot{kind: requestLease, mailbox: mailbox}, attempt: e.Attempt}
		if err == nil {
			subject, err = native.RoleSessionSubject(native.RoleSessionVerbRead, s.sid, c.id)
		}
		if err == nil {
			body, err = native.EncodeRoleLeaseReadRequest(e.Request)
		}
	default:
		panic(fmt.Sprintf("nativeclient: %T is no request", e))
	}
	if err == nil {
		body, err = s.prepareChange(c, p, e, body)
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
	if old, ok := c.slots[p.slot]; ok {
		delete(c.pending, old)
	}
	c.pending[token] = p
	c.slots[p.slot] = token
	if err := c.link.Publish(&nats.Msg{Subject: subject, Reply: c.replyStem + token, Data: body}); err != nil {
		c.endRequest(token, p)
		s.unsent(c, p, err)
	}
}

// unsent takes a request that did not go out: it is counted, and a catch-up request is reported
// failed, so the machine asks again after Periods.Retry. A role request's own timer ends its wait.
func (s *Session) unsent(c *contextLink, p *pendingRequest, err error) {
	s.count(c.id, CountRequestUnsent, p.what()+": "+err.Error())
	if p.verb != "" {
		s.step(RequestFailed{Now: s.now(), Context: c.id, Verb: p.verb, RequestID: p.requestID})
	}
}

// endRequest ends the request in flight under token.
func (c *contextLink) endRequest(token string, p *pendingRequest) {
	delete(c.pending, token)
	if c.slots[p.slot] == token {
		delete(c.slots, p.slot)
	}
}

// endRequests ends every request in flight on the context's connection, which is gone.
func (c *contextLink) endRequests() {
	clear(c.pending)
	clear(c.slots)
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
		s.count(c.id, CountNoResponders, p.what())
		if p.verb != "" {
			s.step(RequestFailed{Now: s.now(), Context: c.id, Verb: p.verb, RequestID: p.requestID})
		}
		return
	}
	if p.change != "" && msg.Header.Get("Nats-Service-Error-Code") == "400" {
		word := listenerwire.CatchupRefusalCode(msg.Header.Get("Nats-Service-Error"))
		switch word {
		case listenerwire.CatchupRefusalBadRequest, "private_subject", listenerwire.CatchupRefusalRestrictedLane:
			c.endRequest(token, p)
			var err error = &ServiceRefused{Code: string(word)}
			if p.slot.kind == requestFollow || p.slot.kind == requestUnfollow {
				err = &TopicsRefused{Refusal: listenerwire.CatchupRefusal{Code: word}}
			}
			s.step(s.contextInput(c, p, nil, nil, nil, err))
			return
		}
	}
	if handled, err := s.stagedAnswer(c, p, msg.Data); handled || err != nil {
		if err != nil {
			s.count(c.id, CountReplyRefused, p.what()+": "+err.Error())
		}
		return
	}
	in, err := s.answer(c, p, msg.Data)
	if err != nil {
		s.count(c.id, CountReplyRefused, p.what()+": "+err.Error())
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
	switch p.slot.kind {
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
	case requestRegister, requestRetire, requestFollow, requestUnfollow:
		return s.contextAnswer(c, p, data)
	case requestDeadLetter:
		a, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterAnswer](data)
		if err == nil {
			err = named(a.RequestID)
		}
		return DeadLetterAnswer{Now: now, Context: c.id, Answer: a}, err
	case requestRoleCatchup:
		a, err := native.DecodeRoleCatchupAnswer(data, p.roleRead)
		return RoleCatchupAnswer{Now: now, Context: c.id, Answer: a}, err
	case requestReceipt:
		a, err := native.DecodeRoleReceiptAnswer(data)
		if err == nil && a.ReceiptSeq != p.receipt.ReceiptSeq {
			err = fmt.Errorf("the answer names receipt %d", a.ReceiptSeq)
		}
		return ReceiptAnswer{Now: now, Context: c.id, Attempt: p.attempt, Request: p.receipt, Answer: a}, err
	default:
		read, err := native.DecodeRoleLeaseRead(data)
		return LeaseAnswer{Now: now, Context: c.id, Attempt: p.attempt, Read: read}, err
	}
}
