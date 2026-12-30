package route

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func refID(tag string, fields ...any) string {
	h := sha256.New()
	number := func(n uint64) { h.Write(binary.BigEndian.AppendUint64(nil, n)) }
	bytes := func(b []byte) {
		number(uint64(len(b)))
		h.Write(b)
	}
	bytes([]byte(tag))
	for _, field := range fields {
		switch v := field.(type) {
		case string:
			bytes([]byte(v))
		case []byte:
			bytes(v)
		case uint64:
			number(v)
		default:
			panic("refID: a field is neither text, bytes nor a number")
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func isLowerHex64(id string) bool {
	if len(id) != 64 {
		return false
	}
	for i := range len(id) {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

const (
	idSubject = "notifications.team.alpha"
	idSender  = "ses_sender"
)

var idStoredAt = start.UnixNano()

func idMessage(logID string, seq uint64, data []byte, msgID string) Message {
	m := Message{LogID: logID, Seq: seq, StoredAt: idStoredAt, Subject: idSubject, Header: map[string][]string{}, Data: data}
	if msgID != "" {
		m.Header["Nats-Msg-Id"] = []string{msgID}
	}
	return m
}

func stated() []byte {
	return envelope(idSubject, "sender", map[string]string{"session_id": idSender})
}

func idOf(t *testing.T, m Message, eventID string) string {
	t.Helper()
	id, _, err := messageID(m, eventID)
	if err != nil {
		t.Fatalf("messageID(%s at %d): %v", m.Subject, m.Seq, err)
	}
	return id
}

func writtenUnder(tag string, texts ...string) string {
	w := newIDWriter(tag)
	for _, text := range texts {
		w.text(text)
	}
	return w.sum()
}

func twoCopiesOfOneMessage(t *testing.T) (string, string) {
	t.Helper()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	w.list("ses_b", subject)
	w.vis.answers["ses_b"], w.vis.cut["ses_b"] = Cut, envelope(subject)
	v := w.apply(w.message(subject, paddedTo(t, subject, maxFinishedBody+1)))
	if len(v.Copies) != 2 || v.Copies[0].Kind != KindTooLarge || v.Copies[1].Kind != KindMessage {
		t.Fatalf("copies %+v, want a too_large word for ses_a and a cut message for ses_b", v.Copies)
	}
	return v.Copies[0].MessageID, v.Copies[1].MessageID
}

func brokenChainGap(t *testing.T) Copy {
	t.Helper()
	w := newWorld(t)
	w.list("ses_a")
	v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteBefore: "write-lost", Change: 3})
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindGap {
		t.Fatalf("copies %+v, want one gap", v.Copies)
	}
	return v.Copies[0]
}

func removedWord(t *testing.T, logID string, shift uint64, later time.Duration) Copy {
	t.Helper()
	w := newWorld(t)
	w.logID, w.seq, w.at = logID, w.seq+shift, w.at+int64(later)
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Projects: []string{"ACME", "BETA"}})
	v := w.entry(entryText{Session: "ses_a", Kind: EntryList, Projects: []string{"ACME"}, WriteID: "write-removing"})
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindProjectRemoved {
		t.Fatalf("copies %+v, want one project_removed word", v.Copies)
	}
	return v.Copies[0]
}

func TestMessageIDs(t *testing.T) {
	t.Parallel()
	data := envelope(idSubject)
	sum := sha256.Sum256(data)
	gap := native.FanoutGap{Reason: native.FanoutGapListChainBroken, Since: 1798000000000}
	lost := native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: 500, Since: 1798000000000}
	with := func(g native.FanoutGap, change func(*native.FanoutGap)) native.FanoutGap {
		change(&g)
		return g
	}
	for _, row := range []struct {
		name string
		a, b func(t *testing.T) string
		same bool
	}{
		{"a native message takes its publication digest",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, stated(), "msg-1"), "evt-1") },
			func(t *testing.T) string {
				digest, err := native.ComputePublicationDigest(idSender, native.MsgIDPublicationID("msg-1"), idSubject)
				if err != nil {
					t.Fatal(err)
				}
				return digest.String()
			}, true},
		{"a Nats-Msg-Id with no stated sender takes the message rule over the subject and event id",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, data, "msg-1"), "evt-1") },
			func(*testing.T) string { return refID("envoy-message-id-v1", idSubject, "evt-1") }, true},
		{"a stated sender with no Nats-Msg-Id takes the message rule",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, stated(), ""), "evt-1") },
			func(*testing.T) string { return refID("envoy-message-id-v1", idSubject, "evt-1") }, true},
		{"a message with no event id takes its subject, stored time and stored bytes",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, data, ""), "") },
			func(*testing.T) string { return refID("envoy-message-id-v1", idSubject, uint64(idStoredAt), sum[:]) }, true},
		{"a gap",
			func(*testing.T) string { return gapID("ses_a", gap, "log-a", 3) },
			func(*testing.T) string {
				return refID("envoy-marker-id-v1", "gap", "ses_a", "list_chain_broken", uint64(1798000000000), "log-a", uint64(3))
			}, true},
		{"a gap with its last lost number",
			func(*testing.T) string { return gapID("ses_a", lost, "log-a", 3) },
			func(*testing.T) string {
				return refID("envoy-marker-id-v1", "gap", "ses_a", "list_chain_broken", uint64(1798000000000), "log-a", uint64(3), uint64(500))
			}, true},
		{"route's gap where a list's chain broke",
			func(t *testing.T) string { return brokenChainGap(t).MessageID },
			func(*testing.T) string {
				at := uint64((start.UnixNano() + 2*int64(time.Second)) / 1e6)
				return refID("envoy-marker-id-v1", "gap", "ses_a", "list_chain_broken", at, "log-a", uint64(3))
			}, true},
		{"a project_removed word",
			func(*testing.T) string { return projectRemovedID("ses_a", "ACME", "write-7") },
			func(*testing.T) string {
				return refID("envoy-marker-id-v1", "project_removed", "ses_a", "ACME", "write-7")
			}, true},
		{"route's project_removed word, from its entry's write id alone",
			func(t *testing.T) string { return removedWord(t, "log-b", 100, time.Hour).MessageID },
			func(*testing.T) string {
				return refID("envoy-marker-id-v1", "project_removed", "ses_a", "BETA", "write-removing")
			}, true},

		{"two copies of one message, of two kinds, give one id",
			func(t *testing.T) string { a, _ := twoCopiesOfOneMessage(t); return a },
			func(t *testing.T) string { _, b := twoCopiesOfOneMessage(t); return b }, true},

		{"a native message after a restore of the log",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, stated(), "msg-1"), "evt-1") },
			func(t *testing.T) string { return idOf(t, idMessage("log-b", 9, stated(), "msg-1"), "evt-1") }, true},
		{"a message with an event id after a restore of the log",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, data, ""), "evt-1") },
			func(t *testing.T) string { return idOf(t, idMessage("log-b", 9, data, ""), "evt-1") }, true},
		{"a message with no event id after a restore of the log",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, data, ""), "") },
			func(t *testing.T) string { return idOf(t, idMessage("log-b", 9, data, ""), "") }, true},
		{"a stated sender with no Nats-Msg-Id after a restore of the log",
			func(t *testing.T) string { return idOf(t, idMessage("log-a", 5, stated(), ""), "evt-1") },
			func(t *testing.T) string { return idOf(t, idMessage("log-b", 9, stated(), ""), "evt-1") }, true},

		{"a text moved across the subject's end gives another id",
			func(t *testing.T) string {
				m := idMessage("log-a", 5, data, "")
				m.Subject = "notifications.team.ab"
				return idOf(t, m, "c")
			},
			func(t *testing.T) string {
				m := idMessage("log-a", 5, data, "")
				m.Subject = "notifications.team.a"
				return idOf(t, m, "bc")
			}, false},
		{"a text moved across the session's end gives another word's id",
			func(*testing.T) string { return projectRemovedID("ses_a", "BC", "write-7") },
			func(*testing.T) string { return projectRemovedID("ses_aB", "C", "write-7") }, false},

		{"the message rule and the marker rule give two ids for equal fields",
			func(*testing.T) string { return writtenUnder(messageIDTag, "gap", "ses_a") },
			func(*testing.T) string { return writtenUnder(markerIDTag, "gap", "ses_a") }, false},
		{"a project_removed word and a gap give two ids for equal inputs",
			func(*testing.T) string { return projectRemovedID("ses_a", "ACME", "log-a") },
			func(*testing.T) string { return gapID("ses_a", native.FanoutGap{Reason: "ACME"}, "log-a", 0) }, false},

		{"a gap written again gets the same id",
			func(t *testing.T) string { return brokenChainGap(t).MessageID },
			func(t *testing.T) string { return brokenChainGap(t).MessageID }, true},
		{"two sessions' gaps",
			func(*testing.T) string { return gapID("ses_a", gap, "log-a", 3) },
			func(*testing.T) string { return gapID("ses_b", gap, "log-a", 3) }, false},
		{"two reasons",
			func(*testing.T) string { return gapID("ses_a", gap, "log-a", 3) },
			func(*testing.T) string {
				return gapID("ses_a", with(gap, func(g *native.FanoutGap) { g.Reason = native.FanoutGapBeforeFirstCopy }), "log-a", 3)
			}, false},
		{"two since values",
			func(*testing.T) string { return gapID("ses_a", gap, "log-a", 3) },
			func(*testing.T) string {
				return gapID("ses_a", with(gap, func(g *native.FanoutGap) { g.Since++ }), "log-a", 3)
			}, false},
		{"one last lost number under two log identities",
			func(*testing.T) string { return gapID("ses_a", lost, "log-a", 3) },
			func(*testing.T) string { return gapID("ses_a", lost, "log-b", 3) }, false},
		{"two stays",
			func(*testing.T) string { return gapID("ses_a", gap, "log-a", 3) },
			func(*testing.T) string { return gapID("ses_a", gap, "log-a", 4) }, false},
		{"a last lost number present and absent",
			func(*testing.T) string { return gapID("ses_a", lost, "log-a", 3) },
			func(*testing.T) string {
				return gapID("ses_a", with(lost, func(g *native.FanoutGap) { g.LastLostLogSeq = 0 }), "log-a", 3)
			}, false},

		{"a project_removed word written back under a new log identity, number and time",
			func(t *testing.T) string { return removedWord(t, "log-a", 0, 0).MessageID },
			func(t *testing.T) string { return removedWord(t, "log-b", 100, time.Hour).MessageID }, true},
		{"two sessions' words",
			func(*testing.T) string { return projectRemovedID("ses_a", "ACME", "write-7") },
			func(*testing.T) string { return projectRemovedID("ses_b", "ACME", "write-7") }, false},
		{"two projects",
			func(*testing.T) string { return projectRemovedID("ses_a", "ACME", "write-7") },
			func(*testing.T) string { return projectRemovedID("ses_a", "BETA", "write-7") }, false},
		{"two removing entries",
			func(*testing.T) string { return projectRemovedID("ses_a", "ACME", "write-7") },
			func(*testing.T) string { return projectRemovedID("ses_a", "ACME", "write-8") }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a, b := row.a(t), row.b(t)
			for _, id := range []string{a, b} {
				if !isLowerHex64(id) {
					t.Errorf("message id vector %q: id is not 64 lowercase hex characters: %q", row.name, id)
				}
			}
			if (a == b) != row.same {
				t.Errorf("message id vector %q: ids equal %t, want %t (got %s and %s)", row.name, a == b, row.same, a, b)
			}
		})
	}
}
