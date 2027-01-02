package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWritesTextReferences preserves text-derived references when their targets are hidden from the writer.
// A short id that a text writes is resolved among the items of every project, whoever wrote it, so that the reference
// names its item for those who may read it. The writer is answered a hidden item's short id as one that nobody has.
const OwnerWritesTextReferences ownerrule.Rule = "derive references from a write's text"

// OwnerStatesDerivedGraph preserves text-derived links and party facts whose hidden ends must not refuse the write.
// A link that only says who wrote, answered, decided, kept or removed an item, or whose agent it is, is such a party fact:
// whoever reads the item or the agent reads the person there.
const OwnerStatesDerivedGraph ownerrule.Rule = "state text-derived links and party facts"

// OwnerBuildsOpenEditions copies the earlier editions of a comment or a question from the old tables before a save of it.
// It answers nothing to the writer.
const OwnerBuildsOpenEditions ownerrule.Rule = "build the open editions of a text before its next one"

// OwnerRecordsReachedSession records a delivery's reached session without granting its sender session content.
const OwnerRecordsReachedSession ownerrule.Rule = "record the session a delivery reached"

// OwnerChecksDocumentRemoval includes hidden dependents in a removal refusal without returning their identities.
const OwnerChecksDocumentRemoval ownerrule.Rule = "check every dependent before removing a document"
