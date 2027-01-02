package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWritesTextReferences is ownerrule.WritesTextReferences.
const OwnerWritesTextReferences = ownerrule.WritesTextReferences

// OwnerStatesDerivedGraph is ownerrule.StatesDerivedGraph.
const OwnerStatesDerivedGraph = ownerrule.StatesDerivedGraph

// OwnerRecordsReachedSession records a delivery's reached session without granting its sender session content.
const OwnerRecordsReachedSession ownerrule.Rule = "record the session a delivery reached"

// OwnerChecksDocumentRemoval includes hidden dependents in a removal refusal without returning their identities.
const OwnerChecksDocumentRemoval ownerrule.Rule = "check every dependent before removing a document"
