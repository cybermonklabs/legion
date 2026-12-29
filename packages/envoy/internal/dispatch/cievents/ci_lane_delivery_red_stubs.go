package cievents

// This file holds the red commit's stubs for the #14165′ tests, with PR-α's behaviour; the
// implementation replaces it.

// Red-commit stubs, replaced by the implementation: the stored reasons of the copy durable's delivery rows, which PR-α never writes.
const (
	CIGapRetentionPrefix  = "retention_prefix"
	CIGapRetentionTail    = "retention_tail_unproved"
	CIGapUnattributedJump = "unattributed_delivery_jump"
	CIGapFilterNarrowed   = "consumer_filter_not_the_whole_stream"
)

// lossCursorRow is a red-commit stub, replaced by the implementation: the scan targets of PR-α's pendingLossRanges.
func lossCursorRow(c *lossCursor) []any {
	return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed, &c.phase,
		&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch}
}
