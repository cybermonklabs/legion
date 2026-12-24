package rolelease

import (
	"strings"
	"time"
)

// SessionCopyTTL is the 72-hour session-copy TTL: a new empty succession link ends at its creation
// plus this TTL, and exact succession holds only while the checkpoint's coverage is no older.
const SessionCopyTTL = 72 * time.Hour

// SuccessionLink is a succession link from Successor back to Predecessor, stored at
// link.<successor>.<predecessor> in envoy_role_succession: its creation time and its recorded end,
// which the sweep writes back. A link that does not decode permits no read and no delete.
type SuccessionLink struct {
	Successor   string
	Predecessor string
	CreatedAt   time.Time
	End         time.Time
}

// SuccessionCheckpoint is the succession bucket's sweep checkpoint, at the reserved key checkpoint:
// the safe observed-through coverage of the last successful complete pass, no later than the
// earliest source read that pass certifies, and that pass's wall completion time, apart from it.
type SuccessionCheckpoint struct {
	CoveredThrough time.Time
	CompletedAt    time.Time
}

// SuccessionMode is how a read computes a link's end.
type SuccessionMode string

// Exact succession holds while the checkpoint's coverage is no more than SessionCopyTTL old;
// otherwise reads take the retained-only fallback.
const (
	SuccessionExact        SuccessionMode = "exact"
	SuccessionRetainedOnly SuccessionMode = "retained_only"
)

const (
	successionLinkKeyPrefix  = "link."
	successionCheckpointKey  = "checkpoint"
	successionCheckpointKind = "succession_checkpoint"
	successionCheckpointForm = 1
)

type successionLinkWire struct {
	Successor   *string `json:"successor,omitzero"`
	Predecessor *string `json:"predecessor,omitzero"`
	CreatedAt   *string `json:"created_at,omitzero"`
	End         *string `json:"end,omitzero"`
}

type successionCheckpointWire struct {
	Kind           *string `json:"kind,omitzero"`
	Version        *uint64 `json:"version,omitzero"`
	CoveredThrough *string `json:"covered_through,omitzero"`
	CompletedAt    *string `json:"completed_at,omitzero"`
}

func successionLinkKey(successor, predecessor string) string {
	return successionLinkKeyPrefix + successor + "." + predecessor
}

func parseSuccessionLinkKey(key string) (string, string, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) != 3 || tokens[0] != "link" || !validSessionToken(tokens[1]) || !validSessionToken(tokens[2]) {
		return "", "", malformed(KindSuccessionLink, key, "the key is not link.<successor>.<predecessor> of two session ids")
	}
	return tokens[1], tokens[2], nil
}

// EncodeSuccessionLink encodes the link stored at key. It refuses a link that DecodeSuccessionLink
// would refuse.
func EncodeSuccessionLink(key string, link SuccessionLink) ([]byte, error) {
	data, err := encodeCanonical(successionLinkWire{
		Successor:   new(link.Successor),
		Predecessor: new(link.Predecessor),
		CreatedAt:   new(formatFixedTime(link.CreatedAt)),
		End:         new(formatFixedTime(link.End)),
	})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeSuccessionLink(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeSuccessionLink strictly decodes the link stored at key: its sessions are its key's, and its
// end is no earlier than its creation.
func DecodeSuccessionLink(key string, data []byte) (SuccessionLink, error) {
	successor, predecessor, err := parseSuccessionLinkKey(key)
	if err != nil {
		return SuccessionLink{}, err
	}
	var wire successionLinkWire
	if err := decodeStrict(KindSuccessionLink, key, data, &wire); err != nil {
		return SuccessionLink{}, err
	}
	c := recordCheck{kind: KindSuccessionLink, key: key}
	link := SuccessionLink{
		Successor:   c.text("successor", wire.Successor),
		Predecessor: c.text("predecessor", wire.Predecessor),
		CreatedAt:   c.time("created_at", wire.CreatedAt),
		End:         c.time("end", wire.End),
	}
	switch {
	case c.err != nil:
	case link.Successor != successor || link.Predecessor != predecessor:
		c.fail("the link names %s to %s, and its key %s to %s", link.Successor, link.Predecessor, successor, predecessor)
	case link.End.Before(link.CreatedAt):
		c.fail("the link ends before its creation")
	}
	if c.err != nil {
		return SuccessionLink{}, c.err
	}
	return link, nil
}

// EncodeSuccessionCheckpoint encodes the checkpoint stored at key. It refuses a checkpoint that
// DecodeSuccessionCheckpoint would refuse.
func EncodeSuccessionCheckpoint(key string, checkpoint SuccessionCheckpoint) ([]byte, error) {
	data, err := encodeCanonical(successionCheckpointWire{
		Kind:           new(successionCheckpointKind),
		Version:        new(uint64(successionCheckpointForm)),
		CoveredThrough: new(formatFixedTime(checkpoint.CoveredThrough)),
		CompletedAt:    new(formatFixedTime(checkpoint.CompletedAt)),
	})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeSuccessionCheckpoint(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeSuccessionCheckpoint strictly decodes the checkpoint stored at key, the reserved checkpoint:
// its coverage is no later than its completion.
func DecodeSuccessionCheckpoint(key string, data []byte) (SuccessionCheckpoint, error) {
	if key != successionCheckpointKey {
		return SuccessionCheckpoint{}, malformed(KindSuccessionCheckpoint, key, "the key is not %s", successionCheckpointKey)
	}
	var wire successionCheckpointWire
	if err := decodeStrict(KindSuccessionCheckpoint, key, data, &wire); err != nil {
		return SuccessionCheckpoint{}, err
	}
	c := recordCheck{kind: KindSuccessionCheckpoint, key: key}
	if kind := c.text("kind", wire.Kind); c.err == nil && kind != successionCheckpointKind {
		c.fail("member \"kind\" is %q, not %s", kind, successionCheckpointKind)
	}
	if version := c.counter("version", wire.Version, 0); c.err == nil && version != successionCheckpointForm {
		c.fail("member \"version\" is %d, not %d", version, successionCheckpointForm)
	}
	checkpoint := SuccessionCheckpoint{
		CoveredThrough: c.time("covered_through", wire.CoveredThrough),
		CompletedAt:    c.time("completed_at", wire.CompletedAt),
	}
	if c.err == nil && checkpoint.CompletedAt.Before(checkpoint.CoveredThrough) {
		c.fail("the coverage at %s lies after the completion at %s", formatFixedTime(checkpoint.CoveredThrough), formatFixedTime(checkpoint.CompletedAt))
	}
	if c.err != nil {
		return SuccessionCheckpoint{}, c.err
	}
	return checkpoint, nil
}

// DecideSuccessionMode decides the succession mode at now from the read of the checkpoint, value
// with found false when it is absent: exact only when the checkpoint decodes strictly and its
// coverage is no more than SessionCopyTTL before now. A missing, malformed or old checkpoint
// selects the retained-only fallback.
func DecideSuccessionMode(value []byte, found bool, now time.Time) SuccessionMode {
	if !found {
		return SuccessionRetainedOnly
	}
	checkpoint, err := DecodeSuccessionCheckpoint(successionCheckpointKey, value)
	if err != nil || now.Sub(checkpoint.CoveredThrough) > SessionCopyTTL {
		return SuccessionRetainedOnly
	}
	return SuccessionExact
}
