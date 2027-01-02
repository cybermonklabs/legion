package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWalksMeaningVectors runs the statements of a search's meaning queue, so that they still read meaning_vectors,
// embedding_queue and, for a search with a filter, search_items once those are closed to requests. They are: the locks
// before the reads, the count of the copies of each project and kind, each walk and exact read of the copies with the check
// of its graph, and the look whether the copies moved. Each takes the projects that the caller reads as its filter, and a
// walk or read also checks the caller's visibility and the search's filters on each item. They answer only the kind, id,
// window and rank of the items that pass, and counts of copies per project and kind.
const OwnerWalksMeaningVectors ownerrule.Rule = "walk the meaning copies of a search's items in the projects that its caller reads"
