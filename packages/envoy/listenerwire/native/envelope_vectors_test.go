//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// senderVector is a stated-sender vector. Its body is Body, or the shared base body with With's
// members put in place of the base's or after them, each a key as it stands between the quotes and
// a value's JSON text, so an escape reaches the reader unread. Splice then puts raw bytes, which a
// fixture string cannot hold, in place of its marker, and Nest that many arrays opened and closed.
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
	readers := map[string]func([]byte) (float64, error){
		"native": func(body []byte) (float64, error) {
			item, err := native.DecodeEnvelope(body)
			return float64(item.Format), err
		},
		"listenerwire": func(body []byte) (float64, error) {
			item, err := listenerwire.DecodeEnvelope(body)
			return float64(item.Format), err
		},
	}
	for name, decode := range readers {
		for _, row := range vectors.Formats {
			t.Run(name+"/"+row.Name, func(t *testing.T) {
				format, err := decode([]byte(row.Body))
				var unsupported *native.UnsupportedEnvelopeFormatError
				var parentUnsupported *listenerwire.UnsupportedEnvelopeFormatError
				higher := errors.As(err, &unsupported) || errors.As(err, &parentUnsupported)
				higherFormat := float64(0)
				if unsupported != nil {
					higherFormat = unsupported.Format
				}
				if parentUnsupported != nil {
					higherFormat = parentUnsupported.Format
				}
				switch row.Status {
				case "supported":
					if err != nil || format != row.Format {
						t.Fatalf("DecodeEnvelope = %v, %v; want format %v", format, err, row.Format)
					}
				case "unsupported":
					if !higher || higherFormat != row.Format {
						t.Fatalf("DecodeEnvelope error = %v; want unsupported format %v", err, row.Format)
					}
				default:
					if err == nil || higher {
						t.Fatalf("DecodeEnvelope error = %v; want malformed", err)
					}
				}
			})
		}
	}
	t.Run("typed format survives JSON decoding and encoding", func(t *testing.T) {
		for name, item := range map[string]any{
			"native":       &native.Envelope{},
			"listenerwire": &listenerwire.Envelope{},
		} {
			t.Run(name, func(t *testing.T) {
				if err := json.Unmarshal([]byte(`{"format":2,"FORMAT":0}`), item); err != nil {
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
