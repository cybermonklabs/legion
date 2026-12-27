package listenerwire

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// RecoveryLink is a decoded restore, not a second stored format. From is the snapshot's identity
// (empty when it held none), To the restored stream's identity, and RestoredThrough the last
// sequence before writers resumed. Only KV_envoy_context_records has Epoch (positive) and the
// fields after it, which other streams leave at their zero values. The bucket's record holds the
// last four or omits them, and an omitted field is a zero value here: a ReplacedStreamID of "", a
// LandedThrough of 0, which proves no revision landed, a zero StartedAt and a ChainCut of false.
type RecoveryLink struct {
	RecoveryID       string
	From, To         string
	RestoredThrough  uint64
	Epoch            uint64
	SyncCompleted    bool
	ReplacedStreamID string
	LandedThrough    uint64
	StartedAt        time.Time
	ChainCut         bool
}

// RecoveryChain is one stream's current identity and its recorded restores, indexed by destination.
// It owns its index, retains no caller map or slice, and reads nothing from NATS. A zero value has
// no restores. Cyclic or disconnected historical records cannot make a walk loop without bound.
type RecoveryChain struct {
	Stream   string
	Identity string
	links    map[string]RecoveryLink
}

// NewRecoveryChain builds stream's chain at identity. It refuses malformed links, self-links,
// duplicate destinations, links without a current identity, and bucket facts on other streams.
// An empty snapshot identity is permitted, as in the original identity-less fan-out snapshot.
func NewRecoveryChain(stream, identity string, links ...RecoveryLink) (RecoveryChain, error) {
	chain := RecoveryChain{Stream: stream, Identity: identity}
	for _, link := range links {
		if err := chain.add(link); err != nil {
			return RecoveryChain{}, err
		}
	}
	return chain, nil
}

// DecodeRecoveryChain decodes every CatchupRecoveryMetadataPrefix entry in metadata for stream.
// The caller supplies identity from the same stream-status answer, avoiding a dependency on the
// bus's metadata-key declaration. Each key must name its record's stream_id. Unknown metadata is
// ignored. The context bucket alone decodes CatchupBucketRecoveryRecord; other streams decode
// CatchupRecoveryRecord. The chain retains no metadata and has no access to NATS.
func DecodeRecoveryChain(stream, identity string, metadata map[string]string) (RecoveryChain, error) {
	chain := RecoveryChain{Stream: stream, Identity: identity}
	for key, text := range metadata {
		to, recovery := strings.CutPrefix(key, CatchupRecoveryMetadataPrefix)
		if !recovery {
			continue
		}
		var link RecoveryLink
		if stream == "KV_"+native.ContextRecordsBucket {
			record, err := DecodeCatchup[CatchupBucketRecoveryRecord]([]byte(text))
			if err != nil {
				return RecoveryChain{}, fmt.Errorf("listenerwire: %s metadata %s: %w", stream, key, err)
			}
			link = RecoveryLink{RecoveryID: record.RecoveryID, From: record.PreviousStreamID,
				To: record.StreamID, RestoredThrough: record.RestoredThrough,
				Epoch: record.Epoch, SyncCompleted: record.SyncCompleted,
				ReplacedStreamID: record.ReplacedStreamID, StartedAt: record.StartedAt,
				ChainCut: record.ChainCut != nil && *record.ChainCut}
			if record.LandedThrough != nil {
				link.LandedThrough = *record.LandedThrough
			}
		} else {
			record, err := DecodeCatchup[CatchupRecoveryRecord]([]byte(text))
			if err != nil {
				return RecoveryChain{}, fmt.Errorf("listenerwire: %s metadata %s: %w", stream, key, err)
			}
			link = RecoveryLink{RecoveryID: record.RecoveryID, From: record.PreviousStreamID,
				To: record.StreamID, RestoredThrough: record.RestoredThrough}
		}
		if link.To != to {
			return RecoveryChain{}, catchupFail(stream, "metadata key %s does not name stream_id %q", key, link.To)
		}
		if err := chain.add(link); err != nil {
			return RecoveryChain{}, err
		}
	}
	return chain, nil
}

func (c *RecoveryChain) add(link RecoveryLink) error {
	switch {
	case !native.ValidStreamID(c.Identity):
		return catchupFail(c.Stream, "recovery records without a valid current identity %q", c.Identity)
	case !validRecoveryID(link.RecoveryID, CatchupRecoveryIDMaxBytes):
		return catchupFail(c.Stream, "invalid recovery id %q", link.RecoveryID)
	case !native.ValidStreamID(link.To):
		return catchupFail(c.Stream, "invalid destination identity %q", link.To)
	case link.From != "" && !native.ValidStreamID(link.From):
		return catchupFail(c.Stream, "invalid previous identity %q", link.From)
	case link.RestoredThrough > native.JSONSequenceMax:
		return catchupFail(c.Stream, "restored_through exceeds the native JSON integer bound")
	case c.Stream == "KV_"+native.ContextRecordsBucket:
		if link.Epoch == 0 || link.Epoch > native.JSONSequenceMax {
			return catchupFail(c.Stream, "epoch is not a positive native JSON integer")
		}
		if link.ReplacedStreamID != "" && !native.ValidStreamID(link.ReplacedStreamID) {
			return catchupFail(c.Stream, "invalid replaced identity %q", link.ReplacedStreamID)
		}
		if link.LandedThrough > native.JSONSequenceMax {
			return catchupFail(c.Stream, "landed_through exceeds the native JSON integer bound")
		}
	case link.Epoch != 0 || link.SyncCompleted || link.ReplacedStreamID != "" || link.LandedThrough != 0 || !link.StartedAt.IsZero() || link.ChainCut:
		return catchupFail(c.Stream, "the context bucket's restore facts on another stream")
	}
	if err := recoveryIdentities(c.Stream, link.From, link.To); err != nil {
		return err
	}
	if _, exists := c.links[link.To]; exists {
		return catchupFail(c.Stream, "two recovery records name destination %q", link.To)
	}
	if c.links == nil {
		c.links = make(map[string]RecoveryLink)
	}
	c.links[link.To] = link
	return nil
}

func validRecoveryID(id string, maxBytes int) bool {
	return id != "" && len(id) <= maxBytes && utf8.ValidString(id) &&
		!strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

func recoveryIdentities(what, from, to string) error {
	if from == to {
		return catchupFail(what, "a restore replaces itself")
	}
	return nil
}

// LinkTo is the restore that gave the stream identity, or false when none is recorded.
func (c RecoveryChain) LinkTo(identity string) (RecoveryLink, bool) {
	link, ok := c.links[identity]
	return link, ok
}

// Restore is the restore that gave the stream its current identity, or false when none is recorded.
func (c RecoveryChain) Restore() (RecoveryLink, bool) {
	return c.LinkTo(c.Identity)
}

// Path returns the restores from c.Identity back to from, newest first, for rebuild markers.
// Unreachable origins return no partial path, including cyclic histories; results are detached.
func (c RecoveryChain) Path(from string) ([]RecoveryLink, bool) {
	id := c.Identity
	for count := 0; count <= len(c.links); count++ {
		if id == from {
			if count == 0 {
				return nil, true
			}
			path := make([]RecoveryLink, count)
			id = c.Identity
			for i := range path {
				path[i] = c.links[id]
				id = path[i].From
			}
			return path, true
		}
		link, ok := c.links[id]
		if !ok {
			return nil, false
		}
		id = link.From
	}
	return nil, false
}

// Links includes disconnected history so two stream-status reads can identify a new restore.
// Its result is ordered by destination and shares no mutable state with the chain.
func (c RecoveryChain) Links() []RecoveryLink {
	links := make([]RecoveryLink, 0, len(c.links))
	for _, link := range c.links {
		links = append(links, link)
	}
	slices.SortFunc(links, func(a, b RecoveryLink) int { return cmp.Compare(a.To, b.To) })
	return links
}

// Map maps a sequence under identity to c.Identity, clamped by every restored_through along that
// path. It is false when the recorded chain does not connect them. The bounded backwards walk
// allocates nothing and cannot follow a cycle forever; equal current identities need no restore.
func (c RecoveryChain) Map(identity string, sequence uint64) (uint64, bool) {
	id := c.Identity
	for range len(c.links) + 1 {
		if id == identity {
			return sequence, true
		}
		link, ok := c.links[id]
		if !ok {
			return 0, false
		}
		sequence = min(sequence, link.RestoredThrough)
		id = link.From
	}
	return 0, false
}

// FirstStored is the identity that first stored sequence, walking back from identity while each
// restore kept it. At a restore with no previous identity, it keeps that restore's identity rather
// than inventing an empty publication identity. The sequence itself never changes.
func (c RecoveryChain) FirstStored(identity string, sequence uint64) string {
	for range len(c.links) {
		link, ok := c.links[identity]
		if !ok || sequence > link.RestoredThrough || link.From == "" {
			return identity
		}
		identity = link.From
	}
	return identity
}
