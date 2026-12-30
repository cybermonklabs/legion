package store

// OwnerWritesTextReferences preserves text-derived references when their targets are hidden from the writer.
// A short id that a text writes is resolved among the items of every project, whoever wrote it, so that the reference
// names its item for those who may read it. The writer is answered a hidden item's short id as one that nobody has.
const OwnerWritesTextReferences OwnerRule = "derive references from a write's text"
