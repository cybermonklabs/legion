//go:build natslive

// The session-position vectors, packages/contracts/fixtures/envoy-native/position.json, which
// src/envoy-native-records.test.ts runs too.

package native_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func nativePositionFields(p native.NativePosition) map[string]any {
	m := map[string]any{
		"protocol":          float64(native.PositionProtocol),
		"mailbox_stream_id": p.MailboxStreamID,
		"mailbox_subject":   p.MailboxSubject,
		"mailbox_seq":       float64(p.MailboxSeq),
		"registration_seq":  float64(p.RegistrationSeq),
		"read_seq":          float64(p.ReadSeq),
		"source_stream_id":  p.SourceStreamID,
		"source_seq":        float64(p.SourceSeq),
		"accounted_seq":     float64(p.AccountedSeq),
		"outcome":           string(p.Outcome),
		"repeats":           float64(p.Repeats),
	}
	if !p.AccountedAt.IsZero() {
		m["accounted_at"] = p.AccountedAt.UTC().Format(time.RFC3339Nano)
	}
	return m
}

// Each legacy and native position decodes to its record, every field, outcome, repeats,
// accounted_seq and accounted_at included, a registration-time position naming no source, a
// later registration's naming the source its context handled and two accounted positions among
// them, and encodes back to its exact bytes under its key; and every refused value, a client
// resume hint, a role receipt's sequence and each half of the no-source pair alone among them, is
// refused.
func TestPositionVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Legacy  []recordVector  `json:"legacy"`
		Native  []recordVector  `json:"native"`
		Refused []refusedVector `json:"refused"`
	}
	readVectors(t, "position", &vectors)
	atLeast(t, "legacy positions", len(vectors.Legacy), 2)
	atLeast(t, "native positions", len(vectors.Native), 9)
	atLeast(t, "position refusals", len(vectors.Refused), 33)
	for _, row := range vectors.Legacy {
		p, err := native.DecodeLegacyPosition([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeLegacyPosition = %v", row.Name, err)
			continue
		}
		got := map[string]any{"protocol": float64(native.PositionProtocol), "source_stream_id": p.SourceStreamID, "source_seq": float64(p.SourceSeq)}
		if want := fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodeLegacyPosition read %v, want %v", row.Name, got, want)
		}
		if key, err := native.LegacyPositionKey(row.SID); err != nil || key != row.Key {
			t.Errorf("%s: LegacyPositionKey(%q) = %q, %v; want %q", row.Name, row.SID, key, err, row.Key)
		}
		if raw, err := native.EncodeLegacyPosition(p); err != nil || string(raw) != row.Value {
			t.Errorf("%s: EncodeLegacyPosition = %s, %v; want %s", row.Name, raw, err, row.Value)
		}
	}
	for _, row := range vectors.Native {
		p, err := native.DecodeNativePosition([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeNativePosition = %v", row.Name, err)
			continue
		}
		if got, want := nativePositionFields(p), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodeNativePosition read %v, want %v", row.Name, got, want)
		}
		if key, err := native.NativePositionKey(row.SID, row.Ctx); err != nil || key != row.Key {
			t.Errorf("%s: NativePositionKey(%q, %q) = %q, %v; want %q", row.Name, row.SID, row.Ctx, key, err, row.Key)
		}
		if key, err := p.Key(); err != nil || key != row.Key {
			t.Errorf("%s: the key of its mailbox subject = %q, %v; want %q", row.Name, key, err, row.Key)
		}
		if raw, err := native.EncodeNativePosition(p); err != nil || string(raw) != row.Value {
			t.Errorf("%s: EncodeNativePosition = %s, %v; want %s", row.Name, raw, err, row.Value)
		}
	}
	for _, row := range vectors.Refused {
		var err error
		if row.Kind == "legacy" {
			_, err = native.DecodeLegacyPosition([]byte(row.Value))
		} else {
			_, err = native.DecodeNativePosition([]byte(row.Value))
		}
		if err == nil {
			t.Errorf("%s: the %s decoder took %s, want a refusal", row.Name, row.Kind, row.Value)
		}
	}
}
