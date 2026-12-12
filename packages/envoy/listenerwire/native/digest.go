package native

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"unicode/utf8"
)

// Every native digest is SHA-256 over one byte string, written as 64 lowercase hexadecimal
// characters. The string starts with the digest's domain tag, then holds each input in order: a
// text input as its byte length (an unsigned 64-bit big-endian integer) followed by its UTF-8
// bytes, and a sequence as an unsigned 64-bit big-endian integer. The tag is length-prefixed like
// any text, so no input of one digest reads as an input of another, and the length prefixes keep
// two tuples whose plain concatenations are equal apart. The TypeScript twin is
// packages/contracts/src/envoy-native-digest.ts, and both run fixtures/envoy-native/digest.json.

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
	var prefix [8]byte
	binary.BigEndian.PutUint64(prefix[:], uint64(n))
	w.hash.Write(prefix[:])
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

func (w *digestWriter) sum() ([32]byte, error) {
	var out [32]byte
	if w.err != nil {
		return out, w.err
	}
	w.hash.Sum(out[:0])
	return out, nil
}

// PublicationDigest names one logical publish: SHA-256 over PublicationDigestTag, the stated
// sender, the publication id and the original destination subject. A retry at a new stream
// sequence, a context change or a reused source sequence leaves it unchanged, and it is
// independent of the copy id and of the origin event id. A copy carries it in
// HeaderPublicationDigest as String writes it.
type PublicationDigest [32]byte

// ComputePublicationDigest is the publication digest of sender, publicationID and
// destinationSubject, each of which must be UTF-8.
func ComputePublicationDigest(sender, publicationID, destinationSubject string) (PublicationDigest, error) {
	w := newDigestWriter(PublicationDigestTag)
	w.text(sender)
	w.text(publicationID)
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
	return isLowerHex(value, 64)
}

// isRandomID reports whether value is 128 random bits as 32 lowercase hexadecimal characters: a
// catch-up request id, a retry nonce or a transfer id.
func isRandomID(value string) bool {
	return isLowerHex(value, 32)
}

// isLowerHex reports whether value is exactly length lowercase hexadecimal characters.
func isLowerHex(value string, length int) bool {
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
	sum, err := w.sum()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}
