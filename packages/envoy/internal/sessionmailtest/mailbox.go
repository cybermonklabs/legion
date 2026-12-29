package sessionmailtest

import (
	"slices"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const pageEnvelopeBytes = 32_000

func (s *Service) mail(from caller, request native.SessionMailRequest) (*native.SessionMailPage, *native.SessionCallRefusal, error) {
	now, ok := s.settle(from.session, nil, false, false)
	if !ok {
		return nil, tryAgain(), nil
	}
	if request.MailboxID != "" && request.MailboxID != s.mailboxes.ID {
		return nil, s.otherMailbox(), nil
	}
	if now.lists.inForce() == nil {
		return nil, &native.SessionCallRefusal{Code: native.SessionCallRefusalNoList}, nil
	}
	after := now.record.Place
	if seq, ok := request.After[from.session]; ok {
		after = mailrules.Position{Seq: seq, LogID: s.log.ID}
	}
	steps, readable, ok := s.judgeCopies(from, &now.record, after)
	if !ok {
		return nil, tryAgain(), nil
	}
	s.records.Sessions[from.session] = now.record
	page, err := s.buildPage(from.session, after, request.Reach, steps)
	if err != nil {
		return nil, nil, err
	}
	answer := &native.SessionMailPage{
		MailboxID: s.mailboxes.ID, LogID: s.log.ID, Through: map[string]native.SessionPlace{},
		More: page.More, RetryAfterMs: uint64(page.RetryAfterMS),
	}
	for _, place := range page.Through {
		answer.Through[place.Session] = wirePlace(s.placeAt(place.Session, place.Position))
	}
	for _, gap := range now.record.Gaps {
		answer.Gaps = append(answer.Gaps, pageGap(gap))
	}
	for _, given := range page.Copies {
		answer.Copies = append(answer.Copies, readable[given.Position.Seq])
	}
	if handled := now.record.Handled; handled != nil && len(request.After) == 0 {
		answer.HostHandled = &native.SessionHandled{LogID: handled.LogID, LogSeq: handled.LogSeq, MessageID: handled.MessageID}
	}
	return answer, nil, nil
}

func (s *Service) judgeCopies(from caller, noted *record, after mailrules.Position) ([]mailrules.PageStep, map[uint64]native.SessionMailCopy, bool) {
	var steps []mailrules.PageStep
	readable := map[uint64]native.SessionMailCopy{}
	before := after.Seq
	entries := s.mailboxes.Entries[from.session]
	for i, entry := range entries {
		stored := entry.Copy
		if stored.Seq <= after.Seq {
			continue
		}
		step := mailrules.PageStep{Position: mailrules.Position{Seq: stored.Seq, LogID: stored.LogID, LogSeq: stored.LogSeq}, Before: before}
		if s.stands(entry) && stored.Kind != native.SessionLiveGap {
			told := func(lost mailrules.NumberRange) bool { return lost.From == stored.Seq }
			noted.ConfirmedLost = slices.DeleteFunc(slices.Clone(noted.ConfirmedLost), told)
			step.Disposition = "hidden"
			if s.givesOut(from.scope, *noted, stored) {
				stored.HandledElsewhere = native.SessionHandledElsewhereNo
				step.Disposition, step.AnswerBytes = "copy", textBytes(stored)+1
				readable[stored.Seq] = stored
			}
		} else {
			if !s.tellLoss(from.session, noted, entries, i) {
				return nil, nil, false
			}
			told := s.lossSince(from.session, 0)
			step.Disposition, step.Gap = "lost", &told
		}
		steps, before = append(steps, step), stored.Seq
	}
	return steps, readable, true
}

func (s *Service) stands(entry mailboxEntry) bool {
	return !entry.Lost && s.now()-entry.StoredAt < retentionMS
}

func (s *Service) givesOut(scope native.CanonicalScope, noted record, stored native.SessionMailCopy) bool {
	refused := func(refusal mailrules.RefusalReservation) bool { return refusal.Seq == stored.Seq }
	if slices.ContainsFunc(noted.Refused, refused) {
		return false
	}
	return stored.Fault != "" || !knownKind(stored.Kind) || maySee(stored, scope)
}

func (s *Service) tellLoss(session string, noted *record, entries []mailboxEntry, i int) bool {
	seq := entries[i].Copy.Seq
	told := func(lost mailrules.NumberRange) bool { return lost.From <= seq && seq <= lost.To }
	if slices.ContainsFunc(noted.ConfirmedLost, told) || !mailrules.GapOwed(mailrules.LossFacts{Place: noted.Place.Seq, LostThrough: seq}) {
		return true
	}
	gap := s.lossSince(session, entries[i].StoredAt)
	if entries[i].Copy.Kind != native.SessionLiveGap {
		gap = s.lossOfUnknownStart(session)
		for _, before := range slices.Backward(entries[:i]) {
			if s.stands(before) && before.Copy.Kind != native.SessionLiveGap {
				gap = s.lossSince(session, before.StoredAt)
				break
			}
		}
		gap.LastLost = seq
	}
	if !s.note(noted, mailrules.AddGap, gap) {
		return false
	}
	noted.ConfirmedLost = append(slices.Clone(noted.ConfirmedLost), mailrules.NumberRange{From: seq, To: seq})
	return true
}

func (s *Service) buildPage(session string, after mailrules.Position, reach uint64, steps []mailrules.PageStep) (mailrules.PageDecision, error) {
	through := after
	if len(steps) > 0 {
		through = steps[len(steps)-1].Position
	}
	stretch, err := mailrules.NewStretch(session, s.mailboxes.ID, after, through, steps, true)
	if err != nil {
		return mailrules.PageDecision{}, err
	}
	facts := mailrules.PageFacts{Own: session, MailboxID: s.mailboxes.ID, EnvelopeBytes: pageEnvelopeBytes, Reach: reach, RetryAfterMS: retryAfterMS}
	return mailrules.BuildPage(facts, []mailrules.Stretch{stretch})
}

func (s *Service) placeAt(session string, place mailrules.Position) mailrules.Position {
	for _, entry := range s.mailboxes.Entries[session] {
		if entry.Copy.Seq == place.Seq {
			place.LogID, place.LogSeq = entry.Copy.LogID, entry.Copy.LogSeq
		}
	}
	return place
}

func (s *Service) newestCopy(session string) uint64 {
	entries := s.mailboxes.Entries[session]
	if len(entries) == 0 {
		return 0
	}
	return entries[len(entries)-1].Copy.Seq
}

func wirePlace(place mailrules.Position) native.SessionPlace {
	return native.SessionPlace{Seq: place.Seq, LogID: place.LogID, LogSeq: place.LogSeq}
}

func pageGap(gap mailrules.Gap) native.SessionMailPageGap {
	return native.SessionMailPageGap{OpenStart: gap.OpenStart, SessionMailGap: native.SessionMailGap{
		Kind: gap.Kind, Session: gap.Session, MailboxID: gap.MailboxID, LastLost: gap.LastLost, Since: uint64(gap.Since), To: gap.To,
	}}
}

func (s *Service) receipt(from caller, request native.SessionReceiptRequest) (*native.SessionPlaces, *native.SessionCallRefusal, error) {
	now, ok := s.settle(from.session, nil, false, false)
	if !ok {
		return nil, tryAgain(), nil
	}
	facts := mailrules.ReceiptFacts{
		MailboxID: s.mailboxes.ID, LogID: s.log.ID, Handled: now.record.Handled, Gaps: now.record.Gaps,
		Mailboxes: []mailrules.ReceiptMailbox{{Session: from.session, Place: now.record.Place, Newest: s.newestCopy(from.session), Read: true}},
	}
	if now.lists.Newest != nil {
		facts.ContextID = now.lists.Newest.List.ContextID
	}
	receipt := mailrules.Receipt{MailboxID: request.MailboxID, ContextID: from.context}
	if handled := request.Handled; handled != nil {
		receipt.Handled = &mailrules.Handled{LogID: handled.LogID, LogSeq: handled.LogSeq, MessageID: handled.MessageID}
	}
	for session, place := range request.Places {
		receipt.Places = append(receipt.Places, mailrules.MailboxPlace{
			Session: session, Position: mailrules.Position{Seq: place.Seq, LogID: place.LogID, LogSeq: place.LogSeq},
		})
	}
	for _, gap := range request.Gaps {
		receipt.Gaps = append(receipt.Gaps, mailrules.Gap{
			Kind: gap.Kind, Session: gap.Session, MailboxID: gap.MailboxID, LastLost: gap.LastLost, Since: int64(gap.Since), To: gap.To,
		})
	}
	decision := mailrules.ApplyReceipt(facts, receipt)
	switch decision.Status {
	case "other_mailbox":
		return nil, s.otherMailbox(), nil
	case "stored":
	default:
		return nil, tryAgain(), nil
	}
	now.record.Place, now.record.Handled, now.record.Gaps = decision.Mailboxes[0].Place, decision.Handled, decision.Gaps
	s.records.Sessions[from.session] = now.record
	result := &native.SessionPlaces{MailboxID: s.mailboxes.ID, LogID: s.log.ID, Places: map[string]native.SessionPlace{}}
	for _, place := range decision.Places {
		result.Places[place.Session] = wirePlace(s.placeAt(place.Session, place.Position))
	}
	return result, nil, nil
}

func (s *Service) refuse(from caller, request native.SessionRefuseRequest) (*native.SessionRefuseResult, *native.SessionCallRefusal, error) {
	now, ok := s.settle(from.session, nil, false, false)
	if !ok {
		return nil, tryAgain(), nil
	}
	facts := mailrules.RefusalFacts{
		MailboxID: s.mailboxes.ID, Session: request.Session, Read: request.Session == from.session, Place: now.record.Place.Seq,
		Newest: s.newestCopy(from.session), CopyState: "ended", Reservations: now.record.Refused,
	}
	for _, entry := range s.mailboxes.Entries[from.session] {
		if entry.Copy.Seq != request.Seq || !s.stands(entry) {
			continue
		}
		facts.CopyState, facts.CopySession, facts.Visibility = "present", entry.Copy.Session, "deny"
		if entry.Copy.Fault != "" || !knownKind(entry.Copy.Kind) || maySee(entry.Copy, from.scope) {
			facts.Visibility = "allow"
		}
	}
	decision := mailrules.JudgeRefusal(facts, request.MailboxID, request.Seq, s.randomID())
	status := decision.Status
	switch status {
	case "other_mailbox":
		return nil, s.otherMailbox(), nil
	case "reserve", "reserved":
		now.record.Refused = decision.Reservations
		s.records.Sessions[from.session] = now.record
		s.records.DeadLetters[decision.Notice] = request
		s.records.SenderNotices[decision.Notice] = request
		status = mailrules.FinishRefusal(mailrules.RefusalWrites{
			Reservation:      mailrules.RefusalReservation{Seq: request.Seq, Notice: decision.Notice},
			DeadLetterNotice: decision.Notice, SenderNotice: decision.Notice,
		})
	case "not_here":
	default:
		return nil, tryAgain(), nil
	}
	return &native.SessionRefuseResult{Status: status}, nil, nil
}
