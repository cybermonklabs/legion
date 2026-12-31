//go:build natslive

package native_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type heartbeatTable struct {
	Valid []struct {
		Name    string `json:"name"`
		Value   string `json:"value"`
		Encoded string `json:"encoded"`
	} `json:"valid"`
	ReadOnly []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Code  string `json:"code"`
	} `json:"read_only"`
	Refused    []refusedVector `json:"refused"`
	MailFaults []refusedVector `json:"mail_faults"`
}

func (table heartbeatTable) run(t *testing.T, what string, decode func([]byte) error, roundTrip func([]byte) ([]byte, error)) {
	for _, row := range table.Valid {
		want := row.Encoded
		if want == "" {
			want = row.Value
		}
		if got, err := roundTrip([]byte(row.Value)); err != nil || string(got) != want {
			t.Errorf("%s, %s: %s is written back as %s (%v), want %s", what, row.Name, row.Value, got, err, want)
		}
	}
	for _, row := range table.Refused {
		if err := decode(row.body()); row.Reason == "" || err == nil || !strings.HasPrefix(err.Error(), "native: "+what) || !strings.Contains(err.Error(), row.Reason) {
			t.Errorf("%s, %s: the decoder answers %q with %v, want its own refusal: %s", what, row.Name, row.body(), err, row.Reason)
		}
	}
}

func TestHeartbeatVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Subject struct {
			Session string `json:"session"`
			Context string `json:"context"`
			Subject string `json:"subject"`
		} `json:"subject"`
		Requests heartbeatTable `json:"requests"`
		Answers  heartbeatTable `json:"answers"`
		Service  heartbeatTable `json:"read_service"`
	}
	readVectors(t, "heartbeat", &vectors)
	atLeast(t, "requests", len(vectors.Requests.Valid), 7)
	atLeast(t, "request refusals", len(vectors.Requests.Refused), 20)
	atLeast(t, "answers", len(vectors.Answers.Valid), 7)
	atLeast(t, "answers that are only read", len(vectors.Answers.ReadOnly), 3)
	atLeast(t, "answer refusals", len(vectors.Answers.Refused), 21)
	atLeast(t, "read service records", len(vectors.Service.Valid), 3)
	atLeast(t, "read service refusals", len(vectors.Service.Refused), 12)
	sid := vectors.Subject.Session
	if subject, err := native.SessionServiceSubject(native.HeartbeatVerb, sid, vectors.Subject.Context); err != nil || subject != vectors.Subject.Subject {
		t.Errorf("a heartbeat goes to %s (%v), want %s", subject, err, vectors.Subject.Subject)
	}
	vectors.Requests.run(t, "heartbeat request", func(raw []byte) error {
		_, err := native.DecodeHeartbeatRequest(raw, sid)
		return err
	}, func(raw []byte) ([]byte, error) {
		request, err := native.DecodeHeartbeatRequest(raw, sid)
		if err != nil {
			return nil, err
		}
		return native.EncodeHeartbeatRequest(request)
	})
	vectors.Answers.run(t, "heartbeat answer", func(raw []byte) error {
		_, err := native.DecodeHeartbeatAnswer(raw)
		return err
	}, func(raw []byte) ([]byte, error) {
		answer, err := native.DecodeHeartbeatAnswer(raw)
		if err != nil {
			return nil, err
		}
		return native.EncodeHeartbeatAnswer(answer)
	})
	vectors.Service.run(t, "read service record", func(raw []byte) error {
		_, err := native.DecodeReadServiceRecord(raw)
		return err
	}, func(raw []byte) ([]byte, error) {
		record, err := native.DecodeReadServiceRecord(raw)
		if err != nil {
			return nil, err
		}
		return native.EncodeReadServiceRecord(record)
	})
	for _, row := range vectors.Requests.MailFaults {
		t.Run("request mail fault/"+row.Name, func(t *testing.T) {
			request, err := native.DecodeHeartbeatRequest(row.body(), sid)
			if err != nil || request.Presence == nil || request.Presence.SessionID != sid || request.Mail != nil || !strings.Contains(request.MailFault, row.Reason) {
				t.Fatalf("read as %+v (%v), want presence and mail fault %q", request, err, row.Reason)
			}
			if raw, err := native.EncodeHeartbeatRequest(request); err == nil {
				t.Errorf("a mail fault was written as %s", raw)
			}
		})
	}
	for _, row := range vectors.Answers.MailFaults {
		t.Run("answer mail fault/"+row.Name, func(t *testing.T) {
			answer, err := native.DecodeHeartbeatAnswer(row.body())
			if err != nil || answer.Presence != native.HeartbeatPresenceStands || answer.Mail != nil || !strings.Contains(answer.MailFault, row.Reason) {
				t.Fatalf("read as %+v (%v), want presence and mail fault %q", answer, err, row.Reason)
			}
			if raw, err := native.EncodeHeartbeatAnswer(answer); err == nil {
				t.Errorf("a mail fault was written as %s", raw)
			}
		})
	}
	for _, row := range vectors.Answers.ReadOnly {
		answer, err := native.DecodeHeartbeatAnswer([]byte(row.Value))
		if err != nil || answer.Refusal == nil || *answer.Refusal != (native.HeartbeatRefusal{Code: native.HeartbeatRefusalCode(row.Code)}) {
			t.Errorf("%s: %s is read as %+v (%v), want the code %s alone", row.Name, row.Value, answer.Refusal, err, row.Code)
		}
		if raw, err := native.EncodeHeartbeatAnswer(answer); err == nil {
			t.Errorf("%s: the code is written as %s, want it refused", row.Name, raw)
		}
	}
}

func TestARefusedHeartbeatGivesTheRequestsID(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	for _, row := range []struct{ name, body, id string }{
		{"another session's presence", `{"request_id":"` + id + `","presence":{"protocol":1,"session_id":"ses_b","client_instance_id":"i1","instance_missing":false,"plugin":"p","plugin_version":"1","machine_id":"","host":"h","dir":"/","title":"","capabilities":[]}}`, id},
		{"neither presence nor end", `{"request_id":"` + id + `"}`, id},
		{"an empty end", `{"end":"","request_id":"` + id + `"}`, id},
		{"an id that is none", `{"request_id":"x","end":"i1"}`, ""},
		{"no id", `{"end":"i1"}`, ""},
		{"no object", `[]`, ""},
	} {
		if request, err := native.DecodeHeartbeatRequest([]byte(row.body), "ses_a"); err == nil || request != (native.HeartbeatRequest{RequestID: row.id}) {
			t.Errorf("%s: read as %+v with %v, want a refusal beside the id %q alone", row.name, request, err, row.id)
		}
	}
}

func TestEachHeartbeatEncoderRefusesWhatItsDecoderRefuses(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	request := func(request native.HeartbeatRequest) func() ([]byte, error) {
		return func() ([]byte, error) { return native.EncodeHeartbeatRequest(request) }
	}
	answer := func(answer native.HeartbeatAnswer) func() ([]byte, error) {
		return func() ([]byte, error) { return native.EncodeHeartbeatAnswer(answer) }
	}
	stands := &native.Presence{SessionID: "ses_a", ClientInstanceID: "i1", Plugin: "p", PluginVersion: "1"}
	if raw, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: stands}); err != nil {
		t.Fatalf("a sound heartbeat is written as %s (%v)", raw, err)
	}
	for name, encode := range map[string]func() ([]byte, error){
		"a request with no id":       request(native.HeartbeatRequest{End: "i1"}),
		"a request of neither":       request(native.HeartbeatRequest{RequestID: id}),
		"a request of both":          request(native.HeartbeatRequest{RequestID: id, Presence: stands, End: "i1"}),
		"a presence with no session": request(native.HeartbeatRequest{RequestID: id, Presence: &native.Presence{ClientInstanceID: "i1"}}),
		"an end that is not UTF-8":   request(native.HeartbeatRequest{RequestID: id, End: "i\xff"}),
		"an answer with no id":       answer(native.HeartbeatAnswer{Presence: native.HeartbeatPresenceStands}),
		"an answer of neither":       answer(native.HeartbeatAnswer{RequestID: id}),
		"an answer of both":          answer(native.HeartbeatAnswer{RequestID: id, Presence: native.HeartbeatPresenceEnded, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}}),
		"an undeclared presence":     answer(native.HeartbeatAnswer{RequestID: id, Presence: "kept"}),
		"unavailable with no wait":   answer(native.HeartbeatAnswer{RequestID: id, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalUnavailable}}),
		"a wait beside bad_request":  answer(native.HeartbeatAnswer{RequestID: id, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest, RetryAfterMs: 1}}),
		"a since with no previous": func() ([]byte, error) {
			return native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Unix(1, 0)})
		},
	} {
		if raw, err := encode(); err == nil {
			t.Errorf("%s is written as %s, want it refused", name, raw)
		}
	}
}

func TestHeartbeatMailEncodersRefuseMalformedMail(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	presence := &native.Presence{SessionID: "ses_a", ClientInstanceID: "i1", Plugin: "p", PluginVersion: "1"}
	for name, mail := range map[string]*native.HeartbeatMailRequest{
		"mailbox alone":         {MailboxID: "m"},
		"at host alone":         {AtHost: map[string]uint64{"ses_a": 1}},
		"zero at host":          {MailboxID: "m", AtHost: map[string]uint64{"ses_a": 0}},
		"at host past bound":    {MailboxID: "m", AtHost: map[string]uint64{"ses_a": 9007199254740992}},
		"mailbox id past bound": {MailboxID: strings.Repeat("m", 98), AtHost: map[string]uint64{"ses_a": 1}},
		"not a session":         {MailboxID: "m", AtHost: map[string]uint64{"bad.session": 1}},
	} {
		if raw, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: presence, Mail: mail}); err == nil {
			t.Errorf("%s was written as %s", name, raw)
		}
	}
	for name, request := range map[string]native.HeartbeatRequest{
		"mail beside end": {RequestID: id, End: "i1", Mail: &native.HeartbeatMailRequest{}},
		"mail fault":      {RequestID: id, Presence: presence, MailFault: "fault"},
	} {
		if raw, err := native.EncodeHeartbeatRequest(request); err == nil {
			t.Errorf("%s was written as %s", name, raw)
		}
	}
	for name, change := range map[string]func(*native.HeartbeatMail){
		"known retry":        func(m *native.HeartbeatMail) { m.RetryAfterMs = 1 },
		"known full record":  func(m *native.HeartbeatMail) { m.GapsFull = true },
		"write without list": func(m *native.HeartbeatMail) { m.ListWrite = strings.Repeat("4f", 16) },
		"list without write": func(m *native.HeartbeatMail) { m.ListSeq = new(uint64(1)) },
		"short list write":   func(m *native.HeartbeatMail) { m.ListSeq, m.ListWrite = new(uint64(1)), strings.Repeat("4", 31) },
		"capital list write": func(m *native.HeartbeatMail) { m.ListSeq, m.ListWrite = new(uint64(1)), strings.Repeat("4F", 16) },
		"zero list":          func(m *native.HeartbeatMail) { m.ListSeq, m.ListWrite = new(uint64(0)), strings.Repeat("4f", 16) },
		"list past bound": func(m *native.HeartbeatMail) {
			m.ListSeq, m.ListWrite = new(uint64(9007199254740992)), strings.Repeat("4f", 16)
		},
		"newest past bound":  func(m *native.HeartbeatMail) { m.Newest = map[string]uint64{"ses_a": 9007199254740992} },
		"invalid session":    func(m *native.HeartbeatMail) { m.Newest = map[string]uint64{"bad.session": 0} },
		"empty mailbox":      func(m *native.HeartbeatMail) { m.MailboxID = "" },
		"empty log":          func(m *native.HeartbeatMail) { m.LogID = "" },
		"invalid topic text": func(m *native.HeartbeatMail) { m.TakenOff = map[string][]string{"reason": {"\xff"}} },
	} {
		mail := &native.HeartbeatMail{State: native.HeartbeatMailStateKnown, MailboxID: "m", LogID: "l"}
		change(mail)
		if raw, err := native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: id, Presence: native.HeartbeatPresenceStands, Mail: mail}); err == nil {
			t.Errorf("%s was written as %s", name, raw)
		}
	}
	for name, change := range map[string]func(*native.HeartbeatMail){
		"mailbox":          func(m *native.HeartbeatMail) { m.MailboxID = "m" },
		"log":              func(m *native.HeartbeatMail) { m.LogID = "l" },
		"list":             func(m *native.HeartbeatMail) { m.ListSeq = new(uint64(1)) },
		"list write":       func(m *native.HeartbeatMail) { m.ListWrite = strings.Repeat("4f", 16) },
		"list read":        func(m *native.HeartbeatMail) { m.ListRead = true },
		"newest":           func(m *native.HeartbeatMail) { m.Newest = map[string]uint64{} },
		"taken off":        func(m *native.HeartbeatMail) { m.TakenOff = map[string][]string{} },
		"gaps":             func(m *native.HeartbeatMail) { m.Gaps = true },
		"given again":      func(m *native.HeartbeatMail) { m.GivenAgain = true },
		"replaces wanted":  func(m *native.HeartbeatMail) { m.ReplacesWanted = true },
		"zero retry":       func(m *native.HeartbeatMail) { m.RetryAfterMs = 0 },
		"retry past bound": func(m *native.HeartbeatMail) { m.RetryAfterMs = 9007199254740992 },
		"later state":      func(m *native.HeartbeatMail) { m.State = "later" },
	} {
		mail := &native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: 1}
		change(mail)
		if raw, err := native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: id, Presence: native.HeartbeatPresenceStands, Mail: mail}); err == nil {
			t.Errorf("%s beside unknown was written as %s", name, raw)
		}
	}
	if raw, err := native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: id, Presence: native.HeartbeatPresenceStands, MailFault: "fault"}); err == nil {
		t.Errorf("mail fault was written as %s", raw)
	}
}

func TestHeartbeatMailKeepsItsFields(t *testing.T) {
	request, err := native.DecodeHeartbeatRequest([]byte(`{"request_id":"0123456789abcdef0123456789abcdef","presence":{"protocol":1,"session_id":"ses_a","client_instance_id":"i1","instance_missing":false,"plugin":"p","plugin_version":"1","machine_id":"","host":"h","dir":"/","title":"","capabilities":[]},"mail":{"mailbox_id":"m","at_host":{"ses_a":48213,"ses_b":48210}}}`), "ses_a")
	if err != nil || request.Mail == nil || request.Mail.MailboxID != "m" || request.Mail.AtHost["ses_a"] != 48213 || request.Mail.AtHost["ses_b"] != 48210 {
		t.Fatalf("host-held mail read as %+v (%v)", request.Mail, err)
	}
	answer, err := native.DecodeHeartbeatAnswer([]byte(`{"request_id":"0123456789abcdef0123456789abcdef","result":{"presence":"stands","mail":{"state":"known","mailbox_id":"m","log_id":"l","list_seq":90211,"list_write":"4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f","list_read":true,"newest":{"ses_a":48213},"taken_off":{},"gaps":false,"given_again":false,"replaces_wanted":true}}}`))
	if err != nil || answer.Mail == nil {
		t.Fatalf("known mail read as %+v (%v)", answer.Mail, err)
	}
	m := answer.Mail
	if m.State != native.HeartbeatMailStateKnown || m.MailboxID != "m" || m.LogID != "l" || m.ListSeq == nil || *m.ListSeq != 90211 || m.ListWrite != strings.Repeat("4f", 16) || !m.ListRead || m.Newest["ses_a"] != 48213 || m.Gaps || m.GivenAgain || !m.ReplacesWanted {
		t.Fatalf("known mail lost a field: %+v", m)
	}
}
