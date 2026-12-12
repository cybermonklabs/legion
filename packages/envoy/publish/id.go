package publish

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

// nonceBytes is how many random bytes a Nonce holds: 128 bits.
const nonceBytes = 16

// Nonce is the 128 random bits that end a PublicationID, as 32 lowercase hexadecimal digits: the
// text the daemon stores in its outbox row when it creates the row, before the row's first publish,
// and reads back for every retry of the row.
type Nonce string

// NewNonce draws a Nonce from crypto/rand.
func NewNonce() (Nonce, error) {
	var drawn [nonceBytes]byte
	if _, err := rand.Read(drawn[:]); err != nil {
		return "", fmt.Errorf("publish: draw a nonce: %w", err)
	}
	return Nonce(hex.EncodeToString(drawn[:])), nil
}

// ParseNonce is text as a Nonce, as an outbox row holds it, and refuses text that is not 32
// lowercase hexadecimal digits.
func ParseNonce(text string) (Nonce, error) {
	nonce := Nonce(text)
	if err := nonce.check(); err != nil {
		return "", err
	}
	return nonce, nil
}

// check refuses a nonce that is not 32 lowercase hexadecimal digits.
func (n Nonce) check() error {
	if len(n) != 2*nonceBytes || strings.Trim(string(n), "0123456789abcdef") != "" {
		return fmt.Errorf("publish: nonce %q is not %d lowercase hexadecimal digits", string(n), 2*nonceBytes)
	}
	return nil
}

// PublicationID is the id one publication of the daemon's keeps across every retry, the
// publish's Nats-Msg-Id: the outbox row's dedupe key, a colon, the destination subject, a colon and
// the row's Nonce. Its first two parts are the bus's forward id (bus.ForwardMsgID), and the nonce
// keeps any session from publishing under the id first (the package's doc). Make one with
// NewPublicationID; Stored refuses any other.
type PublicationID string

// NewPublicationID is the id of the publication of the row whose dedupe key is dedupeKey to
// subject, under the row's nonce. It refuses an empty dedupe key and one holding a line break,
// which a Nats-Msg-Id header cannot carry, a subject Stored refuses, and a malformed nonce.
func NewPublicationID(dedupeKey, subject string, nonce Nonce) (PublicationID, error) {
	if err := checkDedupeKey(dedupeKey); err != nil {
		return "", err
	}
	if err := checkSubject(subject); err != nil {
		return "", fmt.Errorf("publish: %w", err)
	}
	if err := nonce.check(); err != nil {
		return "", err
	}
	return PublicationID(bus.ForwardMsgID(dedupeKey, subject) + ":" + string(nonce)), nil
}

// Split reads id as the id NewPublicationID made for a publication to subject, and returns its
// dedupe key and nonce. It refuses an id that does not end in a colon, subject, a colon and a
// nonce, or whose dedupe key NewPublicationID would refuse. It reads id against subject because a
// dedupe key and a session id can each hold a colon, so no split of the id alone finds where the
// subject starts. It does not judge subject itself, which Stored and NewPublicationID do.
func (id PublicationID) Split(subject string) (dedupeKey string, nonce Nonce, err error) {
	rest, nonceText, found := cutLast(string(id), ":")
	if !found {
		return "", "", fmt.Errorf("publish: publication id %q ends in no nonce", string(id))
	}
	if nonce, err = ParseNonce(nonceText); err != nil {
		return "", "", fmt.Errorf("publish: publication id %q: %w", string(id), err)
	}
	dedupeKey, found = strings.CutSuffix(rest, ":"+subject)
	if !found {
		return "", "", fmt.Errorf("publish: publication id %q does not name %s as its destination", string(id), subject)
	}
	if err := checkDedupeKey(dedupeKey); err != nil {
		return "", "", fmt.Errorf("publish: publication id %q: %w", string(id), err)
	}
	return dedupeKey, nonce, nil
}

// cutLast is s split around the last sep in it, and whether sep is there.
func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// checkDedupeKey refuses an empty dedupe key and one holding a line break, which a Nats-Msg-Id
// header cannot carry.
func checkDedupeKey(dedupeKey string) error {
	if dedupeKey == "" {
		return errors.New("publish: a publication id needs the row's dedupe key")
	}
	if strings.ContainsAny(dedupeKey, "\r\n") {
		return fmt.Errorf("publish: dedupe key %q holds a line break", dedupeKey)
	}
	return nil
}
