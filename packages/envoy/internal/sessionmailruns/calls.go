package sessionmailruns

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type call struct {
	name, verb, requestID, rights string
	conn, nth                     int
	at                            time.Time
	heartbeat                     *native.HeartbeatRequest
	list                          *native.SessionListRequest
	mail                          *native.SessionMailRequest
	receipt                       *native.SessionReceiptRequest
	refuse                        *native.SessionRefuseRequest
}

func readCall(verb string, body []byte) (call, error) {
	c := call{verb: verb}
	var err error
	switch verb {
	case callHeartbeat:
		var r native.HeartbeatRequest
		r, err = native.DecodeHeartbeatRequest(body, sessionID)
		c.heartbeat, c.requestID = &r, r.RequestID
	case native.SessionCallVerbList:
		var r native.SessionListRequest
		r, err = native.DecodeSessionListRequest(body)
		c.list, c.requestID = &r, r.RequestID
	case native.SessionCallVerbMail:
		var r native.SessionMailRequest
		r, err = native.DecodeSessionMailRequest(body)
		c.mail, c.requestID = &r, r.RequestID
	case native.SessionCallVerbReceipt:
		var r native.SessionReceiptRequest
		r, err = native.DecodeSessionReceiptRequest(body)
		c.receipt, c.requestID = &r, r.RequestID
	case native.SessionCallVerbRefuse:
		var r native.SessionRefuseRequest
		r, err = native.DecodeSessionRefuseRequest(body)
		c.refuse, c.requestID = &r, r.RequestID
	default:
		err = fmt.Errorf("no such call: %s", verb)
	}
	return c, err
}

type answer struct {
	refusal   *native.SessionCallRefusal
	heartbeat *native.HeartbeatAnswer
	list      *native.SessionListResult
	page      *native.SessionMailPage
	// endsShort says that the page ends below the number that its read named, and names no reason.
	endsShort bool
	places    *native.SessionPlaces
	refused   *native.SessionRefuseResult
	// stays is a page that cannot be read because its number has not risen.
	stays *native.SessionMailPage
}

func (a answer) unreadable() bool { return a == answer{stays: a.stays} }

// isBadRequest says that the service calls the request malformed.
func (a answer) isBadRequest() bool {
	return a.refusal != nil && a.refusal.Code == native.SessionCallRefusalBadRequest ||
		a.heartbeat != nil && a.heartbeat.Refusal != nil && a.heartbeat.Refusal.Code != native.HeartbeatRefusalUnavailable
}

func readAnswer(c call, raw []byte) answer {
	switch c.verb {
	case callHeartbeat:
		if a, err := native.DecodeHeartbeatAnswer(raw); err == nil {
			return answer{heartbeat: &a}
		}
	case native.SessionCallVerbList:
		if a, err := native.DecodeSessionListAnswer(raw); err == nil && !(a.Result != nil && a.Result.Status == native.SessionListStatusEnded && c.list.End == "") {
			return answer{refusal: a.Refusal, list: a.Result}
		}
	case native.SessionCallVerbMail:
		a, err := native.DecodeSessionMailAnswer(raw)
		endsShort := false
		if err == nil && a.Result != nil {
			endsShort = endsBelowReach(*c.mail, *a.Result)
			a.Result.More = a.Result.More || endsShort
		}
		if err == nil && c.readable(a.Result) && !c.contradicts(a.Refusal) {
			return answer{refusal: a.Refusal, page: a.Result, endsShort: endsShort}
		}
		if err == nil && a.Result != nil && c.isOfItsMailbox(a.Result) && c.stays(a.Result) {
			return answer{stays: a.Result}
		}
	case native.SessionCallVerbReceipt:
		if a, err := native.DecodeSessionReceiptAnswer(raw); err == nil && !c.contradicts(a.Refusal) {
			return answer{refusal: a.Refusal, places: a.Result}
		}
	case native.SessionCallVerbRefuse:
		if a, err := native.DecodeSessionRefuseAnswer(raw); err == nil && !c.contradicts(a.Refusal) {
			return answer{refusal: a.Refusal, refused: a.Result}
		}
	}
	return answer{}
}

// contradicts says that an answer other_mailbox makes no sense: the call named no mailbox, or that very one (rule 11).
func (c call) contradicts(r *refusal) bool {
	named := c.mailbox().box
	return r != nil && r.Code == native.SessionCallRefusalOtherMailbox && (named == "" || r.MailboxID == named)
}

// endsBelowReach says that a page ends below the number that its read named with reach, and names no reason: it counts like one
// with more (rule 11).
func endsBelowReach(r native.SessionMailRequest, p native.SessionMailPage) bool {
	through, named := p.Through[sessionID]
	return named && through.Seq < r.Reach && !p.More && p.RetryAfterMs == 0
}

func (c call) isOfItsMailbox(p *native.SessionMailPage) bool {
	return c.mail.MailboxID == "" || p.MailboxID == c.mail.MailboxID
}

// stays says that a page announces more and names no number above the one that its read named (rule 11).
func (c call) stays(p *native.SessionMailPage) bool {
	through, named := p.Through[sessionID]
	return p.More && named && through.Seq <= c.mail.After[sessionID] && c.mail.After[sessionID] > 0
}

func (c call) readable(p *native.SessionMailPage) bool {
	if p == nil {
		return true
	}
	_, named := p.Through[sessionID]
	return c.isOfItsMailbox(p) && (named || p.More && len(p.Through) > 0 || p.RetryAfterMs > 0) && !c.stays(p)
}

func (w *world) serve(c call) []byte {
	switch c.verb {
	case callHeartbeat:
		a := native.HeartbeatAnswer{RequestID: c.requestID, Presence: native.HeartbeatPresenceStands}
		if c.heartbeat.End != "" {
			a.Presence = native.HeartbeatPresenceEnded
		} else if wait := w.beatWait; wait > 0 {
			w.beatWait = 0
			return w.unavailable(c, wait)
		} else if c.heartbeat.Mail != nil {
			a.Mail = w.stores.heartbeat()
			if time.Now().Before(w.unknownUntil) {
				a.Mail = &native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: ms(w.unknownWait)}
			}
		}
		return must(native.EncodeHeartbeatAnswer(a))
	case native.SessionCallVerbList:
		if c.list.End == "" && time.Now().Before(w.listEndedUntil) {
			return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: c.requestID, Result: &native.SessionListResult{Status: native.SessionListStatusEnded}}))
		}
		if time.Now().Before(w.listWaitsUntil) {
			return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: c.requestID, Refusal: tryAgain(20 * time.Second)}))
		}
		if carries := len(c.list.Add)+len(c.list.Remove) > 0; carries && !c.list.Whole && time.Now().Before(w.changesFindNone) {
			w.stores.restore("lists", "none", false, false)
			w.losesTheLog()
		}
		result, no := w.stores.changeList(c.rights, *c.list)
		return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: c.requestID, Result: result, Refusal: no}))
	case native.SessionCallVerbMail:
		result, no := w.stores.page(c.rights, *c.mail, w.pageLimit())
		switch {
		case w.longWait > 0:
			result, no, w.longWait = nil, tryAgain(w.longWait), 0
		case time.Now().Before(w.noListUntil):
			result, no = nil, &refusal{Code: native.SessionCallRefusalNoList}
		case time.Now().Before(w.mailWaitsUntil):
			result, no = nil, tryAgain(20*time.Second)
		}
		return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: c.requestID, Result: result, Refusal: no}))
	case native.SessionCallVerbReceipt:
		w.judgeReceiptArrives(c)
		result, no := w.stores.receipt(c.rights, *c.receipt)
		return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: c.requestID, Result: result, Refusal: no}))
	}
	result, no := w.stores.refuse(c.rights, *c.refuse)
	return must(native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{RequestID: c.requestID, Result: result, Refusal: no}))
}

func (w *world) pageLimit() int {
	w.stores.looksAt = w.run.Script.PageLooksAt
	if w.run.Script.PageLimit > 0 {
		return w.run.Script.PageLimit
	}
	return w.data.World.PageLimit
}

func (w *world) unavailable(c call, wait time.Duration) []byte {
	if c.verb == callHeartbeat {
		return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: c.requestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalUnavailable, RetryAfterMs: ms(wait)}}))
	}
	return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: c.requestID, Refusal: tryAgain(wait)}))
}

func malformed(c call) []byte {
	if c.verb == callHeartbeat {
		return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: c.requestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}}))
	}
	return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: c.requestID, Refusal: &refusal{Code: native.SessionCallRefusalBadRequest}}))
}

// badMailPart gives the mail part of a heartbeat's answer a text where a number belongs. An answer without that part stays as it is.
func badMailPart(raw []byte) []byte {
	a := must(native.DecodeHeartbeatAnswer(raw))
	if a.Mail == nil {
		return raw
	}
	out := within(raw, func(mail fields) {
		if a.Mail.State == native.HeartbeatMailStateKnown {
			mail["newest"] = json.RawMessage(fmt.Sprintf(`{%q:"%d"}`, sessionID, a.Mail.Newest[sessionID]))
		} else {
			mail["retry_after_ms"] = json.RawMessage(fmt.Sprintf(`"%d"`, a.Mail.RetryAfterMs))
		}
	}, "result", "mail")
	if must(native.DecodeHeartbeatAnswer(out)).MailFault == "" {
		panic("the mail part can be read: " + string(out))
	}
	return out
}

type fields map[string]json.RawMessage

// within changes the object that raw has under these names, one inside the other.
func within(raw []byte, change func(fields), names ...string) []byte {
	var object fields
	if err := json.Unmarshal(raw, &object); err != nil {
		panic(err)
	}
	if len(names) == 0 {
		change(object)
	} else {
		object[names[0]] = within(object[names[0]], change, names[1:]...)
	}
	return must(json.Marshal(object))
}

// withBadFields gives the copies of a page that are of such a kind a field of the wrong type, or one that nobody knows.
func (w *world) withBadFields(c call, raw []byte) []byte {
	if c.verb != native.SessionCallVerbMail {
		return raw
	}
	page := readAnswer(c, raw).page
	bad := func(id string) string {
		if m := w.byID(id); m != nil {
			return m.kind
		}
		return ""
	}
	if page == nil || !slices.ContainsFunc(page.Copies, func(x native.SessionMailCopy) bool {
		return bad(x.MessageID) == kindWrongField || bad(x.MessageID) == kindLaterField
	}) {
		return raw
	}
	return within(raw, func(result fields) {
		var copies []json.RawMessage
		if err := json.Unmarshal(result["copies"], &copies); err != nil {
			panic(err)
		}
		for i, x := range page.Copies {
			switch bad(x.MessageID) {
			case kindWrongField:
				copies[i] = within(copies[i], func(f fields) { f["first_at"] = json.RawMessage(`"noon"`) })
			case kindLaterField:
				copies[i] = within(copies[i], func(f fields) { f["a_later_field"] = json.RawMessage(`{"of":[1]}`) })
			}
		}
		result["copies"] = must(json.Marshal(copies))
	}, "result")
}

func (w *world) badPage(c call, fault string) []byte {
	through, more := "{}", fault != "page_without_own"
	if more {
		w.stores.noteLosses()
		at := w.stores.place(max(c.mail.After[sessionID], w.stores.record.place.Seq))
		through = fmt.Sprintf(`{%q:{"seq":%d,"log_seq":%d}}`, sessionID, at.Seq, at.LogSeq)
		if fault == "page_says_more_of_another" {
			through = fmt.Sprintf(`{%q:{"seq":%d,"log_seq":%d},%q:{"seq":7,"log_seq":%d}}`, sessionID, at.Seq, at.LogSeq, anotherSession, at.LogSeq)
		}
	}
	return fmt.Appendf(nil, `{"request_id":%q,"result":{"mailbox_id":%q,"log_id":%q,"through":%s,"more":%v,"gaps":[],"given_again":[],"copies":[]}}`,
		c.requestID, w.stores.box.id, w.stores.log.id, through, more)
}

// pageBelowReach cuts a page off just below the number that its read named with reach, and names no reason.
func (w *world) pageBelowReach(c call, raw []byte) []byte {
	a := must(native.DecodeSessionMailAnswer(raw))
	if a.Result == nil {
		return raw
	}
	if _, named := a.Result.Through[sessionID]; !named {
		return raw
	}
	p, last := a.Result, max(c.mail.Reach-1, c.mail.After[sessionID], w.stores.record.place.Seq, w.stores.first.Seq)
	if last >= c.mail.Reach {
		return raw
	}
	if p.Through[sessionID].Seq > last {
		p.Copies = slices.DeleteFunc(p.Copies, func(copied native.SessionMailCopy) bool { return copied.Seq > last })
		p.Through = map[string]native.SessionPlace{sessionID: w.stores.place(last)}
	}
	p.More, p.RetryAfterMs = false, 0
	return must(native.EncodeSessionMailAnswer(a))
}

// pageOfOther gives a page under the name of a mailbox that its read did not name.
func (w *world) pageOfOther(raw []byte) []byte {
	a := must(native.DecodeSessionMailAnswer(raw))
	if a.Result == nil {
		return raw
	}
	id := []byte(a.Result.MailboxID)
	if id[0]++; id[0] > '9' {
		id[0] = '1'
	}
	a.Result.MailboxID = string(id)
	return must(native.EncodeSessionMailAnswer(a))
}

func (w *world) namesMailbox(c call, box string) []byte {
	return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: c.requestID, Refusal: &refusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: box}}))
}

func unreadable(c call) []byte {
	return fmt.Appendf(nil, `{"request_id":%q,"result":{"a_later_form":true}}`, c.requestID)
}

func (w *world) other(c call, raw []byte) []byte {
	if c.verb == callHeartbeat && c.heartbeat.End == "" {
		return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
			RequestID: c.requestID, Presence: native.HeartbeatPresenceStands,
			Mail: &native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: ms(w.data.World.Unavailable.d())},
		}))
	}
	return w.unavailable(c, w.data.World.Unavailable.d())
}

func (w *world) answerText(c call, raw []byte) string {
	a := readAnswer(c, raw)
	switch {
	case a.unreadable():
		return "it cannot be read"
	case a.refusal != nil:
		return fmt.Sprintf("%s %d", a.refusal.Code, a.refusal.RetryAfterMs)
	case a.list != nil:
		text := a.list.Status
		if a.list.List != nil {
			text += fmt.Sprintf(" %d %v", a.list.List.ListSeq, w.short(a.list.List.Topics))
		}
		return text
	case a.page != nil:
		var names []string
		for _, copied := range a.page.Copies {
			names = append(names, w.nameOf(copied.MessageID))
		}
		return fmt.Sprintf("%v, %d gaps, through %d, more %v, wait %d", names, len(a.page.Gaps), a.page.Through[sessionID].Seq, a.page.More, a.page.RetryAfterMs)
	case a.places != nil:
		return fmt.Sprintf("the place is %d", a.places.Places[sessionID].Seq)
	case a.refused != nil:
		return a.refused.Status
	case a.heartbeat.Mail != nil && a.heartbeat.Mail.State == native.HeartbeatMailStateKnown:
		m, seq := a.heartbeat.Mail, uint64(0)
		if m.ListSeq != nil {
			seq = *m.ListSeq
		}
		return fmt.Sprintf("newest %d, list %d read %v, gaps %v", m.Newest[sessionID], seq, m.ListRead, m.Gaps)
	case a.heartbeat.Mail != nil:
		return "the mail is " + a.heartbeat.Mail.State
	case a.heartbeat.MailFault != "":
		return "its mail part cannot be read"
	}
	return string(a.heartbeat.Presence)
}

func (w *world) short(topics []string) []string {
	out := make([]string, len(topics))
	for i, topic := range topics {
		out[i] = w.data.shortTopic(topic)
	}
	return out
}

func (w *world) nameOf(messageID string) string {
	if i := slices.IndexFunc(w.messages, func(m *message) bool { return m.id == messageID }); i >= 0 {
		return w.messages[i].name
	}
	return "an unknown message"
}

func (c call) String() string {
	switch {
	case c.list != nil:
		base, words := uint64(0), []string{}
		if c.list.Base != nil {
			base = c.list.Base.ListSeq
		}
		for word, on := range map[string]bool{"start": c.list.Start, "whole": c.list.Whole, "new": c.list.NewSession} {
			if on {
				words = append(words, word)
			}
		}
		slices.Sort(words)
		if c.list.End != "" {
			return "list ends " + c.list.End
		}
		return fmt.Sprintf("list on %d %s +%d -%d saved %d", base, strings.Join(words, " "), len(c.list.Add), len(c.list.Remove), len(c.list.Saved))
	case c.mail != nil:
		if after, ok := c.mail.After[sessionID]; ok {
			return fmt.Sprintf("mail after %d reach %d", after, c.mail.Reach)
		}
		return fmt.Sprintf("mail from the place reach %d", c.mail.Reach)
	case c.receipt != nil:
		handled := uint64(0)
		if c.receipt.Handled != nil {
			handled = c.receipt.Handled.LogSeq
		}
		return fmt.Sprintf("receipt %d handled %d gaps %d", c.receipt.Places[sessionID].Seq, handled, len(c.receipt.Gaps))
	case c.refuse != nil:
		return fmt.Sprintf("refuse %d %s", c.refuse.Seq, c.refuse.Reason.Kind)
	case c.heartbeat.End != "":
		return "heartbeat ends"
	case c.heartbeat.Mail != nil:
		return fmt.Sprintf("heartbeat at host %d", c.heartbeat.Mail.AtHost[sessionID])
	}
	return "heartbeat"
}

func (s *stores) written(c *stored) native.SessionMailCopy {
	m := c.message
	out := native.SessionMailCopy{
		Session: s.session, Seq: c.seq, Before: c.before, LogID: c.logID, LogSeq: c.logSeq, ListSeq: c.listSeq, MessageID: m.id,
		Kind: native.SessionMailCopyKindMessage, HandledElsewhere: native.SessionHandledElsewhereNo, FirstAt: uint64(m.at.UnixMilli()),
		PublicationDigest: m.id, Publisher: "dispatch", MentionDedupeKeys: map[string]string{}, OriginSubject: m.subject(), OriginProject: m.project, Body: m.body(),
	}
	switch m.kind {
	case kindUnknown:
		out = native.SessionMailCopy{Session: out.Session, Seq: out.Seq, Before: out.Before, LogID: out.LogID, LogSeq: out.LogSeq, ListSeq: out.ListSeq, MessageID: out.MessageID, Kind: unknownCopyKind}
	case kindTooLarge:
		out.Kind = native.SessionMailCopyKindTooLarge
	}
	return out
}

func (s *stores) liveForm(c *stored, owner string) (map[string][]string, []byte) {
	copied := native.SessionLiveCopy{MailboxID: s.box.id, SessionMailCopy: s.written(c)}
	copied.HandledElsewhere = ""
	var headers native.Headers
	var body []byte
	if c.gap || c.message.kind == kindUnknown {
		kind := native.SessionLiveGap
		if !c.gap {
			kind = unknownCopyKind
		}
		headers = native.Headers{
			{Name: native.HeaderMailboxID, Value: s.box.id}, {Name: native.HeaderMailboxBefore, Value: native.FormatSequence(c.before)}, {Name: native.HeaderLogID, Value: c.logID},
			{Name: native.HeaderLogSeq, Value: native.FormatSequence(c.logSeq)}, {Name: native.HeaderListSeq, Value: native.FormatSequence(c.listSeq)},
			{Name: native.HeaderMessageID, Value: c.message.id}, {Name: native.HeaderKind, Value: kind},
		}
		body = []byte("{}")
	} else {
		var err error
		if headers, body, err = native.EncodeSessionLiveCopy(copied); err != nil {
			panic(err)
		}
	}
	out := headers.Map()
	out[native.HeaderNatsStream] = []string{native.MailboxStream}
	out[native.HeaderNatsSubject] = []string{must(native.SessionMailboxSubject(owner, contextID(s.world, owner, c.rights)))}
	out[native.HeaderNatsSequence] = []string{native.FormatSequence(c.seq)}
	out[native.HeaderNatsLastSequence] = []string{"0"}
	if c.message.bad != "" {
		delete(out, c.message.bad)
	}
	return out, body
}

func (m *message) subject() string {
	switch m.kind {
	case kindOwnOrder:
		return must(native.AgentInputSubject("acme", sessionID, native.AgentInputInstruction))
	case kindForeign:
		return must(native.AgentInputSubject("acme", otherSession, native.AgentInputInstruction))
	case kindElsewhere:
		return must(native.AgentInputSubject("ops", sessionID, native.AgentInputInstruction))
	case kindMisshapen:
		return must(native.AgentInputSubject("acme", sessionID, native.AgentInputInstruction)) + ".more"
	case kindLaterOrder:
		return strings.TrimSuffix(must(native.AgentInputSubject("acme", sessionID, native.AgentInputInstruction)), native.AgentInputInstruction) + "wish"
	case kindModeOther, kindModeNumber, kindModeTaken:
		return "notifications.agent." + sessionID
	}
	if m.topic != "" {
		return strings.TrimSuffix(m.topic, ">") + "note"
	}
	return "notifications.agent." + sessionID
}

var newerFormats = map[string]float64{
	kindNewer: 3, kindNewerLast: native.JSONSequenceMax, kindNewerPast: native.JSONSequenceMax + 1, kindNewerHuge: 1e30, kindNewerPart: 1.5,
}

func sendable(format float64) uint64 {
	if format != math.Trunc(format) || format > native.JSONSequenceMax {
		return 0
	}
	return uint64(format)
}

func (m *message) body() string {
	payload := map[string]any{"text": m.name}
	switch m.kind {
	case kindModeOther:
		payload["delivery"] = map[string]any{"mode": "btw"}
	case kindModeNumber:
		payload["delivery"] = map[string]any{"mode": 3}
	case kindModeTaken:
		payload["delivery"] = map[string]any{"mode": "steer"}
	}
	if m.kind == kindTooLarge {
		payload = map[string]any{
			"reason": "too_large", "event_id": m.name, "original_topic": m.subject(), "stream_seq": 7, "size": 2_000_000, "source": "agent",
			"source_session": otherSession, "payload_summary": m.name,
		}
	}
	envelope := map[string]any{
		"event_id": m.name, "source": "agent", "source_event_id": m.name, "topic": m.subject(), "dedupe_key": m.name, "issued_at": 1,
		"payload_summary": m.name, "payload": string(must(json.Marshal(payload))), "trace_id": "trace", "sender": map[string]any{"session_id": otherSession},
	}
	if m.kind == kindTooLarge {
		envelope["source"] = "envoy"
	}
	if format, ok := newerFormats[m.kind]; ok {
		envelope["format"] = format
	}
	text := string(must(json.Marshal(envelope)))
	if m.kind == kindBroken {
		text = text[:len(text)-1]
	}
	return text
}
