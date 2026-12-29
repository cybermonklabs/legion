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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type bodyVector struct {
	Name, Body string
	With       map[string]string
	Splice     *struct {
		At    string
		Bytes []byte
	}
	Nest *struct {
		At    string
		Depth int
	}
	Zeros *struct {
		At    string
		Count int
	}
}

type senderVector struct {
	bodyVector
	Sender string
}

func (row bodyVector) body(base [][2]string) []byte {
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
	if row.Zeros != nil {
		text = strings.Replace(text, row.Zeros.At, strings.Repeat("0", row.Zeros.Count), 1)
	}
	if row.Splice != nil {
		return bytes.Replace([]byte(text), []byte(row.Splice.At), row.Splice.Bytes, 1)
	}
	return []byte(text)
}

type formatVector struct {
	bodyVector
	Status string
	Format float64
	Reads  map[string]any
	Omits  []string
}

func (row formatVector) requireRead(t *testing.T, reader string, read any) {
	t.Helper()
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	var held map[string]any
	if err := json.Unmarshal(encoded, &held); err != nil {
		t.Fatal(err)
	}
	for key, want := range row.Reads {
		if got, present := held[key]; !present || !reflect.DeepEqual(got, want) {
			t.Errorf("%s read %s as %v (present %v); want %v", reader, key, got, present, want)
		}
	}
	for _, key := range row.Omits {
		if got, present := held[key]; present {
			t.Errorf("%s read %s as %v; want it absent", reader, key, got)
		}
	}
}

type envelopeVectors struct {
	Formats    []formatVector
	SenderBase [][2]string `json:"sender_base"`
	Senders    []senderVector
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
			body := row.body(vectors.SenderBase)
			item, err := listenerwire.DecodeEnvelope(body)
			var unsupported *listenerwire.UnsupportedEnvelopeFormatError
			higher := errors.As(err, &unsupported)
			switch row.Status {
			case "supported":
				if err != nil || float64(item.Format) != row.Format {
					t.Fatalf("DecodeEnvelope = %v, %v; want format %v", item.Format, err, row.Format)
				}
				fields, err := native.ReadEnvelope(body)
				if err != nil {
					t.Fatal(err)
				}
				row.requireRead(t, "DecodeEnvelope", item)
				row.requireRead(t, "ReadEnvelope", fields)
			case "unsupported":
				if !higher || unsupported.Format != row.Format {
					t.Fatalf("DecodeEnvelope error = %v; want unsupported format %v", err, row.Format)
				}
			default:
				if err == nil || higher {
					t.Fatalf("DecodeEnvelope error = %v; want malformed", err)
				}
			}
			var sender string
			if err == nil && item.Sender != nil {
				sender = item.Sender.SessionID
			}
			if got := native.StatedSender(body); got != sender {
				t.Errorf("StatedSender = %q where DecodeEnvelope reads the sender %q", got, sender)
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
