package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// casFixture is an ID-less CAS record member writing count records on subject.
func casFixture(id, constructor, subject string) MixtureMember {
	return MixtureMember{
		ID: id, Class: "cas", Family: "notifications.envoy.>", Label: "observation",
		Constructor: constructor, Formula: "record body; no Nats-Msg-Id", Count: 3, Window: "longest",
		SubjectBytes: len(subject),
		Packet: MixturePacket{
			Envelope: "raw_record", IDForm: "none",
			SubjectTemplate: []MixtureSegment{{Kind: "literal", Value: subject}},
		},
	}
}

// The no-ID CAS chain: every record of a member lands on its one subject, each write expecting the
// sequence its predecessor took, with no Nats-Msg-Id, and the stored body is the producer's.
func TestNoIDCASChainStoresEveryRecordOnOneSubject(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	ctx := testwait.Context(t)
	r := &rig{cfg: Config{NATSURL: url}}
	records, err := r.newRecordWriter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(records.close)
	js, err := jetstream.New(testnats.Connect(t, url, nats.Name("natsmem-test-cas-chain")))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, topology.Stream)
	if err != nil {
		t.Fatal(err)
	}
	const writes = 4
	for _, member := range []MixtureMember{
		casFixture("cursor", "packages/envoy/internal/bus/nats.go::PublishCursorAt", bus.KeptRoleCursorSubject("synthetic")),
		casFixture("takeover", "packages/envoy/internal/bus/takeover.go::WriteTakeoverRecordAt", bus.TakeoverSubject("synthetic", "previous", "attempt")),
		casFixture("handover", "packages/envoy/internal/bus/takeover.go::WriteHandoverRecord", bus.HandoverSubject("synthetic", "previous", "successor")),
	} {
		subject := member.Packet.SubjectTemplate[0].Value
		var sequences []uint64
		for range writes {
			sequence, err := records.write(ctx, member, subject)
			if err != nil {
				t.Fatalf("%s: %v", member.ID, err)
			}
			sequences = append(sequences, sequence)
		}
		info, err := stream.Info(ctx, jetstream.WithSubjectFilter(subject))
		if err != nil {
			t.Fatal(err)
		}
		last, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil {
			t.Fatal(err)
		}
		if info.State.Subjects[subject] != writes || last.Sequence != sequences[writes-1] {
			t.Fatalf("%s: %d records on its subject, last at %d; want %d, last at %d", member.ID, info.State.Subjects[subject], last.Sequence, writes, sequences[writes-1])
		}
		for n, sequence := range sequences {
			stored, err := stream.GetMsg(ctx, sequence)
			if err != nil {
				t.Fatal(err)
			}
			_, want, err := casRecordValue(member, subject, uint64(n))
			if err != nil {
				t.Fatal(err)
			}
			if stored.Subject != subject || stored.Header.Get(jetstream.MsgIDHeader) != "" || !bytes.Equal(stored.Data, want) {
				t.Fatalf("%s write %d: subject %s, Nats-Msg-Id %q, body %s; want no ID and %s", member.ID, n, stored.Subject, stored.Header.Get(jetstream.MsgIDHeader), stored.Data, want)
			}
		}
		if member.ID == "handover" && bytes.Contains(last.Data, []byte(`"synthetic"`)) {
			t.Fatalf("handover body names its role: %s", last.Data)
		}
	}
}

// A write whose expectation is not its subject's last sequence is refused and stores nothing.
func TestCASRecordWithAWrongExpectationIsRefused(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	ctx := testwait.Context(t)
	r := &rig{cfg: Config{NATSURL: url}}
	records, err := r.newRecordWriter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(records.close)
	js, err := jetstream.New(testnats.Connect(t, url, nats.Name("natsmem-test-cas-refusal")))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, topology.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		member MixtureMember
		moved  error
	}{
		{casFixture("cursor", "packages/envoy/internal/bus/nats.go::PublishCursorAt", bus.KeptRoleCursorSubject("refused")), bus.ErrCursorMoved},
		{casFixture("takeover", "packages/envoy/internal/bus/takeover.go::WriteTakeoverRecordAt", bus.TakeoverSubject("refused", "previous", "attempt")), bus.ErrTakeoverRecordMoved},
	} {
		subject := row.member.Packet.SubjectTemplate[0].Value
		first, err := records.write(ctx, row.member, subject)
		if err != nil {
			t.Fatal(err)
		}
		records.last[subject] = first + 7
		if _, err := records.write(ctx, row.member, subject); !errors.Is(err, row.moved) {
			t.Fatalf("%s: a write expecting %d returned %v, want %v", row.member.ID, first+7, err, row.moved)
		}
		info, err := stream.Info(ctx, jetstream.WithSubjectFilter(subject))
		if err != nil {
			t.Fatal(err)
		}
		if info.State.Subjects[subject] != 1 {
			t.Fatalf("%s: the refused write left %d records on the subject, want 1", row.member.ID, info.State.Subjects[subject])
		}
	}
}

func TestMixtureEchoesProvenanceAndRefusesOtherFields(t *testing.T) {
	t.Parallel()
	input := mixtureFixture()
	input.Provenance = json.RawMessage(`{"class_table":[{"class":"agent","messages":4}],"source":"synthetic"}`)
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseMixture(data)
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(MixtureResult{Input: parsed})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(result, []byte(`"provenance":{"class_table":[{"class":"agent","messages":4}],"source":"synthetic"}`)) {
		t.Fatalf("result does not echo the provenance: %s", result)
	}
	for _, bad := range []string{
		strings.Replace(string(data), `"provenance":{`, `"diagnostics":{},"provenance":{`, 1),
		strings.Replace(string(data), `"provenance":{"class_table":[{"class":"agent","messages":4}],"source":"synthetic"}`, `"provenance":[1]`, 1),
	} {
		if _, err := parseMixture([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestMixtureRefusesSharedOrForeignCASSubjects(t *testing.T) {
	t.Parallel()
	cursor := func(window, role string) MixtureMember {
		member := casFixture("cursor-"+window, "packages/envoy/internal/bus/nats.go::PublishCursorAt", bus.KeptRoleCursorSubject(role))
		member.Window = window
		return member
	}
	parse := func(input MixtureInput) error {
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		_, err = parseMixture(data)
		return err
	}
	distinct := mixtureFixture()
	distinct.Members = append(distinct.Members, cursor("longest", "w1role"), cursor("mixture", "w2role"))
	if err := parse(distinct); err != nil {
		t.Fatal(err)
	}
	shared := mixtureFixture()
	shared.Members = append(shared.Members, cursor("longest", "samerole"), cursor("mixture", "samerole"))
	if err := parse(shared); err == nil || !strings.Contains(err.Error(), "distinct subjects") {
		t.Fatalf("accepted one CAS subject in both windows: %v", err)
	}
	unequal := mixtureFixture()
	unequal.Members = append(unequal.Members, cursor("longest", "w1role"))
	if err := parse(unequal); err == nil || !strings.Contains(err.Error(), "same complete message count") {
		t.Fatalf("accepted windows of different message counts: %v", err)
	}
	foreign := mixtureFixture()
	subject := bus.TakeoverSubject("foreign", "previous", "attempt")
	foreign.Members[0].Packet.SubjectTemplate = []MixtureSegment{{Kind: "literal", Value: subject}}
	foreign.Members[0].SubjectBytes = len(subject)
	foreign.Members[0].IDBytes = len("publish.") + 12 + 1 + len(subject)
	if err := parse(foreign); err == nil || !strings.Contains(err.Error(), "CAS record lane") {
		t.Fatalf("accepted an ID-bearing member on a takeover lane: %v", err)
	}
}
