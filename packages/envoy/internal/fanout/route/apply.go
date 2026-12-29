package route

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type recipient struct {
	judge *ListEntry
	named string
}

func (s *State) route(m Message) (Verdict, error) {
	var verdict Verdict
	if reason := copyrules.LaneMessageRefusal(m.Subject, m.HeaderBlock); reason != "" {
		verdict.Forged = reason
		return verdict, nil
	}
	msg := &mail{Message: m}
	if s.checkSources && msg.load() == nil {
		if reason := copyrules.SourceRefusal(msg.envelope.Source, m.Subject); reason != "" {
			verdict.Forged = reason
			return verdict, nil
		}
	}
	for _, id := range s.order {
		delete(s.recipients, id)
	}
	s.order, s.told, s.held = s.order[:0], s.told[:0], Counts{}
	if !s.addDirect(m, &verdict) {
		s.addTopics(m)
	}
	slices.Sort(s.order)
	for _, id := range s.order {
		r := s.recipients[id]
		answer, text, err := s.visible.Judge(Judgement{Session: id, Named: r.named, Rights: r.judge.Rights, Message: m})
		if err != nil {
			return Verdict{}, fmt.Errorf("route: visible judged no copy of %s at %d for %s: %w", m.Subject, m.Seq, id, err)
		}
		switch answer {
		case NotNow:
			verdict.Behind = append(verdict.Behind, id)
		case Withheld:
			verdict.Dropped = append(verdict.Dropped, Drop{id, DropWithheld})
		case AnotherSession:
			verdict.Dropped = append(verdict.Dropped, Drop{id, DropAnotherSession})
		case Whole, Cut:
			if answer == Whole {
				text = nil
			}
			c, ok, err := msg.copyFor(id, r.judge, text)
			if err != nil {
				return Verdict{}, err
			}
			if !ok {
				verdict.Dropped = append(verdict.Dropped, Drop{id, DropUnreadable})
				continue
			}
			if ss := s.sessions[id]; ss != nil && ss.bucketLost {
				gap, err := gapCopy(id, r.judge, native.FanoutGapBucketLost, 0, cmp.Or(r.judge.StoredAt, m.StoredAt))
				if err != nil {
					return Verdict{}, err
				}
				verdict.Copies = append(verdict.Copies, gap)
				s.told = append(s.told, id)
			}
			verdict.Copies = append(verdict.Copies, c)
		default:
			return Verdict{}, fmt.Errorf("route: visible answered %d for %s at %d", answer, m.Subject, m.Seq)
		}
	}
	for _, id := range s.told {
		s.sessions[id].bucketLost = false
	}
	if msg.gapped {
		s.held.MessageIDOutOfForm++
	}
	s.counts.SubagentUndecoded += s.held.SubagentUndecoded
	s.counts.BeforeBorder += s.held.BeforeBorder
	s.counts.NoBorder += s.held.NoBorder
	s.counts.MessageIDOutOfForm += s.held.MessageIDOutOfForm
	return verdict, nil
}

func (s *State) add(id string, judge *ListEntry, named string) {
	if _, held := s.recipients[id]; held {
		return
	}
	s.recipients[id] = recipient{judge: judge, named: named}
	s.order = append(s.order, id)
}

func (s *State) addDirect(m Message, verdict *Verdict) bool {
	if rest, agent := strings.CutPrefix(m.Subject, contracts.AgentTopicPrefix); agent {
		if subagentAddress(rest) {
			parent, ok := contracts.TaskSubagentTopicOwner(m.Subject)
			if !ok {
				s.held.SubagentUndecoded++
				return true
			}
			s.addChain(parent, m, verdict, true)
		} else if named, ok := agentSession(m.Subject); ok {
			s.addChain(named, m, verdict, false)
		}
		return true
	}
	if contracts.UnderPerSessionFormPrefix(m.Subject) {
		if form, ok := contracts.PerSessionFormOf(m.Subject); ok {
			s.addChain(form.Session, m, verdict, false)
		}
		return true
	}
	switch parsed := native.ParseAgentInputSubject(m.Subject); parsed.Class {
	case native.AgentInputInFamily:
		s.addInstruction(parsed.Input.Session, m, verdict)
		return true
	case native.AgentInputMalformed:
		return true
	}
	return false
}

func subagentAddress(address string) bool {
	_, target, _ := strings.Cut(address, ".")
	return strings.HasPrefix(address, contracts.TaskSubagentPrefix) || strings.HasPrefix(target, contracts.TaskSubagentPrefix)
}

func agentSession(subject string) (string, bool) {
	if twin, ok := contracts.LegacyTwin(subject); ok {
		subject = twin
	}
	session := strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
	if session == "" || session == "*" || session == ">" || strings.Contains(session, ".") {
		return "", false
	}
	return session, true
}

func (s *State) addChain(named string, m Message, verdict *Verdict, subagent bool) {
	end, judge, how := s.chainEnd(named, m.StoredAt)
	if !s.owned(end) {
		return
	}
	switch {
	case how == reached:
		s.add(end, judge, named)
	case how == noEntry && (subagent || end != named):
		verdict.BeforeList = append(verdict.BeforeList, end)
	}
}

func (s *State) addInstruction(id string, m Message, verdict *Verdict) {
	e := s.inForce(id, m.StoredAt)
	if e == nil || e.Kind == EntryMoveBackEnd || !s.owned(id) {
		return
	}
	switch {
	case !s.borderSet:
		s.held.NoBorder++
		verdict.Dropped = append(verdict.Dropped, Drop{id, DropNoBorder})
	case m.StoredAt < s.border:
		s.held.BeforeBorder++
		verdict.Dropped = append(verdict.Dropped, Drop{id, DropBeforeBorder})
	default:
		s.add(id, e, id)
	}
}

func (s *State) addTopics(m Message) {
	s.matched = s.index.match(s.matched[:0], m.Subject, contracts.IsGithubNamedOnlySubject(m.Subject))
	for _, id := range s.matched {
		if _, held := s.recipients[id]; held || !s.owned(id) {
			continue
		}
		if e := s.inForce(id, m.StoredAt); e != nil && e.Kind == EntryList {
			s.add(id, e, "")
		}
	}
}
