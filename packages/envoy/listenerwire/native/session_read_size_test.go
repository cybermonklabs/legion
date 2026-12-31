package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheMessagesOfAReadAddUpToItsLength(t *testing.T) {
	const requestID = "0123456789abcdef0123456789abcdef"
	message := func(seq uint64, kind, body string) native.SessionMailCopy {
		digest := strings.Repeat("d", 64)
		return native.SessionMailCopy{
			LogSeq: seq, MessageID: digest, Kind: kind, FirstAt: 1_798_387_200_123, PublicationDigest: digest, Publisher: "agent",
			MentionDedupeKeys: map[string]string{"ses_a": `a "key"`}, OriginSubject: "notifications.agent.INFRA.ses_a", OriginProject: "INFRA", Body: body,
		}
	}
	damaged := message(9, native.SessionStoredMessageKindMessage, "not written")
	damaged.Fault = `the body is "damaged"`
	messages := []native.SessionMailCopy{
		message(1, native.SessionStoredMessageKindMessage, strings.Repeat(`"`, 1000)), message(5, native.SessionStoredMessageKindTooLarge, "\x00\n\\ and \u00e9"),
		message(6, "later_kind", "not written"), damaged,
	}
	size := func(of []native.SessionMailCopy) int {
		t.Helper()
		page := native.SessionReadPageResult{
			Status: native.SessionReadPageStatusPage, LogID: "log-1", Reached: 1000, More: true, Messages: of,
			Expired: &native.SessionLogRange{From: 1, To: 2}, Unreadable: []native.SessionLogRange{{From: 3, To: 4}, {From: 7, To: 7}}, LeavesOut: []string{"ci_events"},
		}
		got, err := native.SessionReadPageSize(requestID, page)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := native.EncodeSessionReadPageAnswer(native.SessionCallAnswer[native.SessionReadPageResult]{RequestID: requestID, Result: &page})
		if err != nil || got != len(encoded) {
			t.Fatalf("SessionReadPageSize = %d, and the answer has %d bytes (%v)", got, len(encoded), err)
		}
		return got
	}
	alone := size(nil)
	sum := alone - 1
	for i, m := range messages {
		sum += m.StoredSize()
		if with := size(messages[i : i+1]); alone+m.StoredSize()-1 != with {
			t.Errorf("message %d adds %d bytes with its comma, and the page grows from %d to %d", i, m.StoredSize(), alone, with)
		}
	}
	if whole := size(messages); whole != sum {
		t.Errorf("the page has %d bytes, and its parts have %d", whole, sum)
	}
	if got, err := native.SessionReadPageSize(requestID, native.SessionReadPageResult{Status: native.SessionReadPageStatusPage}); err == nil {
		t.Errorf("a page that no session could read has %d bytes", got)
	}
}
