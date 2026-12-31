package model

import "encoding/json"

// These declarations bind the writers and readers of a document's events to their payload types.
var (
	ArtifactCreated          = declareEventPayload[ArtifactCreatedEventPayload]("artifact.created")
	ArtifactVersion          = declareEventPayloadRead("artifact.version", readArtifactVersionEventPayload)
	ArtifactRenamed          = declareEventPayload[ArtifactRenamedEventPayload]("artifact.renamed")
	ArtifactRemoved          = declareEventPayload[ArtifactRemovalEventPayload]("artifact.removed")
	ArtifactRestored         = declareEventPayload[ArtifactRemovalEventPayload]("artifact.restored")
	ArtifactHumanEdited      = declareEventPayload[ArtifactHumanEditedEventPayload]("artifact.human_edited")
	ArtifactApproved         = declareEventPayload[ArtifactReviewEventPayload]("artifact.approved")
	ArtifactChangesRequested = declareEventPayload[ArtifactReviewEventPayload]("artifact.changes_requested")
	BlockInvalid             = declareEventPayload[BlockInvalidEventPayload]("block.invalid")
	BlockRepaired            = declareEventPayload[BlockRepairedEventPayload]("block.repaired")
	DocumentRetired          = declareEventPayload[DocumentRetiredEventPayload](DocumentRetiredEventType)
	ReferencesPublished      = declareEventPayload[ReferencesPublishedEventPayload]("references.published")
)

// ArtifactCreatedEventPayload is the payload of artifact.created: the new document or file as its row
// holds it, and what the write moved in the reference graph.
type ArtifactCreatedEventPayload struct {
	Artifact Artifact `json:"artifact"`
	ReferenceChangesPayload
}

// ArtifactVersionEventPayload is the payload of artifact.version: the version a write added to a
// document or file, the version's body, absent where the writer stored none, the diff from the named
// version before it, absent where the writer made none, and what the write moved in the reference
// graph. NoArtifactID and NoVersionNumber mark a payload read from a stored one in which that member
// is absent or null.
type ArtifactVersionEventPayload struct {
	ArtifactID      string  `json:"artifact_id"`
	NoArtifactID    bool    `json:"-"`
	Name            string  `json:"name"`
	Version         Version `json:"version"`
	NoVersionNumber bool    `json:"-"`
	Body            *string `json:"body,omitempty"`
	Diff            *string `json:"diff,omitempty"`
	ReferenceChangesPayload
}

func readArtifactVersionEventPayload(raw []byte) (payload ArtifactVersionEventPayload, err error) {
	var version struct {
		*Version
		Number *int `json:"number"`
	}
	version.Version = &payload.Version
	stored := struct {
		*ArtifactVersionEventPayload
		ArtifactID *string `json:"artifact_id"`
		Version    any     `json:"version"`
	}{ArtifactVersionEventPayload: &payload, Version: &version}
	err = json.Unmarshal(raw, &stored)
	payload.ArtifactID, payload.NoArtifactID = storedText(stored.ArtifactID)
	if payload.NoVersionNumber = version.Number == nil; !payload.NoVersionNumber {
		payload.Version.Number = *version.Number
	}
	return payload, err
}

// ArtifactRenamedEventPayload is the payload of artifact.renamed: the document under its new name, and
// the name it left.
type ArtifactRenamedEventPayload struct {
	Artifact     Artifact `json:"artifact"`
	PreviousName string   `json:"previous_name"`
}

// ArtifactRemovalEventPayload is the payload of artifact.removed, the document as it stood when it was
// removed, and of artifact.restored, which no writer appends now.
type ArtifactRemovalEventPayload struct {
	Artifact Artifact `json:"artifact"`
}
