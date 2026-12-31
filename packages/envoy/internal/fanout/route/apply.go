package route

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/visible"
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
	closed := mailrules.ClosedLane(contracts.PublicForm(m.Subject))
	if closed && strings.HasPrefix(m.Subject, contracts.PrivatePrefix) {
		return verdict, nil
	}
	msg, refusal := s.admit(m)
	if refusal != "" {
		verdict.Forged = refusal
		return verdict, nil
	}
	for _, id := range s.order {
		delete(s.recipients, id)
	}
	s.order, s.held = s.order[:0], Counts{}
	if !s.addDirect(m, &verdict) && !closed {
		s.addTopics(m)
	}
	slices.Sort(s.order)
	for i, id := range s.order {
		r := s.recipients[id]
		asked := Judgement{Session: id, Named: r.named, Replaced: s.replaced(r.named, id, m), Rights: r.judge.Rights, Copied: msg.copied, Message: m}
		if i == 0 && untold(asked) {
			s.held.Untold++
		}
		answer, text, err := s.visible.Judge(asked)
		if err != nil && answer != Withheld {
			return Verdict{}, fmt.Errorf("route: visible judged no copy of %s at %d for %s: %w", m.Subject, m.Seq, id, err)
		}
		switch answer {
		case NotNow:
			verdict.Behind = append(verdict.Behind, id)
		case Withheld:
			verdict.Dropped = append(verdict.Dropped, Drop{Session: id, Reason: DropWithheld, Err: err})
		case AnotherSession:
			verdict.Dropped = append(verdict.Dropped, Drop{Session: id, Reason: DropAnotherSession})
		case Whole, Cut:
			c, err := msg.copyFor(id, r.judge, answer == Cut, text)
			if err != nil {
				verdict.Dropped = append(verdict.Dropped, Drop{Session: id, Reason: DropUnreadable, Err: err})
				continue
			}
			verdict.Copies = append(verdict.Copies, c)
		default:
			return Verdict{}, fmt.Errorf("route: visible answered %d for %s at %d", answer, m.Subject, m.Seq)
		}
	}
	s.counts.add(s.held)
	return verdict, nil
}

func (s *State) admit(m Message) (*mail, string) {
	frame, refusal := copyrules.ReadStoredFrame(m.Subject, m.Data)
	if refusal != "" {
		return nil, refusal
	}
	first := cmp.Or(m.First, m.Subject)
	msg := &mail{Message: m, frame: frame, copied: visible.CopyOf(frame, first)}
	msg.copied.Projects, msg.copied.ProjectsKnown = projectsOutside(m)
	if name, _ := msg.copied.PrivateName(); name != nil && name.Err != nil {
		return nil, ForgedPrivateName
	}
	if s.checkSources && m.First != "" && msg.load() == nil {
		if reason := sourceRefusal(msg.form.Source(), first); reason != "" {
			return nil, reason
		}
	}
	return msg, ""
}

func sourceRefusal(source, first string) string {
	if source == native.CopyPublisherLegionDaemon && native.ParseAgentInputSubject(first).Class != native.AgentInputOutside {
		return ""
	}
	return copyrules.SourceRefusal(source, contracts.PublicForm(first))
}

func (s *State) replaced(named, end string, m Message) []string {
	if named == "" {
		return nil
	}
	var replaced []string
	for id := named; id != end; id = s.inForce(id, m.StoredAt).Successor {
		replaced = append(replaced, id)
	}
	if m.Subject == contracts.LegacyAgentSubject(named) {
		if first := contracts.SubjectSession(m.First); first != "" && first != end && !slices.Contains(replaced, first) {
			replaced = append(replaced, first)
		}
	}
	return replaced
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
	if m.Subject == contracts.LegacyAgentSubject(named) && s.owned(named) {
		s.held.AgentName++
	}
	end, judge, how := s.chainEnd(named, m.StoredAt)
	if !s.owned(end) {
		return
	}
	if m.RoleCopy {
		if how == reached {
			s.held.RoleCopies++
		}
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
		verdict.Dropped = append(verdict.Dropped, Drop{Session: id, Reason: DropNoBorder})
	case m.StoredAt < s.border:
		s.held.BeforeBorder++
		verdict.Dropped = append(verdict.Dropped, Drop{Session: id, Reason: DropBeforeBorder})
	default:
		s.add(id, e, id)
	}
}

func (s *State) addTopics(m Message) {
	s.matched = s.matched[:0]
	for _, name := range contracts.PublicSpellings(m.Subject) {
		s.matched = s.index.match(s.matched, name, contracts.IsGithubNamedOnlySubject(name))
	}
	for _, id := range s.matched {
		if _, held := s.recipients[id]; held || !s.owned(id) {
			continue
		}
		if e := s.inForce(id, m.StoredAt); e != nil && e.Kind == EntryList {
			s.add(id, e, "")
		}
	}
}
