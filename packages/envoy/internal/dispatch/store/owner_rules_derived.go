package store

// OwnerWritesTextReferences preserves text-derived references when their targets are hidden from the writer.
// A short id in text that another writer wrote is resolved under it as that writer sees items; one in
// the caller's own text is not, because it would show that a hidden item exists.
const OwnerWritesTextReferences OwnerRule = "derive references from a write's text"

// OwnerStatesDerivedGraph preserves text-derived links and party facts whose hidden ends must not refuse the write.
// It also counts the kinds that a lens holds, so a kind hidden from its writer still refuses a second one.
// And it withdraws a removed document's marks of the runs that changed it, some of which its remover may not read.
const OwnerStatesDerivedGraph OwnerRule = "state text-derived links and party facts"

// OwnerRecordsReachedSession records a delivery's reached session without granting its sender session content.
const OwnerRecordsReachedSession OwnerRule = "record the session a delivery reached"

// OwnerChecksDocumentRemoval includes hidden dependents in a removal refusal without returning their identities.
const OwnerChecksDocumentRemoval OwnerRule = "check every dependent before removing a document"

// OwnerChecksConstraintPlacement reads whether a constraint its caller may see stands on another
// issue. A placement the caller cannot see must refuse a pointer as a visible one does, and the
// answer is that refusal alone, never the issue.
const OwnerChecksConstraintPlacement OwnerRule = "check which issue a constraint stands on"

// OwnerHoldsWorkflowNode makes or locks the workflow node of the id that a write names. An id is one
// key for the nodes of every issue, so a node of a hidden issue must refuse the write as a visible
// one does, and the answer is that refusal, which does not name the hidden issue.
const OwnerHoldsWorkflowNode OwnerRule = "hold the workflow node that a write names"
