//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type senderVector struct {
	Name, Body, Sender string
	With               map[string]string
	Splice             *struct {
		At    string
		Bytes []byte
	}
	Nest *struct {
		At    string
		Depth int
	}
}

func (row senderVector) body(base [][2]string) []byte {
	text := row.Body
	if row.With != nil {
		members := make([]string, 0, len(base)+len(row.With))
		for _, member := range base {
			value, replaced := row.With[member[0]]
			if !replaced {
				value = member[1]
			}
			members = append(members, `"`+member[0]+`":`+value)
		}
		for _, key := range slices.Sorted(maps.Keys(row.With)) {
			if !slices.ContainsFunc(base, func(member [2]string) bool { return member[0] == key }) {
				members = append(members, `"`+key+`":`+row.With[key])
			}
		}
		text = "{" + strings.Join(members, ",") + "}"
	}
	if row.Nest != nil {
		text = strings.Replace(text, row.Nest.At, strings.Repeat("[", row.Nest.Depth)+strings.Repeat("]", row.Nest.Depth), 1)
	}
	if row.Splice != nil {
		return bytes.Replace([]byte(text), []byte(row.Splice.At), row.Splice.Bytes, 1)
	}
	return []byte(text)
}

type envelopeVectors struct {
	Formats []struct {
		Name, Body, Status string
		Format             float64
	}
	SenderBase     [][2]string `json:"sender_base"`
	Senders        []senderVector
	OriginalCopies []struct {
		senderVector
		Carried map[string]string
		Status  string
	} `json:"original_copies"`
	RefusedIDs []struct {
		Name               string
		Bytes              []byte
		Sender             string
		SourceStreamID     string `json:"source_stream_id"`
		SourceSeq          string `json:"source_seq"`
		DestinationSubject string `json:"destination_subject"`
		Digest             string
	} `json:"refused_ids"`
}

func TestEnvelopeFormatVectors(t *testing.T) {
	var vectors envelopeVectors
	readVectors(t, "envelope", &vectors)
	for _, row := range vectors.Formats {
		t.Run(row.Name, func(t *testing.T) {
			item, err := listenerwire.DecodeEnvelope([]byte(row.Body))
			var unsupported *listenerwire.UnsupportedEnvelopeFormatError
			higher := errors.As(err, &unsupported)
			switch row.Status {
			case "supported":
				if err != nil || float64(item.Format) != row.Format {
					t.Fatalf("DecodeEnvelope = %v, %v; want format %v", item.Format, err, row.Format)
				}
			case "unsupported":
				if !higher || unsupported.Format != row.Format {
					t.Fatalf("DecodeEnvelope error = %v; want unsupported format %v", err, row.Format)
				}
			default:
				if err == nil || higher {
					t.Fatalf("DecodeEnvelope error = %v; want malformed", err)
				}
			}
		})
	}
	t.Run("typed format survives JSON decoding and encoding", func(t *testing.T) {
		var item listenerwire.Envelope
		if err := json.Unmarshal([]byte(`{"format":2,"FORMAT":0}`), &item); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["format"]) != "2" {
			t.Fatalf("encoded format = %s; want 2", fields["format"])
		}
		if raw, present := fields["FORMAT"]; present {
			t.Fatalf("encoded unknown FORMAT = %s; want it omitted", raw)
		}
	})
	t.Run("a body with no format validates as today: white space is no event_id", func(t *testing.T) {
		body := `{"event_id":"\t\n","source":"agent","source_event_id":"source","topic":"notifications.agent.INFRA.ses_b","dedupe_key":"dedupe","issued_at":1,"payload_summary":"message","trace_id":"trace"}`
		if item, err := listenerwire.DecodeEnvelope([]byte(body)); err == nil {
			t.Fatalf("DecodeEnvelope = %+v; want an event_id of white space refused", item)
		}
	})
}

func TestStatedSenderVectors(t *testing.T) {
	var vectors envelopeVectors
	readVectors(t, "envelope", &vectors)
	for _, row := range vectors.Senders {
		t.Run(row.Name, func(t *testing.T) {
			if got := native.StatedSender(row.body(vectors.SenderBase)); got != row.Sender {
				t.Fatalf("StatedSender = %q; want %q", got, row.Sender)
			}
		})
	}
}

func TestOriginalCopyVectors(t *testing.T) {
	var vectors envelopeVectors
	readVectors(t, "envelope", &vectors)
	atLeast(t, "original copies", len(vectors.OriginalCopies), 1)
	for _, row := range vectors.OriginalCopies {
		t.Run(row.Name, func(t *testing.T) {
			body := row.body(vectors.SenderBase)
			item, err := listenerwire.DecodeEnvelope(body)
			var typed listenerwire.Envelope
			typedErr := json.Unmarshal(body, &typed)
			if typedErr == nil {
				typedErr = typed.Validate()
			}
			sender := native.StatedSender(body)
			if row.Status != "supported" {
				if err == nil {
					t.Errorf("DecodeEnvelope took %s", body)
				}
				if typedErr == nil {
					t.Errorf("encoding/json and Validate took %s", body)
				}
				if sender != "" {
					t.Errorf("StatedSender = %q of %s; want none", sender, body)
				}
				return
			}
			if err != nil || typedErr != nil || sender != "ses_a" {
				t.Fatalf("DecodeEnvelope error = %v, encoding/json and Validate error = %v, StatedSender = %q; want a supported envelope from ses_a", err, typedErr, sender)
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if row.Carried != nil {
				row.With = row.Carried
			}
			var got, want map[string]any
			if err := errors.Join(json.Unmarshal(encoded, &got), json.Unmarshal(row.body(vectors.SenderBase), &want)); err != nil {
				t.Fatal(err)
			}
			want["format"] = 1.0
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("re-encoded envelope = %v; want %v", got, want)
			}
		})
	}
}

func TestTypedOriginalCopyIsHeldToTheNativeForms(t *testing.T) {
	for _, row := range []struct {
		name, streamID string
		sequence       int64
		valid          bool
	}{
		{"absent", "", 0, true},
		{"first sequence", "original", 1, true},
		{"largest sequence", "original", 1<<53 - 1, true},
		{"no stream identity", "", 1, false},
		{"stream identity with a slash", "original/stream", 1, false},
		{"no sequence", "original", 0, false},
		{"negative sequence", "original", -1, false},
		{"sequence one past the largest", "original", 1 << 53, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := listenerwire.Envelope{
				EventID: "event", Source: "envoy", SourceEventID: "source", Topic: "notifications.agent.INFRA.ses_b", DedupeKey: "dedupe",
				IssuedAt: 1, PayloadSummary: "message", TraceID: "trace",
				OriginalCopy: listenerwire.EnvelopeOriginalCopy{StreamID: row.streamID, Sequence: row.sequence},
			}
			if err := item.Validate(); (err == nil) != row.valid {
				t.Fatalf("Validate = %v; want it valid: %v", err, row.valid)
			}
		})
	}
}

func TestRefusedMsgIDVectors(t *testing.T) {
	var vectors envelopeVectors
	readVectors(t, "envelope", &vectors)
	for _, row := range vectors.RefusedIDs {
		t.Run(row.Name, func(t *testing.T) {
			if got, err := native.ComputePublicationDigest(row.Sender, native.MsgIDPublicationID(string(row.Bytes)), row.DestinationSubject); err == nil {
				t.Fatalf("invalid UTF-8 message id gave digest %s", got)
			}
			selected, refused := native.SourcePublicationID(string(row.Bytes), row.SourceStreamID, 1203)
			if !refused || selected.Kind != native.PublicationIDKindPosition || selected.Text != row.SourceStreamID+":"+row.SourceSeq {
				t.Fatalf("SourcePublicationID = %+v, %v; want refused id's position", selected, refused)
			}
			got, err := native.ComputePublicationDigest(row.Sender, selected, row.DestinationSubject)
			if err != nil || got.String() != row.Digest {
				t.Fatalf("fallback digest = %s, %v; want %s", got, err, row.Digest)
			}
		})
	}
	if got, refused := native.SourcePublicationID("id", "stream", 1); refused || got != native.MsgIDPublicationID("id") {
		t.Fatalf("valid message id = %+v, %v", got, refused)
	}
	if got, refused := native.SourcePublicationID("", "stream", 1); refused || got != native.PositionPublicationID("stream", 1) {
		t.Fatalf("absent message id = %+v, %v", got, refused)
	}
}
