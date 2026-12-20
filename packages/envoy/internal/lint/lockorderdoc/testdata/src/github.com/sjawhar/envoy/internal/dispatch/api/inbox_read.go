package api

type server struct{}

type other struct{}

/* Two writes of one node for one run are ordered by what each holds before it reads: a block
comment is no part of the run of // lines the rule reads. */
// markInboxReadThreads states the order with the plant: the clause on appending a tuple says it
// another way, so the clause the rule reads is missing.
//
//  1. The owner's lock comes first, through store.LockOwner (store/ownerlock.go) or
//     lockArtifactOwner (docs/service.go), as it does for every other writer above;
//  2. a node's graph_nodes row is written before any projection row whose foreign key names it;
//  3. the event is appended before the tuples whose cause it is;
//  4. a graph_nodes write touching several nodes takes them in ascending (kind, id);
//  5. a writer under the revision fence takes the document's owner lock, through
//     lockArtifactOwner or events.LockOwnerRows, then the document's document_block_versions row
//     `for no key update`.
//
// Appending a tuple takes no lock on another table. A writer owning no issue - an operator's own
// write - takes no owner lock at all. A Frame of a Run takes the run's interaction graph_nodes
// row `for no key update` first.
func (s *server) markInboxReadThreads() {} // want `^lockorderdoc: the lock order on func \(s \*server\) markInboxReadThreads does not say "appending a tuple locks no row of another table": this store's steps belong in the one place the order is written \(internal/dispatch/api/inbox_read\.go\), where every other writer reads it$` `^lockorderdoc: the lock order on func \(s \*server\) markInboxReadThreads does not say "two writes of one node for one run are ordered by what each holds before it reads": `

// markInboxReadThreads of another type is not where the order is written, and states none of it.
func (o *other) markInboxReadThreads() {} // allowed: a method of another type is not the order's declaration
