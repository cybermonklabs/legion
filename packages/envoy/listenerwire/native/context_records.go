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

const (
	contextPartRequestHeadBytes = 1 + randomIDHexLength
	contextPartItemHeadBytes    = 1 + 8 + 8
)

func TopicDigest(topic string) (string, error) {
	return TextDigest(TopicDigestTag, topic)
}

func ContextCkey(sid, ctx string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	return TextDigest(ContextKeyTag, sid, ctx)
}

func ContextHeadKey(sid, ctx string) (string, error) {
	return underContext(ContextHeadKeyToken+".", sid, ctx)
}

func ContextSlotKey(sid string) (string, error) {
	return underSession(ContextSlotKeyToken, sid)
}

func ContextReadFenceKey(sid string) (string, error) {
	return underSession(ContextReadFenceKeyToken, sid)
}

func underSession(token, sid string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return token + "." + sid, nil
}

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

// ContextHoldKey is the key of a context's collection hold, <ckey>.hold: 69 bytes, and 95 as a
// subject, whatever the session id's length.
func ContextHoldKey(sid, ctx string) (string, error) {
	ckey, err := ContextCkey(sid, ctx)
	if err != nil {
		return "", err
	}
	return ckey + ".hold", nil
}

// ContextBudgetKey is the key of a context's byte budget, <ckey>.budget: 71 bytes, and 97 as a
// subject, whatever the session id's length.
func ContextBudgetKey(sid, ctx string) (string, error) {
	ckey, err := ContextCkey(sid, ctx)
	if err != nil {
		return "", err
	}
	return ckey + ".budget", nil
}

func contextPartToken(part uint64) (string, error) {
	if part > JSONSequenceMax {
		return "", fmt.Errorf("native: part index %d is past %d", part, uint64(JSONSequenceMax))
	}
	return strconv.FormatUint(part, 10), nil
}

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

func ContextHeadKeySubject(sid, ctx string) (string, error) {
	key, err := ContextHeadKey(sid, ctx)
	return keySubject(ContextRecordsBucket, key, err)
}

func ContextSlotKeySubject(sid string) (string, error) {
	key, err := ContextSlotKey(sid)
	return keySubject(ContextRecordsBucket, key, err)
}

func ContextReadFenceKeySubject(sid string) (string, error) {
	key, err := ContextReadFenceKey(sid)
	return keySubject(ContextRecordsBucket, key, err)
}

func ContextTopicKeySubject(sid, ctx, topic string) (string, error) {
	key, err := ContextTopicKey(sid, ctx, topic)
	return keySubject(ContextRecordsBucket, key, err)
}

func ContextHoldKeySubject(sid, ctx string) (string, error) {
	key, err := ContextHoldKey(sid, ctx)
	return keySubject(ContextRecordsBucket, key, err)
}

func ContextBudgetKeySubject(sid, ctx string) (string, error) {
	key, err := ContextBudgetKey(sid, ctx)
	return keySubject(ContextRecordsBucket, key, err)
}
func ContextAuthorityKeySubject(sid, ctx string, part uint64) (string, error) {
	key, err := ContextAuthorityKey(sid, ctx, part)
	return keySubject(ContextRecordsBucket, key, err)
}

func ContextStagedKeySubject(sid, ctx, change string, part uint64) (string, error) {
	key, err := ContextStagedKey(sid, ctx, change, part)
	return keySubject(ContextRecordsBucket, key, err)
}

func (r *recordReader) contextChange() string {
	return r.matching("change", isRandomID, "32 lowercase hexadecimal characters")
}

func (r *recordReader) recordSeq(key string) uint64 {
	seq := r.integer(key, JSONSequenceMax)
	if r.failed() == nil && seq == 0 {
		r.fail("%s is not a whole number from 1 to %d", key, uint64(JSONSequenceMax))
	}
	return seq
}

func (r *recordReader) word(key string, words []string) string {
	var value string
	if r.decode(key, &value, "a string") && !slices.Contains(words, value) {
		r.fail("%s %q is none of %v", key, value, words)
	}
	return value
}

type ContextWatermark struct {
	Seq uint64
	At  time.Time
}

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

func DecodeContextWatermark(raw []byte) (ContextWatermark, error) {
	r := readRecord("context watermark", raw, 0)
	r.keys([]string{"seq", "at"})
	w := ContextWatermark{Seq: r.integer("seq", JSONSequenceMax), At: r.time("at")}
	if err := r.failed(); err != nil {
		return ContextWatermark{}, err
	}
	return w, nil
}

// Decode the member's original bytes so nesting does not bypass its decoder's checks.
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

type ContextPartItem struct {
	Kind  string
	Index uint64
	Bytes []byte
}

type ContextPartRequest struct {
	Change string
	Items  []ContextPartItem
}

func contextPartKindByte(kind string) (byte, bool) {
	at := slices.Index(contextPartKinds, kind)
	return byte(at + 1), at >= 0
}

func errContextPartRequest(format string, args ...any) error {
	return fmt.Errorf("native: context part request: "+format, args...)
}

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

type ContextManifestTopic struct {
	Digest  string
	Follows bool
}

type ContextManifest struct {
	Change        string
	Kind          string
	Topics        []ContextManifestTopic
	Parts         uint64
	ExpectsChange *string
	Acknowledges  *ContextBinding
}

type contextManifestTopicWire struct {
	T string `json:"t"`
	F bool   `json:"f"`
}

type contextManifestWire struct {
	V             int                        `json:"v"`
	Change        string                     `json:"change"`
	Kind          string                     `json:"kind"`
	Topics        []contextManifestTopicWire `json:"topics"`
	Parts         uint64                     `json:"parts"`
	ExpectsChange *string                    `json:"expects_change,omitempty"`
	Acknowledges  *contextBindingWire        `json:"acknowledges,omitempty"`
}

func EncodeContextManifest(m ContextManifest) ([]byte, error) {
	if len(m.Topics) > ContextManifestMaxTopics {
		return nil, fmt.Errorf("native: context manifest: more than %d topics", ContextManifestMaxTopics)
	}
	topics := make([]contextManifestTopicWire, len(m.Topics))
	for i, topic := range m.Topics {
		topics[i] = contextManifestTopicWire{T: topic.Digest, F: topic.Follows}
	}
	wire := contextManifestWire{V: ContextChangeVersion, Change: m.Change, Kind: m.Kind, Topics: topics, Parts: m.Parts, ExpectsChange: m.ExpectsChange}
	texts := []string{m.Change, m.Kind}
	if m.ExpectsChange != nil {
		texts = append(texts, *m.ExpectsChange)
	}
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

func DecodeContextManifest(raw []byte) (ContextManifest, error) {
	r := readRecord("context manifest", raw, ContextManifestMaxBytes)
	r.keys([]string{"v", "change", "kind", "topics", "parts"}, "expects_change", "acknowledges")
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
	if r.failed() == nil && r.has("expects_change") {
		named := 0
		for _, member := range jsonMembers(raw) {
			if member.name == "expects_change" {
				named++
			}
		}
		switch {
		case named > 1:
			r.fail("repeated member expects_change")
		case m.Kind != ContextChangeRegistration:
			r.fail("expects_change is on a manifest of kind %s, not registration", m.Kind)
		default:
			change := r.matching("expects_change", func(value string) bool { return value == "" || IsLowerHex(value, 32) }, "a change id or empty")
			m.ExpectsChange = &change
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

type ContextPartAnswer struct {
	Change string
	Stored uint64
}

type contextPartAnswerWire struct {
	V      int    `json:"v"`
	Change string `json:"change"`
	Stored uint64 `json:"stored"`
}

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

type ContextHistoryRestore struct {
	StreamID        string
	RestoredThrough uint64
}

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

const bindingTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

const bindingTimeForm = "an RFC 3339 time in UTC with nine fraction digits"

func formatBindingTime(t time.Time) string {
	return t.UTC().Format(bindingTimeLayout)
}

func parseBindingTime(text string) (time.Time, bool) {
	t, err := time.Parse(bindingTimeLayout, text)
	if err != nil || formatBindingTime(t) != text || t.IsZero() {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func (r *recordReader) bindingTime(key string) time.Time {
	var t time.Time
	r.matching(key, func(value string) bool {
		parsed, ok := parseBindingTime(value)
		t = parsed
		return ok
	}, bindingTimeForm)
	return t
}

type ContextRetirementPair struct {
	Seq    uint64
	Stream string
}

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

func (b ContextBinding) texts() []string {
	texts := []string{b.Context, b.Generation, b.State, b.History, b.Reason}
	if b.Retirement != nil {
		texts = append(texts, b.Retirement.Stream)
	}
	return texts
}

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

func skipJSONSpace(raw []byte, i int) int {
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
		i++
	}
	return i
}

func jsonStringEnd(raw []byte, i int) int {
	for i++; raw[i] != '"'; i++ {
		if raw[i] == '\\' {
			i++
		}
	}
	return i + 1
}

func jsonName(raw []byte) string {
	var name string
	_ = json.Unmarshal(raw, &name)
	return name
}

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

type jsonMember struct {
	name  string
	value []byte
}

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

func (r *recordReader) refuseRepeatedMember(raw []byte) {
	if r.failed() != nil {
		return
	}
	if _, name, found := scanJSONValue(raw, skipJSONSpace(raw, 0)); found {
		r.fail("repeated member %s", name)
	}
}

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
