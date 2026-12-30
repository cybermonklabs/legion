package fanouttest

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestDayMessageKeepsDecodableEnvelopesAtTheirStoredSizes(t *testing.T) {
	pad := bytes.Repeat([]byte{'x'}, 2048)
	for _, size := range []int{396, 900, 1389} {
		m := ReplayMessage{Seq: 34124275, Time: stageDay, Subject: "notifications.legion.wake", Source: "envoy", DataBytes: size}
		msg, grown, err := dayMessage(m, nil, pad)
		if err != nil {
			t.Fatal(err)
		}
		if grown || len(msg.Data) != size || msg.Subject != m.Subject {
			t.Fatalf("message at %d bytes: size %d, grown %t, subject %s", size, len(msg.Data), grown, msg.Subject)
		}
		envelope, err := listenerwire.DecodeEnvelope(msg.Data)
		if err != nil {
			t.Fatalf("message at %d bytes does not decode: %v", size, err)
		}
		if envelope.Source != "envoy" || envelope.Topic != m.Subject || strings.TrimSpace(envelope.PayloadSummary) == "" {
			t.Fatalf("decoded envelope: %+v", envelope)
		}
	}
}

func TestDayMessageLeavesNonEnvelopesUnreadableAtTheirStoredSizes(t *testing.T) {
	m := ReplayMessage{Seq: 34124731, Time: stageDay, Subject: "notifications.envoy.kept.cursor.session", DataBytes: 37}
	msg, grown, err := dayMessage(m, nil, bytes.Repeat([]byte{'x'}, 2048))
	if err != nil {
		t.Fatal(err)
	}
	if grown || len(msg.Data) != 37 {
		t.Fatalf("non-envelope: %d bytes, grown %t; want 37 bytes, not grown", len(msg.Data), grown)
	}
	if _, err := listenerwire.DecodeEnvelope(msg.Data); err == nil {
		t.Fatal("a stored non-envelope became readable")
	}
}

func TestDayMessageRoutesTheStoredEnvelopeToItsListedSession(t *testing.T) {
	m := ReplayMessage{Seq: 100, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 900}
	pad := bytes.Repeat([]byte{'x'}, 2048)
	if _, _, err := dayMessage(ReplayMessage{Seq: 99, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 396}, nil, pad); err != nil {
		t.Fatal(err)
	}
	msg, _, err := dayMessage(m, nil, pad)
	if err != nil {
		t.Fatal(err)
	}
	st := route.New(FixtureLists{}, FixtureVisibility{})
	st.Load([]route.ListEntry{{Session: "a", Kind: route.EntryList, Topics: []string{watched}, Rights: FixtureRights(FixtureContext("a")), Change: 1, Seq: 1}})
	v, err := st.Apply(route.Message{LogID: strings.Repeat("a", 32), Seq: 2, StoredAt: stageDay.UnixNano(), Subject: msg.Subject, Header: msg.Header, Data: msg.Data})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Copies) != 1 || len(v.Dropped) != 0 || v.Copies[0].Session != "a" || v.Copies[0].Kind != native.SessionMailCopyKindMessage {
		t.Fatalf("route verdict: %+v; want a's message copy without a drop", v)
	}
}

func TestDayMessageRefusesAnEnvelopeThatCannotFitItsStoredSize(t *testing.T) {
	m := ReplayMessage{Seq: 100, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 1}
	_, _, err := dayMessage(m, nil, bytes.Repeat([]byte{'x'}, 1024))
	if err == nil || !strings.Contains(err.Error(), "stored size 1") {
		t.Fatalf("an envelope at one byte: %v; want a stored-size refusal", err)
	}
}

func TestDayMessageRefusesAnUnknownStoredHeader(t *testing.T) {
	m := ReplayMessage{Seq: 100, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 900, HeaderNames: []string{"Unexpected"}}
	_, _, err := dayMessage(m, nil, bytes.Repeat([]byte{'x'}, 1024))
	if err == nil || !strings.Contains(err.Error(), "header Unexpected") {
		t.Fatalf("an unknown stored header: %v; want its name in the refusal", err)
	}
}
