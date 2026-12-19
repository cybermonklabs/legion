package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
)

// UnmarshalJSON reads one entry of a node type's content_versions, for every decoder of a
// manifest: the embedded file's, Install's and the store's (graphstore, through
// encoding/json/v2). A missing since or creatable_since is refused, never read as 0 or 1: null is
// how a manifest keeps the shape uncreatable at every version, so a default would make it
// creatable at the next raise of the version for another element. A member a later release adds
// is ignored, even under a decoder that refuses unknown members, which reaches no custom
// decoder: a build put back over a store that release migrated still reads the entry.
func (v *BlockContentVersions) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return fmt.Errorf("content_versions entry: %w", err)
	}
	if _, ok := members["since"]; !ok {
		return errors.New("content_versions entry: since is required")
	}
	if _, ok := members["creatable_since"]; !ok {
		return errors.New("content_versions entry: creatable_since is required; null means creation is off")
	}
	// known has BlockContentVersions' fields without this method, so decoding into it reads the
	// two members and does not come back here.
	type known BlockContentVersions
	if err := json.Unmarshal(data, (*known)(v)); err != nil {
		return fmt.Errorf("content_versions entry: %w", err)
	}
	return nil
}
