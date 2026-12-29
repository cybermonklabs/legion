package sessionmailtest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestListEndAndOldLogBase(t *testing.T) {
	t.Parallel()
	b := setup(t)
	base := b.signIn()
	before := b.s.LogLast()
	expectList(t, b.list(native.SessionListRequest{Base: &native.SessionListBase{LogID: "older", ListSeq: 999999999}}), "changed", "log-1", 1, topicA)
	equal(t, b.s.LogLast(), before)
	answer := b.list(native.SessionListRequest{End: "stale-id"})
	equal(t, answer.Result.Status, "ended")
	current := b.stored(native.SessionListRequest{Start: true, Base: &base})
	answer = b.list(native.SessionListRequest{End: current.ListID})
	equal(t, answer.Result.Status, "ended")
	equal(t, b.beat(true).Mail.ListSeq, (*uint64)(nil))
	expectList(t, b.list(native.SessionListRequest{}), "no_list", "", 0)
}

func TestRequestTopicLimitsApplyToEachArray(t *testing.T) {
	t.Parallel()
	b := setup(t)
	base := b.signIn()
	topic := "notifications.dispatch." + strings.Repeat("x", 33000)
	answer := b.list(native.SessionListRequest{Base: &base, Add: []string{topic}, Saved: []string{topic}})
	if answer.Result == nil {
		t.Fatalf("two fitting arrays refused together: %+v", answer.Refusal)
	}
	equal(t, answer.Result.Status, "stored")
	for _, field := range []string{"add", "remove", "saved"} {
		t.Run(field, func(t *testing.T) {
			b := setup(t)
			base := b.signIn()
			request := native.SessionListRequest{Base: &base}
			names := []string{strings.Repeat("x", 64001)}
			switch field {
			case "add":
				request.Add = names
			case "remove":
				request.Remove = names
			case "saved":
				request.Saved = names
			}
			equal(t, b.list(request).Refusal, &native.SessionCallRefusal{Code: "list_too_large"})
		})
	}
}

func TestRightsHeaderAndMailboxRefusals(t *testing.T) {
	t.Parallel()
	b := setup(t)
	b.signIn()
	good := b.headers
	b.headers = nil
	equal(t, b.list(native.SessionListRequest{}).Refusal, &native.SessionCallRefusal{Code: "unavailable", RetryAfterMs: 60000})
	b.headers = good
	request := native.SessionMailRequest{RequestID: b.id(), MailboxID: "another-mailbox", After: map[string]uint64{session: 1}}
	raw, err := native.EncodeSessionMailRequest(request)
	answer, err := native.DecodeSessionMailAnswer(b.ask("mail", raw, err))
	must(t, err)
	equal(t, answer.Refusal, &native.SessionCallRefusal{Code: "other_mailbox", MailboxID: "mailbox-1"})
}

func TestFanoutUsesTheListAtEachLogEntry(t *testing.T) {
	t.Parallel()
	b := setup(t)
	base := b.signIn()
	equal(t, b.beat(true).Mail.ListRead, false)
	equal(t, b.s.Publish("notifications.dispatch.ACME-1.changed", message(1)), uint64(2))
	must(t, b.s.Fanout())
	equal(t, b.beat(true).Mail.ListRead, true)
	page := b.page(native.SessionMailRequest{})
	equal(t, len(page.Copies), 1)
	equal(t, page.Copies[0].Seq, uint64(1))
	equal(t, page.Copies[0].LogSeq, uint64(2))
	equal(t, page.Copies[0].ListSeq, uint64(1))
	frames := b.s.Live()
	equal(t, len(frames), 1)
	live, err := native.DecodeSessionLiveCopy(session, frames[0].Headers, frames[0].Body)
	must(t, err)
	equal(t, live.Fault, "")
	equal(t, live.Body, `{"text":"m1"}`)
	b.stored(native.SessionListRequest{Base: &base, Remove: []string{topicA}, Add: []string{topicB}})
	b.s.Publish("notifications.dispatch.ACME-1.changed", message(2))
	b.s.Publish("notifications.dispatch.ACME-2.changed", message(3))
	must(t, b.s.Fanout())
	page = b.page(native.SessionMailRequest{})
	equal(t, len(page.Copies), 2)
	equal(t, page.Copies[1].LogSeq, uint64(5))
	equal(t, page.Copies[1].ListSeq, uint64(3))
}

func TestStoreSnapshotsAreIndependent(t *testing.T) {
	t.Parallel()
	b := setup(t)
	base := b.signIn()
	b.copy(1)
	must(t, b.s.Fanout())
	old := b.s.Snapshot()
	b.stored(native.SessionListRequest{Base: &base, Add: []string{topicB}})
	b.copy(2)
	must(t, b.s.Fanout())
	b.restore(old, "mailboxes", "mailbox-2")
	page := b.page(native.SessionMailRequest{})
	equal(t, len(page.Copies), 1)
	equal(t, page.Copies[0].Seq, uint64(1))
	equal(t, page.Gaps, []native.SessionMailPageGap{lost(uint64(start), 0, "mailbox-2", false)})
	b.restore(old, Rows, "rows-2")
	equal(t, b.beat(true).Mail.Gaps, true)
	must(t, b.s.Fanout())
	b.restore(old, "records", "records-2")
	equal(t, b.beat(true).Mail.ReplacesWanted, true)
	if err := b.s.Restore(Store("missing"), old, "unused"); err == nil {
		t.Fatal("unknown store was restored")
	}
	if err := b.s.GrowLog(0); err == nil {
		t.Fatal("log moved backwards without a restore")
	}
	if err := b.s.SetLost(session, 999, true); err == nil {
		t.Fatal("an absent copy was lost")
	}
	if _, err := b.s.Answer(Frame{Subject: "wrong", Body: []byte("{}")}); err == nil {
		t.Fatal("invalid subject was accepted")
	}
}

func TestGapLiveAndUnknownCopyKind(t *testing.T) {
	t.Parallel()
	b := setup(t)
	b.signIn()
	_, err := b.s.Copy(session, native.SessionMailCopy{Kind: native.SessionLiveGap})
	must(t, err)
	frames := b.s.Live()
	equal(t, len(frames), 1)
	live, err := native.DecodeSessionLiveCopy(session, frames[0].Headers, frames[0].Body)
	must(t, err)
	equal(t, live.Kind, "gap")
	equal(t, live.Seq, uint64(1))
	page := b.page(native.SessionMailRequest{})
	equal(t, page.Through[session], pos(1, 0))
	equal(t, len(page.Copies), 0)
	equal(t, page.Gaps, []native.SessionMailPageGap{lost(uint64(start), 0, "mailbox-1", false)})
	copy := message(1)
	copy.Kind = "another_future_kind"
	copy.OriginProject = "OTHER"
	_, err = b.s.Copy(session, copy)
	must(t, err)
	page = b.page(native.SessionMailRequest{})
	equal(t, len(page.Copies), 1)
	equal(t, page.Copies[0].Kind, "another_future_kind")
	equal(t, page.Copies[0].Body, "")
}
