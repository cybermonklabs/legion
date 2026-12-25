package nativeclient

import (
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A registration, a follow or an unfollow goes as the bodies of a stagedChange: its canonical
// request where that fits native.ContextPartRequestMaxBytes, and otherwise part requests, which
// carry its topic texts and then a registration's staged authority parts, each packed up to that
// bound, and its manifest last. The bodies stay with the change's request in flight, so the
// machine's next attempt under the same change id, after a lost answer or a failed send, sends the
// body whose answer it lacks, and a text_missing or authority_missing refusal sends them all again
// from the first, which stores each text and part again before the change commits again. A
// retirement is one canonical request, since its subject takes no part request.

// stagedChange is a change's bodies and the one its request sends next. items is how many items
// each part request carries, which its answer's stored count names: 0 for the manifest and for a
// canonical request, whose answer ends the change.
type stagedChange struct {
	bodies [][]byte
	items  []uint64
	next   int
}

// serviceErrorCode is the NATS Services error code of the catch-up service's terminal answer to a
// change, whose error header names one of the words that ends the change.
const serviceErrorCode = "400"

// stageChange is the body of change effect e's attempt on context c, request p: the body the
// change in flight under the same change id sends next, or the first of the change's bodies,
// built now.
func (s *Session) stageChange(c *contextLink, p *pendingRequest, e Effect) ([]byte, error) {
	var (
		kind         string
		topics       []string
		acknowledges *native.ContextBinding
		whole        func() ([]byte, error)
		authority    func() ([][]byte, error)
	)
	switch e := e.(type) {
	case SendRegistration:
		p.change, kind, topics, acknowledges = e.Request.Change, native.ContextChangeRegistration, e.Request.Topics, e.Request.Acknowledges
		whole = func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) }
		authority = func() ([][]byte, error) {
			return listenerwire.EncodeCatchupAuthorityParts(s.sid, e.Request.Scope, e.Request.ReadOnly, e.Request.Projects)
		}
	case SendFollow:
		p.change, kind, topics = e.Request.Change, native.ContextChangeFollow, e.Request.Topics
		whole = func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) }
	case SendUnfollow:
		p.change, kind, topics = e.Request.Change, native.ContextChangeUnfollow, e.Request.Topics
		whole = func() ([]byte, error) { return listenerwire.EncodeCatchup(e.Request) }
	default:
		return nil, fmt.Errorf("nativeclient: %T is no change in parts", e)
	}
	if old := c.pending[c.slots[p.slot]]; old != nil && old.change == p.change && old.staged != nil && len(old.staged.bodies) > 1 {
		p.staged = old.staged
		return p.staged.bodies[p.staged.next], nil
	}
	body, err := whole()
	if err != nil {
		return nil, err
	}
	if len(body) <= native.ContextPartRequestMaxBytes {
		p.staged = &stagedChange{bodies: [][]byte{body}, items: []uint64{0}}
		return body, nil
	}
	var parts [][]byte
	if authority != nil {
		if parts, err = authority(); err != nil {
			return nil, err
		}
	}
	if p.staged, err = stageParts(p.change, kind, topics, parts, acknowledges); err != nil {
		return nil, err
	}
	return p.staged.bodies[0], nil
}

// stageParts is change's part requests, its topic texts and then its authority parts, each request
// packed as full as native.ContextPartRequestMaxBytes lets it, and then its manifest, which names
// the binding a registration acknowledges, nil for none. A topic named twice is staged once, since
// the manifest names each topic once.
func stageParts(change, kind string, topics []string, authority [][]byte, acknowledges *native.ContextBinding) (*stagedChange, error) {
	head, each, err := partOverhead(change)
	if err != nil {
		return nil, err
	}
	staged := &stagedChange{}
	var items []native.ContextPartItem
	size := head
	flush := func() error {
		body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: items})
		if err != nil {
			return err
		}
		staged.bodies = append(staged.bodies, body)
		staged.items = append(staged.items, uint64(len(items)))
		items, size = items[:0], head
		return nil
	}
	add := func(item native.ContextPartItem) error {
		if len(items) > 0 && size+each+len(item.Bytes) > native.ContextPartRequestMaxBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		items = append(items, item)
		size += each + len(item.Bytes)
		return nil
	}
	manifest := native.ContextManifest{Change: change, Kind: kind, Parts: uint64(len(authority)), Topics: make([]native.ContextManifestTopic, 0, len(topics)), Acknowledges: acknowledges}
	named := make(map[string]bool, len(topics))
	for _, topic := range topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			return nil, err
		}
		if named[digest] {
			continue
		}
		named[digest] = true
		text, err := listenerwire.EncodeCatchupTopicText(topic)
		if err != nil {
			return nil, err
		}
		manifest.Topics = append(manifest.Topics, native.ContextManifestTopic{Digest: digest, Follows: kind != native.ContextChangeUnfollow})
		if err := add(native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text}); err != nil {
			return nil, err
		}
	}
	for i, part := range authority {
		if err := add(native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(i), Bytes: part}); err != nil {
			return nil, err
		}
	}
	if len(items) > 0 {
		if err := flush(); err != nil {
			return nil, err
		}
	}
	last, err := native.EncodeContextManifest(manifest)
	if err != nil {
		return nil, err
	}
	staged.bodies = append(staged.bodies, last)
	staged.items = append(staged.items, 0)
	return staged, nil
}

// partOverhead is what a part request of change adds to its items' bytes: the bytes before its
// first item, and the bytes before each item's own. listenerwire/native keeps that layout to
// itself, so they are read from two encodings of its encoder rather than written here again.
func partOverhead(change string) (head, each int, err error) {
	item := native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: []byte{0}}
	one, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{item}})
	if err != nil {
		return 0, 0, err
	}
	two, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{item, item}})
	if err != nil {
		return 0, 0, err
	}
	each = len(two) - len(one) - len(item.Bytes)
	return len(one) - each - len(item.Bytes), each, nil
}

// publishRequest sends body, the next body of change request p, on a reply token of its own, which
// replaces the token of p's slot. A send that fails keeps p in flight, so the machine's next
// attempt of the change sends the same body. A request the machine dropped sends nothing more.
func (s *Session) publishRequest(c *contextLink, p *pendingRequest, body []byte) {
	if p.dropped {
		return
	}
	subject, err := native.SessionServiceSubject(string(p.verb), s.sid, c.id)
	if err != nil {
		s.unsent(c, p, err)
		return
	}
	token := id.New()
	if old, ok := c.slots[p.slot]; ok {
		delete(c.pending, old)
	}
	c.pending[token], c.slots[p.slot] = p, token
	if err := c.link.Publish(&nats.Msg{Subject: subject, Reply: c.replyStem + token, Data: body}); err != nil {
		s.unsent(c, p, err)
	}
}

// contextAnswer takes msg, an answer to change request p: the NATS Services error 400 whose word
// ends the change, or a bare refusal or result that names p's change, or a registration's
// challenge, decoded strictly, as the machine's input; or, while the change goes on, a part answer,
// after which the change's next body goes, or a text_missing or authority_missing refusal, after
// which its bodies go again from the first. A registration's result may name the change id of the
// registration in force in place of p's: one equal to it commits nothing and answers so. The input
// is nil while the change goes on, and the error says why msg is no answer of p.
func (s *Session) contextAnswer(c *contextLink, p *pendingRequest, msg *nats.Msg) (Input, error) {
	if msg.Header.Get(micro.ErrorCodeHeader) == serviceErrorCode {
		switch word := msg.Header.Get(micro.ErrorHeader); listenerwire.CatchupRefusalCode(word) {
		case listenerwire.CatchupRefusalBadRequest, "private_subject", listenerwire.CatchupRefusalRestrictedLane:
			var err error = &ServiceRefused{Code: word}
			if p.slot.kind == requestFollow || p.slot.kind == requestUnfollow {
				err = &TopicsRefused{Refusal: listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalCode(word)}}
			}
			return s.contextInput(c, p, contextAnswers{err: err}), nil
		}
	}
	staged := p.staged
	if ref, err := native.DecodeContextRefusal(msg.Data); err == nil {
		if ref.Change != p.change {
			return nil, fmt.Errorf("the refusal names change %q", ref.Change)
		}
		if staged == nil || ref.Refused != native.ContextRefusalTextMissing && ref.Refused != native.ContextRefusalAuthorityMissing {
			return s.contextInput(c, p, contextAnswers{refusal: &ref}), nil
		}
		staged.next = 0
		s.sendStaged(c, p)
		return nil, nil
	}
	if challenge, err := native.DecodeContextChallenge(msg.Data); err == nil && p.slot.kind == requestRegister {
		if challenge.Change != p.change {
			return nil, fmt.Errorf("the challenge names change %q", challenge.Change)
		}
		return s.contextInput(c, p, contextAnswers{challenge: &challenge}), nil
	}
	if staged != nil && staged.items[staged.next] > 0 {
		answer, err := native.DecodeContextPartAnswer(msg.Data)
		if err != nil {
			return nil, err
		}
		if answer.Change != p.change || answer.Stored != staged.items[staged.next] {
			return nil, fmt.Errorf("the part answer names change %q and %d stored items", answer.Change, answer.Stored)
		}
		staged.next++
		s.sendStaged(c, p)
		return nil, nil
	}
	if p.slot.kind == requestRegister {
		result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](msg.Data)
		if err != nil {
			return nil, err
		}
		return s.contextInput(c, p, contextAnswers{registration: &result}), nil
	}
	result, err := native.DecodeContextCommitAnswer(msg.Data)
	if err == nil && result.Change != p.change {
		err = fmt.Errorf("the commit names change %q", result.Change)
	}
	if err != nil {
		return nil, err
	}
	return s.contextInput(c, p, contextAnswers{commit: &result}), nil
}

// sendStaged renews the machine's answer wait of change request p and sends its next body.
func (s *Session) sendStaged(c *contextLink, p *pendingRequest) {
	s.step(ContextPartStored{Now: s.now(), Context: c.id, RequestID: p.requestID, Verb: p.verb})
	s.publishRequest(c, p, p.staged.bodies[p.staged.next])
}

// dropChange ends the change request the machine dropped (DropChange): its token takes no answer,
// and none of its bodies goes again.
func (c *contextLink) dropChange(e DropChange) {
	for token, p := range c.pending {
		if p.verb == e.Verb && p.requestID == e.RequestID {
			p.dropped = true
			c.endRequest(token, p)
		}
	}
}

// contextAnswers is the answer a change request took: a registration's result or challenge, a
// commit answer, a refusal, or the error that ends the change.
type contextAnswers struct {
	registration *listenerwire.CatchupRegisterResult
	challenge    *native.ContextChallenge
	commit       *native.ContextCommitAnswer
	refusal      *native.ContextRefusal
	err          error
}

func (s *Session) contextInput(c *contextLink, p *pendingRequest, a contextAnswers) Input {
	now := s.now()
	switch p.slot.kind {
	case requestRegister:
		return RegistrationAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: a.registration, Challenge: a.challenge, Refusal: a.refusal, Err: a.err}
	case requestFollow:
		return FollowAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: a.commit, Refusal: a.refusal, Err: a.err}
	case requestUnfollow:
		return UnfollowAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: a.commit, Refusal: a.refusal, Err: a.err}
	default:
		return RetirementAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: a.commit, Refusal: a.refusal, Err: a.err}
	}
}
