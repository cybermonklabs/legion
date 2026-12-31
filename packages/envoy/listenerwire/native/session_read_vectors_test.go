//go:build natslive

package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func plainReadRequest(c native.SessionReadRequest) map[string]any {
	if one := c.One; one != nil {
		place := plainLogPlace(one.SessionLogPlace)
		set(place, "mailbox_id", one.MailboxID)
		set(place, "session", one.Session)
		set(place, "seq", one.Seq)
		return map[string]any{"request_id": c.RequestID, "one": place}
	}
	fields := map[string]any{"request_id": c.RequestID, "topic": c.Topic, "limit": c.Limit}
	if c.After != nil {
		fields["after"] = plainLogPlace(*c.After)
	}
	set(fields, "since", c.Since)
	return fields
}

func plainLogPlace(p native.SessionLogPlace) map[string]any {
	return map[string]any{"log_id": p.LogID, "log_seq": p.LogSeq}
}

func plainStoredMessage(m native.SessionMailCopy) map[string]any {
	fields := plainSessionCopy(m)
	if m.Fault == "" && m.Kind != native.SessionStoredMessageKindMessage && m.Kind != native.SessionStoredMessageKindTooLarge {
		fields["kind"], fields["word"] = native.RefuseKindNewerFormat, m.Kind
		delete(fields, "first_at")
		delete(fields, "origin_project")
	}
	for _, name := range []string{"session", "seq", "log_id"} {
		if field := fields[name]; field == "" || field == uint64(0) {
			delete(fields, name)
		}
	}
	return fields
}

func plainLogRange(g native.SessionLogRange) map[string]any {
	return map[string]any{"from": g.From, "to": g.To}
}

func plainPageAnswer(a native.SessionCallAnswer[native.SessionReadPageResult]) map[string]any {
	if a.Result == nil {
		return plainSessionAnswer(a.RequestID, a.Refusal, nil)
	}
	p := a.Result
	fields := map[string]any{"status": p.Status}
	set(fields, "reason", p.Reason)
	set(fields, "instead", p.Instead)
	if p.Status == native.SessionReadPageStatusPage {
		unreadable, leavesOut, messages := []any{}, []any{}, []any{}
		for _, g := range p.Unreadable {
			unreadable = append(unreadable, plainLogRange(g))
		}
		for _, word := range p.LeavesOut {
			leavesOut = append(leavesOut, word)
		}
		for _, m := range p.Messages {
			messages = append(messages, plainStoredMessage(m))
		}
		fields["log_id"], fields["reached"], fields["more"], fields["unreadable"], fields["leaves_out"], fields["messages"] = p.LogID, p.Reached, p.More, unreadable, leavesOut, messages
		if p.Expired != nil {
			fields["expired"] = plainLogRange(*p.Expired)
		}
	}
	return plainSessionAnswer(a.RequestID, a.Refusal, fields)
}

func plainOneAnswer(a native.SessionCallAnswer[native.SessionReadOneResult]) map[string]any {
	if a.Result == nil {
		return plainSessionAnswer(a.RequestID, a.Refusal, nil)
	}
	fields := map[string]any{"status": a.Result.Status}
	if a.Result.Message != nil {
		fields["message"] = plainStoredMessage(*a.Result.Message)
	}
	return plainSessionAnswer(a.RequestID, a.Refusal, fields)
}

func TestSessionReadVectors(t *testing.T) {
	runSessionCallVectors(t, "session-read", map[string]func(*testing.T, sessionMailVector){
		"read_requests": sessionMailCodec(native.DecodeSessionReadRequest, native.EncodeSessionReadRequest, plainReadRequest),
		"page_answers":  sessionMailCodec(native.DecodeSessionReadPageAnswer, native.EncodeSessionReadPageAnswer, plainPageAnswer),
		"one_answers":   sessionMailCodec(native.DecodeSessionReadOneAnswer, native.EncodeSessionReadOneAnswer, plainOneAnswer),
	})
}

func TestASessionReadEncoderRefusesWhatNoSessionCouldRead(t *testing.T) {
	place := native.SessionLogPlace{LogID: "l", LogSeq: 1}
	for name, tc := range map[string]struct {
		request native.SessionReadRequest
		written bool
	}{
		"a page":                       {native.SessionReadRequest{Topic: "a", After: &place, Limit: 50}, true},
		"a message":                    {native.SessionReadRequest{One: &native.SessionReadOne{SessionLogPlace: place}}, true},
		"a page without a limit":       {native.SessionReadRequest{Topic: "a"}, false},
		"a time beside a place":        {native.SessionReadRequest{Topic: "a", After: &place, Since: 1, Limit: 50}, false},
		"a topic beside a message":     {native.SessionReadRequest{Topic: "a", One: &native.SessionReadOne{SessionLogPlace: place}}, false},
		"a limit beside a message":     {native.SessionReadRequest{Limit: 50, One: &native.SessionReadOne{SessionLogPlace: place}}, false},
		"a copy without its mailbox":   {native.SessionReadRequest{One: &native.SessionReadOne{SessionLogPlace: place, Session: "ses_a", Seq: 1}}, false},
		"a message without its number": {native.SessionReadRequest{One: &native.SessionReadOne{SessionLogPlace: native.SessionLogPlace{LogID: "l"}}}, false},
	} {
		tc.request.RequestID = sessionCallID
		if raw, err := native.EncodeSessionReadRequest(tc.request); (err == nil) != tc.written {
			t.Errorf("%s: written %s with error %v, want written %t", name, raw, err, tc.written)
		}
	}

	message := func(change func(*native.SessionMailCopy)) *native.SessionMailCopy {
		m := native.SessionMailCopy{
			LogSeq: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionStoredMessageKindMessage, FirstAt: 1, PublicationDigest: strings.Repeat("b", 64),
			Publisher: "dispatch", OriginSubject: "notifications.dispatch", Body: "{}",
		}
		change(&m)
		return &m
	}
	good := message(func(*native.SessionMailCopy) {})
	for name, tc := range map[string]struct {
		message *native.SessionMailCopy
		written bool
	}{
		"a message":                       {good, true},
		"a message without its time":      {message(func(m *native.SessionMailCopy) { m.FirstAt = 0 }), false},
		"a message with its log":          {message(func(m *native.SessionMailCopy) { m.LogID = "l" }), false},
		"a message with its session":      {message(func(m *native.SessionMailCopy) { m.Session = "ses_a" }), false},
		"a message with its mailbox's no": {message(func(m *native.SessionMailCopy) { m.Seq = 1 }), false},
		"a message handled elsewhere":     {message(func(m *native.SessionMailCopy) { m.HandledElsewhere = native.SessionHandledElsewhereNo }), false},
	} {
		page := &native.SessionReadPageResult{Status: native.SessionReadPageStatusPage, LogID: "l", Reached: 1, Messages: []native.SessionMailCopy{*tc.message}}
		raw, err := native.EncodeSessionReadPageAnswer(native.SessionCallAnswer[native.SessionReadPageResult]{RequestID: sessionCallID, Result: page})
		if (err == nil) != tc.written {
			t.Errorf("a page with %s: written %s with error %v, want written %t", name, raw, err, tc.written)
		}
		one := &native.SessionReadOneResult{Status: native.SessionReadOneStatusMessage, Message: tc.message}
		raw, err = native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: sessionCallID, Result: one})
		if (err == nil) != tc.written {
			t.Errorf("%s alone: written %s with error %v, want written %t", name, raw, err, tc.written)
		}
	}

	for name, result := range map[string]native.SessionReadPageResult{
		"a message behind the end": {Status: native.SessionReadPageStatusPage, LogID: "l", Messages: []native.SessionMailCopy{*good}},
		"a page with a reason":     {Status: native.SessionReadPageStatusPage, LogID: "l", Reason: native.SessionTopicReasonNoRight},
		"another log with a page":  {Status: native.SessionReadPageStatusOtherLog, More: true},
		"another log with a gap":   {Status: native.SessionReadPageStatusOtherLog, LeavesOut: []string{native.SessionTopicGapCiEvents}},
		"a refusal with a page":    {Status: native.SessionReadPageStatusRefused, Reason: native.SessionTopicReasonNoRight, Reached: 1},
	} {
		if raw, err := native.EncodeSessionReadPageAnswer(native.SessionCallAnswer[native.SessionReadPageResult]{RequestID: sessionCallID, Result: &result}); err == nil {
			t.Errorf("%s was written: %s", name, raw)
		}
	}
	for name, result := range map[string]native.SessionReadOneResult{
		"a word that is no status":       {Status: "gone"},
		"no message under its word":      {Status: native.SessionReadOneStatusMessage},
		"a message under the word ended": {Status: native.SessionReadOneStatusEnded, Message: good},
	} {
		if raw, err := native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: sessionCallID, Result: &result}); err == nil {
			t.Errorf("%s was written: %s", name, raw)
		}
	}
}
