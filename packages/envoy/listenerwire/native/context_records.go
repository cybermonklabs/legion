package native

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// The keys of a session context's records in the envoy_context_records bucket, the topic digest
// that names a topic's text, and the codecs of the session's context operation: the commit answer,
// and the part request, the manifest, the part answer and the refusal answer of a change in parts.
// They are the twins of packages/contracts' src/envoy-native-context-records.ts, and
// fixtures/envoy-native/context-records.json holds both languages to the same keys and bytes. The
// values these keys hold, and their maxima, are the catch-up service's contracts, and none is read
// here: the part request carries a topic's text and a staged authority part as opaque bytes, and the
// manifest names topics by digest and authority parts by count. The head subject, the sync subject
// and the retirement-request subject are in subjects.go (ContextSubject, ContextSyncSubject,
// RetirementRequestSubject).
//
// The commit answer, the manifest, the part answer and the refusal answer are JSON in the rules of
// the context records: one object with no white space and its fields in the order each encoder
// writes them, v first; digests as 64 lowercase hexadecimal characters and the change id, 128
// random bits, as 32; every number a whole number in decimal from 0 to JSONSequenceMax; and a time
// as its canonical text (canonicalTime). Each decoder refuses text checkJSONText refuses, a v other
// than ContextChangeVersion, a missing or unknown field, a value of another form and an encoding
// past its maximum, and each encoder refuses what its decoder refuses.
//
// The part request is binary, since an authority part is a byte range of UTF-8 text that may end
// inside a character: the version byte ContextChangeVersion, the change id as its 32 ASCII
// characters, then one or more items, each its kind's byte (its index in contextPartKinds plus one),
// its part index and its length, each an unsigned 64-bit big-endian integer, and that many bytes. A
// topic text's part index is 0, and a part index is at most JSONSequenceMax, as a key's is.

const (
	// contextPartRequestHeadBytes is a part request's version byte and change id, before its first
	// item.
	contextPartRequestHeadBytes = 1 + randomIDHexLength
	// contextPartItemHeadBytes is an item's kind byte, part index and length, before its bytes.
	contextPartItemHeadBytes = 1 + 8 + 8
)

// TopicDigest is the topic digest: textDigest of TopicDigestTag over the topic's UTF-8 bytes, so a
// topic text stored under its key proves itself, and the key is as long whatever the topic's length.
// A topic that is not UTF-8 is refused.
func TopicDigest(topic string) (string, error) {
	return textDigest(TopicDigestTag, topic)
}

// ContextCkey is a context's ckey: textDigest of ContextKeyTag over the session id and the context
// id, which every key of the context's topic texts and authority parts starts with.
func ContextCkey(sid, ctx string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	return textDigest(ContextKeyTag, sid, ctx)
}

// ContextHeadKey is a context's head key, h.<sid>.<ctx>, which names the session and the context in
// full, since the source's subject transform copies its tokens to the head subject.
func ContextHeadKey(sid, ctx string) (string, error) {
	return underContext(ContextHeadKeyToken+".", sid, ctx)
}

// ContextTopicKey is the key of one topic's text, <ckey>.topic.<topic>, where topic is the topic's
// digest (TopicDigest): 135 bytes, and 161 as a subject, whatever the session id's length.
func ContextTopicKey(sid, ctx, topic string) (string, error) {
	if !isDigestHex(topic) {
		return "", fmt.Errorf("native: %q is not a topic digest", topic)
	}
	ckey, err := ContextCkey(sid, ctx)
	if err != nil {
		return "", err
	}
	return ckey + "." + ContextTopicKeyToken + "." + topic, nil
}

// contextPartToken is a part index as a key writes it: decimal with no leading zero, at most
// JSONSequenceMax.
func contextPartToken(part uint64) (string, error) {
	if part > JSONSequenceMax {
		return "", fmt.Errorf("native: part index %d is past %d", part, uint64(JSONSequenceMax))
	}
	return strconv.FormatUint(part, 10), nil
}

// ContextAuthorityKey is the key of the authority part at index part, <ckey>.authority.<n>.
func ContextAuthorityKey(sid, ctx string, part uint64) (string, error) {
	n, err := contextPartToken(part)
	if err != nil {
		return "", err
	}
	ckey, err := ContextCkey(sid, ctx)
	if err != nil {
		return "", err
	}
	return ckey + "." + ContextAuthorityKeyToken + "." + n, nil
}

// ContextStagedKey is the key of the staged authority part at index part of the change change,
// <ckey>.staged.<change>.<n>.
func ContextStagedKey(sid, ctx, change string, part uint64) (string, error) {
	n, err := contextPartToken(part)
	if err != nil {
		return "", err
	}
	if !isRandomID(change) {
		return "", fmt.Errorf("native: %q is not a change id", change)
	}
	ckey, err := ContextCkey(sid, ctx)
	if err != nil {
		return "", err
	}
	return ckey + "." + ContextStagedKeyToken + "." + change + "." + n, nil
}

// ContextHeadKeySubject is the subject of a context's head key,
// $KV.envoy_context_records.h.<sid>.<ctx>: exactly as long as the head subject (ContextSubject),
// since both prefixes are 28 bytes.
func ContextHeadKeySubject(sid, ctx string) (string, error) {
	key, err := ContextHeadKey(sid, ctx)
	return keySubject(ContextRecordsBucket, key, err)
}

// ContextTopicKeySubject is the subject of a topic text's key (ContextTopicKey), 161 bytes.
func ContextTopicKeySubject(sid, ctx, topic string) (string, error) {
	key, err := ContextTopicKey(sid, ctx, topic)
	return keySubject(ContextRecordsBucket, key, err)
}

// ContextAuthorityKeySubject is the subject of an authority part's key (ContextAuthorityKey).
func ContextAuthorityKeySubject(sid, ctx string, part uint64) (string, error) {
	key, err := ContextAuthorityKey(sid, ctx, part)
	return keySubject(ContextRecordsBucket, key, err)
}

// ContextStagedKeySubject is the subject of a staged authority part's key (ContextStagedKey).
func ContextStagedKeySubject(sid, ctx, change string, part uint64) (string, error) {
	key, err := ContextStagedKey(sid, ctx, change, part)
	return keySubject(ContextRecordsBucket, key, err)
}

// contextVersion refuses a form whose v is not ContextChangeVersion.
func (r *recordReader) contextVersion() {
	if v := r.integer("v", JSONSequenceMax); r.failed() == nil && v != ContextChangeVersion {
		r.fail("unknown version %d", v)
	}
}

// contextChange reads a form's change id.
func (r *recordReader) contextChange() string {
	return r.matching("change", isRandomID, "32 lowercase hexadecimal characters")
}

// landedSeq reads the sequence of a record that landed in a stream, which is at least 1.
func (r *recordReader) landedSeq(key string) uint64 {
	seq := r.integer(key, JSONSequenceMax)
	if r.failed() == nil && seq == 0 {
		r.fail("%s is not a whole number from 1 to %d", key, uint64(JSONSequenceMax))
	}
	return seq
}

// word reads a string field that is one of words.
func (r *recordReader) word(key string, words []string) string {
	var value string
	if r.decode(key, &value, "a string") && !slices.Contains(words, value) {
		r.fail("%s %q is none of %v", key, value, words)
	}
	return value
}

// ContextWatermark is the watermark a commit answer names: the tail of the context's mailbox that
// the catch-up service captured, and the time it read just before.
type ContextWatermark struct {
	Seq uint64
	At  time.Time
}

// ContextCommitAnswer is the answer to a change once its commit has landed: the change, the
// sequence its record landed at in ENVOY_NOTIFICATIONS, which is its cut, the registration in
// force's registration_seq and registration_stream as its confirmation names them, and the
// registration's watermark. Each sequence of a landed record is at least 1.
type ContextCommitAnswer struct {
	Change             string
	Seq                uint64
	RegistrationSeq    uint64
	RegistrationStream string
	Watermark          ContextWatermark
}

type contextWatermarkWire struct {
	Seq uint64 `json:"seq"`
	At  string `json:"at"`
}

type contextCommitAnswerWire struct {
	V                  int                  `json:"v"`
	Change             string               `json:"change"`
	Seq                uint64               `json:"seq"`
	RegistrationSeq    uint64               `json:"registration_seq"`
	RegistrationStream string               `json:"registration_stream"`
	Watermark          contextWatermarkWire `json:"watermark"`
}

// EncodeContextCommitAnswer writes a, refusing what DecodeContextCommitAnswer refuses.
func EncodeContextCommitAnswer(a ContextCommitAnswer) ([]byte, error) {
	raw, err := encodeRecord(contextCommitAnswerWire{
		V:                  ContextChangeVersion,
		Change:             a.Change,
		Seq:                a.Seq,
		RegistrationSeq:    a.RegistrationSeq,
		RegistrationStream: a.RegistrationStream,
		Watermark:          contextWatermarkWire{Seq: a.Watermark.Seq, At: canonicalTime(a.Watermark.At)},
	}, a.Change, a.RegistrationStream)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextCommitAnswer(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextCommitAnswer reads a commit answer. A sequence of a landed record, seq and
// registration_seq, is at least 1; the watermark's seq, a mailbox tail, may be 0.
func DecodeContextCommitAnswer(raw []byte) (ContextCommitAnswer, error) {
	r := readRecord("context commit answer", raw, ContextCommitAnswerMaxBytes)
	r.keys([]string{"v", "change", "seq", "registration_seq", "registration_stream", "watermark"})
	r.contextVersion()
	a := ContextCommitAnswer{
		Change:             r.contextChange(),
		Seq:                r.landedSeq("seq"),
		RegistrationSeq:    r.landedSeq("registration_seq"),
		RegistrationStream: r.matching("registration_stream", isDigestHex, "64 lowercase hexadecimal characters"),
	}
	if r.failed() == nil {
		w := r.object("watermark", r.fields["watermark"])
		w.keys([]string{"seq", "at"})
		a.Watermark = ContextWatermark{Seq: w.integer("seq", JSONSequenceMax), At: w.time("at")}
	}
	if err := r.failed(); err != nil {
		return ContextCommitAnswer{}, err
	}
	return a, nil
}

// ContextPartItem is one item of a part request: a topic's text (part index 0) or one staged part
// of the change's authority, as opaque bytes. Kind is ContextPartTopicText or
// ContextPartStagedAuthorityPart. A decoded item's Bytes are a slice of the body it was read from.
type ContextPartItem struct {
	Kind  string
	Index uint64
	Bytes []byte
}

// ContextPartRequest is one of the first requests of a change in parts: some of its topic texts or
// staged authority parts.
type ContextPartRequest struct {
	Change string
	Items  []ContextPartItem
}

// contextPartKindByte is the byte that names kind on the wire, and false for no kind.
func contextPartKindByte(kind string) (byte, bool) {
	at := slices.Index(contextPartKinds, kind)
	return byte(at + 1), at >= 0
}

// errContextPartRequest refuses a part request, naming why.
func errContextPartRequest(format string, args ...any) error {
	return fmt.Errorf("native: context part request: "+format, args...)
}

// EncodeContextPartRequest writes r. It refuses a change id that is not 32 lowercase hexadecimal
// characters, no item, an item of another kind, a part index past JSONSequenceMax, a topic text
// whose part index is not 0, and a body past ContextPartRequestMaxBytes.
func EncodeContextPartRequest(r ContextPartRequest) ([]byte, error) {
	if !isRandomID(r.Change) {
		return nil, errContextPartRequest("change %q is not 32 lowercase hexadecimal characters", r.Change)
	}
	if len(r.Items) == 0 {
		return nil, errContextPartRequest("no item")
	}
	size := contextPartRequestHeadBytes
	for _, item := range r.Items {
		if _, ok := contextPartKindByte(item.Kind); !ok {
			return nil, errContextPartRequest("item kind %q is none of %v", item.Kind, contextPartKinds)
		}
		if item.Index > JSONSequenceMax {
			return nil, errContextPartRequest("part index %d is past %d", item.Index, uint64(JSONSequenceMax))
		}
		if item.Kind == ContextPartTopicText && item.Index != 0 {
			return nil, errContextPartRequest("a topic text's part index is not 0")
		}
		size += contextPartItemHeadBytes + len(item.Bytes)
		if size > ContextPartRequestMaxBytes {
			return nil, errContextPartRequest("a body longer than %d bytes", ContextPartRequestMaxBytes)
		}
	}
	body := make([]byte, 0, size)
	body = append(body, ContextChangeVersion)
	body = append(body, r.Change...)
	for _, item := range r.Items {
		kind, _ := contextPartKindByte(item.Kind)
		body = append(body, kind)
		body = binary.BigEndian.AppendUint64(body, item.Index)
		body = binary.BigEndian.AppendUint64(body, uint64(len(item.Bytes)))
		body = append(body, item.Bytes...)
	}
	return body, nil
}

// DecodeContextPartRequest reads a part request body. It refuses a body past
// ContextPartRequestMaxBytes, a version other than ContextChangeVersion, a change id that is not 32
// lowercase hexadecimal characters, no item, an item cut short before or within its bytes, an
// unknown kind's byte, a part index past JSONSequenceMax and a topic text whose part index is not 0.
// It reads no item's bytes, which may be any bytes: each item's Bytes are a slice of body, capped at
// its end.
func DecodeContextPartRequest(body []byte) (ContextPartRequest, error) {
	if len(body) > ContextPartRequestMaxBytes {
		return ContextPartRequest{}, errContextPartRequest("a body longer than %d bytes", ContextPartRequestMaxBytes)
	}
	if len(body) < contextPartRequestHeadBytes {
		return ContextPartRequest{}, errContextPartRequest("a body shorter than its version and change id")
	}
	if body[0] != ContextChangeVersion {
		return ContextPartRequest{}, errContextPartRequest("unknown version %d", body[0])
	}
	change := string(body[1:contextPartRequestHeadBytes])
	if !isRandomID(change) {
		return ContextPartRequest{}, errContextPartRequest("change %q is not 32 lowercase hexadecimal characters", change)
	}
	var items []ContextPartItem
	for at := contextPartRequestHeadBytes; at < len(body); {
		if len(body)-at < contextPartItemHeadBytes {
			return ContextPartRequest{}, errContextPartRequest("an item cut short before its bytes")
		}
		kindAt := int(body[at]) - 1
		if kindAt < 0 || kindAt >= len(contextPartKinds) {
			return ContextPartRequest{}, errContextPartRequest("unknown item kind %d", body[at])
		}
		kind := contextPartKinds[kindAt]
		index := binary.BigEndian.Uint64(body[at+1:])
		if index > JSONSequenceMax {
			return ContextPartRequest{}, errContextPartRequest("part index %d is past %d", index, uint64(JSONSequenceMax))
		}
		if kind == ContextPartTopicText && index != 0 {
			return ContextPartRequest{}, errContextPartRequest("a topic text's part index is not 0")
		}
		start := at + contextPartItemHeadBytes
		length := binary.BigEndian.Uint64(body[at+9:])
		if length > uint64(len(body)-start) {
			return ContextPartRequest{}, errContextPartRequest("an item cut short in its bytes")
		}
		end := start + int(length)
		items = append(items, ContextPartItem{Kind: kind, Index: index, Bytes: body[start:end:end]})
		at = end
	}
	if len(items) == 0 {
		return ContextPartRequest{}, errContextPartRequest("no item")
	}
	return ContextPartRequest{Change: change, Items: items}, nil
}

// ContextManifestTopic is one topic a change touches, by its digest (TopicDigest), with whether the
// change follows it.
type ContextManifestTopic struct {
	Digest  string
	Follows bool
}

// ContextManifest is the last request of a change in parts: its kind (ContextChangeRegistration,
// ContextChangeFollow, ContextChangeUnfollow or ContextChangeRetirement), each topic it touches and
// the number of its authority parts.
type ContextManifest struct {
	Change string
	Kind   string
	Topics []ContextManifestTopic
	Parts  uint64
}

type contextManifestTopicWire struct {
	T string `json:"t"`
	F bool   `json:"f"`
}

type contextManifestWire struct {
	V      int                        `json:"v"`
	Change string                     `json:"change"`
	Kind   string                     `json:"kind"`
	Topics []contextManifestTopicWire `json:"topics"`
	Parts  uint64                     `json:"parts"`
}

// EncodeContextManifest writes m, refusing what DecodeContextManifest refuses.
func EncodeContextManifest(m ContextManifest) ([]byte, error) {
	if len(m.Topics) > ContextManifestMaxTopics {
		return nil, fmt.Errorf("native: context manifest: more than %d topics", ContextManifestMaxTopics)
	}
	topics := make([]contextManifestTopicWire, len(m.Topics))
	for i, topic := range m.Topics {
		topics[i] = contextManifestTopicWire{T: topic.Digest, F: topic.Follows}
	}
	raw, err := encodeRecord(contextManifestWire{V: ContextChangeVersion, Change: m.Change, Kind: m.Kind, Topics: topics, Parts: m.Parts}, m.Change, m.Kind)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextManifest(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextManifest reads a manifest. It refuses a kind outside contextChangeKinds, more than
// ContextManifestMaxTopics topics, a topic that is not a digest and a boolean, and a topic named
// twice.
func DecodeContextManifest(raw []byte) (ContextManifest, error) {
	r := readRecord("context manifest", raw, ContextManifestMaxBytes)
	r.keys([]string{"v", "change", "kind", "topics", "parts"})
	r.contextVersion()
	m := ContextManifest{
		Change: r.contextChange(),
		Kind:   r.word("kind", contextChangeKinds),
		Parts:  r.integer("parts", JSONSequenceMax),
	}
	values := r.array("topics")
	if r.failed() == nil && len(values) > ContextManifestMaxTopics {
		r.fail("more than %d topics", ContextManifestMaxTopics)
	}
	if r.failed() == nil {
		m.Topics = make([]ContextManifestTopic, 0, len(values))
		seen := make(map[string]struct{}, len(values))
		for i, value := range values {
			topic := r.object("topic "+strconv.Itoa(i), value)
			topic.keys([]string{"t", "f"})
			digest := topic.matching("t", isDigestHex, "64 lowercase hexadecimal characters")
			follows := topic.boolean("f")
			if _, named := seen[digest]; named && r.failed() == nil {
				topic.fail("topic %s is named twice", digest)
			}
			if r.failed() != nil {
				break
			}
			seen[digest] = struct{}{}
			m.Topics = append(m.Topics, ContextManifestTopic{Digest: digest, Follows: follows})
		}
	}
	if err := r.failed(); err != nil {
		return ContextManifest{}, err
	}
	return m, nil
}

// ContextPartAnswer is the answer to a part request: how many of its items the catch-up service
// stored.
type ContextPartAnswer struct {
	Change string
	Stored uint64
}

type contextPartAnswerWire struct {
	V      int    `json:"v"`
	Change string `json:"change"`
	Stored uint64 `json:"stored"`
}

// EncodeContextPartAnswer writes a, refusing what DecodeContextPartAnswer refuses.
func EncodeContextPartAnswer(a ContextPartAnswer) ([]byte, error) {
	raw, err := encodeRecord(contextPartAnswerWire{V: ContextChangeVersion, Change: a.Change, Stored: a.Stored}, a.Change)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextPartAnswer(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextPartAnswer reads a part answer.
func DecodeContextPartAnswer(raw []byte) (ContextPartAnswer, error) {
	r := readRecord("context part answer", raw, ContextPartAnswerMaxBytes)
	r.keys([]string{"v", "change", "stored"})
	r.contextVersion()
	a := ContextPartAnswer{Change: r.contextChange(), Stored: r.integer("stored", JSONSequenceMax)}
	if err := r.failed(); err != nil {
		return ContextPartAnswer{}, err
	}
	return a, nil
}

// ContextRefusal is a refused change: the change, why (one of the ContextRefusal words), and the
// interval after which the library may ask again.
type ContextRefusal struct {
	Change       string
	Refused      string
	RetryAfterMs uint64
}

type contextRefusalWire struct {
	V            int    `json:"v"`
	Change       string `json:"change"`
	Refused      string `json:"refused"`
	RetryAfterMs uint64 `json:"retry_after_ms"`
}

// EncodeContextRefusal writes a refusal answer, refusing what DecodeContextRefusal refuses.
func EncodeContextRefusal(a ContextRefusal) ([]byte, error) {
	raw, err := encodeRecord(contextRefusalWire{V: ContextChangeVersion, Change: a.Change, Refused: a.Refused, RetryAfterMs: a.RetryAfterMs}, a.Change, a.Refused)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextRefusal(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextRefusal reads a refusal answer. It refuses a word outside contextRefusals.
func DecodeContextRefusal(raw []byte) (ContextRefusal, error) {
	r := readRecord("context refusal answer", raw, ContextRefusalMaxBytes)
	r.keys([]string{"v", "change", "refused", "retry_after_ms"})
	r.contextVersion()
	a := ContextRefusal{
		Change:       r.contextChange(),
		Refused:      r.word("refused", contextRefusals),
		RetryAfterMs: r.integer("retry_after_ms", JSONSequenceMax),
	}
	if err := r.failed(); err != nil {
		return ContextRefusal{}, err
	}
	return a, nil
}
