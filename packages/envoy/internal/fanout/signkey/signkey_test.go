package signkey

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	logID     = "log.loss"
	mailboxID = "mailboxes.loss"
	subject   = "notifications.envoy.issue.one"
	envelope  = `{"event_id":"e","source":"agent","source_event_id":"e","topic":"notifications.envoy.issue.one","dedupe_key":"e","issued_at":1,"payload_summary":"hello","trace_id":"t","sender":{"session_id":"ses_1"}}`
	noted     = 50
)

var (
	now      = time.Date(2026, 12, 30, 12, 0, 0, 123_456_789, time.UTC)
	writeID  = strings.Repeat("a", 32)
	copyID   = strings.Repeat("c", 64)
	otherSum = strings.Repeat("d", 64)
)

func publicationDigest(t *testing.T, msgID string) string {
	t.Helper()
	publication, _ := native.SourcePublicationID(msgID, logID, noted)
	digest, err := native.ComputePublicationDigest("ses_1", publication, subject)
	if err != nil {
		t.Fatalf("compute the publication digest: %v", err)
	}
	return digest.String()
}

func TestSubject(t *testing.T) {
	if got, err := Subject(3); err != nil || got != "$KV.envoy_fanout.sign.3" {
		t.Fatalf("slice 3's note is at %q, %v", got, err)
	}
	if got, err := Subject(native.FanoutSlices); err == nil {
		t.Fatalf("a slice that fan-out does not have got the note %q", got)
	}
}

func TestEndedAgeIsTheServices(t *testing.T) {
	if service := look.NewJudge().Ended; EndedAge != service {
		t.Fatalf("a message ends by age from %s here and from %s in the service", EndedAge, service)
	}
}

func TestStoreOf(t *testing.T) {
	copied := Identities{LogStream: "log", LogID: logID, MailboxID: mailboxID, CopiedAt: now}
	before, after := now.Add(-time.Minute), now.Add(time.Minute)
	for _, c := range []struct {
		name    string
		shown   Identities
		store   string
		notedAt time.Time
		want    Store
	}{
		{"present-log", copied, logID, before, Log},
		{"present-mailboxes", copied, mailboxID, before, Mailboxes},
		{"present-log-noted-after-the-copy", copied, logID, after, Log},
		{"earlier-log-loss", copied, "log.earlier", before, Earlier},
		{"earlier-mailboxes-loss", copied, "mailboxes.earlier", before, Earlier},
		{"earlier-stream", copied, "gone.earlier", before, Earlier},
		{"other-log-loss-noted-after-the-copy", copied, "log.newer", after, Log},
		{"other-mailboxes-loss-noted-after-the-copy", copied, "mailboxes.newer", after, Mailboxes},
		{"other-stream-noted-after-the-copy", copied, "newer.loss", after, Unsettled},
		{"no-copy-present-log-stream", Identities{LogStream: "log"}, logID, before, Log},
		{"no-copy-another-stream", Identities{LogStream: "log"}, mailboxID, before, Unsettled},
		{"copy-of-another-log-stream", Identities{LogStream: "new", LogID: logID, MailboxID: mailboxID, CopiedAt: now}, mailboxID, before, Unsettled},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.shown.StoreOf(native.FanoutSign{Store: c.store}, c.notedAt); got != c.want {
				t.Fatalf("%s: the note is about store %d, want %d", c.name, got, c.want)
			}
		})
	}
}

func TestJudge(t *testing.T) {
	const hour = time.Hour
	copyBody, err := native.CopyBody{
		FirstAt: 1, PublicationDigest: publicationDigest(t, "m1"), Publisher: "agent", OriginSubject: subject, Body: envelope,
	}.Encode(native.SessionMailCopyKindMessage)
	if err != nil {
		t.Fatalf("encode the copy: %v", err)
	}
	onLog := func(name, value string, age time.Duration) *Message {
		return &Message{Subject: subject, Header: map[string][]string{name: {value}}, Data: []byte(envelope), StoredAt: now.Add(-age)}
	}
	listOn := func(write string, age time.Duration) *Message {
		entry := onLog(listentry.HeaderWrite, write, age)
		entry.Subject = native.SessionListPrefix + "some-session"
		return entry
	}
	copied := func(kind, id string, body []byte) *Message {
		return &Message{Header: map[string][]string{native.HeaderKind: {kind}, native.HeaderMessageID: {id}}, Data: body, StoredAt: now.Add(-hour)}
	}
	digestOf := func(digest string, age time.Duration) native.FanoutSign {
		return native.FanoutSign{Store: logID, Seq: noted, PublicationDigest: digest, StoredAt: uint64(now.Add(-age).UnixMilli())}
	}
	published, listed := digestOf(publicationDigest(t, "m1"), hour), digestOf("", hour)
	listed.WriteID = writeID
	old := digestOf(publicationDigest(t, "m1"), 100*hour)
	at := func(age time.Duration) *Message { return &Message{StoredAt: now.Add(-age)} }
	timed := func(age time.Duration) native.FanoutSign { return digestOf("", age) }
	sumOf := func(ages ...time.Duration) (sum Sum) {
		for i, age := range ages {
			sum = sum.With(uint64(noted-len(ages)+1+i), now.Add(-age).UnixNano())
		}
		return sum
	}
	stretch := sumOf(3*hour, hour)
	placed := func(start, age time.Duration) native.FanoutSign {
		note := timed(age)
		note.LookSum, note.LookSeq, note.LookAt = stretch.String(), noted-2, uint64(now.Add(-start).UnixMilli())
		return note
	}
	fromZero := placed(0, hour)
	fromZero.LookSeq, fromZero.LookAt = 0, 0
	same := placed(hour, hour)
	same.LookSum, same.LookSeq = sumOf().String(), noted
	for _, c := range []struct {
		name  string
		store Store
		note  native.FanoutSign
		shown Shown
		want  Answer
	}{
		{"right-message", Log, published, Shown{Standing: onLog(native.HeaderNatsMsgID, "m1", hour)}, Right},
		{"right-message-without-msg-id", Log, digestOf(publicationDigest(t, ""), hour), Shown{Standing: onLog("Other", "x", hour)}, Right},
		{"another-message", Log, published, Shown{Standing: onLog(native.HeaderNatsMsgID, "m2", hour)}, Wrong},
		{"right-message-at-another-time", Log, published, Shown{Standing: onLog(native.HeaderNatsMsgID, "m1", 2*hour)}, Wrong},
		{"another-message-when-old", Log, old, Shown{Standing: onLog(native.HeaderNatsMsgID, "m2", hour)}, Wrong},
		{"right-list-entry", Log, listed, Shown{Standing: listOn(writeID, hour)}, Right},
		{"right-list-entry-at-another-time", Log, listed, Shown{Standing: listOn(writeID, hour-time.Minute)}, Right},
		{"another-list-entry", Log, listed, Shown{Standing: listOn(strings.Repeat("b", 32), hour)}, Wrong},
		{"mail-whose-sender-set-the-list-entrys-header", Log, listed, Shown{Standing: onLog(listentry.HeaderWrite, writeID, hour)}, Wrong},
		{"message-instead-of-a-list-entry", Log, listed, Shown{Standing: onLog(native.HeaderNatsMsgID, "m1", hour)}, Wrong},
		{"copy-by-publication-digest", Mailboxes, published, Shown{Standing: copied(native.SessionMailCopyKindMessage, otherSum, copyBody)}, Right},
		{"copy-by-message-id", Mailboxes, digestOf(copyID, hour), Shown{Standing: copied(native.SessionMailCopyKindMessage, copyID, copyBody)}, Right},
		{"gap-entry-by-message-id", Mailboxes, digestOf(copyID, hour), Shown{Standing: copied(native.SessionLiveGap, copyID, nil)}, Right},
		{"another-copy", Mailboxes, digestOf(copyID, hour), Shown{Standing: copied(native.SessionMailCopyKindMessage, otherSum, copyBody)}, Wrong},
		{"absent-one-second-under-71-hours", Log, digestOf(copyID, 71*hour-time.Second), Shown{First: 60}, Wrong},
		{"absent-at-71-hours", Log, digestOf(copyID, 71*hour), Shown{First: 60}, EndedByAge},
		{"absent-old-at-the-first-number", Log, old, Shown{First: noted}, Wrong},
		{"absent-old-above-the-first-number", Log, old, Shown{First: 10}, Wrong},
		{"absent-old-just-below-the-first-number", Log, old, Shown{First: noted + 1}, EndedByAge},
		{"absent-old-in-an-empty-store", Log, old, Shown{}, Unknown},
		{"absent-young-in-an-empty-store", Log, published, Shown{}, Wrong},
		{"copy-at-another-time", Mailboxes, digestOf(copyID, 2*hour), Shown{Standing: copied(native.SessionMailCopyKindMessage, copyID, copyBody)}, Right},
		{"time-alone", Log, timed(hour), Shown{Standing: onLog("Other", "x", hour)}, Right},
		{"time-alone-at-another-time", Log, timed(hour), Shown{Standing: at(hour - time.Millisecond)}, Wrong},
		{"place", Log, placed(4*hour, hour), Shown{Start: at(4 * hour), Standing: at(hour), First: 1, Sum: stretch}, Right},
		{"place-whose-start-has-another-time", Log, placed(4*hour, hour), Shown{Start: at(5 * hour), Standing: at(hour), First: 1, Sum: stretch}, Wrong},
		{"place-with-another-time-at-its-number", Log, placed(4*hour, hour), Shown{Start: at(4 * hour), Standing: at(2 * hour), First: 1, Sum: stretch}, Wrong},
		{"place-with-another-sum", Log, placed(4*hour, hour), Shown{Start: at(4 * hour), Standing: at(hour), First: 1, Sum: sumOf(2*hour, hour)}, Wrong},
		{"place-that-is-its-own-start", Log, same, Shown{Start: at(hour), Standing: at(hour), First: 1}, Right},
		{"place-that-is-its-own-start-at-another-time", Log, same, Shown{Start: at(2 * hour), Standing: at(2 * hour), First: 1}, Wrong},
		{"place-from-0", Log, fromZero, Shown{Standing: at(hour), First: 1, Sum: stretch}, Right},
		{"place-without-its-young-start", Log, placed(4*hour, hour), Shown{Standing: at(hour), First: noted - 1, Sum: stretch}, Wrong},
		{"place-without-its-old-start", Log, placed(72*hour, hour), Shown{Standing: at(hour), First: noted - 1, Sum: stretch}, Right},
		{"place-without-its-old-start-and-another-sum", Log, placed(72*hour, hour), Shown{Standing: at(hour), First: noted - 1, Sum: sumOf(2*hour, hour)}, Wrong},
		{"place-whose-stretch-has-ended-in-part", Log, placed(73*hour, hour), Shown{Standing: at(hour), First: noted, Sum: sumOf(hour)}, EndedByAge},
		{"place-that-has-ended", Log, placed(74*hour, 72*hour), Shown{First: noted + 1}, EndedByAge},
		{"place-in-an-empty-store", Log, placed(74*hour, 72*hour), Shown{}, Unknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.shown.At = now
			if got := Judge(c.store, c.note, c.shown); got != c.want {
				t.Fatalf("%s: the server shows %q, want %q", c.name, got, c.want)
			}
		})
	}
}

func TestTheSumTellsEachMessageOfItsStretch(t *testing.T) {
	const at = int64(1_767_225_600_123_000_000)
	of := func(messages ...[2]int64) (sum Sum) {
		for _, m := range messages {
			sum = sum.With(uint64(m[0]), m[1])
		}
		return sum
	}
	stretch := of([2]int64{7, at}, [2]int64{8, at + 5e6})
	if got := of().String(); got != "0000000000000000" {
		t.Errorf("the sum of no message is %s", got)
	}
	if got := of([2]int64{7, at + 999_999}, [2]int64{8, at + 5e6}); got != stretch {
		t.Errorf("a stored time with finer digits gives the sum %s, want %s", got, stretch)
	}
	for name, other := range map[string]Sum{
		"a message less":          of([2]int64{7, at}),
		"another time":            of([2]int64{7, at + 1e6}, [2]int64{8, at + 5e6}),
		"another number":          of([2]int64{7, at}, [2]int64{9, at + 5e6}),
		"its times the other way": of([2]int64{7, at + 5e6}, [2]int64{8, at}),
	} {
		if other == stretch {
			t.Errorf("a stretch with %s has the same sum %s", name, other)
		}
	}
}
