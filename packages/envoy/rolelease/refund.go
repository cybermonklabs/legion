package rolelease

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// PendingRefundKey is the key of a pending refund,
// refund.<generation>.<sender-hash>.<publication-hash>.<instance>: the holder generation, the
// lowercase hex SHA-256 of the sender and of the publication id, and the sender budget's
// reservation instance, 32 lowercase hex characters.
type PendingRefundKey struct {
	Generation      uint64
	SenderHash      string
	PublicationHash string
	Instance        string
}

// PendingRefundKeyMaxBytes is the length of the longest pending-refund key, at the largest
// generation.
const PendingRefundKeyMaxBytes = len("refund.") + len("9007199254740991") + 1 + 64 + 1 + 64 + 1 + 32

// String is the key's text.
func (k PendingRefundKey) String() string {
	return "refund." + generationToken(k.Generation) + "." + k.SenderHash + "." + k.PublicationHash + "." + k.Instance
}

// ParsePendingRefundKey strictly parses a pending-refund key.
func ParsePendingRefundKey(key string) (PendingRefundKey, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) != 5 || tokens[0] != "refund" {
		return PendingRefundKey{}, malformed(KindPendingRefund, key, "the key is not refund.<generation>.<sender-hash>.<publication-hash>.<instance>")
	}
	generation, err := parseGenerationToken(KindPendingRefund, key, tokens[1])
	if err != nil {
		return PendingRefundKey{}, err
	}
	parsed := PendingRefundKey{Generation: generation, SenderHash: tokens[2], PublicationHash: tokens[3], Instance: tokens[4]}
	switch {
	case !isLowerHex(parsed.SenderHash, 64):
		return PendingRefundKey{}, malformed(KindPendingRefund, key, "the sender hash is not 64 lowercase hex characters")
	case !isLowerHex(parsed.PublicationHash, 64):
		return PendingRefundKey{}, malformed(KindPendingRefund, key, "the publication hash is not 64 lowercase hex characters")
	case !isLowerHex(parsed.Instance, 32):
		return PendingRefundKey{}, malformed(KindPendingRefund, key, "the reservation instance is not 32 lowercase hex characters")
	}
	return parsed, nil
}

// PendingRefund is the value of a pending-refund key: the same holder generation, sender,
// publication id and reservation instance that its key binds.
type PendingRefund struct {
	Generation    uint64
	Sender        string
	PublicationID string
	Instance      string
}

// Key is the pending-refund key that binds the refund.
func (r PendingRefund) Key() PendingRefundKey {
	return PendingRefundKey{Generation: r.Generation, SenderHash: textHash(r.Sender), PublicationHash: textHash(r.PublicationID), Instance: r.Instance}
}

// ForGeneration is the refund as a generation copy into generation writes it: the generation
// changes in key and value together, and the reservation instance stays.
func (r PendingRefund) ForGeneration(generation uint64) PendingRefund {
	r.Generation = generation
	return r
}

type pendingRefundWire struct {
	Generation    *uint64 `json:"generation,omitzero"`
	Sender        *string `json:"sender,omitzero"`
	PublicationID *string `json:"publication_id,omitzero"`
	Instance      *string `json:"instance,omitzero"`
}

// EncodePendingRefund encodes the value stored at key. It refuses a value that DecodePendingRefund
// would refuse.
func EncodePendingRefund(key string, refund PendingRefund) ([]byte, error) {
	data, err := encodeCanonical(pendingRefundWire{Generation: new(refund.Generation), Sender: new(refund.Sender), PublicationID: new(refund.PublicationID), Instance: new(refund.Instance)})
	if err != nil {
		return nil, err
	}
	if _, err := DecodePendingRefund(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodePendingRefund strictly decodes the value stored at key and refuses a value that binds
// another generation, sender, publication id or reservation instance than its key.
func DecodePendingRefund(key string, data []byte) (PendingRefund, error) {
	parsed, err := ParsePendingRefundKey(key)
	if err != nil {
		return PendingRefund{}, err
	}
	var wire pendingRefundWire
	if err := decodeStrict(KindPendingRefund, key, data, &wire); err != nil {
		return PendingRefund{}, err
	}
	c := recordCheck{kind: KindPendingRefund, key: key}
	refund := PendingRefund{
		Generation:    c.counter("generation", wire.Generation, 1),
		Sender:        c.text("sender", wire.Sender),
		PublicationID: c.text("publication_id", wire.PublicationID),
		Instance:      c.hex("instance", wire.Instance, 32),
	}
	if c.err == nil && refund.Key() != parsed {
		c.fail("the value binds the key %q, not its own key", refund.Key().String())
	}
	if c.err != nil {
		return PendingRefund{}, c.err
	}
	return refund, nil
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
