package sessionmailtest

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	session      = "01a2a80a-e8ad-7241-9081-1218b905fe00"
	start        = int64(1800000000000)
	unknownSince = uint64(1799740800000)
	topicA       = "notifications.dispatch.ACME-1.>"
	topicB       = "notifications.dispatch.ACME-2.>"
	topicC       = "notifications.dispatch.ACME-3.>"
)

type bench struct {
	t       *testing.T
	s       *Service
	now     int64
	context string
	headers map[string][]string
	serial  uint64
}

func setup(t *testing.T) *bench {
	b := &bench{t: t, now: start}
	b.s = New(func() int64 { return b.now })
	scope := native.CanonicalScope{Scope: "named", Projects: []string{"ACME"}, OnBehalfOf: "person:test"}
	var err error
	b.context, err = scope.ContextID(session)
	must(t, err)
	raw, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	must(t, err)
	b.headers = map[string][]string{rolecaller.AuthorityHeader: {string(raw)}}
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal[T any](t *testing.T, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func (b *bench) id() string { b.serial++; return fmt.Sprintf("%032x", b.serial) }

func (b *bench) ask(verb string, raw []byte, err error) []byte {
	b.t.Helper()
	must(b.t, err)
	subject, err := native.SessionServiceSubject(verb, session, b.context)
	must(b.t, err)
	reply, err := b.s.Answer(Frame{Subject: subject, Headers: b.headers, Body: raw})
	must(b.t, err)
	prefix, err := native.SessionServiceReplyPrefix(session, b.context)
	must(b.t, err)
	if !strings.HasPrefix(reply.Subject, prefix+".") {
		b.t.Fatalf("reply subject %q", reply.Subject)
	}
	return reply.Body
}

func presence() *native.Presence {
	return &native.Presence{SessionID: session, ClientInstanceID: "test", Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/work", Title: "session"}
}

func (b *bench) list(request native.SessionListRequest) native.SessionCallAnswer[native.SessionListResult] {
	b.t.Helper()
	request.RequestID = b.id()
	if request.Start {
		request.Presence = presence()
	}
	raw, err := native.EncodeSessionListRequest(request)
	answer, err := native.DecodeSessionListAnswer(b.ask("list", raw, err))
	must(b.t, err)
	equal(b.t, answer.RequestID, request.RequestID)
	return answer
}

func (b *bench) signIn(topics ...string) native.SessionListBase {
	b.t.Helper()
	if len(topics) == 0 {
		topics = []string{topicA}
	}
	expectList(b.t, b.list(native.SessionListRequest{Start: true, NewSession: true}), "no_list", "", 0)
	return b.stored(native.SessionListRequest{Start: true, Whole: true, NewSession: true, Add: topics}).SessionListBase
}

func (b *bench) stored(request native.SessionListRequest) *native.SessionList {
	b.t.Helper()
	answer := b.list(request)
	if answer.Result == nil || answer.Result.Status != "stored" {
		b.t.Fatalf("not stored: %+v", answer)
	}
	return answer.Result.List
}

func (b *bench) page(request native.SessionMailRequest) native.SessionMailPage {
	b.t.Helper()
	request.RequestID = b.id()
	raw, err := native.EncodeSessionMailRequest(request)
	answer, err := native.DecodeSessionMailAnswer(b.ask("mail", raw, err))
	must(b.t, err)
	equal(b.t, answer.RequestID, request.RequestID)
	if answer.Result == nil {
		b.t.Fatalf("mail refused: %+v", answer.Refusal)
	}
	return *answer.Result
}

func (b *bench) receipt(request native.SessionReceiptRequest) native.SessionPlaces {
	b.t.Helper()
	request.RequestID = b.id()
	if request.MailboxID == "" {
		request.MailboxID = "mailbox-1"
	}
	if request.LogID == "" {
		request.LogID = "log-1"
	}
	raw, err := native.EncodeSessionReceiptRequest(request)
	answer, err := native.DecodeSessionReceiptAnswer(b.ask("receipt", raw, err))
	must(b.t, err)
	equal(b.t, answer.RequestID, request.RequestID)
	if answer.Result == nil {
		b.t.Fatalf("receipt refused: %+v", answer.Refusal)
	}
	return *answer.Result
}

func (b *bench) beat(mail bool) native.HeartbeatAnswer {
	b.t.Helper()
	request := native.HeartbeatRequest{RequestID: b.id(), Presence: presence()}
	if mail {
		request.Mail = &native.HeartbeatMailRequest{}
	}
	raw, err := native.EncodeHeartbeatRequest(request)
	answer, err := native.DecodeHeartbeatAnswer(b.ask("heartbeat", raw, err))
	must(b.t, err)
	equal(b.t, answer.RequestID, request.RequestID)
	equal(b.t, answer.MailFault, "")
	return answer
}

func (b *bench) copy(number uint64) uint64 {
	b.t.Helper()
	seq, err := b.s.Copy(session, message(number))
	must(b.t, err)
	return seq
}

func message(number uint64) native.SessionMailCopy {
	return native.SessionMailCopy{MessageID: fmt.Sprintf("%064x", number), Kind: "message", FirstAt: uint64(start), PublicationDigest: fmt.Sprintf("%064x", number), Publisher: "dispatch", MentionDedupeKeys: map[string]string{}, OriginSubject: "notifications.dispatch.ACME-1.changed", OriginProject: "ACME", Body: fmt.Sprintf("{\"text\":\"m%d\"}", number)}
}

func lost(since, last uint64, mailbox string, open bool) native.SessionMailPageGap {
	return native.SessionMailPageGap{SessionMailGap: native.SessionMailGap{Kind: "lost", Session: session, MailboxID: mailbox, LastLost: last, Since: since}, OpenStart: open}
}

func pos(seq, log uint64) native.SessionPlace {
	return native.SessionPlace{Seq: seq, LogID: "log-1", LogSeq: log}
}

func (b *bench) restore(snapshot Snapshot, store Store, id string) {
	b.t.Helper()
	must(b.t, b.s.Restore(store, snapshot, id))
}

func TestWireSurface(t *testing.T) {
	t.Parallel()
	b := setup(t)
	base := b.signIn()
	equal(t, b.beat(false).Mail, (*native.HeartbeatMail)(nil))
	equal(t, *b.beat(true).Mail.ListSeq, uint64(1))
	for number := uint64(1); number <= 101; number++ {
		b.copy(number)
	}
	page := b.page(native.SessionMailRequest{})
	equal(t, len(page.Copies), 100)
	equal(t, page.More, true)
	equal(t, page.Through[session], pos(100, 101))
	page = b.page(native.SessionMailRequest{MailboxID: "mailbox-1", After: map[string]uint64{session: 100}})
	equal(t, len(page.Copies), 1)
	equal(t, page.More, false)
	equal(t, b.receipt(native.SessionReceiptRequest{Places: map[string]native.SessionPlace{session: pos(100, 101)}}).Places[session], pos(100, 101))
	page = b.page(native.SessionMailRequest{})
	equal(t, page.Copies[0].Seq, uint64(101))
	request := native.SessionRefuseRequest{RequestID: b.id(), MailboxID: "mailbox-1", Session: session, Seq: 101, Reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: "unreadable"}}}
	raw, err := native.EncodeSessionRefuseRequest(request)
	answer, err := native.DecodeSessionRefuseAnswer(b.ask("refuse", raw, err))
	must(t, err)
	equal(t, answer.Result.Status, "refused")
	equal(t, len(b.page(native.SessionMailRequest{}).Copies), 0)
	frames := b.s.Live()
	equal(t, len(frames), 101)
	live, err := native.DecodeSessionLiveCopy(session, frames[0].Headers, frames[0].Body)
	must(t, err)
	equal(t, live.Fault, "")
	equal(t, live.Seq, uint64(1))
	equal(t, live.Before, uint64(0))
	wrong := b.list(native.SessionListRequest{Base: &native.SessionListBase{LogID: base.LogID, ListSeq: 1000103}})
	expectList(t, wrong, "changed", "log-1", 1, topicA)
	subject, err := native.SessionServiceSubject("mail", session, b.context)
	must(t, err)
	reply, err := b.s.Answer(Frame{Subject: subject, Headers: b.headers, Body: []byte(`{"request_id":"000000000000000000000000000000ff"}`)})
	must(t, err)
	bad, err := native.DecodeSessionMailAnswer(reply.Body)
	must(t, err)
	equal(t, bad.Refusal.Code, "bad_request")
}
