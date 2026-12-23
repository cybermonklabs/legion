//go:build natslive

// The context-record vectors, packages/contracts/fixtures/envoy-native/context-records.json, which
// src/envoy-native-context-records.test.ts runs too: the keys of a context's records, the topic
// digest, the head, sync and retirement-request subjects and the change codecs of the context
// operation.

package native_test

import (
	"bytes"
	"encoding/hex"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type contextPartKey struct {
	Part    uint64 `json:"part"`
	Key     string `json:"key"`
	Subject string `json:"subject"`
}

type contextKeyVector struct {
	Name            string           `json:"name"`
	SID             string           `json:"sid"`
	Ctx             string           `json:"ctx"`
	Ckey            string           `json:"ckey"`
	HeadKey         string           `json:"head_key"`
	HeadKeySubject  string           `json:"head_key_subject"`
	HeadSubject     string           `json:"head_subject"`
	Topic           string           `json:"topic"`
	TopicDigest     string           `json:"topic_digest"`
	TopicKey        string           `json:"topic_key"`
	TopicKeySubject string           `json:"topic_key_subject"`
	Authority       []contextPartKey `json:"authority"`
	Change          string           `json:"change"`
	Staged          []contextPartKey `json:"staged"`
}

type sessionKeyVector struct {
	Name                string `json:"name"`
	SID                 string `json:"sid"`
	SlotKey             string `json:"slot_key"`
	SlotKeySubject      string `json:"slot_key_subject"`
	ReadFenceKey        string `json:"read_fence_key"`
	ReadFenceKeySubject string `json:"read_fence_key_subject"`
}

type contextPartRequestVector struct {
	Name   string `json:"name"`
	Body   string `json:"body"`
	Record struct {
		Change string `json:"change"`
		Items  []struct {
			Kind  string `json:"kind"`
			Index uint64 `json:"index"`
			Bytes string `json:"bytes"`
		} `json:"items"`
	} `json:"record"`
}

type contextRecordVectors struct {
	SyncKey        string             `json:"sync_key"`
	SyncKeySubject string             `json:"sync_key_subject"`
	Keys           []contextKeyVector `json:"keys"`
	KeyRefused     []struct {
		Name string `json:"name"`
		SID  string `json:"sid"`
		Ctx  string `json:"ctx"`
	} `json:"key_refused"`
	HeadSourceFilters []string           `json:"head_source_filters"`
	SessionKeys       []sessionKeyVector `json:"session_keys"`
	SessionKeyRefused []struct {
		Name string `json:"name"`
		SID  string `json:"sid"`
	} `json:"session_key_refused"`
	TopicRefused []struct {
		Name  string `json:"name"`
		Topic string `json:"topic"`
	} `json:"topic_refused"`
	PartRefused []struct {
		Name string  `json:"name"`
		Part float64 `json:"part"`
	} `json:"part_refused"`
	ChangeRefused []struct {
		Name   string `json:"name"`
		Change string `json:"change"`
	} `json:"change_refused"`
	TopicDigests []struct {
		Name   string `json:"name"`
		Topic  string `json:"topic"`
		Digest string `json:"digest"`
	} `json:"topic_digests"`
	Subjects           []builderVector            `json:"subjects"`
	SubjectsRefused    []builderVector            `json:"subjects_refused"`
	CommitAnswers      []recordVector             `json:"commit_answers"`
	CommitAnswerRefuse []refusedVector            `json:"commit_answer_refused"`
	PartRequests       []contextPartRequestVector `json:"part_requests"`
	PartRequestRefused []struct {
		Name string `json:"name"`
		Body string `json:"body"`
	} `json:"part_request_refused"`
	Manifests         []recordVector  `json:"manifests"`
	ManifestOrders    []orderVector   `json:"manifest_orders"`
	ManifestRefused   []refusedVector `json:"manifest_refused"`
	PartAnswers       []recordVector  `json:"part_answers"`
	PartAnswerRefused []refusedVector `json:"part_answer_refused"`
	Refusals          []recordVector  `json:"refusals"`
	RefusalRefused    []refusedVector `json:"refusal_refused"`
	Bindings          []recordVector  `json:"bindings"`
	BindingOrders     []orderVector   `json:"binding_orders"`
	BindingRefused    []refusedVector `json:"binding_refused"`
	Challenges        []recordVector  `json:"challenges"`
	ChallengeOrders   []orderVector   `json:"challenge_orders"`
	ChallengeRefused  []refusedVector `json:"challenge_refused"`
	Histories         []struct {
		Name     string          `json:"name"`
		Current  string          `json:"current"`
		Restores historyRestores `json:"restores"`
		History  string          `json:"history"`
	} `json:"histories"`
	HistoryRefused []struct {
		Name     string          `json:"name"`
		Current  string          `json:"current"`
		Restores historyRestores `json:"restores"`
	} `json:"history_refused"`
	ChallengeRecordKeys []struct {
		Name    string `json:"name"`
		Binding string `json:"binding"`
		Key     string `json:"key"`
	} `json:"challenge_record_keys"`
	Watermarks            []recordVector  `json:"watermarks"`
	WatermarkRefused      []refusedVector `json:"watermark_refused"`
	RetirementPairs       []recordVector  `json:"retirement_pairs"`
	RetirementPairRefused []refusedVector `json:"retirement_pair_refused"`
	SourceLimit           struct {
		SourcedHeadBytes    int `json:"sourced_head_bytes"`
		HeaderBlockBytes    int `json:"header_block_bytes"`
		SubjectBytes        int `json:"subject_bytes"`
		SourceLimitMinBytes int `json:"source_limit_min_bytes"`
	} `json:"source_limit"`
}

// orderVector is a form its encoder does not write, its members in another order or padded with
// white space, and the canonical text its decoded value encodes to.
type orderVector struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Canonical string `json:"canonical"`
}

// pastMaximum is whether rows hold a refused value one byte longer than maxBytes.
func pastMaximum(rows []refusedVector, maxBytes int) bool {
	return slices.ContainsFunc(rows, func(row refusedVector) bool { return len(row.Value) == maxBytes+1 })
}

// historyRestores is a history vector's restores as JSON names them.
type historyRestores []struct {
	StreamID        string `json:"stream_id"`
	RestoredThrough uint64 `json:"restored_through"`
}

func (h historyRestores) native() []native.ContextHistoryRestore {
	restores := make([]native.ContextHistoryRestore, len(h))
	for i, restore := range h {
		restores[i] = native.ContextHistoryRestore{StreamID: restore.StreamID, RestoredThrough: restore.RestoredThrough}
	}
	return restores
}

func readContextRecordVectors(t *testing.T) contextRecordVectors {
	t.Helper()
	var vectors contextRecordVectors
	readVectors(t, "context-records", &vectors)
	return vectors
}

// decimalToken is a part index as a key writes it: decimal with no leading zero.
var decimalToken = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// contextChange is the change id the key builders' refusals are tried with.
const contextChange = "5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5"

// contextOfVectors is a context id the key builders' refusals are tried with.
const contextOfVectors = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace"

// partIndex is a vector's part index as the builders' uint64, false where no uint64 holds it (a
// negative index or a fraction), which the Go builders' type refuses.
func partIndex(part float64) (uint64, bool) {
	if part < 0 || part != math.Trunc(part) || part >= math.Exp2(64) {
		return 0, false
	}
	return uint64(part), true
}

// contextSubjectBuilders are the Go twins of the subject builders the vectors name.
var contextSubjectBuilders = map[string]func(args []any) (string, error){
	"contextSubject":     twoTexts(native.ContextSubject),
	"contextSyncSubject": func([]any) (string, error) { return native.ContextSyncSubject, nil },
	"retirementRequestSubject": func(args []any) (string, error) {
		p, err := partition(args)
		return native.RetirementRequestSubject(p), err
	},
}

// Every key of a context's records is its vector at a one-byte, a 254-byte and a bound-length
// session id, and each refused argument is refused: the ckey is the length-prefixed digest of
// envoy-context-key-v1, the session id and the context id, distinct for every (sid, ctx) pair, two
// contexts of one session among them; the head key names both in full and is exactly as long as
// the head subject; a topic-text key is 161 bytes as a subject whatever the session id's length; a
// part index is decimal with no leading zero. The topic digest, the head, sync and
// retirement-request subjects are their vectors, and SubjectProject answers no project for each.
func TestContextRecordKeyVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "context keys", len(vectors.Keys), 6)
	atLeast(t, "context key refusals", len(vectors.KeyRefused), 5)
	atLeast(t, "topic digests", len(vectors.TopicDigests), 4)
	atLeast(t, "context subjects", len(vectors.Subjects), 5)
	if native.ContextSyncKey != vectors.SyncKey || native.ContextSyncKeySubject != vectors.SyncKeySubject {
		t.Errorf("ContextSyncKey, ContextSyncKeySubject = %q, %q; want the shared %q, %q", native.ContextSyncKey, native.ContextSyncKeySubject, vectors.SyncKey, vectors.SyncKeySubject)
	}
	ckeys := map[string]string{}
	var sessionBytes []int
	for _, row := range vectors.Keys {
		got := contextKeyVector{Name: row.Name, SID: row.SID, Ctx: row.Ctx, Topic: row.Topic, Change: row.Change}
		var errs []error
		collect := func(value string, err error) string {
			errs = append(errs, err)
			return value
		}
		got.Ckey = collect(native.ContextCkey(row.SID, row.Ctx))
		got.HeadKey = collect(native.ContextHeadKey(row.SID, row.Ctx))
		got.HeadKeySubject = collect(native.ContextHeadKeySubject(row.SID, row.Ctx))
		got.HeadSubject = collect(native.ContextSubject(row.SID, row.Ctx))
		got.TopicDigest = collect(native.TopicDigest(row.Topic))
		got.TopicKey = collect(native.ContextTopicKey(row.SID, row.Ctx, row.TopicDigest))
		got.TopicKeySubject = collect(native.ContextTopicKeySubject(row.SID, row.Ctx, row.TopicDigest))
		for _, part := range row.Authority {
			got.Authority = append(got.Authority, contextPartKey{
				Part:    part.Part,
				Key:     collect(native.ContextAuthorityKey(row.SID, row.Ctx, part.Part)),
				Subject: collect(native.ContextAuthorityKeySubject(row.SID, row.Ctx, part.Part)),
			})
		}
		for _, part := range row.Staged {
			got.Staged = append(got.Staged, contextPartKey{
				Part:    part.Part,
				Key:     collect(native.ContextStagedKey(row.SID, row.Ctx, row.Change, part.Part)),
				Subject: collect(native.ContextStagedKeySubject(row.SID, row.Ctx, row.Change, part.Part)),
			})
		}
		for _, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", row.Name, err)
			}
		}
		if !reflect.DeepEqual(got, row) {
			t.Errorf("%s: the keys are\n%+v,\nwant\n%+v", row.Name, got, row)
		}
		if len(row.HeadKeySubject) != len(row.HeadSubject) || row.HeadKey != native.ContextHeadKeyToken+"."+row.SID+"."+row.Ctx {
			t.Errorf("%s: head key %q of %d bytes as a subject, head subject of %d", row.Name, row.HeadKey, len(row.HeadKeySubject), len(row.HeadSubject))
		}
		if len(row.TopicKeySubject) != 161 || !strings.HasPrefix(row.TopicKey, row.Ckey+"."+native.ContextTopicKeyToken+".") {
			t.Errorf("%s: topic key subject %q is %d bytes, want 161 under its ckey", row.Name, row.TopicKeySubject, len(row.TopicKeySubject))
		}
		for _, part := range append(slices.Clone(row.Authority), row.Staged...) {
			n := part.Key[strings.LastIndex(part.Key, ".")+1:]
			if n != strconv.FormatUint(part.Part, 10) || !decimalToken.MatchString(n) {
				t.Errorf("%s: part %d is written %q", row.Name, part.Part, n)
			}
		}
		if other, seen := ckeys[row.Ckey]; seen {
			t.Errorf("%s and %s share the ckey %s", row.Name, other, row.Ckey)
		}
		ckeys[row.Ckey] = row.Name
		sessionBytes = append(sessionBytes, len(row.SID))
	}
	for _, want := range []int{1, 254, native.NativeSessionIDMaxBytes} {
		if !slices.Contains(sessionBytes, want) {
			t.Errorf("the key vectors hold no session id of %d bytes", want)
		}
	}

	digest, err := native.TopicDigest("notifications.dispatch.issue.INFRA.>")
	if err != nil {
		t.Fatal(err)
	}
	keyBuilders := func(sid, ctx string) map[string]func() (string, error) {
		return map[string]func() (string, error){
			"ContextCkey":                func() (string, error) { return native.ContextCkey(sid, ctx) },
			"ContextHeadKey":             func() (string, error) { return native.ContextHeadKey(sid, ctx) },
			"ContextHeadKeySubject":      func() (string, error) { return native.ContextHeadKeySubject(sid, ctx) },
			"ContextSubject":             func() (string, error) { return native.ContextSubject(sid, ctx) },
			"ContextTopicKey":            func() (string, error) { return native.ContextTopicKey(sid, ctx, digest) },
			"ContextTopicKeySubject":     func() (string, error) { return native.ContextTopicKeySubject(sid, ctx, digest) },
			"ContextAuthorityKey":        func() (string, error) { return native.ContextAuthorityKey(sid, ctx, 0) },
			"ContextAuthorityKeySubject": func() (string, error) { return native.ContextAuthorityKeySubject(sid, ctx, 0) },
			"ContextStagedKey":           func() (string, error) { return native.ContextStagedKey(sid, ctx, contextChange, 0) },
			"ContextStagedKeySubject":    func() (string, error) { return native.ContextStagedKeySubject(sid, ctx, contextChange, 0) },
		}
	}
	pastTheBound := false
	for _, row := range vectors.KeyRefused {
		pastTheBound = pastTheBound || len(row.SID) == native.NativeSessionIDMaxBytes+1
		for name, build := range keyBuilders(row.SID, row.Ctx) {
			if got, err := build(); err == nil {
				t.Errorf("%s: %s = %q, want a refusal", row.Name, name, got)
			}
		}
	}
	if !pastTheBound {
		t.Errorf("the key refusals hold no session id a byte past NativeSessionIDMaxBytes")
	}
	for _, row := range vectors.TopicRefused {
		if got, err := native.ContextTopicKey("ses_a", contextOfVectors, row.Topic); err == nil {
			t.Errorf("%s: ContextTopicKey = %q, want a refusal", row.Name, got)
		}
		if got, err := native.ContextTopicKeySubject("ses_a", contextOfVectors, row.Topic); err == nil {
			t.Errorf("%s: ContextTopicKeySubject = %q, want a refusal", row.Name, got)
		}
	}
	for _, row := range vectors.PartRefused {
		part, ok := partIndex(row.Part)
		if !ok {
			continue
		}
		if got, err := native.ContextAuthorityKey("ses_a", contextOfVectors, part); err == nil {
			t.Errorf("%s: ContextAuthorityKey = %q, want a refusal", row.Name, got)
		}
		if got, err := native.ContextStagedKey("ses_a", contextOfVectors, contextChange, part); err == nil {
			t.Errorf("%s: ContextStagedKey = %q, want a refusal", row.Name, got)
		}
	}
	for _, row := range vectors.ChangeRefused {
		if got, err := native.ContextStagedKey("ses_a", contextOfVectors, row.Change, 0); err == nil {
			t.Errorf("%s: ContextStagedKey = %q, want a refusal", row.Name, got)
		}
		if got, err := native.ContextStagedKeySubject("ses_a", contextOfVectors, row.Change, 0); err == nil {
			t.Errorf("%s: ContextStagedKeySubject = %q, want a refusal", row.Name, got)
		}
	}

	var empty, multiByte, atSubjectMax bool
	for _, row := range vectors.TopicDigests {
		if got, err := native.TopicDigest(row.Topic); err != nil || got != row.Digest {
			t.Errorf("%s: TopicDigest = %q, %v; want %q", row.Name, got, err, row.Digest)
		}
		empty = empty || row.Topic == ""
		multiByte = multiByte || len(row.Topic) > utf8.RuneCountInString(row.Topic)
		atSubjectMax = atSubjectMax || len(row.Topic) == native.SubjectMaxBytes
	}
	if !empty || !multiByte || !atSubjectMax {
		t.Errorf("the topic digest vectors hold an empty topic %t, a multi-byte topic %t and a topic of SubjectMaxBytes %t; want each", empty, multiByte, atSubjectMax)
	}

	subjects := []string{}
	for _, row := range vectors.Subjects {
		build, ok := contextSubjectBuilders[row.Fn]
		if !ok {
			t.Errorf("the shared vectors name a builder, %s, with no Go twin", row.Fn)
			continue
		}
		if got, err := build(row.Args); err != nil || got != row.Want {
			t.Errorf("%s(%v) = %q, %v; want %q", row.Fn, row.Args, got, err, row.Want)
		}
		subjects = append(subjects, row.Want)
	}
	for _, row := range vectors.SubjectsRefused {
		build, ok := contextSubjectBuilders[row.Fn]
		if !ok {
			t.Errorf("the shared vectors name a builder, %s, with no Go twin", row.Fn)
			continue
		}
		if got, err := build(row.Args); err == nil {
			t.Errorf("%s(%v) = %q, want a refusal", row.Fn, row.Args, got)
		}
	}
	if !slices.Contains(subjects, native.ContextSyncSubject) || !slices.ContainsFunc(subjects, func(s string) bool { return strings.HasPrefix(s, native.RetirePrefix) }) {
		t.Errorf("the subject vectors %q hold no sync subject or no retirement-request subject", subjects)
	}
	for _, row := range vectors.Keys {
		subjects = append(subjects, row.HeadSubject)
	}
	for _, subject := range subjects {
		if project, repo, ok := contracts.SubjectProject(subject); project != contracts.NoProject || repo != "" || !ok {
			t.Errorf("SubjectProject(%q) = %q, %q, %t; want no project", subject, project, repo, ok)
		}
	}
}

// filterTakes reports whether the NATS filter pattern, whose * stands for one token and > for one
// or more, takes subject.
func filterTakes(pattern, subject string) bool {
	want, got := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range want {
		if token == ">" {
			return len(got) > i
		}
		if i >= len(got) || (token != "*" && token != got[i]) {
			return false
		}
	}
	return len(want) == len(got)
}

// A session's slot key s.<sid> and read-fence key r.<sid> are their vectors at a one-byte, a
// 254-byte and a bound-length session id. Neither is taken by a filter of the head source, which
// takes every head key and the sync key, so the source of the bucket into ENVOY_NOTIFICATIONS
// stores neither; each is shorter than the session's head key, so neither moves the native
// session-id bound; and each builder refuses a session id a byte past the bound.
func TestContextSlotAndFenceKeyVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "session keys", len(vectors.SessionKeys), 4)
	atLeast(t, "session key refusals", len(vectors.SessionKeyRefused), 4)
	headSourceTakes := func(subject string) bool {
		return slices.ContainsFunc(vectors.HeadSourceFilters, func(filter string) bool { return filterTakes(filter, subject) })
	}
	heads := []string{native.ContextSyncKeySubject}
	for _, row := range vectors.Keys {
		heads = append(heads, row.HeadKeySubject)
	}
	for _, subject := range heads {
		if !headSourceTakes(subject) {
			t.Errorf("no head source filter of %q takes %q", vectors.HeadSourceFilters, subject)
		}
	}
	var sessionBytes []int
	for _, row := range vectors.SessionKeys {
		got := sessionKeyVector{Name: row.Name, SID: row.SID}
		var errs []error
		collect := func(value string, err error) string {
			errs = append(errs, err)
			return value
		}
		got.SlotKey = collect(native.ContextSlotKey(row.SID))
		got.SlotKeySubject = collect(native.ContextSlotKeySubject(row.SID))
		got.ReadFenceKey = collect(native.ContextReadFenceKey(row.SID))
		got.ReadFenceKeySubject = collect(native.ContextReadFenceKeySubject(row.SID))
		headKey := collect(native.ContextHeadKey(row.SID, contextOfVectors))
		for _, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", row.Name, err)
			}
		}
		if got != row {
			t.Errorf("%s: the keys are\n%+v,\nwant\n%+v", row.Name, got, row)
		}
		for _, subject := range []string{row.SlotKeySubject, row.ReadFenceKeySubject} {
			if headSourceTakes(subject) {
				t.Errorf("%s: a head source filter of %q takes %q", row.Name, vectors.HeadSourceFilters, subject)
			}
		}
		if len(row.SlotKey) >= len(headKey) || len(row.ReadFenceKey) >= len(headKey) {
			t.Errorf("%s: the slot key is %d bytes and the read-fence key %d; want each shorter than the head key's %d", row.Name, len(row.SlotKey), len(row.ReadFenceKey), len(headKey))
		}
		sessionBytes = append(sessionBytes, len(row.SID))
	}
	for _, want := range []int{1, 254, native.NativeSessionIDMaxBytes} {
		if !slices.Contains(sessionBytes, want) {
			t.Errorf("the session key vectors hold no session id of %d bytes", want)
		}
	}

	pastTheBound := false
	for _, row := range vectors.SessionKeyRefused {
		pastTheBound = pastTheBound || len(row.SID) == native.NativeSessionIDMaxBytes+1
		for name, build := range map[string]func(string) (string, error){
			"ContextSlotKey":             native.ContextSlotKey,
			"ContextSlotKeySubject":      native.ContextSlotKeySubject,
			"ContextReadFenceKey":        native.ContextReadFenceKey,
			"ContextReadFenceKeySubject": native.ContextReadFenceKeySubject,
		} {
			if got, err := build(row.SID); err == nil {
				t.Errorf("%s: %s = %q, want a refusal", row.Name, name, got)
			}
		}
	}
	if !pastTheBound {
		t.Errorf("the session key refusals hold no session id a byte past NativeSessionIDMaxBytes")
	}
}

func commitAnswerFields(a native.ContextCommitAnswer) map[string]any {
	return map[string]any{
		"change":              a.Change,
		"seq":                 float64(a.Seq),
		"registration_seq":    float64(a.RegistrationSeq),
		"registration_stream": a.RegistrationStream,
		"watermark":           watermarkFields(a.Watermark),
	}
}

func watermarkFields(w native.ContextWatermark) map[string]any {
	return map[string]any{"seq": float64(w.Seq), "at": w.At.UTC().Format(time.RFC3339Nano)}
}

func manifestFields(m native.ContextManifest) map[string]any {
	topics := make([]any, len(m.Topics))
	for i, topic := range m.Topics {
		topics[i] = map[string]any{"t": topic.Digest, "f": topic.Follows}
	}
	fields := map[string]any{"change": m.Change, "kind": m.Kind, "topics": topics, "parts": float64(m.Parts)}
	if m.Acknowledges != nil {
		fields["acknowledges"] = bindingFields(*m.Acknowledges)
	}
	return fields
}

// bindingTimeLayout is a binding's time as a vector writes it: nine fraction digits.
const bindingTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

func bindingFields(b native.ContextBinding) map[string]any {
	fields := map[string]any{
		"context":    b.Context,
		"generation": b.Generation,
		"revision":   float64(b.Revision),
		"state":      b.State,
		"history":    b.History,
		"reason":     b.Reason,
		"at":         b.At.UTC().Format(bindingTimeLayout),
	}
	if b.Retirement != nil {
		fields["retirement"] = map[string]any{"seq": float64(b.Retirement.Seq), "stream": b.Retirement.Stream}
	}
	return fields
}

func challengeFields(a native.ContextChallenge) map[string]any {
	fields := map[string]any{"change": a.Change, "challenge": bindingFields(a.Challenge)}
	if !a.GenerationSeen.IsZero() {
		fields["generation_seen"] = a.GenerationSeen.UTC().Format(bindingTimeLayout)
	}
	return fields
}

// Each change codec writes its vector's bytes from its record and reads its record back from them:
// a commit answer naming registration_seq and registration_stream, a part request whose items give
// back their bytes unchanged (one of them no UTF-8 text), a manifest of each kind, a part answer and
// a refusal answer of each of the nine words, retired and unknown among them; a manifest padded
// with white space to exactly ContextManifestMaxBytes, or its acknowledges to the binding's
// maximum, decodes to the record its canonical text encodes; and each refused vector is refused,
// for its reason where it names one, a body that is not UTF-8 and a manifest a byte past its
// maximum among them.
func TestContextChangeCodecVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "commit answers", len(vectors.CommitAnswers), 3)
	atLeast(t, "commit answer refusals", len(vectors.CommitAnswerRefuse), 22)
	atLeast(t, "part requests", len(vectors.PartRequests), 4)
	atLeast(t, "part request refusals", len(vectors.PartRequestRefused), 14)
	atLeast(t, "manifests", len(vectors.Manifests), 5)
	atLeast(t, "manifest orders", len(vectors.ManifestOrders), 2)
	atLeast(t, "manifest refusals", len(vectors.ManifestRefused), 23)
	atLeast(t, "part answers", len(vectors.PartAnswers), 2)
	atLeast(t, "part answer refusals", len(vectors.PartAnswerRefused), 5)
	atLeast(t, "refusal answers", len(vectors.Refusals), 9)
	atLeast(t, "refusal answer refusals", len(vectors.RefusalRefused), 7)

	for _, row := range vectors.CommitAnswers {
		a, err := native.DecodeContextCommitAnswer([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextCommitAnswer = %v", row.Name, err)
			continue
		}
		if got, want := commitAnswerFields(a), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextCommitAnswer(a); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextCommitAnswer = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
	}
	kinds := map[string]bool{}
	for _, row := range vectors.Manifests {
		m, err := native.DecodeContextManifest([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextManifest = %v", row.Name, err)
			continue
		}
		if got, want := manifestFields(m), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextManifest(m); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextManifest = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
		kinds[m.Kind] = true
	}
	for _, kind := range []string{native.ContextChangeRegistration, native.ContextChangeFollow, native.ContextChangeUnfollow, native.ContextChangeRetirement} {
		if !kinds[kind] {
			t.Errorf("no manifest vector of the kind %s", kind)
		}
	}
	manifestAtMaximum := false
	for _, row := range vectors.ManifestOrders {
		manifestAtMaximum = manifestAtMaximum || len(row.Value) == native.ContextManifestMaxBytes
		m, err := native.DecodeContextManifest([]byte(row.Value))
		encoded, encodeErr := native.EncodeContextManifest(m)
		if err != nil || encodeErr != nil || row.Value == row.Canonical || string(encoded) != row.Canonical {
			t.Errorf("%s: decoded and encoded again to %s (%v, %v), want %s", row.Name, encoded, err, encodeErr, row.Canonical)
		}
	}
	for _, row := range vectors.PartAnswers {
		a, err := native.DecodeContextPartAnswer([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextPartAnswer = %v", row.Name, err)
			continue
		}
		if got, want := (map[string]any{"change": a.Change, "stored": float64(a.Stored)}), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextPartAnswer(a); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextPartAnswer = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
	}
	var words []string
	for _, row := range vectors.Refusals {
		a, err := native.DecodeContextRefusal([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextRefusal = %v", row.Name, err)
			continue
		}
		if got, want := (map[string]any{"change": a.Change, "refused": a.Refused, "retry_after_ms": float64(a.RetryAfterMs)}), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextRefusal(a); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextRefusal = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
		words = append(words, a.Refused)
	}
	// The spec's words, written here as it writes them, so that a word gone from the generated list
	// fails this run rather than its build.
	if want := []string{"too_many_topics", "too_many_contexts", "transfer_pending", "unavailable", "text_missing", "authority_missing", "authority_mismatch", "retired", "unknown"}; !slices.Equal(words, want) {
		t.Errorf("the refusal answers name %q, want each of %q", words, want)
	}
	notText := 0
	for _, row := range vectors.PartRequests {
		body, err := hex.DecodeString(row.Body)
		if err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		r, err := native.DecodeContextPartRequest(body)
		if err != nil {
			t.Errorf("%s: DecodeContextPartRequest = %v", row.Name, err)
			continue
		}
		want := native.ContextPartRequest{Change: row.Record.Change}
		for _, item := range row.Record.Items {
			raw, err := hex.DecodeString(item.Bytes)
			if err != nil {
				t.Fatalf("%s: %v", row.Name, err)
			}
			want.Items = append(want.Items, native.ContextPartItem{Kind: item.Kind, Index: item.Index, Bytes: raw})
			if !utf8.Valid(raw) {
				notText++
			}
		}
		if !reflect.DeepEqual(r, want) {
			t.Errorf("%s: decoded %+v, want %+v", row.Name, r, want)
		}
		if encoded, err := native.EncodeContextPartRequest(want); err != nil || !bytes.Equal(encoded, body) {
			t.Errorf("%s: EncodeContextPartRequest = %x, %v; want %s", row.Name, encoded, err, row.Body)
		}
	}
	if notText == 0 {
		t.Errorf("no part request vector carries an item that is no UTF-8 text")
	}

	refused := func(form string, rows []refusedVector, decode func([]byte) error) {
		for _, row := range rows {
			if err := decode(row.body()); !refusedFor(err, row.Reason) {
				t.Errorf("%s %s: decoded (%v), want a refusal %s", form, row.Name, err, row.Reason)
			}
		}
	}
	refused("commit answer", vectors.CommitAnswerRefuse, func(raw []byte) error { _, err := native.DecodeContextCommitAnswer(raw); return err })
	refused("manifest", vectors.ManifestRefused, func(raw []byte) error { _, err := native.DecodeContextManifest(raw); return err })
	refused("part answer", vectors.PartAnswerRefused, func(raw []byte) error { _, err := native.DecodeContextPartAnswer(raw); return err })
	refused("refusal answer", vectors.RefusalRefused, func(raw []byte) error { _, err := native.DecodeContextRefusal(raw); return err })
	for _, row := range vectors.PartRequestRefused {
		body, err := hex.DecodeString(row.Body)
		if err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		if r, err := native.DecodeContextPartRequest(body); err == nil {
			t.Errorf("part request %s: decoded %+v, want a refusal", row.Name, r)
		}
	}
	if !slices.ContainsFunc(vectors.ManifestRefused, func(row refusedVector) bool { return row.Name == "a manifest of another kind" }) {
		t.Errorf("no manifest refusal of another kind")
	}
	if !manifestAtMaximum || !pastMaximum(vectors.ManifestRefused, native.ContextManifestMaxBytes) {
		t.Errorf("the manifest vectors do not hold both a manifest of ContextManifestMaxBytes bytes and one a byte longer")
	}
}

// TestContextChallengeVectors runs the binding and challenge answer vectors, which
// src/envoy-native-context-records.test.ts runs too: each encodes to its value from its record and
// decodes back to its record, a retired binding with its retirement's pair and an unknown one with
// none, an answer with and without generation_seen; each decodes from its members in any order, or
// padded with white space to exactly its maximum (a binding in a challenge answer to the
// binding's), to the record its canonical text encodes; and each refused vector is refused, for its
// reason where it names one, each form a byte past its maximum among them.
func TestContextChallengeVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "bindings", len(vectors.Bindings), 2)
	atLeast(t, "binding orders", len(vectors.BindingOrders), 3)
	atLeast(t, "binding refusals", len(vectors.BindingRefused), 28)
	atLeast(t, "challenges", len(vectors.Challenges), 2)
	atLeast(t, "challenge orders", len(vectors.ChallengeOrders), 3)
	atLeast(t, "challenge refusals", len(vectors.ChallengeRefused), 12)

	var reasons []string
	for _, row := range vectors.Bindings {
		b, err := native.DecodeContextBinding([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextBinding = %v", row.Name, err)
			continue
		}
		if got, want := bindingFields(b), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextBinding(b); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextBinding = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
		reasons = append(reasons, b.Reason)
	}
	if want := []string{"retired", "unknown"}; !slices.Equal(reasons, want) {
		t.Errorf("the bindings name the reasons %q, want %q", reasons, want)
	}
	for _, row := range vectors.Challenges {
		a, err := native.DecodeContextChallenge([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextChallenge = %v", row.Name, err)
			continue
		}
		if got, want := challengeFields(a), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextChallenge(a); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextChallenge = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
	}
	var bindingAtMaximum, challengeAtMaximum bool
	for _, row := range vectors.BindingOrders {
		bindingAtMaximum = bindingAtMaximum || len(row.Value) == native.ContextBindingMaxBytes
		b, err := native.DecodeContextBinding([]byte(row.Value))
		encoded, encodeErr := native.EncodeContextBinding(b)
		if err != nil || encodeErr != nil || row.Value == row.Canonical || string(encoded) != row.Canonical {
			t.Errorf("%s: decoded and encoded again to %s (%v, %v), want %s", row.Name, encoded, err, encodeErr, row.Canonical)
		}
	}
	for _, row := range vectors.ChallengeOrders {
		challengeAtMaximum = challengeAtMaximum || len(row.Value) == native.ContextChallengeMaxBytes
		a, err := native.DecodeContextChallenge([]byte(row.Value))
		encoded, encodeErr := native.EncodeContextChallenge(a)
		if err != nil || encodeErr != nil || row.Value == row.Canonical || string(encoded) != row.Canonical {
			t.Errorf("%s: decoded and encoded again to %s (%v, %v), want %s", row.Name, encoded, err, encodeErr, row.Canonical)
		}
	}
	for form, rows := range map[string][]refusedVector{"binding": vectors.BindingRefused, "challenge answer": vectors.ChallengeRefused} {
		for _, row := range rows {
			var err error
			if form == "binding" {
				_, err = native.DecodeContextBinding(row.body())
			} else {
				_, err = native.DecodeContextChallenge(row.body())
			}
			if !refusedFor(err, row.Reason) {
				t.Errorf("%s %s: decoded (%v), want a refusal %s", form, row.Name, err, row.Reason)
			}
		}
	}
	if !bindingAtMaximum || !pastMaximum(vectors.BindingRefused, native.ContextBindingMaxBytes) {
		t.Errorf("the binding vectors do not hold both a binding of ContextBindingMaxBytes bytes and one a byte longer")
	}
	if !challengeAtMaximum || !pastMaximum(vectors.ChallengeRefused, native.ContextChallengeMaxBytes) {
		t.Errorf("the challenge vectors do not hold both a challenge answer of ContextChallengeMaxBytes bytes and one a byte longer")
	}
}

// TestContextWatermarkAndRetirementPairVectors runs the watermark and retirement-pair vectors,
// which src/envoy-native-context-records.test.ts runs too: each piece encodes on its own to its
// value from its record and decodes back to its record, and each refused vector is refused.
func TestContextWatermarkAndRetirementPairVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "watermarks", len(vectors.Watermarks), 3)
	atLeast(t, "watermark refusals", len(vectors.WatermarkRefused), 9)
	atLeast(t, "retirement pairs", len(vectors.RetirementPairs), 2)
	atLeast(t, "retirement pair refusals", len(vectors.RetirementPairRefused), 8)
	for _, row := range vectors.Watermarks {
		w, err := native.DecodeContextWatermark([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextWatermark = %v", row.Name, err)
			continue
		}
		if got, want := watermarkFields(w), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextWatermark(w); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextWatermark = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
	}
	for _, row := range vectors.RetirementPairs {
		p, err := native.DecodeContextRetirementPair([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeContextRetirementPair = %v", row.Name, err)
			continue
		}
		if got, want := (map[string]any{"seq": float64(p.Seq), "stream": p.Stream}), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %v, want %v", row.Name, got, want)
		}
		if encoded, err := native.EncodeContextRetirementPair(p); err != nil || string(encoded) != row.Value {
			t.Errorf("%s: EncodeContextRetirementPair = %s, %v; want %s", row.Name, encoded, err, row.Value)
		}
	}
	for _, row := range vectors.WatermarkRefused {
		if w, err := native.DecodeContextWatermark(row.body()); !refusedFor(err, row.Reason) {
			t.Errorf("watermark %s: decoded %+v (%v), want a refusal %s", row.Name, w, err, row.Reason)
		}
	}
	for _, row := range vectors.RetirementPairRefused {
		if p, err := native.DecodeContextRetirementPair(row.body()); !refusedFor(err, row.Reason) {
			t.Errorf("retirement pair %s: decoded %+v (%v), want a refusal %s", row.Name, p, err, row.Reason)
		}
	}
}

// TestContextHistoryVectors runs the history vectors: each history is the length-prefixed digest
// of ContextHistoryTag over the current identity and each restore's identity and restored_through
// in chain order, every vector's another, and an identity that is no stream identity or a
// restored_through past JSONSequenceMax is refused.
func TestContextHistoryVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "histories", len(vectors.Histories), 6)
	atLeast(t, "history refusals", len(vectors.HistoryRefused), 3)
	seen := map[string]string{}
	for _, row := range vectors.Histories {
		history, err := native.ContextHistory(row.Current, row.Restores.native())
		if err != nil || history != row.History {
			t.Errorf("%s: ContextHistory = %s (%v), want %s", row.Name, history, err, row.History)
		}
		if other, taken := seen[row.History]; taken {
			t.Errorf("%s and %s share the history %s", other, row.Name, row.History)
		}
		seen[row.History] = row.Name
	}
	for _, row := range vectors.HistoryRefused {
		if history, err := native.ContextHistory(row.Current, row.Restores.native()); err == nil {
			t.Errorf("%s: ContextHistory = %s, want a refusal", row.Name, history)
		}
	}
}

// TestGapChallengeRecordKeyVectors runs the record keys of the challenge form: a challenge's report
// is keyed by its binding's canonical text, at included, so a binding decoded from its members in
// any order gives the canonical text's key, and a binding read a nanosecond later or against
// another history another key.
func TestGapChallengeRecordKeyVectors(t *testing.T) {
	t.Parallel()
	vectors := readContextRecordVectors(t)
	atLeast(t, "challenge record keys", len(vectors.ChallengeRecordKeys), 5)
	keyOf := map[string]string{}
	for _, row := range vectors.ChallengeRecordKeys {
		b, err := native.DecodeContextBinding([]byte(row.Binding))
		if err != nil {
			t.Errorf("%s: DecodeContextBinding = %v", row.Name, err)
			continue
		}
		key, err := native.GapChallengeRecordKey(b)
		if err != nil || key != row.Key {
			t.Errorf("%s: GapChallengeRecordKey = %s (%v), want %s", row.Name, key, err, row.Key)
		}
		canonical, err := native.EncodeContextBinding(b)
		if err != nil {
			t.Fatalf("%s: EncodeContextBinding = %v", row.Name, err)
		}
		if other, seen := keyOf[string(canonical)]; seen && other != row.Key {
			t.Errorf("%s: key %s, while the same canonical binding has %s", row.Name, row.Key, other)
		}
		keyOf[string(canonical)] = row.Key
	}
	owners := map[string]bool{}
	for _, key := range keyOf {
		if owners[key] {
			t.Errorf("two canonical bindings share the key %s", key)
		}
		owners[key] = true
	}
	if len(keyOf) >= len(vectors.ChallengeRecordKeys) {
		t.Errorf("no vector decodes from another order to a binding another vector holds")
	}
}

// largestBinding is the largest binding: every digest and stream identity at its 64 characters,
// both numbers at JSONSequenceMax and a retirement, which an unknown binding does not carry.
func largestBinding() native.ContextBinding {
	return native.ContextBinding{
		Context:    strings.Repeat("f", 64),
		Generation: strings.Repeat("s", 64),
		Revision:   native.JSONSequenceMax,
		State:      strings.Repeat("f", 64),
		History:    strings.Repeat("f", 64),
		Reason:     native.ContextChallengeRetired,
		Retirement: &native.ContextRetirementPair{Seq: native.JSONSequenceMax, Stream: strings.Repeat("s", 64)},
		At:         longestTime,
	}
}

// longestTime is a time whose canonical text is the longest, nine fractional digits.
var longestTime = time.Date(2026, 12, 12, 15, 4, 5, 123456789, time.UTC)

// contextManifestTopics is count distinct topic digests, each not followed, the longer boolean.
func contextManifestTopics(t *testing.T, count int) []native.ContextManifestTopic {
	t.Helper()
	topics := make([]native.ContextManifestTopic, count)
	for i := range topics {
		digest, err := native.TopicDigest("topic." + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		topics[i] = native.ContextManifestTopic{Digest: digest}
	}
	return topics
}

// filledContextItems is staged authority parts that fill a part request body to exactly bodyBytes
// bytes: a version byte, a 32-character change id and two items of 17 bytes before their bytes.
func filledContextItems(bodyBytes int) []native.ContextPartItem {
	const first = 262_144
	return []native.ContextPartItem{
		{Kind: native.ContextPartStagedAuthorityPart, Index: native.JSONSequenceMax, Bytes: make([]byte, first)},
		{Kind: native.ContextPartStagedAuthorityPart, Index: native.JSONSequenceMax - 1, Bytes: make([]byte, bodyBytes-1-32-2*17-first)},
	}
}

// The largest legal case of each form, built with the real encoders, fits its stated maximum, and
// each encoder refuses a value past it: a number past JSONSequenceMax, a body a byte past
// ContextPartRequestMaxBytes and a manifest of one topic more than ContextManifestMaxTopics. The
// binding at 509 bytes, the challenge answer at 624 and the manifest that acknowledges it at 43,130
// are the largest with 16-digit numbers, within the declared 517, 632 and 43,144, which count
// 20-digit numbers. The binding_orders, challenge_orders and manifest_orders vectors reach each
// maximum exactly with white space.
func TestContextChangeCodecSizes(t *testing.T) {
	t.Parallel()
	maxima := []int{native.ContextCommitAnswerMaxBytes, native.ContextBindingMaxBytes, native.ContextChallengeMaxBytes, native.ContextPartRequestMaxBytes, native.ContextManifestMaxBytes, native.ContextManifestMaxTopics, native.ContextPartAnswerMaxBytes, native.ContextRefusalMaxBytes}
	if want := []int{293, 517, 632, 524288, 43144, 512, 81, 120}; !slices.Equal(maxima, want) {
		t.Fatalf("the context operation's maxima are %v, want %v", maxima, want)
	}
	commit, err := native.EncodeContextCommitAnswer(native.ContextCommitAnswer{
		Change:             contextChange,
		Seq:                native.JSONSequenceMax,
		RegistrationSeq:    native.JSONSequenceMax,
		RegistrationStream: strings.Repeat("f", 64),
		Watermark:          native.ContextWatermark{Seq: native.JSONSequenceMax, At: longestTime},
	})
	if err != nil || len(commit) > native.ContextCommitAnswerMaxBytes {
		t.Errorf("the largest commit answer is %d bytes (%v), want at most %d", len(commit), err, native.ContextCommitAnswerMaxBytes)
	}
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: contextChange, Items: filledContextItems(native.ContextPartRequestMaxBytes)})
	if err != nil || len(body) != native.ContextPartRequestMaxBytes {
		t.Errorf("the largest part request body is %d bytes (%v), want %d", len(body), err, native.ContextPartRequestMaxBytes)
	} else if r, err := native.DecodeContextPartRequest(body); err != nil || len(r.Items) != 2 {
		t.Errorf("the largest part request body decodes to %d items, %v", len(r.Items), err)
	}
	largest := largestBinding()
	manifest, err := native.EncodeContextManifest(native.ContextManifest{
		Change:       contextChange,
		Kind:         native.ContextChangeRegistration,
		Topics:       contextManifestTopics(t, native.ContextManifestMaxTopics),
		Parts:        native.JSONSequenceMax,
		Acknowledges: &largest,
	})
	if err != nil || len(manifest) > native.ContextManifestMaxBytes || len(manifest) != 43_130 {
		t.Errorf("the largest manifest is %d bytes (%v), want 43,130, at most %d", len(manifest), err, native.ContextManifestMaxBytes)
	}
	binding, err := native.EncodeContextBinding(largest)
	if err != nil || len(binding) > native.ContextBindingMaxBytes || len(binding) != 509 {
		t.Errorf("the largest binding is %d bytes (%v), want 509, at most %d", len(binding), err, native.ContextBindingMaxBytes)
	}
	challenge, err := native.EncodeContextChallenge(native.ContextChallenge{Change: contextChange, Challenge: largest, GenerationSeen: longestTime})
	if err != nil || len(challenge) > native.ContextChallengeMaxBytes || len(challenge) != 624 {
		t.Errorf("the largest challenge answer is %d bytes (%v), want 624, at most %d", len(challenge), err, native.ContextChallengeMaxBytes)
	}
	partAnswer, err := native.EncodeContextPartAnswer(native.ContextPartAnswer{Change: contextChange, Stored: native.JSONSequenceMax})
	if err != nil || len(partAnswer) > native.ContextPartAnswerMaxBytes {
		t.Errorf("the largest part answer is %d bytes (%v), want at most %d", len(partAnswer), err, native.ContextPartAnswerMaxBytes)
	}
	refusal, err := native.EncodeContextRefusal(native.ContextRefusal{Change: contextChange, Refused: native.ContextRefusalAuthorityMismatch, RetryAfterMs: native.JSONSequenceMax})
	if err != nil || len(refusal) > native.ContextRefusalMaxBytes {
		t.Errorf("the largest refusal answer is %d bytes (%v), want at most %d", len(refusal), err, native.ContextRefusalMaxBytes)
	}

	const past = native.JSONSequenceMax + 1
	pastTheMaximum := map[string]func() ([]byte, error){
		"a part request body a byte past its maximum": func() ([]byte, error) {
			return native.EncodeContextPartRequest(native.ContextPartRequest{Change: contextChange, Items: filledContextItems(native.ContextPartRequestMaxBytes + 1)})
		},
		"a manifest of one topic past its maximum": func() ([]byte, error) {
			return native.EncodeContextManifest(native.ContextManifest{Change: contextChange, Kind: native.ContextChangeRegistration, Topics: contextManifestTopics(t, native.ContextManifestMaxTopics+1)})
		},
		"a commit answer's seq past JSONSequenceMax": func() ([]byte, error) {
			return native.EncodeContextCommitAnswer(native.ContextCommitAnswer{Change: contextChange, Seq: past, RegistrationSeq: 1, RegistrationStream: strings.Repeat("f", 64), Watermark: native.ContextWatermark{At: longestTime}})
		},
		"a manifest's parts past JSONSequenceMax": func() ([]byte, error) {
			return native.EncodeContextManifest(native.ContextManifest{Change: contextChange, Kind: native.ContextChangeFollow, Parts: past})
		},
		"a part answer's count past JSONSequenceMax": func() ([]byte, error) {
			return native.EncodeContextPartAnswer(native.ContextPartAnswer{Change: contextChange, Stored: past})
		},
		"a refusal's retry interval past JSONSequenceMax": func() ([]byte, error) {
			return native.EncodeContextRefusal(native.ContextRefusal{Change: contextChange, Refused: native.ContextRefusalUnavailable, RetryAfterMs: past})
		},
		"a binding's revision past JSONSequenceMax": func() ([]byte, error) {
			over := largestBinding()
			over.Revision = past
			return native.EncodeContextBinding(over)
		},
		"a challenge answer whose binding's retirement is past JSONSequenceMax": func() ([]byte, error) {
			over := largestBinding()
			over.Retirement.Seq = past
			return native.EncodeContextChallenge(native.ContextChallenge{Change: contextChange, Challenge: over})
		},
		"an unknown binding that names a retirement": func() ([]byte, error) {
			over := largestBinding()
			over.Reason = native.ContextChallengeUnknown
			return native.EncodeContextBinding(over)
		},
	}
	for name, encode := range pastTheMaximum {
		if encoded, err := encode(); err == nil {
			t.Errorf("%s: encoded %d bytes, want a refusal", name, len(encoded))
		}
	}
	if r, err := native.DecodeContextPartRequest(bytes.Repeat([]byte{1}, native.ContextPartRequestMaxBytes+1)); err == nil {
		t.Errorf("a part request body a byte past its maximum decoded to %d items, want a refusal", len(r.Items))
	}
}
