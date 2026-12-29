package sessionmailtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	retryAfterMS  = 1_000
	faultRetryMS  = 60_000
	topicsMaxSize = 64_000
)

// Frame is a request, an answer or a live copy.
type Frame struct {
	Subject string
	Headers map[string][]string
	Body    []byte
}

type caller struct {
	session string
	context string
	scope   native.CanonicalScope
}

// Answer answers one request of a session: heartbeat, list, mail, receipt or refuse. It gives an error where the real
// service answers nothing, as for a subject that is no session's or a body without a request_id.
func (s *Service) Answer(request Frame) (Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	verb, rest, _ := strings.Cut(strings.TrimPrefix(request.Subject, native.CatchupPrefix), ".session.")
	from := caller{}
	from.session, from.context, _ = strings.Cut(rest, ".")
	if subject, err := native.SessionServiceSubject(verb, from.session, from.context); err != nil || subject != request.Subject {
		return Frame{}, fmt.Errorf("sessionmailtest: %q is not the subject of a session's call", request.Subject)
	}
	var named struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(request.Body, &named); err != nil {
		return Frame{}, fmt.Errorf("sessionmailtest: a request without an id: %w", err)
	}
	body, err := s.answer(verb, from, request, named.RequestID)
	if err != nil {
		return Frame{}, err
	}
	prefix, err := native.SessionServiceReplyPrefix(from.session, from.context)
	if err != nil {
		return Frame{}, err
	}
	return Frame{Subject: prefix + "." + named.RequestID, Body: body}, nil
}

func (s *Service) answer(verb string, from caller, request Frame, requestID string) ([]byte, error) {
	if verb == "heartbeat" {
		return s.heartbeat(from, request.Body, requestID)
	}
	var denied *native.SessionCallRefusal
	scope, err := statedScope(from, request.Headers[rolecaller.AuthorityHeader])
	if err != nil {
		denied = &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: faultRetryMS}
	}
	from.scope = scope
	switch verb {
	case "list":
		return answerCall(from, request.Body, requestID, denied, native.DecodeSessionListRequest, s.list, native.EncodeSessionListAnswer)
	case "mail":
		return answerCall(from, request.Body, requestID, denied, native.DecodeSessionMailRequest, s.mail, native.EncodeSessionMailAnswer)
	case "receipt":
		return answerCall(from, request.Body, requestID, denied, native.DecodeSessionReceiptRequest, s.receipt, native.EncodeSessionReceiptAnswer)
	case "refuse":
		return answerCall(from, request.Body, requestID, denied, native.DecodeSessionRefuseRequest, s.refuse, native.EncodeSessionRefuseAnswer)
	}
	return nil, fmt.Errorf("sessionmailtest: no call %q", verb)
}

func statedScope(from caller, stated []string) (native.CanonicalScope, error) {
	if len(stated) != 1 {
		return native.CanonicalScope{}, fmt.Errorf("sessionmailtest: the rights stand %d times", len(stated))
	}
	authority, err := native.DecodeRoleRequestAuthority([]byte(stated[0]))
	if err != nil {
		return native.CanonicalScope{}, err
	}
	session := native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: from.session, ContextID: from.context}
	verified, err := native.ValidateRoleAuthority(session, authority, nil)
	return verified.Scope, err
}

func answerCall[Request, Result any](
	from caller, body []byte, requestID string, denied *native.SessionCallRefusal,
	decode func([]byte) (Request, error),
	decide func(caller, Request) (*Result, *native.SessionCallRefusal, error),
	encode func(native.SessionCallAnswer[Result]) ([]byte, error),
) ([]byte, error) {
	answer := native.SessionCallAnswer[Result]{RequestID: requestID, Refusal: denied}
	if denied == nil {
		request, err := decode(body)
		if err != nil {
			answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}
		} else if answer.Result, answer.Refusal, err = decide(from, request); err != nil {
			return nil, err
		}
	}
	return encode(answer)
}

func tryAgain() *native.SessionCallRefusal {
	return &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: retryAfterMS}
}

func (s *Service) otherMailbox() *native.SessionCallRefusal {
	return &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: s.mailboxes.ID}
}

func textBytes(value any) int {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(fmt.Sprintf("sessionmailtest: a value without a text: %v", err))
	}
	return text.Len() - 1
}

func (s *Service) judgeTopics(session string, topics []string) []mailrules.TopicVerdict {
	verdicts := make([]mailrules.TopicVerdict, 0, len(topics))
	for _, topic := range topics {
		verdict, ok := s.topics[topic]
		if !ok {
			verdict = mailrules.JudgeTopic(topic, mailrules.TopicFacts{
				Session: session, Allowed: []string{"notifications.>"}, Member: "full", ProjectAccess: "open",
			})
		}
		verdicts = append(verdicts, verdict)
	}
	return verdicts
}

func rightsOf(scope native.CanonicalScope) mailrules.ListRights {
	if scope.ReadOnly || scope.ApproveOnly {
		return mailrules.ListRights{}
	}
	return mailrules.ListRights{Projects: scope.Projects, Others: 1}
}

func (s *Service) list(from caller, request native.SessionListRequest) (*native.SessionListResult, *native.SessionCallRefusal, error) {
	if request.Start && request.Presence.SessionID != from.session {
		return nil, &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}, nil
	}
	if !request.Whole && max(textBytes(request.Add), textBytes(request.Remove), textBytes(request.Saved)) > topicsMaxSize {
		return nil, &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}, nil
	}
	now, ok := s.settle(from.session, request.Base, request.Start, request.Whole)
	if !ok {
		return nil, tryAgain(), nil
	}
	facts := mailrules.ListFacts{
		LogID: s.log.ID, NewListID: s.randomID(), AllSlicesPlaced: true, NewSession: isNew(now), At: s.now(),
		ContextID: from.context, Rights: rightsOf(from.scope), WholeWanted: now.lists.WholeWanted,
	}
	change := mailrules.ListChange{
		Base: now.base, Add: request.Add, Remove: request.Remove, Saved: request.Saved, Whole: request.Whole,
		Start: request.Start, NewSession: request.NewSession, End: request.End != "", ListID: request.End,
	}
	if now.lists.Newest != nil {
		facts.Current = &now.lists.Newest.List
		change.BaseWrite = mailrules.HeartbeatListWrite(facts.Current)
	}
	decision := mailrules.ChangeList(facts, change, s.judgeTopics(from.session, request.Add))
	switch decision.Status {
	case "unavailable":
		return nil, tryAgain(), nil
	case "list_too_large":
		return nil, &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}, nil
	}
	if decision.Write {
		if s.logIsBehind(now.lists, s.rows.Lists[from.session], now.lists.lostNumber()) {
			return nil, tryAgain(), nil
		}
		if decision.List, ok = s.storeProgramList(from, request, now, decision); !ok {
			return nil, tryAgain(), nil
		}
	}
	return s.listResult(from.session, request, decision), nil, nil
}

func isNew(now settled) bool {
	return now.lists.Newest == nil && now.lists.LastCount == 0 && now.lists.WholeWanted == nil && now.record.Place.Seq == 0 && !hasOpenLoss(now.record)
}

func (s *Service) storeProgramList(from caller, request native.SessionListRequest, now settled, decision mailrules.ListDecision) (*mailrules.List, bool) {
	noted, lists := now.record, now.lists
	neverListed := mailrules.LossFacts{NoList: isNew(now), NewSession: decision.NewSession}
	switch {
	case decision.GapSince != 0:
		if !s.note(&noted, mailrules.AddGap, s.lossSince(from.session, decision.GapSince)) {
			return nil, false
		}
	case mailrules.GapOwed(neverListed):
		if !s.note(&noted, mailrules.AddGap, s.lossOfUnknownStart(from.session)) {
			return nil, false
		}
	}
	if request.Start {
		noted.StatedRecordsID = s.records.ID
	}
	stored := s.writeList(from.session, storedList{List: *decision.List, Scope: from.scope}, s.beginWrite(from.session, now, decision.List.Kind))
	if stored == nil {
		s.writeWasRefused(from.session, now)
		return nil, false
	}
	var finished mailrules.ListEntry
	if lists.Newest != nil {
		finished = lists.Newest.Entry
	}
	lists.WholeWanted = mailrules.WholeWantedAfterList(lists.WholeWanted, finished, stored.Entry, request.End == "")
	lists.finish(stored)
	s.save(from.session, noted, lists)
	return &stored.List, true
}

func (s *Service) listResult(session string, request native.SessionListRequest, decision mailrules.ListDecision) *native.SessionListResult {
	result := &native.SessionListResult{Status: decision.Status, ContextID: decision.ContextID}
	if decision.Lacks != nil {
		result.Lacks = &native.SessionListLacks{Projects: decision.Lacks.Projects, Others: decision.Lacks.Others}
	}
	if decision.Status == native.SessionListStatusStored || decision.Status == native.SessionListStatusChanged {
		result.List = s.wireList(session, *decision.List)
	}
	if decision.Status != native.SessionListStatusStored {
		return result
	}
	result.Added = decision.Added
	for _, refused := range decision.Refused {
		result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: refused.Topic, Reason: refused.Reason, Instead: refused.Instead})
	}
	if len(decision.Later) > 0 {
		result.Later = &native.SessionTopicsLater{Topics: decision.Later, RetryAfterMs: retryAfterMS}
	}
	if request.Replaces != nil {
		result.Replaced = map[string]native.SessionReplaced{}
		for _, replaced := range request.Replaces {
			result.Replaced[replaced] = native.SessionReplaced{Status: mailrules.JudgeReplacement(mailrules.ReplacementFacts{}).Status}
		}
	}
	return result
}

func (s *Service) wireList(session string, list mailrules.List) *native.SessionList {
	wire := &native.SessionList{
		SessionListBase: native.SessionListBase{LogID: list.LogID, ListSeq: list.Name}, ListID: list.ListID, Topics: list.Topics,
		TakenOff: takenOff(list),
	}
	for _, verdict := range s.judgeTopics(session, list.Topics) {
		if len(verdict.LeavesOut) > 0 {
			wire.LeavesOut = append(wire.LeavesOut, native.SessionTopicGap{Topic: verdict.Topic, What: verdict.LeavesOut})
		}
	}
	return wire
}

func takenOff(list mailrules.List) map[string][]string {
	byReason := map[string][]string{}
	for _, taken := range list.TakenOff {
		byReason[taken.Reason] = append(byReason[taken.Reason], taken.Topic)
	}
	return byReason
}

func (s *Service) heartbeat(from caller, body []byte, requestID string) ([]byte, error) {
	request, err := native.DecodeHeartbeatRequest(body, from.session)
	if err != nil {
		return native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
			RequestID: requestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
		})
	}
	answer := native.HeartbeatAnswer{RequestID: requestID, Presence: native.HeartbeatPresenceStands}
	switch {
	case request.End != "":
		answer.Presence = native.HeartbeatPresenceEnded
	case request.MailFault != "":
		answer.Mail = &native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: faultRetryMS}
	case request.Mail != nil:
		answer.Mail = s.heartbeatMail(from.session)
	}
	return native.EncodeHeartbeatAnswer(answer)
}

func (s *Service) heartbeatMail(session string) *native.HeartbeatMail {
	now, ok := s.settle(session, nil, false, false)
	if ok {
		now, ok = s.takeOffClosedTopics(session, now)
	}
	if !ok {
		return &native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: retryAfterMS}
	}
	mail := &native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: s.mailboxes.ID, LogID: s.log.ID,
		Newest: map[string]uint64{session: s.newestCopy(session)}, TakenOff: map[string][]string{},
		Gaps: len(now.record.Gaps) > 0, ReplacesWanted: now.record.StatedRecordsID != s.records.ID,
	}
	if list := now.lists.inForce(); list != nil {
		row := s.rows.Lists[session]
		mail.ListSeq = mailrules.HeartbeatListSequence(list, now.lists.WholeWanted)
		mail.ListRead = positionOf(row) == positionOf(now.lists.Newest) && writeOf(row) == list.WriteID
		mail.TakenOff = takenOff(*list)
	}
	return mail
}

func (s *Service) takeOffClosedTopics(session string, now settled) (settled, bool) {
	list := now.lists.inForce()
	if list == nil {
		return now, true
	}
	open := mailrules.TakeOff(list.TopicList, s.judgeTopics(session, list.Topics))
	if slices.Equal(open.Topics, list.Topics) {
		return now, true
	}
	next := *now.lists.Newest
	next.List.TopicList = open
	stored := s.writeList(session, next, s.beginWrite(session, now, list.Kind))
	if stored == nil {
		s.writeWasRefused(session, now)
		return now, false
	}
	now.lists.finish(stored)
	s.save(session, now.record, now.lists)
	return now, true
}
