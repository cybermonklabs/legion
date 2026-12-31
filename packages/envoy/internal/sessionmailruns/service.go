package sessionmailruns

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type refusal = native.SessionCallRefusal

func ms(d time.Duration) uint64 { return uint64(d.Milliseconds()) }

func tryAgain(d time.Duration) *refusal {
	return &refusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: ms(d)}
}

// otherMailbox is the refusal of a call that names a mailbox: the present one is another, or a server that is behind stays with
// the one before.
func (s *stores) otherMailbox(named string) *refusal {
	switch {
	case named != s.box.id:
		return &refusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: s.box.id}
	case s.boxBefore != "" && time.Now().Before(s.differ):
		return &refusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: s.boxBefore}
	}
	return nil
}

func (s *stores) heartbeat() *native.HeartbeatMail {
	s.noteLosses()
	s.fansOut()
	a := &native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: s.box.id, LogID: s.log.id, Newest: map[string]uint64{s.session: s.newestSeen()},
		TakenOff: map[string][]string{}, Gaps: len(s.record.gaps) > 0, ReplacesWanted: s.record.asksReplaces,
	}
	if s.list != nil {
		seq := s.list.ListSeq
		a.ListSeq, a.ListWrite, a.ListRead = &seq, s.list.Write, s.fanOutList == seq
		a.TakenOff = byReason(s.list.takenOff)
	}
	return a
}

func byReason(topics map[string]string) map[string][]string {
	out := map[string][]string{}
	for topic, reason := range topics {
		out[reason] = append(out[reason], topic)
	}
	for _, all := range out {
		slices.Sort(all)
	}
	return out
}

func (s *stores) changeList(rights string, r native.SessionListRequest) (*native.SessionListResult, *refusal) {
	s.noteLosses()
	if r.End != "" {
		if s.list != nil && s.list.id == r.End {
			s.list, s.ownEnd = nil, true
		}
		return &native.SessionListResult{Status: native.SessionListStatusEnded}, nil
	}
	base := r.Base
	if base != nil && base.LogID != s.log.id {
		base = nil
	}
	if base != nil && base.ListSeq > max(s.highestList, s.log.last)+farAbove {
		if base = nil; r.Start && !r.Whole && len(s.record.gaps) == 0 {
			s.noteGap(time.Now().Add(-keptFor), 0, true)
		}
	}
	if base != nil && s.list != nil && s.unnoticed && base.ListSeq > s.list.ListSeq {
		base = nil
	}
	none := s.list == nil || base != nil && base.ListSeq > s.list.ListSeq || base == nil && s.wantsWhole
	switch {
	case none && !r.Whole:
		lost := base != nil && (s.list == nil && !s.ownEnd || s.list != nil && base.ListSeq > s.list.ListSeq)
		if lost || s.list == nil && !s.ownEnd && !r.NewSession && base == nil {
			s.noteOnce(time.Now().Add(-keptFor))
		}
		s.wantsWhole = s.list != nil
		return &native.SessionListResult{Status: native.SessionListStatusNoList, Lacks: s.lacks(rights, base)}, nil
	case !none && (r.Whole || base == nil || base.ListSeq != s.list.ListSeq):
		return &native.SessionListResult{Status: native.SessionListStatusChanged, List: s.answered(), ContextID: s.contextOf(s.list.rights), Lacks: s.lacks(rights, base)}, nil
	}
	return s.store(rights, r)
}

func (s *stores) lacks(rights string, base *native.SessionListBase) *native.SessionListLacks {
	var out []string
	for _, project := range s.world.World.Rights[rights] {
		seq := s.lacked[project]
		if s.list != nil && !s.sees(s.list.rights, project) || base != nil && seq > base.ListSeq {
			out = append(out, project)
		}
	}
	others := s.list != nil && s.list.others || base != nil && s.lacked[""] > base.ListSeq
	if len(out) == 0 && !others {
		return nil
	}
	return &native.SessionListLacks{Projects: out, Others: others}
}

func (s *stores) noteOnce(since time.Time) {
	if !slices.ContainsFunc(s.record.gaps, func(g native.SessionMailPageGap) bool { return g.OpenStart && g.LastLost == 0 }) {
		s.noteGap(since, 0, true)
	}
}

func (s *stores) contextOf(rights string) string { return contextID(s.world, s.session, rights) }

func (s *stores) store(rights string, r native.SessionListRequest) (*native.SessionListResult, *refusal) {
	var topics []string
	result := &native.SessionListResult{Status: native.SessionListStatusStored, Added: []string{}}
	takenOff := map[string]string{}
	if s.list != nil && !r.Whole {
		topics = slices.Clone(s.list.topics)
		for topic, reason := range s.list.takenOff {
			if !slices.Contains(r.Saved, topic) || time.Now().Before(s.removalsStay) {
				takenOff[topic] = reason
			}
		}
	}
	topics = slices.DeleteFunc(topics, func(topic string) bool { return slices.Contains(r.Remove, topic) })
	for _, topic := range r.Remove {
		delete(takenOff, topic)
		delete(s.deferred, topic)
	}
	size := s.sizeOf(topics)
	for _, topic := range r.Add {
		how := s.world.how(topic)
		delete(takenOff, topic)
		switch {
		case how.Own:
		case how.Refused != "":
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: topic, Reason: how.Refused, Instead: how.Instead})
		case time.Now().Before(s.laterUntil) && how.Later:
			if result.Later == nil {
				result.Later = &native.SessionTopicsLater{RetryAfterMs: ms(s.laterWait)}
			}
			result.Later.Topics = append(result.Later.Topics, topic)
			if r.Whole && !r.NewSession {
				s.deferred[topic] = time.Now()
			}
		case slices.Contains(topics, topic):
		case size+how.Size > s.world.World.ListSize && !r.Whole:
			return nil, &refusal{Code: native.SessionCallRefusalListTooLarge}
		case size+how.Size > s.world.World.ListSize:
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: topic, Reason: native.SessionTopicReasonListFull})
		default:
			if since, ok := s.deferred[topic]; ok {
				s.noteGap(since, 0, false)
				delete(s.deferred, topic)
			}
			topics, size = append(topics, topic), size+how.Size
		}
	}
	s.movedIn = slices.DeleteFunc(slices.Clone(s.movedIn), func(topic string) bool { return slices.Contains(r.Saved, topic) || slices.Contains(r.Remove, topic) })
	for _, topic := range s.movedIn {
		if !slices.Contains(topics, topic) {
			topics = append(topics, topic)
			delete(takenOff, topic)
		}
		result.Added = append(result.Added, topic)
	}
	s.take(rights, topics, r.Start)
	s.list.takenOff = takenOff
	if r.Start {
		s.record.asksReplaces = false
	}
	result.List = s.answered()
	return result, nil
}

func (s *stores) sizeOf(topics []string) int {
	n := 0
	for _, topic := range topics {
		n += s.world.how(topic).Size
	}
	return n
}

func (s *stores) answered() *native.SessionList {
	l := &native.SessionList{SessionListBase: s.list.SessionListBase, ListID: s.list.id, Topics: slices.Clone(s.list.topics), TakenOff: byReason(s.list.takenOff)}
	for _, topic := range s.list.topics {
		if out := s.list.leavesOut[topic]; len(out) > 0 {
			l.LeavesOut = append(l.LeavesOut, native.SessionTopicGap{Topic: topic, What: out})
		}
	}
	return l
}

func (s *stores) page(rights string, r native.SessionMailRequest, limit int) (*native.SessionMailPage, *refusal) {
	s.noteLosses()
	if s.list != nil && r.MailboxID != "" {
		if other := s.otherMailbox(r.MailboxID); other != nil {
			return nil, other
		}
	}
	if time.Now().Before(s.namesNone) {
		return &native.SessionMailPage{MailboxID: s.box.id, LogID: s.log.id, Through: map[string]native.SessionPlace{}, RetryAfterMs: 1000}, nil
	}
	if time.Now().Before(s.saysMore) {
		return &native.SessionMailPage{MailboxID: s.box.id, LogID: s.log.id, Through: map[string]native.SessionPlace{}, More: true}, nil
	}
	if s.list == nil {
		return nil, &refusal{Code: native.SessionCallRefusalNoList}
	}
	again := time.Now().Before(s.knownAgain) && len(s.log.kept) > 0
	if again {
		s.copyInto(s.log.kept[0].message, s.log.kept[0].seq)
	}
	through, named := s.record.place, false
	if after, ok := r.After[s.session]; ok {
		through, named = s.place(after), true
	}
	if through.Seq < s.first.Seq {
		through = s.first
	}
	p := &native.SessionMailPage{MailboxID: s.box.id, LogID: s.log.id, More: again}
	if !named && len(r.After) == 0 {
		p.HostHandled = s.record.handled
	}
	newest, ended, looked := s.newestSeen(), uint64(0), 0
	for i := range s.box.copies {
		c := &s.box.copies[i]
		if c.seq <= through.Seq {
			continue
		}
		if c.seq > newest {
			break
		}
		if wait := time.Until(c.judgedFrom); wait > 0 {
			p.RetryAfterMs = ms(wait)
			break
		}
		if len(p.Copies) == limit || s.looksAt > 0 && looked == s.looksAt {
			p.More = true
			break
		}
		looked++
		through.Seq = c.seq
		if !c.gap {
			through.LogID, through.LogSeq = c.logID, c.logSeq
		}
		switch {
		case (c.gap || c.missing) && c.noted:
		case c.gap:
			c.noted = true
			s.noteGap(c.at, 0, false)
		case c.missing:
			c.noted = true
			s.noteGap(c.at, c.seq, false)
		case !s.stands(c) && !c.noted:
			c.noted, ended = true, c.seq
		case s.stands(c) && s.sees(rights, c.message.project) && !slices.Contains(s.record.refused, c.seq):
			copied := s.written(c)
			if copied.ListSeq == 0 {
				copied.ListSeq = s.list.ListSeq
			}
			p.Copies = append(p.Copies, copied)
		}
	}
	if ended != 0 {
		s.noteGap(time.Now().Add(-keptFor), ended, true)
	}
	if through.Seq < s.first.Seq {
		through = s.first
	}
	if r.Reach > through.Seq && !p.More && p.RetryAfterMs == 0 {
		p.RetryAfterMs = 1000
	}
	if s.pageWaits > 0 {
		p.RetryAfterMs, s.pageWaits = ms(s.pageWaits), 0
	}
	p.Through = map[string]native.SessionPlace{s.session: through}
	p.Gaps = slices.Clone(s.record.gaps)
	if named && time.Now().Before(s.pageStays) {
		s.stays(p, rights, r.After[s.session])
	}
	return p, nil
}

// stays makes of a page one that says more and names the number of its read again, with the copies up to that number.
func (s *stores) stays(p *native.SessionMailPage, rights string, after uint64) {
	p.Through[s.session], p.More, p.Copies = s.place(after), true, nil
	for i := range s.box.copies {
		if c := &s.box.copies[i]; c.seq <= after && !c.gap && s.stands(c) && s.sees(rights, c.message.project) {
			p.Copies = append(p.Copies, s.written(c))
		}
	}
}

func (s *stores) receipt(rights string, r native.SessionReceiptRequest) (*native.SessionPlaces, *refusal) {
	s.noteLosses()
	if other := s.otherMailbox(r.MailboxID); other != nil {
		return nil, other
	}
	place, ok := r.Places[s.session]
	if ok && place.Seq > s.box.last {
		return nil, tryAgain(time.Second)
	}
	if ok && place.Seq > s.record.place.Seq && s.list != nil && s.list.rights == rights && !time.Now().Before(s.placeStays) {
		for i := range s.box.copies {
			if c := &s.box.copies[i]; c.seq > s.record.place.Seq && c.seq <= place.Seq && !c.gap {
				c.passed = c.passed || !s.sees(rights, c.message.project)
			}
		}
		s.record.place = place
	}
	if h := r.Handled; h != nil && (s.record.handled == nil || h.LogID == s.record.handled.LogID && h.LogSeq > s.record.handled.LogSeq || h.LogID != s.record.handled.LogID && h.LogID == s.log.id) {
		at := *h
		s.record.handled = &at
	}
	s.record.gaps = slices.DeleteFunc(slices.Clone(s.record.gaps), func(g native.SessionMailPageGap) bool {
		return slices.Contains(r.Gaps, native.SessionGapID{Session: g.Session, GapID: g.GapID})
	})
	return &native.SessionPlaces{MailboxID: s.box.id, LogID: s.log.id, Places: map[string]native.SessionPlace{s.session: s.record.place}}, nil
}

func (s *stores) refuse(rights string, r native.SessionRefuseRequest) (*native.SessionRefuseResult, *refusal) {
	s.noteLosses()
	if other := s.otherMailbox(r.MailboxID); other != nil {
		return nil, other
	}
	c := s.copyOf(r.Seq)
	if c == nil || !s.stands(c) || !s.sees(rights, c.message.project) {
		return &native.SessionRefuseResult{Status: native.SessionRefuseStatusNotHere}, nil
	}
	if !slices.Contains(s.record.refused, r.Seq) {
		s.record.refused = append(s.record.refused, r.Seq)
	}
	s.refusedOnce[c.message.id] = true
	return &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}, nil
}
