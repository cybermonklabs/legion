package native

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The keys of a session context's records in the envoy_context_records bucket, and of the session's
// slot and read fence there, the topic digest that names a topic's text, the history digest a
// challenge's binding names, and the codecs of the session's context operation: the commit answer
// with its watermark, the challenge answer with its binding and the binding's retirement pair, and
// the part request, the manifest, the part answer and the refusal answer of a change in parts. The
// slot key and the read-fence key each start with a token of their own, so the head source's
// filters, h.*.* and h.sync, take neither.
// They are the twins of packages/contracts' src/envoy-native-context-records.ts, and
// fixtures/envoy-native/context-records.json holds both languages to the same keys and bytes. The
// values these keys hold, and their maxima, are the catch-up service's contracts, and none is read
// here: the part request carries a topic's text and a staged authority part as opaque bytes, and the
// manifest names topics by digest and authority parts by count. The head subject, the sync subject
// and the retirement-request subject are in subjects.go (ContextSubject, ContextSyncSubject,
// RetirementRequestSubject).
//
// The commit answer, the challenge answer and its binding, the manifest, the part answer and the
// refusal answer are JSON in the rules of the context records: one object with no white space and
// its fields in the order each encoder writes them, v first; digests as 64 lowercase hexadecimal
// characters and the change id, 128 random bits, as 32; every number a whole number in decimal from
// 0 to JSONSequenceMax; and a time as its canonical text (canonicalTime), but a binding's at and a
// challenge answer's generation_seen, which have exactly nine fraction digits (bindingTimeLayout).
// Each decoder refuses text CheckJSONText refuses, a v other than ContextChangeVersion, a missing or
// unknown field, a value of another form and an encoding past its maximum, and each encoder refuses
// what its decoder refuses. A decoder takes an object's fields in any order, and an encoder writes
// them in its own, so a form's decoded value encodes to one text.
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

// TopicDigest is the topic digest: TextDigest of TopicDigestTag over the topic's UTF-8 bytes, so a
// topic text stored under its key proves itself, and the key is as long whatever the topic's length.
// A topic that is not UTF-8 is refused.
func TopicDigest(topic string) (string, error) {
	return TextDigest(TopicDigestTag, topic)
}

// ContextCkey is a context's ckey: TextDigest of ContextKeyTag over the session id and the context
// id, which every key of the context's topic texts and authority parts starts with.
func ContextCkey(sid, ctx string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	return TextDigest(ContextKeyTag, sid, ctx)
}

// ContextHeadKey is a context's head key, h.<sid>.<ctx>, which names the session and the context in
// full, since the source's subject transform copies its tokens to the head subject.
func ContextHeadKey(sid, ctx string) (string, error) {
	return underContext(ContextHeadKeyToken+".", sid, ctx)
}

// ContextSlotKey is a session's slot key, s.<sid>.
func ContextSlotKey(sid string) (string, error) {
	return underSession(ContextSlotKeyToken, sid)
}

// ContextReadFenceKey is a session's read-fence key, r.<sid>.
func ContextReadFenceKey(sid string) (string, error) {
	return underSession(ContextReadFenceKeyToken, sid)
}

// underSession is a key of one session in envoy_context_records: its token and the session id.
func underSession(token, sid string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return token + "." + sid, nil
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

// ContextSlotKeySubject is the subject of a session's slot key, $KV.envoy_context_records.s.<sid>.
func ContextSlotKeySubject(sid string) (string, error) {
	key, err := ContextSlotKey(sid)
	return keySubject(ContextRecordsBucket, key, err)
}

// ContextReadFenceKeySubject is the subject of a session's read-fence key,
// $KV.envoy_context_records.r.<sid>.
func ContextReadFenceKeySubject(sid string) (string, error) {
	key, err := ContextReadFenceKey(sid)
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

// contextChange reads a form's change id.
func (r *recordReader) contextChange() string {
	return r.matching("change", isRandomID, "32 lowercase hexadecimal characters")
}

// recordSeq reads the sequence of a record in a stream, which is at least 1.
func (r *recordReader) recordSeq(key string) uint64 {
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

// ContextCommitAnswer is the answer to a committed change: the change; Seq, which is its cut, the
// sequence of the change's own record in ENVOY_NOTIFICATIONS, or for a registration its resolved
// pair's sequence; that resolved pair, the pair ResolveRegistration returns for the registration
// in force, as RegistrationSeq and RegistrationStream; and the registration's watermark. Seq and
// RegistrationSeq are each at least 1.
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

// EncodeContextWatermark writes w on its own, {"seq","at"}, the text a commit answer holds,
// refusing what DecodeContextWatermark refuses.
func EncodeContextWatermark(w ContextWatermark) ([]byte, error) {
	raw, err := encodeRecord(contextWatermarkWire{Seq: w.Seq, At: canonicalTime(w.At)})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextWatermark(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextWatermark reads a watermark on its own: seq, a mailbox tail, a whole number from 0
// to JSONSequenceMax, and at, a time in its canonical text other than the zero time. The form that
// holds it bounds its encoding.
func DecodeContextWatermark(raw []byte) (ContextWatermark, error) {
	r := readRecord("context watermark", raw, 0)
	r.keys([]string{"seq", "at"})
	w := ContextWatermark{Seq: r.integer("seq", JSONSequenceMax), At: r.time("at")}
	if err := r.failed(); err != nil {
		return ContextWatermark{}, err
	}
	return w, nil
}

// nestedPiece is the piece the member name of r's record holds, which decode reads from the
// member's own raw text, so the piece keeps every refusal it has on its own.
func nestedPiece[T any](r *recordReader, name string, decode func([]byte) (T, error)) T {
	var piece T
	if r.failed() != nil {
		return piece
	}
	piece, err := decode(r.fields[name])
	if err != nil {
		r.fail("%s: %s", name, strings.TrimPrefix(err.Error(), "native: "))
	}
	return piece
}

type contextCommitAnswerWire struct {
	V                  int             `json:"v"`
	Change             string          `json:"change"`
	Seq                uint64          `json:"seq"`
	RegistrationSeq    uint64          `json:"registration_seq"`
	RegistrationStream string          `json:"registration_stream"`
	Watermark          json.RawMessage `json:"watermark"`
}

// EncodeContextCommitAnswer writes a, refusing what DecodeContextCommitAnswer refuses.
func EncodeContextCommitAnswer(a ContextCommitAnswer) ([]byte, error) {
	watermark, err := EncodeContextWatermark(a.Watermark)
	if err != nil {
		return nil, err
	}
	raw, err := encodeRecord(contextCommitAnswerWire{
		V:                  ContextChangeVersion,
		Change:             a.Change,
		Seq:                a.Seq,
		RegistrationSeq:    a.RegistrationSeq,
		RegistrationStream: a.RegistrationStream,
		Watermark:          watermark,
	}, a.Change, a.RegistrationStream)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextCommitAnswer(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextCommitAnswer reads a commit answer. Its seq and registration_seq, each a sequence of
// a record in ENVOY_NOTIFICATIONS, are at least 1; the watermark's seq, a mailbox tail, may be 0.
func DecodeContextCommitAnswer(raw []byte) (ContextCommitAnswer, error) {
	r := readRecord("context commit answer", raw, ContextCommitAnswerMaxBytes)
	r.keys([]string{"v", "change", "seq", "registration_seq", "registration_stream", "watermark"})
	r.version(ContextChangeVersion)
	a := ContextCommitAnswer{
		Change:             r.contextChange(),
		Seq:                r.recordSeq("seq"),
		RegistrationSeq:    r.recordSeq("registration_seq"),
		RegistrationStream: r.matching("registration_stream", isDigestHex, "64 lowercase hexadecimal characters"),
	}
	a.Watermark = nestedPiece(r, "watermark", DecodeContextWatermark)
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
	// Acknowledges is, for a registration sent again after a challenge's report, the binding as the
	// challenge carried it, and nil for none.
	Acknowledges *ContextBinding
}

type contextManifestTopicWire struct {
	T string `json:"t"`
	F bool   `json:"f"`
}

type contextManifestWire struct {
	V            int                        `json:"v"`
	Change       string                     `json:"change"`
	Kind         string                     `json:"kind"`
	Topics       []contextManifestTopicWire `json:"topics"`
	Parts        uint64                     `json:"parts"`
	Acknowledges *contextBindingWire        `json:"acknowledges,omitempty"`
}

// EncodeContextManifest writes m, acknowledges last where it names one, refusing what
// DecodeContextManifest refuses.
func EncodeContextManifest(m ContextManifest) ([]byte, error) {
	if len(m.Topics) > ContextManifestMaxTopics {
		return nil, fmt.Errorf("native: context manifest: more than %d topics", ContextManifestMaxTopics)
	}
	topics := make([]contextManifestTopicWire, len(m.Topics))
	for i, topic := range m.Topics {
		topics[i] = contextManifestTopicWire{T: topic.Digest, F: topic.Follows}
	}
	wire := contextManifestWire{V: ContextChangeVersion, Change: m.Change, Kind: m.Kind, Topics: topics, Parts: m.Parts}
	texts := []string{m.Change, m.Kind}
	if m.Acknowledges != nil {
		acknowledges, err := m.Acknowledges.wire()
		if err != nil {
			return nil, err
		}
		wire.Acknowledges = acknowledges
		texts = append(texts, m.Acknowledges.texts()...)
	}
	raw, err := encodeRecord(wire, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextManifest(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextManifest reads a manifest. It refuses a kind outside contextChangeKinds, more than
// ContextManifestMaxTopics topics, a topic that is not a digest and a boolean, a topic named
// twice, and acknowledges named twice, on a manifest of any kind but a registration, or holding a
// binding DecodeContextBinding refuses, which reads it from its own raw text.
func DecodeContextManifest(raw []byte) (ContextManifest, error) {
	r := readRecord("context manifest", raw, ContextManifestMaxBytes)
	r.keys([]string{"v", "change", "kind", "topics", "parts"}, "acknowledges")
	r.version(ContextChangeVersion)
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
	if r.failed() == nil && r.has("acknowledges") {
		named := 0
		for _, member := range jsonMembers(raw) {
			if member.name == "acknowledges" {
				named++
			}
		}
		switch {
		case named > 1:
			r.fail("repeated member acknowledges")
		case m.Kind != ContextChangeRegistration:
			r.fail("acknowledges is on a manifest of kind %s, not registration", m.Kind)
		default:
			binding := r.nestedBinding(raw, "acknowledges")
			m.Acknowledges = &binding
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
	r.version(ContextChangeVersion)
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
	r.version(ContextChangeVersion)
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

// ContextHistoryRestore is a restore that ENVOY_NOTIFICATIONS's recovery chain records: the
// identity the restore created and the last sequence it recovered.
type ContextHistoryRestore struct {
	StreamID        string
	RestoredThrough uint64
}

// ContextHistory is the history a binding names: TextDigest of ContextHistoryTag over
// ENVOY_NOTIFICATIONS's current stream identity, then each recorded restore's identity and
// RestoredThrough as decimal text with no leading zero, in chain order, framed as the ckey is. So a
// binding read against one recovery chain names another history than one read against a longer or
// another chain. It refuses an identity ValidStreamID refuses and a RestoredThrough past
// JSONSequenceMax.
func ContextHistory(currentStreamID string, restores []ContextHistoryRestore) (string, error) {
	if !ValidStreamID(currentStreamID) {
		return "", fmt.Errorf("native: %q is not a stream identity", currentStreamID)
	}
	texts := make([]string, 0, 1+2*len(restores))
	texts = append(texts, currentStreamID)
	for _, restore := range restores {
		if !ValidStreamID(restore.StreamID) {
			return "", fmt.Errorf("native: %q is not a stream identity", restore.StreamID)
		}
		if restore.RestoredThrough > JSONSequenceMax {
			return "", fmt.Errorf("native: restored_through %d is past %d", restore.RestoredThrough, uint64(JSONSequenceMax))
		}
		texts = append(texts, restore.StreamID, strconv.FormatUint(restore.RestoredThrough, 10))
	}
	return TextDigest(ContextHistoryTag, texts...)
}

// bindingTimeLayout is a binding's time: RFC 3339 in UTC with exactly nine fraction digits, 30
// characters, as a binding's at and a challenge answer's generation_seen are written.
const bindingTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

const bindingTimeForm = "an RFC 3339 time in UTC with nine fraction digits"

func formatBindingTime(t time.Time) string {
	return t.UTC().Format(bindingTimeLayout)
}

// parseBindingTime reads text written by formatBindingTime, other than the zero time, and refuses
// any other spelling of a time.
func parseBindingTime(text string) (time.Time, bool) {
	t, err := time.Parse(bindingTimeLayout, text)
	if err != nil || formatBindingTime(t) != text || t.IsZero() {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// bindingTime reads a time in a binding's form (parseBindingTime).
func (r *recordReader) bindingTime(key string) time.Time {
	var t time.Time
	r.matching(key, func(value string) bool {
		parsed, ok := parseBindingTime(value)
		t = parsed
		return ok
	}, bindingTimeForm)
	return t
}

// ContextRetirementPair is a retirement record's position in ENVOY_NOTIFICATIONS, which a retired
// binding names.
type ContextRetirementPair struct {
	Seq    uint64
	Stream string
}

// ContextBinding is what a challenge binds: the context by its ckey (ContextCkey), the identity of
// the bucket's stream at the read (Generation), the head key's revision, the delete marker's or 0,
// the SHA-256 of the head value's bytes as read, or of the empty string for no value (State), the
// history of ENVOY_NOTIFICATIONS the read resolved against (ContextHistory), the reason
// (ContextChallengeRetired or ContextChallengeUnknown), for a retired binding the retirement
// record's pair, and the service's clock at the read (At).
type ContextBinding struct {
	Context    string
	Generation string
	Revision   uint64
	State      string
	History    string
	Reason     string
	Retirement *ContextRetirementPair
	At         time.Time
}

type contextRetirementWire struct {
	Seq    uint64 `json:"seq"`
	Stream string `json:"stream"`
}

// EncodeContextRetirementPair writes p on its own, {"seq","stream"}, the text a retired binding
// holds, refusing what DecodeContextRetirementPair refuses.
func EncodeContextRetirementPair(p ContextRetirementPair) ([]byte, error) {
	raw, err := encodeRecord(contextRetirementWire{Seq: p.Seq, Stream: p.Stream}, p.Stream)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextRetirementPair(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextRetirementPair reads a retirement pair on its own: seq, a whole number from 0 to
// JSONSequenceMax, and stream, a stream identity (ValidStreamID). The form that holds it bounds its
// encoding.
func DecodeContextRetirementPair(raw []byte) (ContextRetirementPair, error) {
	r := readRecord("context retirement pair", raw, 0)
	r.keys([]string{"seq", "stream"})
	p := ContextRetirementPair{Seq: r.integer("seq", JSONSequenceMax), Stream: r.streamIdentity("stream")}
	if err := r.failed(); err != nil {
		return ContextRetirementPair{}, err
	}
	return p, nil
}

type contextBindingWire struct {
	Context    string          `json:"context"`
	Generation string          `json:"generation"`
	Revision   uint64          `json:"revision"`
	State      string          `json:"state"`
	History    string          `json:"history"`
	Reason     string          `json:"reason"`
	Retirement json.RawMessage `json:"retirement,omitempty"`
	At         string          `json:"at"`
}

func (b ContextBinding) wire() (*contextBindingWire, error) {
	w := &contextBindingWire{
		Context:    b.Context,
		Generation: b.Generation,
		Revision:   b.Revision,
		State:      b.State,
		History:    b.History,
		Reason:     b.Reason,
		At:         formatBindingTime(b.At),
	}
	if b.Retirement != nil {
		retirement, err := EncodeContextRetirementPair(*b.Retirement)
		if err != nil {
			return nil, err
		}
		w.Retirement = retirement
	}
	return w, nil
}

// texts is b's text fields, which encodeRecord checks are UTF-8.
func (b ContextBinding) texts() []string {
	texts := []string{b.Context, b.Generation, b.State, b.History, b.Reason}
	if b.Retirement != nil {
		texts = append(texts, b.Retirement.Stream)
	}
	return texts
}

// contextBinding reads the binding r holds, its fields in the encoder's order. A retired binding
// names its retirement's pair and an unknown one names none.
func (r *recordReader) contextBinding() ContextBinding {
	r.keys([]string{"context", "generation", "revision", "state", "history", "reason", "at"}, "retirement")
	b := ContextBinding{
		Context:    r.matching("context", isDigestHex, "64 lowercase hexadecimal characters"),
		Generation: r.streamIdentity("generation"),
		Revision:   r.integer("revision", JSONSequenceMax),
		State:      r.matching("state", isDigestHex, "64 lowercase hexadecimal characters"),
		History:    r.matching("history", isDigestHex, "64 lowercase hexadecimal characters"),
		Reason:     r.word("reason", contextChallengeReasons),
	}
	if r.failed() == nil {
		switch {
		case b.Reason == ContextChallengeRetired && !r.has("retirement"):
			r.fail("a retired binding names no retirement")
		case b.Reason == ContextChallengeRetired:
			pair := nestedPiece(r, "retirement", DecodeContextRetirementPair)
			b.Retirement = &pair
		case r.has("retirement"):
			r.fail("an unknown binding names a retirement")
		}
	}
	b.At = r.bindingTime("at")
	return b
}

// EncodeContextBinding writes b in its canonical text: its fields in the order context,
// generation, revision, state, history, reason, retirement and at. It refuses what
// DecodeContextBinding refuses.
func EncodeContextBinding(b ContextBinding) ([]byte, error) {
	wire, err := b.wire()
	if err != nil {
		return nil, err
	}
	raw, err := encodeRecord(wire, b.texts()...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextBinding(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// skipJSONSpace returns the index of the first byte at or after i that is no JSON white space.
func skipJSONSpace(raw []byte, i int) int {
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
		i++
	}
	return i
}

// jsonStringEnd returns the index just past the JSON string that opens at i.
func jsonStringEnd(raw []byte, i int) int {
	for i++; raw[i] != '"'; i++ {
		if raw[i] == '\\' {
			i++
		}
	}
	return i + 1
}

// jsonName is the member name raw, one JSON string, holds, its escapes decoded.
func jsonName(raw []byte) string {
	var name string
	_ = json.Unmarshal(raw, &name)
	return name
}

// scanJSONValue scans the JSON value that starts at i in raw, text CheckJSONText and encoding/json
// took: the index just past it, and the first member name, in the order of the text, that an
// object in it names a second time, its escapes decoded, and whether there is one. The TypeScript
// twin is scanJsonValue in src/envoy-native-context-records.ts.
func scanJSONValue(raw []byte, i int) (end int, repeated string, found bool) {
	switch raw[i] {
	case '"':
		return jsonStringEnd(raw, i), "", false
	case '{', '[':
	default:
		for i < len(raw) && strings.IndexByte(",]} \t\n\r", raw[i]) < 0 {
			i++
		}
		return i, "", false
	}
	object := raw[i] == '{'
	closing := byte(']')
	if object {
		closing = '}'
	}
	names := map[string]bool{}
	i = skipJSONSpace(raw, i+1)
	if raw[i] == closing {
		return i + 1, "", false
	}
	for {
		if object {
			nameEnd := jsonStringEnd(raw, i)
			name := jsonName(raw[i:nameEnd])
			if names[name] && !found {
				repeated, found = name, true
			}
			names[name] = true
			i = skipJSONSpace(raw, skipJSONSpace(raw, nameEnd)+1)
		}
		valueEnd, inner, innerFound := scanJSONValue(raw, i)
		if innerFound && !found {
			repeated, found = inner, true
		}
		i = skipJSONSpace(raw, valueEnd)
		if raw[i] == closing {
			return i + 1, repeated, found
		}
		i = skipJSONSpace(raw, i+1)
	}
}

// jsonMember is one member of a JSON object: its name and its value's raw text.
type jsonMember struct {
	name  string
	value []byte
}

// jsonMembers is each member of the JSON object raw holds, text CheckJSONText and encoding/json
// took, in the order of the text.
func jsonMembers(raw []byte) []jsonMember {
	var members []jsonMember
	i := skipJSONSpace(raw, skipJSONSpace(raw, 0)+1)
	if raw[i] == '}' {
		return members
	}
	for {
		nameEnd := jsonStringEnd(raw, i)
		name := jsonName(raw[i:nameEnd])
		start := skipJSONSpace(raw, skipJSONSpace(raw, nameEnd)+1)
		end, _, _ := scanJSONValue(raw, start)
		members = append(members, jsonMember{name: name, value: raw[start:end]})
		i = skipJSONSpace(raw, end)
		if raw[i] == '}' {
			return members
		}
		i = skipJSONSpace(raw, i+1)
	}
}

// refuseRepeatedMember refuses the record raw holds where an object in it, at any depth, names a
// member twice: encoding/json keeps the last of a repeated name, and a binding is read strictly.
func (r *recordReader) refuseRepeatedMember(raw []byte) {
	if r.failed() != nil {
		return
	}
	if _, name, found := scanJSONValue(raw, skipJSONSpace(raw, 0)); found {
		r.fail("repeated member %s", name)
	}
}

// nestedBinding is the binding the member name of the record raw holds, which DecodeContextBinding
// reads from the member's own raw text, so a nested binding keeps the binding's bound and every
// refusal of a binding on its own.
func (r *recordReader) nestedBinding(raw []byte, name string) ContextBinding {
	if r.failed() != nil {
		return ContextBinding{}
	}
	var value []byte
	for _, member := range jsonMembers(raw) {
		if member.name == name {
			value = member.value
		}
	}
	if len(value) == 0 || value[0] != '{' {
		r.fail("%s: not a JSON object", name)
		return ContextBinding{}
	}
	b, err := DecodeContextBinding(value)
	if err != nil {
		r.fail("%s: %s", name, strings.TrimPrefix(err.Error(), "native: "))
	}
	return b
}

// DecodeContextBinding reads a binding on its own: what a challenge answer carries in challenge and
// a registration names in acknowledges, each read from its own raw text. It refuses an encoding
// past ContextBindingMaxBytes, a member named twice in any of its objects, a context that is no
// ckey, a generation that is no stream identity, a revision past JSONSequenceMax, a state or
// history that is no digest, a reason outside contextChallengeReasons, a retired binding with no
// retirement or an unknown one with one, a retirement that is not {"seq","stream"} of a whole number
// and a stream identity, and an at that is not 30 characters with nine fraction digits. Its fields
// may come in any order.
func DecodeContextBinding(raw []byte) (ContextBinding, error) {
	r := readRecord("context binding", raw, ContextBindingMaxBytes)
	r.refuseRepeatedMember(raw)
	var b ContextBinding
	if r.failed() == nil {
		b = r.contextBinding()
	}
	if err := r.failed(); err != nil {
		return ContextBinding{}, err
	}
	return b, nil
}

// ContextChallenge is a withheld change: the change, the binding of the state the library's host
// reports before it registers again, and the stored time of the bucket generation's key
// (GenerationSeen), the zero time while the key does not exist yet.
type ContextChallenge struct {
	Change         string
	Challenge      ContextBinding
	GenerationSeen time.Time
}

type contextChallengeWire struct {
	V              int                 `json:"v"`
	Change         string              `json:"change"`
	Challenge      *contextBindingWire `json:"challenge"`
	GenerationSeen string              `json:"generation_seen,omitempty"`
}

// EncodeContextChallenge writes a challenge answer, generation_seen last where a names one,
// refusing what DecodeContextChallenge refuses.
func EncodeContextChallenge(a ContextChallenge) ([]byte, error) {
	challenge, err := a.Challenge.wire()
	if err != nil {
		return nil, err
	}
	wire := contextChallengeWire{V: ContextChangeVersion, Change: a.Change, Challenge: challenge}
	if !a.GenerationSeen.IsZero() {
		wire.GenerationSeen = formatBindingTime(a.GenerationSeen)
	}
	raw, err := encodeRecord(wire, append([]string{a.Change}, a.Challenge.texts()...)...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeContextChallenge(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeContextChallenge reads a challenge answer. It refuses a member named twice in any of its
// objects, a binding DecodeContextBinding refuses, which reads it from its own raw text, and a
// generation_seen that is not a binding's time; a generation_seen may be absent.
func DecodeContextChallenge(raw []byte) (ContextChallenge, error) {
	r := readRecord("context challenge answer", raw, ContextChallengeMaxBytes)
	r.refuseRepeatedMember(raw)
	r.keys([]string{"v", "change", "challenge"}, "generation_seen")
	r.version(ContextChangeVersion)
	a := ContextChallenge{Change: r.contextChange()}
	a.Challenge = r.nestedBinding(raw, "challenge")
	if r.failed() == nil && r.has("generation_seen") {
		a.GenerationSeen = r.bindingTime("generation_seen")
	}
	if err := r.failed(); err != nil {
		return ContextChallenge{}, err
	}
	return a, nil
}
