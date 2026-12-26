package listenerwire_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire"
)

type retirementVectorBuild struct {
	Name    string `json:"name"`
	Release string `json:"release"`
	Image   string `json:"image"`
}

type retirementVectorRecord struct {
	Stack         string                `json:"stack"`
	GrantRevision string                `json:"grant_revision"`
	LastRestartAt time.Time             `json:"last_restart_at"`
	WaitEndedAt   time.Time             `json:"wait_ended_at"`
	Build         retirementVectorBuild `json:"build"`
}

func (r retirementVectorRecord) record() listenerwire.LegacyRelayRetirementRecord {
	return listenerwire.LegacyRelayRetirementRecord{
		Stack:         r.Stack,
		GrantRevision: r.GrantRevision,
		LastRestartAt: r.LastRestartAt,
		WaitEndedAt:   r.WaitEndedAt,
		Build: listenerwire.LegacyRelayRetirementBuild{
			Name:    r.Build.Name,
			Release: r.Build.Release,
			Image:   r.Build.Image,
		},
	}
}

type retirementValidVector struct {
	Name    string                 `json:"name"`
	Value   string                 `json:"value"`
	Encoded string                 `json:"encoded"`
	Bytes   int                    `json:"bytes"`
	Record  retirementVectorRecord `json:"record"`
}

type retirementRefusedVector struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Replace []struct {
		At   string `json:"at"`
		With string `json:"with"`
	} `json:"replace"`
	Splice *struct {
		At    string `json:"at"`
		Bytes []byte `json:"bytes"`
	} `json:"splice"`
	Bytes int `json:"bytes"`
}

type retirementVectors struct {
	DirectGet string                    `json:"direct_get"`
	Valid     []retirementValidVector   `json:"valid"`
	Refused   []retirementRefusedVector `json:"refused"`
}

func readRetirementVectors(t *testing.T) retirementVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/retirements/LegacyRelayRetirementRecord.json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var vectors retirementVectors
	if err := decoder.Decode(&vectors); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		t.Fatalf("after vectors: %v, want EOF", err)
	}
	if len(vectors.Valid) == 0 || len(vectors.Refused) == 0 {
		t.Fatal("vectors need valid and refused records")
	}
	return vectors
}

func requireRetirementValid(t *testing.T, vectors retirementVectors, name string) retirementValidVector {
	t.Helper()
	for _, row := range vectors.Valid {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("missing valid vector %q", name)
	return retirementValidVector{}
}

func TestLegacyRelayRetirementVectors(t *testing.T) {
	t.Parallel()
	vectors := readRetirementVectors(t)
	for _, row := range vectors.Valid {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			if len(row.Value) != row.Bytes {
				t.Fatalf("wire bytes = %d, want %d", len(row.Value), row.Bytes)
			}
			want := row.Record.record()
			got, err := listenerwire.DecodeLegacyRelayRetirementRecord([]byte(row.Value))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("decoded = %#v, want %#v", got, want)
			}
			encoded, err := listenerwire.EncodeLegacyRelayRetirementRecord(want)
			if err != nil {
				t.Fatal(err)
			}
			canonical := row.Encoded
			if canonical == "" {
				canonical = row.Value
			}
			if string(encoded) != canonical {
				t.Fatalf("encoded = %s, want %s", encoded, canonical)
			}
			roundtrip, err := listenerwire.DecodeLegacyRelayRetirementRecord(encoded)
			if err != nil || !reflect.DeepEqual(roundtrip, want) {
				t.Fatalf("roundtrip = %#v, %v; want %#v", roundtrip, err, want)
			}
		})
	}
	for _, row := range vectors.Refused {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			text := row.Value
			if text == "" {
				text = vectors.Valid[0].Value
			}
			for _, replacement := range row.Replace {
				if !strings.Contains(text, replacement.At) {
					t.Fatalf("missing replacement %q", replacement.At)
				}
				text = strings.Replace(text, replacement.At, replacement.With, 1)
			}
			raw := []byte(text)
			if row.Splice != nil {
				at := bytes.Index(raw, []byte(row.Splice.At))
				if at < 0 {
					t.Fatalf("missing splice %q", row.Splice.At)
				}
				out := append([]byte(nil), raw[:at]...)
				out = append(out, row.Splice.Bytes...)
				raw = append(out, raw[at+len(row.Splice.At):]...)
			}
			if row.Bytes != 0 && len(raw) != row.Bytes {
				t.Fatalf("wire bytes = %d, want %d", len(raw), row.Bytes)
			}
			got, err := listenerwire.DecodeLegacyRelayRetirementRecord(raw)
			if err == nil {
				t.Fatalf("accepted %#v", got)
			}
			if got != (listenerwire.LegacyRelayRetirementRecord{}) {
				t.Fatalf("refusal returned a partial record: %#v", got)
			}
		})
	}
	if got := listenerwire.LegacyRelayRetirementDirectGetSubject(); got != vectors.DirectGet {
		t.Fatalf("direct get = %q, want %q", got, vectors.DirectGet)
	}
}

func TestLegacyRelayRetirementEncodeRefusals(t *testing.T) {
	t.Parallel()
	vectors := readRetirementVectors(t)
	valid := requireRetirementValid(t, vectors, "complete public tagged image example").Record.record()
	fields := []struct {
		name string
		set  func(*listenerwire.LegacyRelayRetirementRecord, string)
	}{
		{"stack", func(r *listenerwire.LegacyRelayRetirementRecord, s string) { r.Stack = s }},
		{"grant revision", func(r *listenerwire.LegacyRelayRetirementRecord, s string) { r.GrantRevision = s }},
		{"build name", func(r *listenerwire.LegacyRelayRetirementRecord, s string) { r.Build.Name = s }},
		{"build release", func(r *listenerwire.LegacyRelayRetirementRecord, s string) { r.Build.Release = s }},
		{"build image", func(r *listenerwire.LegacyRelayRetirementRecord, s string) { r.Build.Image = s }},
	}
	for _, field := range fields {
		for _, text := range []string{"", "a\x00b", "a\x1fb", "a\x7fb", "a\u0085b", "a\u009fb", "a\xffb", "a\xed\xa0\x80b"} {
			record := valid
			field.set(&record, text)
			if raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(record); err == nil || raw != nil {
				t.Errorf("%s %q encoded %q, %v", field.name, text, raw, err)
			}
		}
	}
	for _, field := range []string{"restart", "wait"} {
		for _, instant := range []time.Time{{}, time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
			record := valid
			if field == "restart" {
				record.LastRestartAt = instant
			} else {
				record.WaitEndedAt = instant
			}
			if raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(record); err == nil || raw != nil {
				t.Errorf("%s %s encoded %q, %v", field, instant, raw, err)
			}
		}
	}
	wrongOrder := valid
	wrongOrder.LastRestartAt = valid.WaitEndedAt.Add(time.Nanosecond)
	if raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(wrongOrder); err == nil || raw != nil {
		t.Errorf("wrong order encoded %q, %v", raw, err)
	}

	asciiBoundary := requireRetirementValid(t, vectors, "exactly 256 encoded bytes with complete image tag").Record.record()
	asciiBoundary.Build.Image += "3"
	if raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(asciiBoundary); err == nil || raw != nil {
		t.Errorf("257 ASCII bytes encoded %q, %v", raw, err)
	}

	utf8Row := requireRetirementValid(t, vectors, "exactly 256 UTF-8 bytes rather than characters")
	if utf8.RuneCountInString(utf8Row.Value) >= listenerwire.LegacyRelayRetirementMaxBytes {
		t.Fatalf("non-ASCII boundary rune count = %d, want < %d", utf8.RuneCountInString(utf8Row.Value), listenerwire.LegacyRelayRetirementMaxBytes)
	}
	utf8Over := utf8Row.Record.record()
	utf8Over.Stack += "c"
	if raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(utf8Over); err == nil || raw != nil {
		t.Errorf("257 UTF-8 bytes encoded %q, %v", raw, err)
	}

	escapedOver := requireRetirementValid(t, vectors, "JSON escaping reaches exactly 256 bytes without changing the source string").Record.record()
	escapedOver.Build.Image = strings.Replace(escapedOver.Build.Image, `67"`, `678"`, 1)
	if raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(escapedOver); err == nil || raw != nil {
		t.Errorf("257 JSON-escaped bytes encoded %q, %v", raw, err)
	}
}

func TestLegacyRelayRetirementEncodeUTC(t *testing.T) {
	t.Parallel()
	vectors := readRetirementVectors(t)
	record := vectors.Valid[0].Record.record()
	record.LastRestartAt = record.LastRestartAt.In(time.FixedZone("example", 3600))
	record.WaitEndedAt = record.WaitEndedAt.In(time.FixedZone("example", -3600))
	raw, err := listenerwire.EncodeLegacyRelayRetirementRecord(record)
	if err != nil || string(raw) != vectors.Valid[0].Value {
		t.Fatalf("UTC encoding = %s, %v; want %s", raw, err, vectors.Valid[0].Value)
	}
}
