package store

// OwnerReadsCILaneEvidence reads only activation, coverage and hold facts for the requested
// repository and head, without granting access to the head's CI content.
const OwnerReadsCILaneEvidence OwnerRule = "read the requested CI head's lane evidence"

// OwnerReadsCIReceiptGaps reads only uncovered receipt names and kinds for the requested
// repository and head, without granting access to receipt rows or CI content.
const OwnerReadsCIReceiptGaps OwnerRule = "read the requested CI head's receipt gaps"
