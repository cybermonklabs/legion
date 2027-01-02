package absent

const (
	ReasonGraph          = "This field comes from the reference graph now. The graph keeps no history."
	ReasonNoEvent        = "No event records this field."
	ReasonUntypedBlockID = "A stored document version records the id of a typed block only. " +
		"The block index gives the id of an untyped block only for a version that document_indexed_versions holds, " +
		"and only where no other block of that version has the same text. It gives no id of a table row or a table cell."
	ReasonReviewHashFill = "A fill in an earlier release pinned the content hash of this review with no event. " +
		"No record gives the time of the fill, so no record gives whether the review held the hash at the cut."
	ReasonMigrationFill = "A migration filled this value with no event. " +
		"The records do not give it for an ask whose newest event at the cut is older than 2026-11-04T16:42Z."
	// ReasonNoToken applies to a document version.
	ReasonNoToken = "Dispatch stored this version with no document token. All such versions are from before 2026-11-03."
)

// DocumentFields are the fields of a document at prefix: the documents of the approval request
// that its approval awaits, and the content hash of its latest review and that hash's source,
// which a review whose source is backfill took after its insert with no event and no record of
// the time.
func DocumentFields(prefix string) []Field {
	return []Field{
		{Pointer: prefix + "/approval/documents", Reason: ReasonMigrationFill},
		{Pointer: prefix + "/approval/content_sha256", Reason: ReasonReviewHashFill},
		{Pointer: prefix + "/approval/content_sha256_source", Reason: ReasonReviewHashFill},
	}
}

// BlockFields are the fields of each block at prefix: of the two block routes' blocks, and of the
// blocks the text route gives.
func BlockFields(prefix string) []Field {
	return []Field{
		{Pointer: prefix + "/token", Reason: ReasonNoEvent},
		{Pointer: prefix + "/embedding", Reason: ReasonNoEvent},
		{Pointer: prefix + "/id", Reason: ReasonUntypedBlockID},
		{Pointer: prefix + "/table/rows/*/id", Reason: ReasonUntypedBlockID},
		{Pointer: prefix + "/table/rows/*/cells/*/id", Reason: ReasonUntypedBlockID},
		{Pointer: prefix + "/references", Reason: ReasonGraph},
	}
}
