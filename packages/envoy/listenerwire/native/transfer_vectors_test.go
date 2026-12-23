//go:build natslive

// The transfer vectors, packages/contracts/fixtures/envoy-native/transfer.json, which
// src/envoy-native-transfer.test.ts runs too.

package native_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// transferStateVector is a valid transfer state: its key, the identities whose digests it names,
// its exact bytes, the record decoded from them and, for a committed, open or activated state, its
// followed subjects with their topic keys.
type transferStateVector struct {
	recordVector
	SourceStreamID string `json:"source_stream_id"`
	ProfileVersion string `json:"profile_version"`
	Followed       []struct {
		Subject string `json:"subject"`
		Key     string `json:"key"`
	} `json:"followed"`
}

type transferTopicKeyVector struct {
	Name       string `json:"name"`
	SID        string `json:"sid"`
	Transfer   string `json:"transfer"`
	Subject    string `json:"subject"`
	Topic      string `json:"topic"`
	Tkey       string `json:"tkey"`
	Key        string `json:"key"`
	KeySubject string `json:"key_subject"`
}

type transferVectors struct {
	Valid   []transferStateVector `json:"valid"`
	Refused []refusedVector       `json:"refused"`
	Reasons []struct {
		Reason     string  `json:"reason"`
		TransferID *string `json:"transfer_id"`
	} `json:"reasons"`
	TopicKeys       []transferTopicKeyVector `json:"topic_keys"`
	TopicKeyRefused []struct {
		Name     string `json:"name"`
		SID      string `json:"sid"`
		Transfer string `json:"transfer"`
		Topic    string `json:"topic"`
	} `json:"topic_key_refused"`
	TopicValueRefused []struct {
		Name   string      `json:"name"`
		Topic  string      `json:"topic"`
		Value  string      `json:"value"`
		Splice *byteSplice `json:"splice"`
	} `json:"topic_value_refused"`
	TransferKeys []struct {
		Name    string `json:"name"`
		SID     string `json:"sid"`
		Key     string `json:"key"`
		Subject string `json:"subject"`
	} `json:"transfer_keys"`
	TransferKeyRefused []struct {
		Name string `json:"name"`
		SID  string `json:"sid"`
	} `json:"transfer_key_refused"`
}

func readTransferVectors(t *testing.T) transferVectors {
	t.Helper()
	var vectors transferVectors
	readVectors(t, "transfer", &vectors)
	atLeast(t, "transfers", len(vectors.Valid), 10)
	atLeast(t, "transfer refusals", len(vectors.Refused), 49)
	atLeast(t, "transition reasons", len(vectors.Reasons), 7)
	atLeast(t, "transfer topic keys", len(vectors.TopicKeys), 6)
	atLeast(t, "transfer topic key refusals", len(vectors.TopicKeyRefused), 7)
	atLeast(t, "transfer topic value refusals", len(vectors.TopicValueRefused), 5)
	atLeast(t, "transfer keys", len(vectors.TransferKeys), 3)
	atLeast(t, "transfer key refusals", len(vectors.TransferKeyRefused), 2)
	return vectors
}

// transferFields is t as plain JSON values, in the names its encoding holds.
func transferFields(t native.Transfer) map[string]any {
	m := map[string]any{
		"v":             float64(native.TransferVersion),
		"state":         string(t.State),
		"transfer":      t.TransferID,
		"session":       t.SessionID,
		"source_stream": t.SourceStream,
		"profile":       map[string]any{"name": t.Profile.Name, "version": t.Profile.Version},
	}
	if c := t.Commit; c != nil {
		m["start"] = float64(c.Start)
		m["floor_unknown"] = c.FloorUnknown()
		if c.FloorUnknown() {
			m["reason"] = string(c.Reason)
		}
		m["topics"] = texts(c.Topics)
		m["transition"] = map[string]any{
			"place": float64(c.Transition.Place),
			"link":  c.Transition.Link,
			"at":    c.Transition.At.UTC().Format(time.RFC3339Nano),
		}
	}
	if t.RoleCut != "" {
		m["role_cut"] = t.RoleCut
	}
	return m
}

// fieldOrder is the field order every state's encoding keeps, each field present in its state.
var fieldOrder = []string{"v", "state", "transfer", "session", "source_stream", "profile", "start", "floor_unknown", "reason", "topics", "transition", "role_cut"}

// jsonKeys is the names of the JSON object raw holds, in the order they are written.
func jsonKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	if _, err := decoder.Token(); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key.(string))
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

// largestTransfer is the largest legal committed state: a session id at NativeSessionIDMaxBytes,
// every number at JSONSequenceMax, the longest reason word, TransferMaxTopics topics and a commit
// time with nine fractional digits.
func largestTransfer(t *testing.T) native.Transfer {
	t.Helper()
	topics := make([]string, native.TransferMaxTopics)
	for i := range topics {
		digest, err := native.TopicDigest(fmt.Sprintf("notifications.t%d", i))
		if err != nil {
			t.Fatal(err)
		}
		topics[i] = digest
	}
	return native.Transfer{
		State:        native.TransferCommitted,
		TransferID:   strings.Repeat("f", 32),
		SessionID:    strings.Repeat("s", subjectspec.NativeSessionIDMaxBytes),
		SourceStream: strings.Repeat("f", 64),
		Profile:      native.TransferProfile{Name: native.TransferProfileNative, Version: strings.Repeat("f", 64)},
		Commit: &native.TransferCommit{
			Start:      native.JSONSequenceMax,
			Reason:     native.FloorUnknownConsumerMissing,
			Topics:     topics,
			Transition: native.TransitionIdentity{Place: native.JSONSequenceMax, Link: strings.Repeat("f", 64), At: time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)},
		},
	}
}

// Each transfer state decodes to its record and encodes back to its exact bytes, in the stated
// field order, naming its source stream and profile version by their SHA-256 digests, under the
// key <sid>, whose subject $KV.envoy_transfers.<sid> answers no project; every refused value is
// refused, for its reason where it names one, among them a committed state with no transition
// identity, an open or activated state with no role-side cut, a prepared one with a start, a body
// that is not UTF-8 and a state that names its source stream or profile version in full; the
// transition reason names its transfer alone; and the largest legal committed, open and activated
// states fit their exported maxima.
func TestTransferVectors(t *testing.T) {
	t.Parallel()
	vectors := readTransferVectors(t)
	states := map[native.TransferState]bool{}
	reasons := map[native.FloorUnknownReason]bool{}
	for _, row := range vectors.Valid {
		transfer, err := native.DecodeTransfer([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeTransfer = %v", row.Name, err)
			continue
		}
		if got, want := transferFields(transfer), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodeTransfer read %v, want %v", row.Name, got, want)
		}
		if raw, err := native.EncodeTransfer(transfer); err != nil || string(raw) != row.Value {
			t.Errorf("%s: EncodeTransfer = %s, %v; want %s", row.Name, raw, err, row.Value)
		}
		keys := jsonKeys(t, []byte(row.Value))
		if want := slices.DeleteFunc(slices.Clone(fieldOrder), func(key string) bool { return !slices.Contains(keys, key) }); !slices.Equal(keys, want) {
			t.Errorf("%s: fields in the order %v, want %v", row.Name, keys, want)
		}
		if digest, err := native.TransferDigest(row.SourceStreamID); err != nil || transfer.SourceStream != digest {
			t.Errorf("%s: source_stream %s, want TransferDigest(%q) = %s (%v)", row.Name, transfer.SourceStream, row.SourceStreamID, digest, err)
		}
		if digest, err := native.TransferDigest(row.ProfileVersion); err != nil || transfer.Profile.Version != digest {
			t.Errorf("%s: profile version %s, want TransferDigest(%q) = %s (%v)", row.Name, transfer.Profile.Version, row.ProfileVersion, digest, err)
		}
		if key, err := native.TransferKey(row.SID); err != nil || key != row.Key || key != row.SID {
			t.Errorf("%s: TransferKey(%q) = %q, %v; want %q", row.Name, row.SID, key, err, row.Key)
		}
		subject, err := native.TransferKeySubject(row.SID)
		if want := "$KV." + subjectspec.TransfersBucket + "." + row.Key; err != nil || subject != want {
			t.Errorf("%s: TransferKeySubject(%q) = %q, %v; want %q", row.Name, row.SID, subject, err, want)
		}
		if project, _, ok := contracts.SubjectProject(subject); project != contracts.NoProject || !ok {
			t.Errorf("SubjectProject(%q) = %q, %t; want no project", subject, project, ok)
		}
		states[transfer.State] = true
		if transfer.Commit != nil && transfer.Commit.FloorUnknown() {
			reasons[transfer.Commit.Reason] = true
		}
	}
	if len(states) != 5 || len(reasons) != 3 {
		t.Errorf("the valid vectors hold %d of the five states and %d of the three reasons", len(states), len(reasons))
	}
	for _, row := range vectors.Refused {
		if transfer, err := native.DecodeTransfer(row.body()); !refusedFor(err, row.Reason) {
			t.Errorf("%s: DecodeTransfer = %+v, %v; want a refusal %s", row.Name, transfer, err, row.Reason)
		}
	}
	for _, row := range vectors.Reasons {
		got, ok := native.ParseTransitionReason(row.Reason)
		switch {
		case row.TransferID == nil && ok:
			t.Errorf("ParseTransitionReason(%q) = %q, want no transfer", row.Reason, got)
		case row.TransferID != nil && (!ok || got != *row.TransferID):
			t.Errorf("ParseTransitionReason(%q) = %q, %t; want %q", row.Reason, got, ok, *row.TransferID)
		case row.TransferID != nil:
			if reason, err := native.TransitionReason(got); err != nil || reason != row.Reason {
				t.Errorf("TransitionReason(%q) = %q, %v; want %q", got, reason, err, row.Reason)
			}
		}
	}

	// The size case.
	if native.TransferCommittedMaxBytes != 41880 || native.TransferActivatedMaxBytes != native.TransferCommittedMaxBytes+14+2*native.TransferRoleCutMaxBytes || native.TransferOpenMaxBytes != native.TransferActivatedMaxBytes-5 || native.TransferMaxBytes != native.TransferActivatedMaxBytes {
		t.Errorf("the transfer maxima are %d, %d and %d (any state %d), off their derivation", native.TransferCommittedMaxBytes, native.TransferOpenMaxBytes, native.TransferActivatedMaxBytes, native.TransferMaxBytes)
	}
	largest := largestTransfer(t)
	cut := strings.Repeat(`"`, native.TransferRoleCutMaxBytes)
	sizes := map[native.TransferState]int{}
	for state, maximum := range map[native.TransferState]int{native.TransferCommitted: native.TransferCommittedMaxBytes, native.TransferOpen: native.TransferOpenMaxBytes, native.TransferActivated: native.TransferActivatedMaxBytes} {
		transfer := largest
		transfer.State = state
		if state != native.TransferCommitted {
			transfer.RoleCut = cut
		}
		raw, err := native.EncodeTransfer(transfer)
		if err != nil || len(raw) > maximum {
			t.Errorf("the largest legal %s state encodes to %d bytes (%v), past its maximum %d", state, len(raw), err, maximum)
		}
		sizes[state] = len(raw)
	}
	if sizes[native.TransferActivated]-sizes[native.TransferCommitted] != native.TransferActivatedMaxBytes-native.TransferCommittedMaxBytes || sizes[native.TransferActivated]-sizes[native.TransferOpen] != native.TransferActivatedMaxBytes-native.TransferOpenMaxBytes {
		t.Errorf("the largest legal states are %v bytes, apart by other than the maxima's derivation", sizes)
	}
	pastTopic, err := native.TopicDigest("notifications.past")
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*native.Transfer){
		"one topic past the limit":            func(tr *native.Transfer) { tr.Commit.Topics = append(slices.Clone(tr.Commit.Topics), pastTopic) },
		"a session id a byte past the bound":  func(tr *native.Transfer) { tr.SessionID += "s" },
		"a start past JSONSequenceMax":        func(tr *native.Transfer) { tr.Commit.Start++ },
		"a role-side cut a byte past its end": func(tr *native.Transfer) { tr.State, tr.RoleCut = native.TransferOpen, cut+"x" },
	} {
		over := largestTransfer(t)
		mutate(&over)
		if raw, err := native.EncodeTransfer(over); err == nil {
			t.Errorf("EncodeTransfer with %s = %d bytes, want a refusal", name, len(raw))
		}
	}
}

// Each transfer topic key is t.<tkey>.<topic>: its tkey the length-prefixed digest of
// envoy-transfer-key-v1, the session id and the transfer id, shared by every subject of one
// transfer and another for each transfer, and its topic the subject's topic digest. As a subject it
// is 151 bytes at every session id up to the native bound, and its value is the subject, of at most
// SubjectMaxBytes; a session id one byte past the bound is refused, and the transfer key stays the
// session id alone. A committed, open or activated state names its followed subjects by those
// digests, each under its topic key.
func TestTransferTopicKeyVectors(t *testing.T) {
	t.Parallel()
	vectors := readTransferVectors(t)
	sessionBytes := map[int]bool{}
	tkeys := map[string]string{}
	topicKeys := map[string]bool{}
	for _, row := range vectors.TopicKeys {
		got := transferTopicKeyVector{Name: row.Name, SID: row.SID, Transfer: row.Transfer, Subject: row.Subject}
		var errs []error
		collect := func(value string, err error) string {
			errs = append(errs, err)
			return value
		}
		got.Topic = collect(native.TopicDigest(row.Subject))
		got.Tkey = collect(native.TransferTkey(row.SID, row.Transfer))
		got.Key = collect(native.TransferTopicKey(row.SID, row.Transfer, row.Topic))
		got.KeySubject = collect(native.TransferTopicKeySubject(row.SID, row.Transfer, row.Topic))
		value := collect(native.DecodeTransferTopic([]byte(row.Subject), row.Topic))
		for _, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", row.Name, err)
			}
		}
		if got != row {
			t.Errorf("%s: the keys are\n%+v,\nwant\n%+v", row.Name, got, row)
		}
		if row.Key != native.TransferTopicKeyToken+"."+row.Tkey+"."+row.Topic || len(row.KeySubject) != 151 || value != row.Subject || len(row.Subject) > native.SubjectMaxBytes {
			t.Errorf("%s: key %q, %d bytes as a subject, value %q", row.Name, row.Key, len(row.KeySubject), value)
		}
		if project, _, ok := contracts.SubjectProject(row.KeySubject); project != contracts.NoProject || !ok {
			t.Errorf("SubjectProject(%q) = %q, %t; want no project", row.KeySubject, project, ok)
		}
		pair := row.SID + "." + row.Transfer
		if tkey, seen := tkeys[pair]; seen && tkey != row.Tkey {
			t.Errorf("%s: one transfer has the tkeys %s and %s", row.Name, tkey, row.Tkey)
		}
		tkeys[pair] = row.Tkey
		if topicKeys[row.Key] {
			t.Errorf("%s: the topic key %s is another row's", row.Name, row.Key)
		}
		topicKeys[row.Key] = true
		sessionBytes[len(row.SID)] = true
	}
	distinct := map[string]bool{}
	for _, tkey := range tkeys {
		distinct[tkey] = true
	}
	if len(distinct) != len(tkeys) {
		t.Errorf("%d transfers have %d tkeys", len(tkeys), len(distinct))
	}
	for _, want := range []int{1, subjectspec.LegacySessionIDMaxBytes + 1, subjectspec.NativeSessionIDMaxBytes} {
		if !sessionBytes[want] {
			t.Errorf("the topic key vectors hold no session id of %d bytes", want)
		}
	}
	for _, row := range vectors.TopicKeyRefused {
		if key, err := native.TransferTopicKey(row.SID, row.Transfer, row.Topic); err == nil {
			t.Errorf("%s: TransferTopicKey = %q, want a refusal", row.Name, key)
		}
		if subject, err := native.TransferTopicKeySubject(row.SID, row.Transfer, row.Topic); err == nil {
			t.Errorf("%s: TransferTopicKeySubject = %q, want a refusal", row.Name, subject)
		}
	}
	for _, row := range vectors.TopicValueRefused {
		if subject, err := native.DecodeTransferTopic(spliced(row.Value, row.Splice), row.Topic); err == nil {
			t.Errorf("%s: DecodeTransferTopic = %q, want a refusal", row.Name, subject)
		}
	}
	for _, row := range vectors.TransferKeys {
		key, err := native.TransferKey(row.SID)
		subject, subjectErr := native.TransferKeySubject(row.SID)
		if err != nil || subjectErr != nil || key != row.Key || key != row.SID || subject != row.Subject || len(subject) > native.SubjectMaxBytes {
			t.Errorf("%s: TransferKey, TransferKeySubject = %q, %q (%v, %v); want %q, %q within %d bytes", row.Name, key, subject, err, subjectErr, row.Key, row.Subject, native.SubjectMaxBytes)
		}
	}
	for _, row := range vectors.TransferKeyRefused {
		if key, err := native.TransferKey(row.SID); err == nil {
			t.Errorf("%s: TransferKey = %q, want a refusal", row.Name, key)
		}
		if subject, err := native.TransferKeySubject(row.SID); err == nil {
			t.Errorf("%s: TransferKeySubject = %q, want a refusal", row.Name, subject)
		}
	}

	longest := 0
	for _, row := range vectors.Valid {
		if row.Followed == nil {
			continue
		}
		transfer, err := native.DecodeTransfer([]byte(row.Value))
		if err != nil || transfer.Commit == nil || len(transfer.Commit.Topics) != len(row.Followed) {
			t.Errorf("%s: DecodeTransfer = %+v, %v; want a commit of %d topics", row.Name, transfer, err, len(row.Followed))
			continue
		}
		// The same state naming its followed subjects in place of their digests is refused.
		if len(row.Followed) > 0 {
			var state map[string]any
			if err := json.Unmarshal([]byte(row.Value), &state); err != nil {
				t.Fatal(err)
			}
			subjects := make([]string, len(row.Followed))
			for i, followed := range row.Followed {
				subjects[i] = followed.Subject
			}
			state["topics"] = subjects
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if named, err := native.DecodeTransfer(raw); err == nil {
				t.Errorf("%s: DecodeTransfer took the state naming its subjects in place of their digests: %+v", row.Name, named)
			}
		}
		for i, followed := range row.Followed {
			topic := transfer.Commit.Topics[i]
			digest, err := native.TopicDigest(followed.Subject)
			key, keyErr := native.TransferTopicKey(transfer.SessionID, transfer.TransferID, topic)
			value, valueErr := native.DecodeTransferTopic([]byte(followed.Subject), topic)
			if err != nil || keyErr != nil || valueErr != nil || digest != topic || key != followed.Key || value != followed.Subject || strings.Contains(row.Value, followed.Subject) {
				t.Errorf("%s: subject %d has the digest %s and key %s (%v, %v, %v); the state names %s and the vector %s", row.Name, i, digest, key, err, keyErr, valueErr, topic, followed.Key)
			}
			longest = max(longest, len(followed.Subject))
		}
	}
	if longest != native.SubjectMaxBytes {
		t.Errorf("the longest followed subject is %d bytes, want one of SubjectMaxBytes, %d", longest, native.SubjectMaxBytes)
	}
}
