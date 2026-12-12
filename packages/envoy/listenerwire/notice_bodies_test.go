package listenerwire_test

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestARoleLaneExceptionKeepsItsReadStateBesideItsReasonAndItsPayloadWhole decodes and encodes back the bodies internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (os.ReadFile, ../../contracts/fixtures/role-notices)

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// roundTrip decodes raw into a T, every field of raw declared on T, and fails unless T encodes
// back to raw byte for byte: a carrier that drops a field, closes its values or merges a present
// value into an absent one encodes other bytes.
func roundTrip[T any](t *testing.T, name, raw string) T {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var value T
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%s does not decode: %v", name, err)
	}
	again, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("%s does not encode: %v", name, err)
	}
	if string(again) != raw {
		t.Errorf("%s encodes back as\n%s\nwant\n%s", name, again, raw)
	}
	return value
}

// presence is an optional string as a failure names it: absent, or its value quoted.
func presence(value *string) string {
	if value == nil {
		return "absent"
	}
	return strconv.Quote(*value)
}

// An envelope's read_state is optional and open: an absent field decodes as none and stays
// absent, and every present value - unknown, a value no reader knows and the empty string -
// decodes verbatim and stays present, so the envelope encodes back to the bytes it came as.
func TestAnEnvelopeKeepsItsReadStateAsItCame(t *testing.T) {
	t.Parallel()
	const id = "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000041:3c9e1f0a7b2d4e86"
	envelope := func(readState string) string {
		return `{"event_id":"` + id + `","source":"envoy","source_event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21041",` +
			`"topic":"notifications.agent.INFRA.ses_sender","dedupe_key":"` + id + `","issued_at":1795251641000,` +
			readState + `"payload_summary":"Envoy dropped a message that you published to role legion-infra-infra-12-architect.",` +
			`"trace_id":"trace-role-notice"}`
	}
	for _, form := range []struct {
		name, field string
		want        *string
	}{
		{"absent", "", nil},
		{"unknown", `"read_state":"unknown",`, new("unknown")},
		{"unfamiliar", `"read_state":"some-future-state",`, new("some-future-state")},
		{"empty", `"read_state":"",`, new("")},
	} {
		got := roundTrip[listenerwire.Envelope](t, "the envelope whose read state is "+form.name, envelope(form.field))
		if (got.ReadState == nil) != (form.want == nil) || (got.ReadState != nil && *got.ReadState != *form.want) {
			t.Errorf("the envelope whose read state is %s decodes read state %s, want %s", form.name, presence(got.ReadState), presence(form.want))
		}
		if err := got.Validate(); err != nil {
			t.Errorf("the envelope whose read state is %s is refused: %v", form.name, err)
		}
	}
}

// Each body of daemon.json, which internal/bus's producer writes (bus.KeptDaemonNotice, this
// package's RoleLaneException), decodes with every field declared and encodes back byte for byte.
// Its read state sits beside its reason and keeps presence and value - absent, unknown, a value
// no reader knows and the empty string - and its payload is the original notice's text whole,
// with no read state or reason of the report inside it.
//
// It fails if RoleLaneException writes an absent read state back (a tag without omitempty
// encodes it as null), merges the empty read state into none, or drops a field the producer
// writes.
func TestARoleLaneExceptionKeepsItsReadStateBesideItsReasonAndItsPayloadWhole(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../contracts/fixtures/role-notices/daemon.json")
	if err != nil {
		t.Fatalf("read the producer's daemon notices: %v", err)
	}
	var fixture struct {
		Cases []struct {
			Name string `json:"name"`
			Body string `json:"body"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the producer's daemon notices: %v", err)
	}
	forms := map[string]int{}
	for _, c := range fixture.Cases {
		got := roundTrip[listenerwire.RoleLaneException](t, c.Name, c.Body)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.Body), &fields); err != nil {
			t.Fatalf("%s is no JSON object: %v", c.Name, err)
		}
		if _, present := fields["reason"]; !present || got.Reason == "" {
			t.Errorf("%s names no reason", c.Name)
		}
		rawState, present := fields["read_state"]
		if present != (got.ReadState != nil) {
			t.Errorf("%s carries read_state: %v, and decodes read state %s", c.Name, present, presence(got.ReadState))
		}
		if present {
			var value string
			if err := json.Unmarshal(rawState, &value); err != nil || value != *got.ReadState {
				t.Errorf("%s carries read_state %s and decodes %s", c.Name, rawState, presence(got.ReadState))
			}
		}
		var payload string
		if err := json.Unmarshal(fields["payload"], &payload); err != nil || payload != got.Payload {
			t.Errorf("%s carries payload %s and decodes %q", c.Name, fields["payload"], got.Payload)
		}
		var original map[string]json.RawMessage
		if err := json.Unmarshal([]byte(got.Payload), &original); err != nil {
			t.Errorf("%s's payload %q is no whole notice: %v", c.Name, got.Payload, err)
		}
		for _, field := range []string{"read_state", "reason"} {
			if _, inside := original[field]; inside {
				t.Errorf("%s carries %s inside its original payload %q", c.Name, field, got.Payload)
			}
		}
		switch {
		case got.ReadState == nil:
			forms["absent"]++
		case *got.ReadState == "":
			forms["empty"]++
		case *got.ReadState == "unknown":
			forms["unknown"]++
		default:
			forms["unfamiliar"]++
		}
	}
	for _, form := range []string{"absent", "unknown", "unfamiliar", "empty"} {
		if forms[form] == 0 {
			t.Errorf("daemon.json holds no notice whose read state is %s", form)
		}
	}
}

// Each carrier of a holder epoch - the envelope, the 200 of a live holder and the 404 of a lapsed
// one - keeps the holder generation beside it as it came: the pair, the pair at generation 0, the
// epoch alone that a claim before leases carries, and neither. An absent generation decodes as
// none, which a reader that interprets an epoch reads as 0, and stays absent.
func TestEachEpochCarrierKeepsTheHolderGenerationBesideItsEpoch(t *testing.T) {
	t.Parallel()
	const epoch = `"holder_epoch":1794992400000000,`
	forms := []struct {
		name, fields string
		generation   *uint64
	}{
		{"the pair", epoch + `"holder_generation":3,`, new(uint64(3))},
		{"the pair at generation 0", epoch + `"holder_generation":0,`, new(uint64(0))},
		{"the epoch alone", epoch, nil},
		{"neither", "", nil},
	}
	for _, form := range forms {
		envelope := roundTrip[listenerwire.Envelope](t, "the envelope carrying "+form.name,
			`{"event_id":"evt-epoch","source":"agent","source_event_id":"src-epoch","topic":"notifications.agent.INFRA.ses_holder",`+
				`"dedupe_key":"agent.ses_holder.0123456789abcdef0123456789abcdef","issued_at":1794992400000,`+form.fields+
				`"payload_summary":"Review the plan","trace_id":"trace-epoch"}`)
		requireGeneration(t, "the envelope carrying "+form.name, int64Generation(envelope.HolderGeneration), form.generation)

		holder := roundTrip[listenerwire.RoleHolder](t, "the live holder carrying "+form.name,
			`{"capabilities":[],"claim_revision":7,"claimed_at":1794992400000,"dir":"/work","holder":"ses_holder",`+form.fields+
				`"holder_state":"live","host":"host-a","last_seen":1794992460000,"machine_id":"machine-a","role":"legion-infra-infra-12-architect","title":"Architect"}`)
		requireGeneration(t, "the live holder carrying "+form.name, holder.HolderGeneration, form.generation)

		refusal := roundTrip[listenerwire.RoleRefusal](t, "the lapsed holder carrying "+form.name,
			`{"error":"role legion-infra-infra-12-architect has no live holder","reason":"holder_lapsed","holder":"ses_holder",`+form.fields+
				`"holder_state":"unresponsive","claim_revision":7,"claimed_at":1794992400000,"last_seen":1794992460000,"claim_released":false}`)
		requireGeneration(t, "the lapsed holder carrying "+form.name, refusal.HolderGeneration, form.generation)
	}
}

// int64Generation is an envelope's holder generation as the listener's answers carry one.
func int64Generation(generation *int64) *uint64 {
	if generation == nil {
		return nil
	}
	return new(uint64(*generation))
}

// requireGeneration fails unless got is want: both absent, or both present with one value.
func requireGeneration(t *testing.T, name string, got, want *uint64) {
	t.Helper()
	if (got == nil) != (want == nil) || (got != nil && *got != *want) {
		t.Errorf("%s decodes holder generation %v, want %v", name, generationText(got), generationText(want))
	}
}

// generationText is a holder generation as a failure names it.
func generationText(generation *uint64) string {
	if generation == nil {
		return "absent"
	}
	return strconv.FormatUint(*generation, 10)
}
