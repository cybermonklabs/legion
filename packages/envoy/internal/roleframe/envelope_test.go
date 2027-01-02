package roleframe

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func filledEnvelope(t *testing.T) (contracts.Envelope, []byte, map[string]json.RawMessage) {
	t.Helper()
	expires, kept, epoch := int64(1795191371980), int64(1795191371981), int64(7)
	item := contracts.Envelope{
		Format: 2, EventID: "event", Source: "agent", SourceEventID: "source-event", SourceSession: "ses_source", SourceDedupeKey: "source-key",
		Topic: "notifications.team.a", DedupeKey: "key", IssuedAt: 1795191371979, ExpiresAt: &expires, KeptAt: &kept, HolderEpoch: &epoch,
		MentionDedupeKeys: map[string]string{"ses_reader": "mention-key"}, Role: "INFRA.reviewer", PayloadSummary: "summary", PayloadRef: "ref",
		Payload: "text", TraceID: "trace", Sender: &contracts.EnvelopeSender{SessionID: "ses_source"}, InReplyTo: "earlier", Supersedes: "old",
		Urgency: "high", ExpectsReply: contracts.ExpectsReplyNone, GithubEvent: "push", GithubBody: "body",
		GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyBytes: 1, Event: "push"}, ControllerDelivery: contracts.ControllerDeliveryRoutine,
	}
	if err := json.Unmarshal([]byte("true"), &item.DispatchDeliberate); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	held := 0
	for i := range reflect.TypeFor[contracts.Envelope]().NumField() {
		if reflect.TypeFor[contracts.Envelope]().Field(i).Type.Size() > 0 {
			held++
		}
	}
	if len(fields) != held {
		t.Fatalf("UNKNOWN: the fixture writes %d of the envelope's %d fields, so it says nothing of the others: give each field a value", len(fields), held)
	}
	return item, data, fields
}

func withMember(data []byte, key string, value []byte) []byte {
	member := append([]byte(`,"`+key+`":`), value...)
	return append(append(append([]byte{}, data[:len(data)-1]...), member...), '}')
}

func TestEveryFieldOfTheEnvelopeCanStandOnce(t *testing.T) {
	t.Parallel()
	_, data, fields := filledEnvelope(t)
	if err := SingleEnvelopeFields(data); err != nil {
		t.Fatalf("an envelope as encoding/json writes it: %v, want no refusal", err)
	}
	if err := SingleEnvelopeFields(withMember(withMember(data, "note", []byte("1")), "Note", []byte("2"))); err != nil {
		t.Errorf("a doubled key that is no field: %v, want no refusal", err)
	}
	if err := SingleEnvelopeFields(append([]byte("\xef\xbb\xbf"), withMember(data, "Topic", fields["topic"])...)); !errors.Is(err, ErrAmbiguousKey) {
		t.Errorf("a doubled topic after a byte order mark: %v, want ErrAmbiguousKey", err)
	}
	if err := SingleEnvelopeFields(withMember(data, "__proto__", []byte("{}"))); !errors.Is(err, ErrPrototypeKey) {
		t.Errorf("a __proto__ key: %v, want ErrPrototypeKey", err)
	}
	for name, value := range fields {
		for _, key := range []string{name, strings.ToUpper(name), strings.ToUpper(name[:1]) + name[1:]} {
			if err := SingleEnvelopeFields(withMember(data, key, value)); !errors.Is(err, ErrAmbiguousKey) {
				t.Errorf("a %q key beside %q: %v, want ErrAmbiguousKey", key, name, err)
			}
		}
		if err := SingleEnvelopeFields(withMember([]byte(`{"note":1}`), strings.ToUpper(name), value)); !errors.Is(err, ErrAmbiguousKey) {
			t.Errorf("a %q key with no %q: %v, want ErrAmbiguousKey", strings.ToUpper(name), name, err)
		}
	}
}

func TestTheEnvelopeIsDecodedByItsExactKeys(t *testing.T) {
	t.Parallel()
	want, data, fields := filledEnvelope(t)
	if got, err := DecodeEnvelope(data); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("an envelope as encoding/json writes it reads as %+v, %v; want %+v", got, err, want)
	}
	for name, value := range fields {
		if got, err := DecodeEnvelope(withMember([]byte(`{"note":1}`), strings.ToUpper(name), value)); err != nil || !reflect.DeepEqual(got, contracts.Envelope{}) {
			t.Errorf("a %q key alone reads as %+v, %v; want an empty envelope", strings.ToUpper(name), got, err)
		}
	}
	for _, row := range []struct {
		name, data string
		want       contracts.Envelope
	}{
		{"a topic in another case after it", `{"topic":"a","Topic":"b"}`, contracts.Envelope{Topic: "a"}},
		{"the last of a repeated topic", `{"topic":"a","topic":"b"}`, contracts.Envelope{Topic: "b"}},
		{"a role repeated as null", `{"role":"a","role":null}`, contracts.Envelope{}},
		{"the last of a repeated map", `{"mention_dedupe_keys":{"a":"1"},"mention_dedupe_keys":{"b":"2"}}`, contracts.Envelope{MentionDedupeKeys: map[string]string{"b": "2"}}},
		{"a topic key written with an escape", `{"top\u0069c":"a"}`, contracts.Envelope{Topic: "a"}},
	} {
		if got, err := DecodeEnvelope([]byte(row.data)); err != nil || !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: %s reads as %+v, %v; want %+v", row.name, row.data, got, err, row.want)
		}
	}
}

func TestAnUnreadableEnvelopeIsRefusedAndKeepsWhatWasRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, data string
		want       contracts.Envelope
	}{
		{"a payload that is an object", `{"topic":"a","payload":{},"dedupe_key":"k"}`, contracts.Envelope{Topic: "a", DedupeKey: "k"}},
		{"a time that is text", `{"topic":"a","issued_at":"1"}`, contracts.Envelope{Topic: "a"}},
		{"a time that is no whole number", `{"topic":"a","issued_at":7316529480137.25}`, contracts.Envelope{Topic: "a"}},
		{"a character that no value begins with", "Ж", contracts.Envelope{}},
		{"a byte order mark", "\xef\xbb\xbf" + `{"topic":"a"}`, contracts.Envelope{}},
		{"text after the object", `{"topic":"a"}x`, contracts.Envelope{}},
		{"an invalid value under a key of no field", `{"topic":"a","note":nul}`, contracts.Envelope{}},
		{"an array", `["topic"]`, contracts.Envelope{}},
	} {
		if got, err := DecodeEnvelope([]byte(row.data)); err == nil || !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: %s reads as %+v, %v; want an error and %+v", row.name, row.data, got, err, row.want)
		} else if strings.Contains(err.Error(), "7316529480137.25") || strings.Contains(err.Error(), "Ж") {
			t.Errorf("%s: the error quotes the message: %v", row.name, err)
		}
	}
}
