package store

// OwnerWritesTextReferences reads and writes the references a permitted write derives from its
// text, including their excerpts and owed work. A policy that hides a cited target must not
// refuse the write or leave its old references behind.
const OwnerWritesTextReferences OwnerRule = "derive references from a write's text"

// OwnerStatesDerivedGraph writes text-derived links and the identities and facts recorded in
// a party's name. Their hidden ends must not refuse a permitted write or retain obsolete links.
// It also counts the kinds that a lens holds, so a kind hidden from its writer still refuses a second one.
const OwnerStatesDerivedGraph OwnerRule = "state text-derived links and party facts"

// OwnerRecordsReachedSession records the session a stored delivery attempt reached. The sender
// need not see that session, and the record returns none of its content.
const OwnerRecordsReachedSession OwnerRule = "record the session a delivery reached"

// OwnerChecksDocumentRemoval counts every dependent of a document before its removal. Hidden
// references or asks must still prevent deletion, without disclosing their keys or text.
const OwnerChecksDocumentRemoval OwnerRule = "check every dependent before removing a document"

// OwnerChecksConstraintPlacement reads whether a constraint its caller may see stands on another
// issue. A placement the caller cannot see must refuse a pointer as a visible one does, and the
// answer is that refusal alone, never the issue.
const OwnerChecksConstraintPlacement OwnerRule = "check which issue a constraint stands on"
