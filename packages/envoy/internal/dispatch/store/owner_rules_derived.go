package store

// OwnerWritesTextReferences preserves text-derived references when their targets are hidden from the writer.
// A short id in text that another writer wrote is resolved under it as that writer sees items; one in
// the caller's own text is not, because it would show that a hidden item exists.
const OwnerWritesTextReferences OwnerRule = "derive references from a write's text"

// OwnerStatesDerivedGraph preserves text-derived links and party facts whose hidden ends must not refuse the write.
const OwnerStatesDerivedGraph OwnerRule = "state text-derived links and party facts"

// OwnerRecordsReachedSession records a delivery's reached session without granting its sender session content.
const OwnerRecordsReachedSession OwnerRule = "record the session a delivery reached"

// OwnerChecksDocumentRemoval includes hidden dependents in a removal refusal without returning their identities.
const OwnerChecksDocumentRemoval OwnerRule = "check every dependent before removing a document"
