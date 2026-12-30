package store

// OwnerWritesTextReferences preserves text-derived references when their targets are hidden from the writer.
// A short id that a text writes is resolved among the items of every project, whoever wrote it, so that the reference
// names its item for those who may read it. The writer is answered a hidden item's short id as one that nobody has.
const OwnerWritesTextReferences OwnerRule = "derive references from a write's text"

// OwnerStatesDerivedGraph preserves text-derived links and party facts whose hidden ends must not refuse the write.
const OwnerStatesDerivedGraph OwnerRule = "state text-derived links and party facts"

// OwnerRecordsReachedSession records a delivery's reached session without granting its sender session content.
const OwnerRecordsReachedSession OwnerRule = "record the session a delivery reached"

// OwnerChecksDocumentRemoval includes hidden dependents in a removal refusal without returning their identities.
const OwnerChecksDocumentRemoval OwnerRule = "check every dependent before removing a document"

// OwnerHoldsWorkflowNode makes or locks the workflow node of the id that a write names. An id is one
// key for the nodes of every issue, so a node of a hidden issue must refuse the write as a visible
// one does, and the answer is that refusal, which does not name the hidden issue.
const OwnerHoldsWorkflowNode OwnerRule = "hold the workflow node that a write names"
