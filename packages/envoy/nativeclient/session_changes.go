package nativeclient

import (
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type stagedChange struct {
	bodies [][]byte
	next   int
}

func (s *Session) prepareChange(c *contextLink, p *pendingRequest, effect Effect, body []byte) ([]byte, error) {
	var topics []string
	var authority [][]byte
	var kind string
	switch e := effect.(type) {
	case SendRegistration:
		p.change, topics, kind = e.Request.Change, e.Request.Topics, native.ContextChangeRegistration
	case SendFollow:
		p.change, topics, kind = e.Request.Change, e.Request.Topics, native.ContextChangeFollow
	case SendUnfollow:
		p.change, topics, kind = e.Request.Change, e.Request.Topics, native.ContextChangeUnfollow
	case SendRetirement:
		p.change = e.Request.Change
		return body, nil
	default:
		return body, nil
	}
	if old := c.pending[c.slots[p.slot]]; old != nil && old.change == p.change && old.staged != nil {
		p.staged = old.staged
		return p.staged.bodies[p.staged.next], nil
	}
	if len(body) <= native.ContextPartRequestMaxBytes {
		return body, nil
	}
	if e, ok := effect.(SendRegistration); ok {
		var err error
		authority, err = listenerwire.EncodeCatchupAuthorityParts(s.sid, e.Request.Scope, e.Request.ReadOnly, e.Request.Projects)
		if err != nil {
			return nil, err
		}
	}
	staged := &stagedChange{bodies: make([][]byte, 0, len(topics)+len(authority)+1)}
	manifest := native.ContextManifest{Change: p.change, Kind: kind, Parts: uint64(len(authority)), Topics: make([]native.ContextManifestTopic, 0, len(topics))}
	appendPart := func(item native.ContextPartItem) error {
		encoded, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: p.change, Items: []native.ContextPartItem{item}})
		if err == nil {
			staged.bodies = append(staged.bodies, encoded)
		}
		return err
	}
	for _, topic := range topics {
		text, err := listenerwire.EncodeCatchupTopicText(topic)
		if err != nil {
			return nil, err
		}
		digest, err := native.TopicDigest(topic)
		if err != nil {
			return nil, err
		}
		manifest.Topics = append(manifest.Topics, native.ContextManifestTopic{Digest: digest, Follows: kind != native.ContextChangeUnfollow})
		if err := appendPart(native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text}); err != nil {
			return nil, err
		}
	}
	for i, part := range authority {
		if err := appendPart(native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(i), Bytes: part}); err != nil {
			return nil, err
		}
	}
	last, err := native.EncodeContextManifest(manifest)
	if err != nil {
		return nil, err
	}
	staged.bodies = append(staged.bodies, last)
	p.staged = staged
	return staged.bodies[0], nil
}

func (s *Session) publishRequest(c *contextLink, p *pendingRequest, body []byte) {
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
		// Keep the staged cursor for the machine's next attempt, whose private token replaces this one.
		s.unsent(c, p, err)
	}
}

func (s *Session) stagedAnswer(c *contextLink, p *pendingRequest, data []byte) (bool, error) {
	staged := p.staged
	if staged == nil {
		return false, nil
	}
	part := staged.next < len(staged.bodies)-1
	if ref, err := native.DecodeContextRefusal(data); err == nil {
		if ref.Change != p.change {
			return false, fmt.Errorf("the refusal names change %q", ref.Change)
		}
		if ref.Refused == native.ContextRefusalTextMissing || ref.Refused == native.ContextRefusalAuthorityMissing {
			staged.next = 0
		} else {
			return false, nil
		}
	} else if part {
		answer, err := native.DecodeContextPartAnswer(data)
		if err != nil {
			return false, err
		}
		if answer.Change != p.change || answer.Stored != 1 {
			return false, fmt.Errorf("the part answer names change %q and %d stored items", answer.Change, answer.Stored)
		}
		staged.next++
	} else {
		return false, nil
	}
	s.step(ContextPartStored{Now: s.now(), Context: c.id, RequestID: p.requestID, Verb: p.verb})
	s.publishRequest(c, p, staged.bodies[staged.next])
	return true, nil
}

func (s *Session) contextAnswer(c *contextLink, p *pendingRequest, data []byte) (Input, error) {
	if ref, err := native.DecodeContextRefusal(data); err == nil {
		if ref.Change != p.change {
			return nil, fmt.Errorf("the refusal names change %q", ref.Change)
		}
		return s.contextInput(c, p, nil, nil, &ref, nil), nil
	}
	if p.slot.kind == requestRegister {
		result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](data)
		if err == nil && result.Commit.Change != p.change {
			err = fmt.Errorf("the registration names change %q", result.Commit.Change)
		}
		return s.contextInput(c, p, &result, nil, nil, nil), err
	}
	result, err := native.DecodeContextCommitAnswer(data)
	if err == nil && result.Change != p.change {
		err = fmt.Errorf("the commit names change %q", result.Change)
	}
	return s.contextInput(c, p, nil, &result, nil, nil), err
}

func (s *Session) contextInput(c *contextLink, p *pendingRequest, registration *listenerwire.CatchupRegisterResult, commit *native.ContextCommitAnswer, refusal *native.ContextRefusal, err error) Input {
	now := s.now()
	switch p.slot.kind {
	case requestRegister:
		return RegistrationAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: registration, Refusal: refusal, Err: err}
	case requestFollow:
		return FollowAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: commit, Refusal: refusal, Err: err}
	case requestUnfollow:
		return UnfollowAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: commit, Refusal: refusal, Err: err}
	default:
		return RetirementAnswer{Now: now, Context: c.id, RequestID: p.requestID, Result: commit, Refusal: refusal, Err: err}
	}
}
