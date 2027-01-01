package model

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/posts"
)

// Anchor identifies a document mark at a particular named version.
// TornParts is the JSON of the blocks that held the marked words once they were torn apart, with the words of each, or ""
// where Quote holds all of them. pmdoc writes and reads it (pmdoc.TornPart). It is stored as torn_parts, which DecodeAnchor
// reads, and no answer and no event carries it.
type Anchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`

	TornParts string `json:"-"`
}

// NamesNoBlock says that the anchor is one of no block. A nil anchor is not.
func (a *Anchor) NamesNoBlock() bool {
	return a != nil && (a.BlockID == nil || *a.BlockID == "")
}

// AnchorRefresh is a refresh of an anchor: the anchor that it left, the block id that it cleared, or
// "", and whether the anchor was orphaned before it.
type AnchorRefresh struct {
	Anchor         Anchor
	ClearedBlockID string
	OrphanedBefore bool
}

// AnchorRefreshOf is the refresh that took an anchor from before to after, and whether it changed
// the anchor's quote, orphaned flag or block id. It records the block id the refresh cleared, where
// before named a block and after names none, and whether before was orphaned.
func AnchorRefreshOf(before, after Anchor) (AnchorRefresh, bool) {
	refresh := AnchorRefresh{Anchor: after, OrphanedBefore: before.Orphaned}
	if held := before.BlockID; held != nil && *held != "" && after.BlockID == nil {
		refresh.ClearedBlockID = *held
	}
	sameBlock := (before.BlockID == nil) == (after.BlockID == nil) && (before.BlockID == nil || *before.BlockID == *after.BlockID)
	return refresh, before.Quote != after.Quote || before.Orphaned != after.Orphaned || !sameBlock
}

// DecodeAnchor decodes a stored anchor row, reading artifact_id only where the stored value is a
// JSON string. No release writes a non-string artifact_id - the server writes a document's id,
// which is text - but a row an earlier release wrote could hold one, and a read of such a row
// must answer the ask or comment it belongs to rather than 500 for the whole route, which
// decoding a number into ArtifactID's string field would. Any other JSON value - a number, null,
// an object, a bool - leaves ArtifactID empty, which names no document, the same answer the SQL
// read gives for a value that casts to no uuid. TornParts takes the JSON of torn_parts as it is stored,
// which no struct tag says, so that no encoding of an Anchor holds it. Every other field decodes as its
// struct tag says, errors included, and encoding is unchanged.
//
// This is a function and not an UnmarshalJSON method on Anchor: a method makes encoding/json scan
// every anchor an extra time before calling it, which costs every well-formed anchor a read
// decodes. Here the plain decode runs first, so a well-formed anchor costs one decode. Only the type
// error artifact_id itself raises takes the second decode, which reads that one field as raw JSON;
// any other error is the decode's answer.
func DecodeAnchor(data []byte, anchor *Anchor) error {
	type anchorFields Anchor
	stored := struct {
		*anchorFields
		TornParts json.RawMessage `json:"torn_parts"`
	}{anchorFields: (*anchorFields)(anchor)}
	err := json.Unmarshal(data, &stored)
	if anchor.TornParts = string(stored.TornParts); anchor.TornParts == "null" {
		anchor.TornParts = ""
	}
	if err == nil {
		return nil
	}
	var wrongType *json.UnmarshalTypeError
	if !errors.As(err, &wrongType) || !strings.HasSuffix(wrongType.Field, "artifact_id") {
		return err
	}
	decoded := struct {
		*anchorFields
		ArtifactID json.RawMessage `json:"artifact_id"`
	}{anchorFields: (*anchorFields)(anchor)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var artifactID string
	if err := json.Unmarshal(decoded.ArtifactID, &artifactID); err != nil {
		anchor.ArtifactID = ""
		return nil
	}
	anchor.ArtifactID = artifactID
	return nil
}

// AnchorInput selects document text by quote or identifies a browser-owned mark.
type AnchorInput = posts.AnchorInput

type AnchorBlockRange = posts.AnchorBlockRange
