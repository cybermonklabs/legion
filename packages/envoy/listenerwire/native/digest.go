package native

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"unicode/utf8"
)

// Every native digest is SHA-256 over one byte string, written as 64 lowercase hexadecimal
// characters. The string starts with the digest's domain tag, then holds each input in order: a
// text input as its byte length (an unsigned 64-bit big-endian integer) followed by its UTF-8
// bytes, a sequence as an unsigned 64-bit big-endian integer, and a kind as its one byte. The tag
// is length-prefixed like any text, so no input of one digest reads as an input of another, and
// the length prefixes keep two tuples whose plain concatenations are equal apart. The TypeScript
// twin is packages/contracts/src/envoy-native-digest.ts, and both run
// fixtures/envoy-native/digest.json.

// errInvalidUTF8 refuses a text input that is not UTF-8: the TypeScript twin hashes the UTF-8 of
// its strings, so a Go string holding other bytes has no digest both languages agree on.
var errInvalidUTF8 = errors.New("native: a digest input is not valid UTF-8")

// digestWriter writes a domain-separated digest's input straight into the hash.
type digestWriter struct {
	hash hash.Hash
	err  error
}

func newDigestWriter(tag string) *digestWriter {
	w := &digestWriter{hash: sha256.New()}
	w.text(tag)
	return w
}

func (w *digestWriter) length(n int) {
	w.seq(uint64(n))
}

func (w *digestWriter) text(s string) {
	if !utf8.ValidString(s) {
		w.err = errInvalidUTF8
	}
	w.length(len(s))
	w.hash.Write([]byte(s))
}

func (w *digestWriter) raw(b []byte) {
	w.length(len(b))
	w.hash.Write(b)
}

func (w *digestWriter) seq(v uint64) {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], v)
	w.hash.Write(encoded[:])
}

func (w *digestWriter) kind(k byte) {
	w.hash.Write([]byte{k})
}

func (w *digestWriter) sum() ([32]byte, error) {
	var out [32]byte
	if w.err != nil {
		return out, w.err
	}
	w.hash.Sum(out[:0])
	return out, nil
}

// hexSum is the digest in lowercase hexadecimal.
func (w *digestWriter) hexSum() (string, error) {
	sum, err := w.sum()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

// TextDigest is SHA-256 over tag and texts, each a text input, in lowercase hexadecimal: the digest
// a key names its inputs by, so that the key's length is the same whatever the inputs' lengths,
// and two tuples whose plain concatenations are equal get two keys. The TypeScript twin is
// textDigest in packages/contracts/src/envoy-native-digest.ts.
func TextDigest(tag string, texts ...string) (string, error) {
	w := newDigestWriter(tag)
	for _, text := range texts {
		w.text(text)
	}
	return w.hexSum()
}

// plainDigest is SHA-256 over value's bytes alone, in lowercase hexadecimal: no domain tag and no
// length prefix, unlike the digests above. A transfer state names its source stream and profile
// version by it (TransferDigest), and a native position the stream of its registration's resolved
// pair (RegistrationStream); each caller refuses what it does not take first. The TypeScript twins,
// envoyTransferDigest and registrationStream, hash with sha256Hex over textBytes.
func plainDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// PublicationID is a publication's id as its digest takes it: its kind and its text.
type PublicationID struct {
	Kind PublicationIDKind
	Text string
}

// MsgIDPublicationID is the publication id of a source that carries a Nats-Msg-Id: that id.
func MsgIDPublicationID(msgID string) PublicationID {
	return PublicationID{Kind: PublicationIDKindMsgID, Text: msgID}
}

// PositionPublicationID is the publication id of a source that carries no Nats-Msg-Id: its stream
// position, <source_stream_id>:<source_seq> with the sequence in decimal and no leading zero. A
// message id and a position whose texts are equal name two publications, and the kind keeps
// their digests apart.
func PositionPublicationID(sourceStreamID string, sourceSeq uint64) PublicationID {
	return PublicationID{
		Kind: PublicationIDKindPosition,
		Text: sourceStreamID + PublicationPositionSeparator + strconv.FormatUint(sourceSeq, 10),
	}
}

// SourcePublicationID selects the message id, or its source position when absent or not UTF-8.
// The boolean marks a refused message id for the caller's msg_id_refused counter.
func SourcePublicationID(msgID, sourceStreamID string, sourceSeq uint64) (PublicationID, bool) {
	if msgID == "" {
		return PositionPublicationID(sourceStreamID, sourceSeq), false
	}
	if !utf8.ValidString(msgID) {
		return PositionPublicationID(sourceStreamID, sourceSeq), true
	}
	return MsgIDPublicationID(msgID), false
}

// StatedSender is the stated sender PublicationDigest takes: sender.session_id, unchanged, of a
// body that is a supported envelope as the TypeScript EnvelopeSchema reads it
// (statedEnvelopeFields), the same rule as the TypeScript twin statedSender, and the empty sender
// for any other body or an envelope that names no sender. A sender with no UTF-8 encoding is
// empty too: encoding/json reads an escaped lone surrogate as U+FFFD, a text the sender never
// stated, so the raw token is checked before it is decoded.
func StatedSender(body []byte) string {
	raw, present := statedEnvelopeFields(body)["sender"]
	if !present {
		return ""
	}
	var sender map[string]json.RawMessage
	var sessionID string
	if json.Unmarshal(raw, &sender) != nil || CheckJSONText(sender["session_id"]) != nil ||
		json.Unmarshal(sender["session_id"], &sessionID) != nil {
		return ""
	}
	return sessionID
}

// StatedEventID is event_id, unchanged, of a body that is a supported envelope as the TypeScript
// EnvelopeSchema reads it (statedEnvelopeFields), by its exact key, where encoding/json's decode
// into listenerwire.Envelope would take the last key that equals it in any case; and "" for any
// other body or an event_id with no UTF-8 encoding, whose raw token is checked as StatedSender
// checks a sender's.
func StatedEventID(body []byte) string {
	raw, present := statedEnvelopeFields(body)["event_id"]
	var eventID string
	if !present || CheckJSONText(raw) != nil || json.Unmarshal(raw, &eventID) != nil {
		return ""
	}
	return eventID
}

// PublicationDigest names one logical publish: SHA-256 over PublicationDigestTag, the stated
// sender, the publication id's kind byte, the publication id's text and the original destination
// subject. A retry at a new stream sequence, a context change or a reused source sequence leaves
// it unchanged, and it is independent of the copy id and of the origin event id. A copy carries it
// in HeaderPublicationDigest as String writes it.
type PublicationDigest [32]byte

// ComputePublicationDigest is the publication digest of sender, publicationID and
// destinationSubject, each text of which must be UTF-8. The stated sender is the envelope's
// sender.session_id, empty where the envelope names no sender or the body is no envelope; the
// caller reads it.
func ComputePublicationDigest(sender string, publicationID PublicationID, destinationSubject string) (PublicationDigest, error) {
	if publicationID.Kind != PublicationIDKindMsgID && publicationID.Kind != PublicationIDKindPosition {
		return PublicationDigest{}, fmt.Errorf("native: %d is no publication id kind", publicationID.Kind)
	}
	w := newDigestWriter(PublicationDigestTag)
	w.text(sender)
	w.kind(byte(publicationID.Kind))
	w.text(publicationID.Text)
	w.text(destinationSubject)
	sum, err := w.sum()
	return PublicationDigest(sum), err
}

// String is the digest as HeaderPublicationDigest carries it: 64 lowercase hexadecimal
// characters.
func (d PublicationDigest) String() string {
	return hex.EncodeToString(d[:])
}

// ParsePublicationDigest reads a HeaderPublicationDigest value, refusing every value that is not
// exactly 64 lowercase hexadecimal characters: upper case, a prefix, spaces or another length.
func ParsePublicationDigest(value string) (PublicationDigest, error) {
	var d PublicationDigest
	if !isDigestHex(value) {
		return d, fmt.Errorf("native: %s %q is not 64 lowercase hex characters", HeaderPublicationDigest, value)
	}
	_, _ = hex.Decode(d[:], []byte(value))
	return d, nil
}

// isDigestHex reports whether value is a SHA-256 digest as 64 lowercase hexadecimal characters:
// the form of every native digest, copy id and context id, and of a Cipher transition's link
// digest.
func isDigestHex(value string) bool {
	return IsLowerHex(value, digestHexLength)
}

// isRandomID reports whether value is 128 random bits as 32 lowercase hexadecimal characters: a
// catch-up request id, a retry nonce or a transfer id.
func isRandomID(value string) bool {
	return IsLowerHex(value, randomIDHexLength)
}

// IsLowerHex reports whether value is exactly length lowercase hexadecimal characters.
func IsLowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := range len(value) {
		if c := value[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// CopyID is the id of digest's copy in the mailbox on mailboxSubject: SHA-256 over CopyIDTag, the
// digest's 32 bytes as one length-prefixed field, and the mailbox subject, in lowercase hex.
// Fan-out stores the copy under Nats-Msg-Id FanoutMsgIDPrefix and this id.
func CopyID(digest PublicationDigest, mailboxSubject string) (string, error) {
	w := newDigestWriter(CopyIDTag)
	w.raw(digest[:])
	w.text(mailboxSubject)
	return w.hexSum()
}
