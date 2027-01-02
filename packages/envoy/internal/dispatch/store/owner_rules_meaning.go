package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWalksMeaningVectors runs the statements of a search's meaning queue, so that they still read meaning_vectors,
// embedding_queue and, for a search with a filter, search_items once those are closed to requests. They are: the locks
// before the reads, the count of the copies of each project and kind, each walk and exact read of the copies with the check
// of its graph, the read of the candidates that the walks and reads picked, and the look whether the copies moved. The
// locks, the count, each walk and read of copies and the last look take the projects that the caller reads as their
// filter, and a walk or read of copies also checks the caller's visibility and the search's filters on each item; these
// answer only ids, projects, distances and counts of copies. The read of the candidates takes only what the walks and
// reads picked, and answers the whole row of each hit: its kind and ids, its issue's title and status, its project, the
// document's slug and name, and the time of its last change.
const OwnerWalksMeaningVectors ownerrule.Rule = "walk the meaning copies of a search's items in the projects that its caller reads"
