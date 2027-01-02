//go:build natslive

package native_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const sessionCallID = "0123456789abcdef0123456789abcdef"

type sessionMailVector struct {
	Name     string          `json:"name"`
	Body     string          `json:"body"`
	Decoded  json.RawMessage `json:"decoded"`
	Encoded  string          `json:"encoded"`
	ReadOnly bool            `json:"read_only"`
	Refused  bool            `json:"refused"`
	Reason   string          `json:"reason"`
	Faults   []string        `json:"faults"`
	Session  string          `json:"session"`
	Subject  string          `json:"subject"`
	Request  string          `json:"request_id"`
	Headers  [][2]string     `json:"headers"`
	Written  *struct {
		Headers [][2]string `json:"headers"`
		Body    string      `json:"body"`
	} `json:"written"`
}

func (v sessionMailVector) wantDecoded(t *testing.T, decoded map[string]any) {
	t.Helper()
	var want, got any
	if err := json.Unmarshal(v.Decoded, &want); err != nil {
		t.Fatalf("the vector's decoded: %v", err)
	}
	raw, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	faults := takeFaults(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded %s, want %s", raw, v.Decoded)
	}
	if !slices.EqualFunc(faults, v.Faults, strings.HasSuffix) {
		t.Fatalf("the faults are %q, want ones that end in %q", faults, v.Faults)
	}
}

func takeFaults(value any) (faults []string) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			faults = append(faults, takeFaults(item)...)
		}
	case map[string]any:
		if fault, is := value["fault"].(string); is {
			faults = append(faults, fault)
			delete(value, "fault")
		}
		for _, name := range []string{"result", "given_again", "copies", "copy", "messages"} {
			faults = append(faults, takeFaults(value[name])...)
		}
	}
	return faults
}

func sessionMailCodec[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error), plain func(T) map[string]any) func(*testing.T, sessionMailVector) {
	return func(t *testing.T, v sessionMailVector) {
		value, err := decode([]byte(v.Body))
		if v.Refused {
			if err == nil || !strings.HasSuffix(err.Error(), v.Reason) {
				t.Fatalf("decoded %+v with error %v, want a refusal that ends in %q", value, err, v.Reason)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		v.wantDecoded(t, plain(value))
		encoded, err := encode(value)
		if v.ReadOnly {
			if err == nil {
				t.Fatalf("a value of a later release was written: %s", encoded)
			}
			return
		}
		written := v.Body
		if v.Encoded != "" {
			written = v.Encoded
		}
		if err != nil || string(encoded) != written {
			t.Fatalf("encoded %s (%v), want %s", encoded, err, written)
		}
	}
}

func set(fields map[string]any, name string, value any) {
	if !reflect.ValueOf(value).IsZero() {
		fields[name] = value
	}
}

func plainPlaces(places map[string]native.SessionPlace) map[string]any {
	fields := map[string]any{}
	for session, p := range places {
		fields[session] = map[string]any{"seq": p.Seq, "log_id": p.LogID, "log_seq": p.LogSeq}
	}
	return fields
}

func plainGap(g native.SessionMailPageGap) map[string]any {
	fields := map[string]any{"gap_id": g.GapID, "kind": g.Kind, "session": g.Session, "mailbox_id": g.MailboxID, "since": g.Since}
	set(fields, "last_lost", g.LastLost)
	set(fields, "to", g.To)
	set(fields, "open_start", g.OpenStart)
	return fields
}

func plainSessionCopies(copies []native.SessionMailCopy) []any {
	list := []any{}
	for _, c := range copies {
		list = append(list, plainSessionCopy(c))
	}
	return list
}

func plainGivenCopies(copies []native.SessionGivenCopy) []any {
	list := []any{}
	for _, c := range copies {
		fields := plainSessionCopy(c.SessionMailCopy)
		fields["given_at"] = c.GivenAt
		list = append(list, fields)
	}
	return list
}

func plainSessionCopy(c native.SessionMailCopy) map[string]any {
	fields := map[string]any{"session": c.Session, "seq": c.Seq, "log_id": c.LogID, "log_seq": c.LogSeq, "message_id": c.MessageID, "kind": c.Kind}
	if c.ListSeq != 0 {
		fields["before"], fields["list_seq"] = c.Before, c.ListSeq
	}
	switch {
	case c.Fault != "":
		fields["kind"], fields["fault"] = "unreadable", c.Fault
		set(fields, "word", c.Kind)
		if named := (native.SessionMailCopy{
			Session: c.Session, Seq: c.Seq, Before: c.Before, LogID: c.LogID, LogSeq: c.LogSeq, ListSeq: c.ListSeq, MessageID: c.MessageID, Kind: c.Kind, Fault: c.Fault,
		}); !reflect.DeepEqual(c, named) {
			fields["kind"] = "half read"
		}
		return fields
	case c.Kind == native.SessionMailCopyKindMessage, c.Kind == native.SessionMailCopyKindTooLarge:
		fields["publication_digest"], fields["publisher"], fields["mention_dedupe_keys"] = c.PublicationDigest, c.Publisher, c.MentionDedupeKeys
		fields["origin_subject"], fields["body"] = c.OriginSubject, c.Body
	case c.Kind != native.SessionMailCopyKindProjectRemoved:
		fields["kind"], fields["word"] = native.RefuseKindNewerFormat, c.Kind
		return fields
	}
	fields["first_at"], fields["origin_project"] = c.FirstAt, c.OriginProject
	set(fields, "handled_elsewhere", c.HandledElsewhere)
	return fields
}

func liveHeaders(pairs [][2]string) native.Headers {
	var headers native.Headers
	for _, pair := range pairs {
		headers = append(headers, native.HeaderField{Name: pair[0], Value: pair[1]})
	}
	return headers
}

func runLiveCopy(t *testing.T, v sessionMailVector) {
	live, err := native.DecodeSessionLiveCopy(v.Session, liveHeaders(v.Headers).Map(), []byte(v.Body))
	if v.Refused {
		if err == nil || !strings.HasSuffix(err.Error(), v.Reason) {
			t.Fatalf("decoded %+v with error %v, want a refusal that ends in %q", live, err, v.Reason)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{"kind": live.Kind, "seq": live.Seq}
	if live.Kind != native.SessionLiveGap {
		fields = plainSessionCopy(live.SessionMailCopy)
	}
	v.wantDecoded(t, map[string]any{"mailbox_id": live.MailboxID, "copy": fields})
	live.Seq = 0
	headers, body, err := native.EncodeSessionLiveCopy(live)
	if v.ReadOnly {
		if err == nil {
			t.Fatalf("a copy that this release does not write was written: %v %s", headers, body)
		}
		return
	}
	if err != nil || !slices.Equal(headers, liveHeaders(v.Written.Headers)) || string(body) != v.Written.Body {
		t.Fatalf("encoded %v %s (%v), want %v", headers, body, err, v.Written)
	}
}

func plainSessionAnswer(id string, refusal *native.SessionCallRefusal, result map[string]any) map[string]any {
	fields := map[string]any{"request_id": id}
	if refusal == nil {
		fields["result"] = result
		return fields
	}
	reason := map[string]any{"code": refusal.Code}
	set(reason, "retry_after_ms", refusal.RetryAfterMs)
	set(reason, "mailbox_id", refusal.MailboxID)
	set(reason, "gaps_full", refusal.GapsFull)
	fields["refusal"] = reason
	return fields
}

func plainMailRequest(c native.SessionMailRequest) map[string]any {
	fields := map[string]any{"request_id": c.RequestID, "after": c.After}
	set(fields, "mailbox_id", c.MailboxID)
	set(fields, "reach", c.Reach)
	return fields
}

func plainMailAnswer(a native.SessionCallAnswer[native.SessionMailPage]) map[string]any {
	if a.Result == nil {
		return plainSessionAnswer(a.RequestID, a.Refusal, nil)
	}
	p := a.Result
	gaps := []any{}
	for _, g := range p.Gaps {
		gaps = append(gaps, plainGap(g))
	}
	fields := map[string]any{
		"mailbox_id": p.MailboxID, "log_id": p.LogID, "through": plainPlaces(p.Through), "more": p.More,
		"gaps": gaps, "given_again": plainGivenCopies(p.GivenAgain), "copies": plainSessionCopies(p.Copies),
	}
	set(fields, "more_mailboxes", p.MoreMailboxes)
	set(fields, "retry_after_ms", p.RetryAfterMs)
	set(fields, "gaps_full", p.GapsFull)
	if h := p.HostHandled; h != nil {
		fields["host_handled"] = map[string]any{"log_id": h.LogID, "log_seq": h.LogSeq, "message_id": h.MessageID}
	}
	return plainSessionAnswer(a.RequestID, a.Refusal, fields)
}

func plainSessionReceipt(c native.SessionReceiptRequest) map[string]any {
	given, gaps := []any{}, []any{}
	for _, g := range c.Gaps {
		gaps = append(gaps, map[string]any{"session": g.Session, "gap_id": g.GapID})
	}
	for _, id := range c.GivenAgain {
		given = append(given, map[string]any{"given_at": id.GivenAt, "session": id.Session, "seq": id.Seq})
	}
	fields := map[string]any{
		"request_id": c.RequestID, "mailbox_id": c.MailboxID, "log_id": c.LogID, "places": plainPlaces(c.Places),
		"handled": nil, "gaps": gaps, "given_again": given,
	}
	if h := c.Handled; h != nil {
		fields["handled"] = map[string]any{"log_id": h.LogID, "log_seq": h.LogSeq, "message_id": h.MessageID}
	}
	return fields
}

func plainReceiptAnswer(a native.SessionCallAnswer[native.SessionPlaces]) map[string]any {
	if a.Result == nil {
		return plainSessionAnswer(a.RequestID, a.Refusal, nil)
	}
	return plainSessionAnswer(a.RequestID, a.Refusal, map[string]any{
		"mailbox_id": a.Result.MailboxID, "log_id": a.Result.LogID, "places": plainPlaces(a.Result.Places),
	})
}

func plainSessionRefuse(c native.SessionRefuseRequest) map[string]any {
	reason := map[string]any{"kind": c.Reason.Kind}
	set(reason, "case", c.Reason.Case)
	set(reason, "format", c.Reason.Format)
	return map[string]any{"request_id": c.RequestID, "mailbox_id": c.MailboxID, "session": c.Session, "seq": c.Seq, "reason": reason}
}

func TestSessionMailVectors(t *testing.T) {
	runSessionCallVectors(t, "session-mail", map[string]func(*testing.T, sessionMailVector){
		"mail_requests":    sessionMailCodec(native.DecodeSessionMailRequest, native.EncodeSessionMailRequest, plainMailRequest),
		"mail_answers":     sessionMailCodec(native.DecodeSessionMailAnswer, native.EncodeSessionMailAnswer, plainMailAnswer),
		"receipt_requests": sessionMailCodec(native.DecodeSessionReceiptRequest, native.EncodeSessionReceiptRequest, plainSessionReceipt),
		"receipt_answers":  sessionMailCodec(native.DecodeSessionReceiptAnswer, native.EncodeSessionReceiptAnswer, plainReceiptAnswer),
		"refuse_requests":  sessionMailCodec(native.DecodeSessionRefuseRequest, native.EncodeSessionRefuseRequest, plainSessionRefuse),
		"live_copies":      runLiveCopy,
		"refuse_answers": sessionMailCodec(native.DecodeSessionRefuseAnswer, native.EncodeSessionRefuseAnswer, func(a native.SessionCallAnswer[native.SessionRefuseResult]) map[string]any {
			if a.Result == nil {
				return plainSessionAnswer(a.RequestID, a.Refusal, nil)
			}
			return plainSessionAnswer(a.RequestID, a.Refusal, map[string]any{"status": a.Result.Status})
		}),
	})
}

func runSessionCallVectors(t *testing.T, file string, codecs map[string]func(*testing.T, sessionMailVector)) {
	t.Helper()
	var tables map[string]json.RawMessage
	readVectors(t, file, &tables)
	delete(tables, "description")
	if len(tables) != len(codecs) {
		t.Errorf("the vectors hold %d tables, and %d codecs run", len(tables), len(codecs))
	}
	for table, run := range codecs {
		var vectors []sessionMailVector
		if err := json.Unmarshal(tables[table], &vectors); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		refused := func(v sessionMailVector) bool { return v.Refused }
		if !slices.ContainsFunc(vectors, refused) || !slices.ContainsFunc(vectors, func(v sessionMailVector) bool { return !v.Refused }) {
			t.Errorf("%s holds no body that is read or none that is refused", table)
		}
		for _, v := range vectors {
			t.Run(table+"/"+v.Name, func(t *testing.T) { run(t, v) })
		}
	}
}

func TestAWrongSessionRequestIsNamedByItsID(t *testing.T) {
	const bad = `{"request_id":"` + sessionCallID + `"}`
	for body, want := range map[string]string{bad: sessionCallID, `{"request_id":"x"}`: "", "[]": ""} {
		read, mailErr := native.DecodeSessionMailRequest([]byte(body))
		receipt, receiptErr := native.DecodeSessionReceiptRequest([]byte(body))
		refuse, refuseErr := native.DecodeSessionRefuseRequest([]byte(body))
		if mailErr == nil || receiptErr == nil || refuseErr == nil {
			t.Errorf("%s was read: %v, %v, %v", body, mailErr, receiptErr, refuseErr)
		}
		if read.RequestID != want || receipt.RequestID != want || refuse.RequestID != want {
			t.Errorf("%s is named %q, %q and %q, want %q", body, read.RequestID, receipt.RequestID, refuse.RequestID, want)
		}
	}
}

func TestASessionReadWithoutANumberNamesNoMailbox(t *testing.T) {
	read := native.SessionMailRequest{RequestID: sessionCallID, MailboxID: "m"}
	for reach, want := range map[uint64]bool{0: false, 1: true} {
		read.Reach = reach
		raw, err := native.EncodeSessionMailRequest(read)
		if err != nil || strings.Contains(string(raw), "mailbox_id") != want {
			t.Errorf("a read with the number %d heard of is %s (%v), and names its mailbox %t", reach, raw, err, want)
		}
	}
}

func TestASessionReceiptNamesAPagesGapBySessionAndID(t *testing.T) {
	const name = `{"gap_id":"7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c","kind":"lost","session":"ses_a","mailbox_id":"m","last_lost":7,"since":1}`
	page := `{"request_id":"` + sessionCallID + `","result":{"mailbox_id":"m","log_id":"l","through":{"ses_a":{"seq":1,"log_seq":1}},"more":false,"gaps":[` +
		strings.TrimSuffix(name, "}") + `,"open_start":true}],"given_again":[],"copies":[]}}`
	read, err := native.DecodeSessionMailAnswer([]byte(page))
	if err != nil || len(read.Result.Gaps) != 1 || !read.Result.Gaps[0].OpenStart {
		t.Fatalf("the page is read as %+v (%v)", read, err)
	}
	g := read.Result.Gaps[0]
	raw, err := native.EncodeSessionReceiptRequest(native.SessionReceiptRequest{
		RequestID: sessionCallID, MailboxID: "m", LogID: "l", Gaps: []native.SessionGapID{{Session: g.Session, GapID: g.GapID}},
	})
	want := `{"request_id":"` + sessionCallID + `","mailbox_id":"m","log_id":"l","places":{},"handled":null,"gaps":[{"session":"ses_a","gap_id":"` + g.GapID + `"}],"given_again":[]}`
	if err != nil || string(raw) != want {
		t.Errorf("the receipt is %s (%v), want %s", raw, err, want)
	}
}

func TestASessionCallEncoderRefusesWhatItsDecoderRefuses(t *testing.T) {
	receipt := func(change func(*native.SessionReceiptRequest)) error {
		c := native.SessionReceiptRequest{
			RequestID: sessionCallID, MailboxID: "m", LogID: "l", Places: map[string]native.SessionPlace{"ses_a": {Seq: 1, LogID: "l", LogSeq: 1}},
		}
		change(&c)
		_, err := native.EncodeSessionReceiptRequest(c)
		return err
	}
	refusal := func(r native.SessionCallRefusal) error {
		_, err := native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{RequestID: sessionCallID, Refusal: &r})
		return err
	}
	reason := func(kind, inputCase string, format uint64) error {
		_, err := native.EncodeSessionRefuseRequest(native.SessionRefuseRequest{
			RequestID: sessionCallID, MailboxID: "m", Session: "ses_a", Seq: 1,
			Reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: kind, Case: inputCase}, Format: format},
		})
		return err
	}
	again := func(id native.SessionGivenID) error {
		return receipt(func(c *native.SessionReceiptRequest) { c.GivenAgain = []native.SessionGivenID{id} })
	}
	wentTo := native.SessionMailPageGap{GapID: strings.Repeat("7c", 16), Kind: native.SessionMailGapKindWentTo, Session: "ses_a", MailboxID: "m", Since: 1, To: "ses_b"}
	wentBack := native.SessionMailPageGap{GapID: strings.Repeat("7c", 16), Kind: native.SessionMailGapKindWentBack, Session: "ses_a", MailboxID: "m", Since: 1}
	nowhere, lost, numberedTo, numberedBack := wentTo, wentTo, wentTo, wentBack
	nowhere.To, lost.Kind = "", native.SessionMailGapKindLost
	numberedTo.LastLost, numberedBack.LastLost = 1, 1
	later := native.SessionMailPageGap{GapID: strings.Repeat("7c", 16), Kind: "moved_2", Session: "ses_a", MailboxID: "m", LastLost: 1, Since: 1}
	told := func(g native.SessionGapID) error {
		return receipt(func(c *native.SessionReceiptRequest) { c.Gaps = []native.SessionGapID{g} })
	}
	behindGap := receipt(func(c *native.SessionReceiptRequest) { c.Places["ses_a"] = native.SessionPlace{Seq: 1, LogID: "l"} })
	if err := errors.Join(receipt(func(*native.SessionReceiptRequest) {}), again(native.SessionGivenID{GivenAt: 1, Session: "ses_a", Seq: 1}), told(native.SessionGapID{Session: "ses_a", GapID: strings.Repeat("7c", 16)}), behindGap); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(reason(native.RefuseKindNewerFormat, "", 3), reason(native.AgentInputRefused, "a_later_one", 0)); err != nil {
		t.Fatal(err)
	}
	if err := refusal(native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1}); err != nil {
		t.Fatal(err)
	}
	if err := refusal(native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1, GapsFull: true}); err != nil {
		t.Fatal(err)
	}
	_, both := native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{
		RequestID: sessionCallID, Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}, Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalNoList},
	})
	_, neither := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: sessionCallID})
	message := native.SessionMailCopy{
		Session: "ses_a", Seq: 1, LogID: "l", LogSeq: 1, ListSeq: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage,
		FirstAt: 1, PublicationDigest: strings.Repeat("b", 64), Publisher: "dispatch", OriginSubject: "notifications.dispatch", Body: "{}",
	}
	live := func(change func(*native.SessionMailCopy)) error {
		c := native.SessionLiveCopy{MailboxID: "m", SessionMailCopy: message}
		change(&c.SessionMailCopy)
		_, _, err := native.EncodeSessionLiveCopy(c)
		return err
	}
	answer := func(p native.SessionMailPage) error {
		p.MailboxID, p.LogID, p.Through = "m", "l", map[string]native.SessionPlace{"ses_a": {Seq: 1, LogID: "l", LogSeq: 1}}
		_, err := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: sessionCallID, Result: &p})
		return err
	}
	page := func(change func(*native.SessionMailCopy)) error {
		c := message
		c.HandledElsewhere = native.SessionHandledElsewhereNo
		change(&c)
		return answer(native.SessionMailPage{Copies: []native.SessionMailCopy{c}})
	}
	givenAt := func(at uint64, change func(*native.SessionMailCopy)) error {
		c := native.SessionGivenCopy{GivenAt: at, SessionMailCopy: message}
		c.HandledElsewhere = native.SessionHandledElsewhereNo
		change(&c.SessionMailCopy)
		return answer(native.SessionMailPage{GivenAgain: []native.SessionGivenCopy{c}})
	}
	paged := func(g native.SessionMailPageGap, open bool) error {
		g.OpenStart = open
		return answer(native.SessionMailPage{Gaps: []native.SessionMailPageGap{g}})
	}
	if err := errors.Join(paged(wentTo, false), paged(later, true)); err != nil {
		t.Fatal(err)
	}
	given := func(change func(*native.SessionMailCopy)) error { return givenAt(1, change) }
	for name, write := range map[string]func(func(*native.SessionMailCopy)) error{"live": live, "page": page, "given": given} {
		if err := write(func(*native.SessionMailCopy) {}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := write(func(c *native.SessionMailCopy) { c.Fault = "no text" }); (err == nil) != (name != "live") {
			t.Errorf("%s: a copy that could not be read is answered with %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"a request with a short id": receipt(func(c *native.SessionReceiptRequest) { c.RequestID = "x" }),
		"places without their log":  receipt(func(c *native.SessionReceiptRequest) { c.LogID = "" }),
		"a place of no session": receipt(func(c *native.SessionReceiptRequest) {
			c.Places["a.b"] = native.SessionPlace{Seq: 1, LogID: "l", LogSeq: 1}
		}),
		"a place past 2^53 - 1": receipt(func(c *native.SessionReceiptRequest) {
			c.Places["ses_a"] = native.SessionPlace{Seq: 1 << 53, LogID: "l", LogSeq: 1}
		}),
		"a place with no log":             receipt(func(c *native.SessionReceiptRequest) { c.Places["ses_a"] = native.SessionPlace{Seq: 1, LogSeq: 1} }),
		"a place in the log alone":        receipt(func(c *native.SessionReceiptRequest) { c.Places["ses_a"] = native.SessionPlace{LogID: "l", LogSeq: 1} }),
		"an id that is not UTF-8":         again(native.SessionGivenID{GivenAt: 1, Session: "\xff", Seq: 1}),
		"a receipt of no time":            again(native.SessionGivenID{Session: "ses_a", Seq: 1}),
		"a receipt of no number":          again(native.SessionGivenID{GivenAt: 1, Session: "ses_a"}),
		"a receipt gap without session":   told(native.SessionGapID{GapID: strings.Repeat("7c", 16)}),
		"a receipt gap without id":        told(native.SessionGapID{Session: "ses_a"}),
		"a receipt gap with a capital id": told(native.SessionGapID{Session: "ses_a", GapID: strings.Repeat("7C", 16)}),
		"a page's gap that went nowhere":  paged(nowhere, false),
		"a page's lost gap that went":     paged(lost, false),
		"a full record beside no_list":    refusal(native.SessionCallRefusal{Code: native.SessionCallRefusalNoList, GapsFull: true}),
		"a page's number where mail went": paged(numberedTo, false),
		"a page's number where one is":    paged(numberedBack, false),
		"an open start where mail went":   paged(wentTo, true),
		"an open start where one is back": paged(wentBack, true),
		"more mailboxes than 2^53 - 1":    answer(native.SessionMailPage{MoreMailboxes: 1 << 53}),
		"a wait beside no_list":           refusal(native.SessionCallRefusal{Code: native.SessionCallRefusalNoList, RetryAfterMs: 1}),
		"a mailbox beside no_list":        refusal(native.SessionCallRefusal{Code: native.SessionCallRefusalNoList, MailboxID: "m"}),
		"another mailbox without its id":  refusal(native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox}),
		"a status beside a refusal":       both,
		"neither a page nor a refusal":    neither,
		"a copy with a short digest":      page(func(c *native.SessionMailCopy) { c.PublicationDigest = "4" }),
		"a copy given with a bad digest":  given(func(c *native.SessionMailCopy) { c.PublicationDigest = "4" }),
		"a copy given with no number":     given(func(c *native.SessionMailCopy) { c.Seq = 0 }),
		"a copy given at no time":         givenAt(0, func(*native.SessionMailCopy) {}),
		"a copy with no kind":             page(func(c *native.SessionMailCopy) { c.Kind = "" }),
		"a later copy past 2^53 - 1":      page(func(c *native.SessionMailCopy) { c.Kind, c.ListSeq = "digest-2", 1<<53 }),
		"a later copy of no word":         page(func(c *native.SessionMailCopy) { c.Kind = "Later" }),
		"a case beside another reason":    reason(native.RefuseKindHostRefused, "a_later_one", 0),
		"a format beside another reason":  reason(native.RefuseKindHostRefused, "", 3),
		"a refused input with no case":    reason(native.AgentInputRefused, "", 0),
		"a live copy of a later kind":     live(func(c *native.SessionMailCopy) { c.Kind = "digest-2" }),
		"a live copy with a short digest": live(func(c *native.SessionMailCopy) { c.PublicationDigest = "4" }),
		"a live copy with a short id":     live(func(c *native.SessionMailCopy) { c.MessageID = "4" }),
		"a live copy with a page's word":  live(func(c *native.SessionMailCopy) { c.HandledElsewhere = native.SessionHandledElsewhereNo }),
	} {
		if err == nil {
			t.Errorf("%s was written", name)
		}
	}
}

func TestASessionPageHoldsAtMostAHundredCopies(t *testing.T) {
	page := func(count uint64) native.SessionCallAnswer[native.SessionMailPage] {
		p := native.SessionMailPage{MailboxID: "m", LogID: "l", Through: map[string]native.SessionPlace{"ses_a": {Seq: count, LogID: "l", LogSeq: count}}}
		for seq := uint64(1); seq <= count; seq++ {
			p.Copies = append(p.Copies, native.SessionMailCopy{
				Session: "ses_a", Seq: seq, Before: seq - 1, LogID: "l", LogSeq: seq, ListSeq: 1, MessageID: strings.Repeat("a", 64),
				Kind: native.SessionMailCopyKindProjectRemoved, HandledElsewhere: native.SessionHandledElsewhereNo, FirstAt: 1, OriginProject: "ACME",
			})
		}
		return native.SessionCallAnswer[native.SessionMailPage]{RequestID: sessionCallID, Result: &p}
	}
	most := page(100)
	raw, err := native.EncodeSessionMailAnswer(most)
	if err != nil {
		t.Fatal(err)
	}
	read, err := native.DecodeSessionMailAnswer(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read.Result.Copies, most.Result.Copies) {
		t.Errorf("100 copies are read as %+v", read.Result.Copies)
	}
	if _, err := native.EncodeSessionMailAnswer(page(101)); err == nil || !strings.HasSuffix(err.Error(), "101 copies, more than 100") {
		t.Errorf("101 copies are refused with %v", err)
	}
}
