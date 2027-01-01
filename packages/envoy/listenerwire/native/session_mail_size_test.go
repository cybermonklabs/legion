package native_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestThePartsOfAPageAddUpToItsLength(t *testing.T) {
	t.Parallel()
	const (
		own, before = "ses_own", "ses_before"
		logID       = "log-2"
		oldLogID    = "log-1"
		requestID   = "0123456789abcdef0123456789abcdef"
	)
	digest := strings.Repeat("d", 64)
	name := func(session string, seq uint64) native.SessionMailCopy {
		return native.SessionMailCopy{Session: session, Seq: seq, Before: seq - 1, LogID: logID, LogSeq: seq + 1000, ListSeq: 7, MessageID: digest}
	}
	message := func(session string, seq uint64, body string) native.SessionMailCopy {
		c := name(session, seq)
		c.Kind, c.HandledElsewhere, c.FirstAt = native.SessionMailCopyKindMessage, native.SessionHandledElsewhereNo, 1_798_387_200_123
		c.PublicationDigest, c.Publisher, c.OriginSubject, c.OriginProject = digest, "agent", "notifications.agent.INFRA.ses_own", "INFRA"
		c.MentionDedupeKeys = map[string]string{own: `a "key"`, before: ""}
		c.Body = body
		return c
	}
	older := message(before, 9, `{"payload":"a \"quoted\" text"}`)
	older.LogID = oldLogID
	tooLarge := message(before, 10, `{"payload":"too large"}`)
	tooLarge.Kind = native.SessionMailCopyKindTooLarge
	removed := name(own, 3)
	removed.Kind, removed.HandledElsewhere, removed.FirstAt, removed.OriginProject = native.SessionMailCopyKindProjectRemoved, native.SessionHandledElsewhereMaybe, 1, "INFRA"
	later := name(own, 4)
	later.Kind = "later_kind"
	damaged := message(own, 5, "not written")
	damaged.Fault = `the body is "damaged"`
	unnamed := native.SessionMailCopy{Session: own, Seq: 6, LogID: logID, LogSeq: 1, MessageID: digest, Fault: "no kind"}

	copies := []native.SessionMailCopy{
		older, tooLarge, message(own, 1, strings.Repeat(`"`, 1000)), message(own, 2, "\x00\n\\ and \u00e9"), removed, later, damaged, unnamed,
	}
	again := []native.SessionGivenCopy{{GivenAt: 5, SessionMailCopy: message(own, 1, `"`)}, {GivenAt: 1_798_387_200_123, SessionMailCopy: older}, {GivenAt: 6, SessionMailCopy: damaged}}
	gaps := []native.SessionMailPageGap{
		{GapID: strings.Repeat("1", 32), Kind: native.SessionMailGapKindLost, Session: own, MailboxID: "mbx-1", LastLost: 41, Since: 5, OpenStart: true},
		{GapID: strings.Repeat("2", 32), Kind: native.SessionMailGapKindWentTo, Session: before, MailboxID: "mbx-1", Since: 5, To: "ses_after"},
		{GapID: strings.Repeat("3", 32), Kind: "later_gap", Session: before, MailboxID: "mbx-1", Since: 5},
	}
	bare := native.SessionMailPage{
		MailboxID: "mbx-1", LogID: logID, MoreMailboxes: 2, RetryAfterMs: 5000, HostHandled: &native.SessionHandled{LogID: oldLogID, LogSeq: 4, MessageID: digest},
		Through: map[string]native.SessionPlace{before: {Seq: 10, LogID: oldLogID, LogSeq: 8}, own: {Seq: 6, LogID: logID, LogSeq: 1006}},
	}
	size := func(change func(p *native.SessionMailPage)) int {
		t.Helper()
		page := bare
		change(&page)
		got, err := native.SessionMailPageSize(requestID, page)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: requestID, Result: &page})
		if err != nil || got != len(encoded) {
			t.Fatalf("SessionMailPageSize = %d, and the answer has %d bytes (%v)", got, len(encoded), err)
		}
		return got
	}
	alone := size(func(*native.SessionMailPage) {})

	sum := alone
	part := func(what string, added int, put func(p *native.SessionMailPage)) {
		t.Helper()
		sum += added
		if with := size(put); alone+added-1 != with {
			t.Errorf("%s adds %d bytes with its comma, and the page grows from %d to %d", what, added, alone, with)
		}
	}
	for i, c := range copies {
		part(fmt.Sprintf("copy %d of the kind %q", i, c.Kind), c.PageSize(logID), func(p *native.SessionMailPage) { p.Copies = copies[i : i+1] })
	}
	for i, c := range again {
		part(fmt.Sprintf("copy %d given again", i), c.PageSize(logID), func(p *native.SessionMailPage) { p.GivenAgain = again[i : i+1] })
	}
	for i, g := range gaps {
		part(fmt.Sprintf("a gap of the kind %q", g.Kind), g.PageSize(), func(p *native.SessionMailPage) { p.Gaps = gaps[i : i+1] })
	}
	whole := size(func(p *native.SessionMailPage) { p.Copies, p.GivenAgain, p.Gaps = copies, again, gaps })
	const lists = 3
	if sum-lists != whole {
		t.Errorf("the page has %d bytes, and its parts have %d without the one comma that each list does not write", whole, sum-lists)
	}

	if got, err := native.SessionMailPageSize(requestID, native.SessionMailPage{MailboxID: "mbx-1", LogID: logID}); err == nil {
		t.Errorf("a page that no session could read has %d bytes", got)
	}
}
