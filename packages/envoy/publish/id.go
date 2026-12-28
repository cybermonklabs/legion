package publish

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/serverheader"
)

const nonceBytes = 16

// Nonce is the 128 random bits that end a PublicationID, as 32 lowercase hexadecimal digits: the
// text the daemon stores in its outbox row when it creates the row, before the row's first publish,
// and reads back for every retry of the row.
type Nonce string

// NewNonce draws a Nonce from crypto/rand, whose Read never fails.
func NewNonce() Nonce {
	return Nonce(id.New())
}

// ParseNonce is text as a Nonce, as an outbox row holds it, and refuses text that is not 32
// lowercase hexadecimal digits.
func ParseNonce(text string) (Nonce, error) {
	nonce := Nonce(text)
	if err := nonce.check(); err != nil {
		return "", fmt.Errorf("publish: %w", err)
	}
	return nonce, nil
}

func (n Nonce) check() error {
	if len(n) != 2*nonceBytes || strings.Trim(string(n), "0123456789abcdef") != "" {
		return fmt.Errorf("nonce %q is not %d lowercase hexadecimal digits", string(n), 2*nonceBytes)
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
// subject, under the row's nonce. It refuses an empty dedupe key, one holding a line break, which a
// Nats-Msg-Id header cannot carry, or the name of a header that the NATS server acts on, a subject
// Stored refuses, and a malformed nonce.
func NewPublicationID(dedupeKey, subject string, nonce Nonce) (PublicationID, error) {
	if err := checkDedupeKey(dedupeKey); err != nil {
		return "", fmt.Errorf("publish: %w", err)
	}
	if err := checkSubject(subject); err != nil {
		return "", fmt.Errorf("publish: %w", err)
	}
	if err := nonce.check(); err != nil {
		return "", fmt.Errorf("publish: %w", err)
	}
	return PublicationID(bus.ForwardMsgID(dedupeKey, subject) + ":" + string(nonce)), nil
}

func (id PublicationID) split(subject string) (dedupeKey string, nonce Nonce, err error) {
	rest, nonceText, found := cutLast(string(id), ":")
	if !found {
		return "", "", fmt.Errorf("publish: publication id %q ends in no nonce", string(id))
	}
	nonce = Nonce(nonceText)
	if err := nonce.check(); err != nil {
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

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

func checkDedupeKey(dedupeKey string) error {
	if dedupeKey == "" {
		return errors.New("a publication id needs the row's dedupe key")
	}
	if strings.ContainsAny(dedupeKey, "\r\n") {
		return fmt.Errorf("dedupe key %q holds a line break", dedupeKey)
	}
	if serverheader.Named(dedupeKey) {
		return fmt.Errorf("dedupe key %q holds the name of a NATS header", dedupeKey)
	}
	return nil
}
