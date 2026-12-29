package sessionmailtest

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestLostListJoinsAnOpenLoss(t *testing.T) {
	t.Parallel()
	b := lostThird(t)
	_, err := b.s.NoteGap(session, lost(unknownSince, 7, "mailbox-1", false))
	must(t, err)
	must(t, b.s.GrowLog(3))
	base := native.SessionListBase{LogID: "log-1", ListSeq: 3}
	expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "no_list", "", 0)
	equal(t, b.gaps(), []native.SessionMailPageGap{lost(1799740799999, 7, "mailbox-1", true)})
}

func TestALowerBaseIsNoSignOfALostList(t *testing.T) {
	t.Parallel()
	b := setup(t)
	base := b.signIn()
	b.stored(native.SessionListRequest{Base: &base, Add: []string{topicB}})
	expectList(t, b.list(native.SessionListRequest{Base: &base}), "changed", "log-1", 2, topicA, topicB)
	equal(t, len(b.gaps()), 0)
}

func TestRefusalRepeatKeepsOneNoticeAndReceiptNeverGoesBack(t *testing.T) {
	t.Parallel()
	b := setup(t)
	b.signIn()
	b.copy(1)
	b.copy(2)
	for range 2 {
		request := native.SessionRefuseRequest{
			RequestID: b.id(), MailboxID: "mailbox-1", Session: session, Seq: 1,
			Reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: "unreadable"}},
		}
		raw, err := native.EncodeSessionRefuseRequest(request)
		answer, err := native.DecodeSessionRefuseAnswer(b.ask("refuse", raw, err))
		must(t, err)
		equal(t, answer.Result.Status, "refused")
	}
	equal(t, len(b.s.records.DeadLetters), 1)
	equal(t, len(b.s.records.SenderNotices), 1)
	equal(t, b.page(native.SessionMailRequest{}).Copies[0].Seq, uint64(2))
	b.receipt(native.SessionReceiptRequest{Places: map[string]native.SessionPlace{session: pos(2, 3)}})
	equal(t, b.receipt(native.SessionReceiptRequest{Places: map[string]native.SessionPlace{session: pos(1, 2)}}).Places[session], pos(2, 3))
}
