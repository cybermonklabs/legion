//go:build natslive

// The session-position vectors, packages/contracts/fixtures/envoy-native/position.json, which
// src/envoy-native-records.test.ts runs too.

package native_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

func nativePositionFields(p native.NativePosition) map[string]any {
	m := map[string]any{
		"protocol":            float64(native.PositionProtocol),
		"mailbox_stream_id":   p.MailboxStreamID,
		"mailbox_subject":     p.MailboxSubject,
		"mailbox_seq":         float64(p.MailboxSeq),
		"registration_seq":    float64(p.RegistrationSeq),
		"registration_stream": p.RegistrationStream,
		"read_seq":            float64(p.ReadSeq),
		"source_stream_id":    p.SourceStreamID,
		"source_seq":          float64(p.SourceSeq),
		"accounted_seq":       float64(p.AccountedSeq),
		"outcome":             string(p.Outcome),
		"repeats":             float64(p.Repeats),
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
// resume hint, a role receipt's sequence, each half of the no-source pair alone and a body that is
// not UTF-8 among them, is refused, for its reason where it names one.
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
			_, err = native.DecodeLegacyPosition(row.body())
		} else {
			_, err = native.DecodeNativePosition(row.body())
		}
		if !refusedFor(err, row.Reason) {
			t.Errorf("%s: the %s decoder took %q (%v), want a refusal %s", row.Name, row.Kind, row.body(), err, row.Reason)
		}
	}
}

// A native context's key is n.<pkey>, the length-prefixed digest of envoy-position-key-v1, the
// session id and the context id: each committed key, its subject of 94 bytes and its direct get of
// 140 bytes come out of NativePositionKey, NativePositionKeySubject and
// NativePositionDirectGetSubject at a one-byte, a 254-byte and a bound-length session id, two
// contexts of one session apart. A session id a byte past the native bound is refused by each, and
// the legacy key, <sid>.legacy, keeps its form and refuses a 254-byte session id.
func TestNativePositionKeyVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Legacy     []recordVector `json:"legacy"`
		NativeKeys []struct {
			Name      string `json:"name"`
			SID       string `json:"sid"`
			Ctx       string `json:"ctx"`
			Key       string `json:"key"`
			Subject   string `json:"subject"`
			DirectGet string `json:"direct_get"`
		} `json:"native_keys"`
		NativeKeyRefused []struct {
			Name string `json:"name"`
			SID  string `json:"sid"`
			Ctx  string `json:"ctx"`
		} `json:"native_key_refused"`
		LegacyKeyRefused []struct {
			Name string `json:"name"`
			SID  string `json:"sid"`
		} `json:"legacy_key_refused"`
	}
	readVectors(t, "position", &vectors)
	atLeast(t, "native keys", len(vectors.NativeKeys), 5)
	atLeast(t, "native key refusals", len(vectors.NativeKeyRefused), 1)
	atLeast(t, "legacy key refusals", len(vectors.LegacyKeyRefused), 1)
	lengths, keys := map[int]bool{}, map[string]bool{}
	for _, row := range vectors.NativeKeys {
		key, err := native.NativePositionKey(row.SID, row.Ctx)
		subject, subjectErr := native.NativePositionKeySubject(row.SID, row.Ctx)
		directGet, directGetErr := native.NativePositionDirectGetSubject(row.SID, row.Ctx)
		if err != nil || subjectErr != nil || directGetErr != nil || key != row.Key || subject != row.Subject || directGet != row.DirectGet {
			t.Errorf("%s: the key, subject and direct get = %q, %q, %q (%v, %v, %v); want %q, %q, %q",
				row.Name, key, subject, directGet, err, subjectErr, directGetErr, row.Key, row.Subject, row.DirectGet)
		}
		if len(subject) != 94 || len(directGet) != 140 || !strings.HasPrefix(key, native.NativePositionKeyToken+".") {
			t.Errorf("%s: the key %q's subject is %d bytes and its direct get %d, want n.<pkey> of 94 and 140", row.Name, key, len(subject), len(directGet))
		}
		lengths[len(row.SID)] = true
		keys[key] = true
	}
	for _, length := range []int{1, 254, subjectspec.NativeSessionIDMaxBytes} {
		if !lengths[length] {
			t.Errorf("no native key vector of a %d-byte session id", length)
		}
	}
	if len(keys) != len(vectors.NativeKeys) {
		t.Errorf("the native key vectors hold %d distinct keys of %d", len(keys), len(vectors.NativeKeys))
	}
	for _, row := range vectors.NativeKeyRefused {
		for name, build := range map[string]func(string, string) (string, error){
			"NativePositionKey":              native.NativePositionKey,
			"NativePositionKeySubject":       native.NativePositionKeySubject,
			"NativePositionDirectGetSubject": native.NativePositionDirectGetSubject,
		} {
			if got, err := build(row.SID, row.Ctx); err == nil {
				t.Errorf("%s: %s = %q, want a refusal", row.Name, name, got)
			}
		}
	}
	for _, row := range vectors.LegacyKeyRefused {
		if got, err := native.LegacyPositionKey(row.SID); err == nil {
			t.Errorf("%s: LegacyPositionKey = %q, want a refusal", row.Name, got)
		}
		if got, err := native.LegacyPositionKeySubject(row.SID); err == nil {
			t.Errorf("%s: LegacyPositionKeySubject = %q, want a refusal", row.Name, got)
		}
	}
	for _, row := range vectors.Legacy {
		if subject, err := native.LegacyPositionKeySubject(row.SID); err != nil || subject != "$KV."+subjectspec.PositionsBucket+"."+row.Key {
			t.Errorf("%s: LegacyPositionKeySubject(%q) = %q, %v; want the subject of %q", row.Name, row.SID, subject, err, row.Key)
		}
	}
}

// RegistrationStream builds each committed registration_stream from its identity, the SHA-256 of
// the identity's bytes in lowercase hexadecimal with no domain tag and no length prefix, at a
// one-byte and a StreamIDMaxBytes identity and one holding '.', '_' and '-', and refuses each
// identity ValidStreamID refuses, one a byte past StreamIDMaxBytes among them. Each native position
// decodes the registration_stream its record names, one RegistrationStream builds, 64 lowercase
// hexadecimal characters apart from its source_stream_id, a registration-time position and a later
// registration's among them, and encodes it back in its place after registration_seq; a position
// with no registration_stream, with one in upper case or with one of 63 characters is refused.
func TestPositionRegistrationStreamVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Native                    []recordVector  `json:"native"`
		RegistrationStreamRefused []refusedVector `json:"registration_stream_refused"`
		RegistrationStreams       []struct {
			Name               string `json:"name"`
			Identity           string `json:"identity"`
			RegistrationStream string `json:"registration_stream"`
		} `json:"registration_streams"`
		IdentityRefused []struct {
			Name     string `json:"name"`
			Identity string `json:"identity"`
		} `json:"registration_stream_identity_refused"`
	}
	readVectors(t, "position", &vectors)
	atLeast(t, "native positions", len(vectors.Native), 9)
	atLeast(t, "registration_stream refusals", len(vectors.RegistrationStreamRefused), 3)
	atLeast(t, "registration_streams", len(vectors.RegistrationStreams), 4)
	atLeast(t, "registration_stream identity refusals", len(vectors.IdentityRefused), 4)
	built, lengths := map[string]bool{}, map[int]bool{}
	for _, row := range vectors.RegistrationStreams {
		got, err := native.RegistrationStream(row.Identity)
		if err != nil || got != row.RegistrationStream {
			t.Errorf("%s: RegistrationStream(%q) = %q, %v; want %q", row.Name, row.Identity, got, err, row.RegistrationStream)
			continue
		}
		built[got] = true
		lengths[len(row.Identity)] = true
	}
	for _, length := range []int{1, native.StreamIDMaxBytes} {
		if !lengths[length] {
			t.Errorf("no registration_streams vector of a %d-byte identity that RegistrationStream builds", length)
		}
	}
	refusedLengths := map[int]bool{}
	for _, row := range vectors.IdentityRefused {
		if got, err := native.RegistrationStream(row.Identity); err == nil {
			t.Errorf("%s: RegistrationStream(%q) = %q, want a refusal", row.Name, row.Identity, got)
		}
		refusedLengths[len(row.Identity)] = true
	}
	if !refusedLengths[native.StreamIDMaxBytes+1] {
		t.Errorf("no registration_stream identity refusal of %d bytes", native.StreamIDMaxBytes+1)
	}
	firstRegistrations, laterRegistrations := 0, 0
	for _, row := range vectors.Native {
		p, err := native.DecodeNativePosition([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeNativePosition = %v", row.Name, err)
			continue
		}
		want, _ := fields(t, row.Record)["registration_stream"].(string)
		if p.RegistrationStream != want || p.RegistrationStream == p.SourceStreamID {
			t.Errorf("%s: registration_stream = %q, want %q, apart from source_stream_id %q", row.Name, p.RegistrationStream, want, p.SourceStreamID)
		}
		if !built[p.RegistrationStream] {
			t.Errorf("%s: registration_stream %q is none RegistrationStream builds from a registration_streams identity", row.Name, p.RegistrationStream)
		}
		if raw, err := native.EncodeNativePosition(p); err != nil || !strings.Contains(string(raw), fmt.Sprintf(`"registration_seq":%d,"registration_stream":%q,`, p.RegistrationSeq, want)) {
			t.Errorf("%s: EncodeNativePosition = %s, %v; want registration_stream after registration_seq", row.Name, raw, err)
		}
		if p.Outcome == native.OutcomeRegistered {
			if p.SourceStreamID == "" {
				firstRegistrations++
			} else {
				laterRegistrations++
			}
		}
	}
	if firstRegistrations == 0 || laterRegistrations == 0 {
		t.Errorf("the native vectors hold %d registration-time and %d later-registration positions, want both", firstRegistrations, laterRegistrations)
	}
	for _, row := range vectors.RegistrationStreamRefused {
		if _, err := native.DecodeNativePosition([]byte(row.Value)); err == nil || !strings.Contains(err.Error(), "registration_stream") {
			t.Errorf("%s: DecodeNativePosition = %v, want a refusal of its registration_stream", row.Name, err)
		}
	}
}

// The predecessor-progress key is p.<pred>, the length-prefixed digest of envoy-pred-progress-v1,
// the successor's session id and context id and the predecessor's session id: each committed key
// and its 94-byte subject come out of PredecessorProgressKey and PredecessorProgressKeySubject for
// every pair of a one-byte, a 254-byte and a bound-length successor and predecessor. Two contexts
// of one successor, a pair and the same pair swapped, and two triples whose plain concatenations
// are equal each get two keys, and a successor or a predecessor a byte past the native bound is
// refused.
func TestPredecessorProgressKeyVectors(t *testing.T) {
	t.Parallel()
	type triple struct {
		Name        string `json:"name"`
		SID         string `json:"sid"`
		Ctx         string `json:"ctx"`
		Predecessor string `json:"predecessor"`
		Key         string `json:"key"`
		Subject     string `json:"subject"`
	}
	var vectors struct {
		Keys     []triple   `json:"predecessor_keys"`
		Distinct [][]string `json:"predecessor_keys_distinct"`
		Refused  []triple   `json:"predecessor_key_refused"`
	}
	readVectors(t, "position", &vectors)
	atLeast(t, "predecessor keys", len(vectors.Keys), 15)
	atLeast(t, "distinct predecessor keys", len(vectors.Distinct), 3)
	atLeast(t, "predecessor key refusals", len(vectors.Refused), 2)
	pairs, keyOf := map[[2]int]bool{}, map[string]string{}
	for _, row := range vectors.Keys {
		key, err := native.PredecessorProgressKey(row.SID, row.Ctx, row.Predecessor)
		subject, subjectErr := native.PredecessorProgressKeySubject(row.SID, row.Ctx, row.Predecessor)
		if err != nil || subjectErr != nil || key != row.Key || subject != row.Subject {
			t.Errorf("%s: the key and subject = %q, %q (%v, %v); want %q, %q", row.Name, key, subject, err, subjectErr, row.Key, row.Subject)
		}
		if len(subject) != 94 || !strings.HasPrefix(key, native.PredecessorProgressKeyToken+".") {
			t.Errorf("%s: the key %q's subject is %d bytes, want p.<pred> of 94", row.Name, key, len(subject))
		}
		pairs[[2]int{len(row.SID), len(row.Predecessor)}] = true
		keyOf[row.Name] = key
	}
	sizes := []int{1, 254, subjectspec.NativeSessionIDMaxBytes}
	for _, successor := range sizes {
		for _, predecessor := range sizes {
			if !pairs[[2]int{successor, predecessor}] {
				t.Errorf("no predecessor key vector of a %d-byte successor and a %d-byte predecessor", successor, predecessor)
			}
		}
	}
	for _, names := range vectors.Distinct {
		seen := map[string]bool{}
		for _, name := range names {
			key, ok := keyOf[name]
			if !ok {
				t.Fatalf("the distinct names %q name no predecessor key vector %q", names, name)
			}
			seen[key] = true
		}
		if len(seen) != len(names) {
			t.Errorf("the predecessor keys of %q share a key", names)
		}
	}
	for _, row := range vectors.Refused {
		if got, err := native.PredecessorProgressKey(row.SID, row.Ctx, row.Predecessor); err == nil {
			t.Errorf("%s: PredecessorProgressKey = %q, want a refusal", row.Name, got)
		}
		if got, err := native.PredecessorProgressKeySubject(row.SID, row.Ctx, row.Predecessor); err == nil {
			t.Errorf("%s: PredecessorProgressKeySubject = %q, want a refusal", row.Name, got)
		}
	}
}
