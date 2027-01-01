package signkey

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	logID     = "log.loss"
	mailboxID = "mailboxes.loss"
	subject   = "notifications.envoy.issue.one"
	envelope  = `{"event_id":"e","source":"agent","source_event_id":"e","topic":"notifications.envoy.issue.one","dedupe_key":"e","issued_at":1,"payload_summary":"hello","trace_id":"t","sender":{"session_id":"ses_1"}}`
	noted     = 50
)

var (
	now      = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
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
	copied := func(kind, id string, body []byte) *Message {
		return &Message{Header: map[string][]string{native.HeaderKind: {kind}, native.HeaderMessageID: {id}}, Data: body, StoredAt: now.Add(-hour)}
	}
	digestOf := func(digest string, age time.Duration) native.FanoutSign {
		return native.FanoutSign{Store: logID, Seq: noted, PublicationDigest: digest, StoredAt: now.Add(-age).UnixNano()}
	}
	published, listed := digestOf(publicationDigest(t, "m1"), hour), digestOf("", hour)
	listed.WriteID = writeID
	old := digestOf(publicationDigest(t, "m1"), 100*hour)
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
		{"right-list-entry", Log, listed, Shown{Standing: onLog(listWriteHeader, writeID, hour)}, Right},
		{"another-list-entry", Log, listed, Shown{Standing: onLog(listWriteHeader, strings.Repeat("b", 32), hour)}, Wrong},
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
	} {
		t.Run(c.name, func(t *testing.T) {
			c.shown.At = now
			if got := Judge(c.store, c.note, c.shown); got != c.want {
				t.Fatalf("%s: the server shows %q, want %q", c.name, got, c.want)
			}
		})
	}
}
