package model

import (
	"time"
)

// ServerViewer is the server's own read of content that belongs to one owner, which each of its
// uses gates per viewer where it leaves the server: it sees every project and every party.
var ServerViewer = &Viewer{Open: true, All: true}

// StepAnswer is one model that answered a step's agent, named as StepRecord.Model names one, with
// its count of calls during the step, 1 or more.
type StepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

// ReferencedBy identifies a post or artifact that mentions an artifact.
type ReferencedBy struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
	Project  string  `json:"project"`
	Excerpt  string  `json:"excerpt"`
	RefKey   string  `json:"ref_key,omitempty"`
}

// OutgoingReference is a target edge from an artifact.
type OutgoingReference struct {
	Kind     string    `json:"kind"`
	ToID     string    `json:"to_id"`
	Artifact *Artifact `json:"artifact,omitempty"`
}

// ArtifactReferences describes an artifact's outgoing and incoming reference edges.
type ArtifactReferences struct {
	Outgoing     []OutgoingReference `json:"outgoing"`
	ReferencedBy []ReferencedBy      `json:"referenced_by"`
}

// GraphFrame is one frame of a run's stream as the run's interaction node holds it, one `frame`
// value tuple (graphstore.FrameTuple): its sequence in the run, its name (contracts.GoingEvent*)
// and its payload, the data the stream writes under that name.
type GraphFrame struct {
	Sequence int            `json:"sequence"`
	Name     string         `json:"name"`
	Data     map[string]any `json:"data"`
}

// NodeParent names the node a graph node belongs to: its kind and its node id (an artifact's
// uuid, an issue's key, a component's `<project>/<id>`), and Ref, its dispatch:// address,
// absent for a parent that has none (a session, a direct message, a document no project owns).
// NamedDocument is the document a `#id` in the parent's own text resolves against for the read's
// reader (refs.ScopeOf of the parent): the parent's id where it is a document, the scope of a
// comment, an ask or a message parent, which the loader reads beside the node, for a block parent
// its holder's, since a block's text is its holder's, and null for a parent whose text belongs to
// no document. A block's excerpt is its parent's text, so a reader of a block node reads the
// parent's. A parent no reader-specific read named carries none.
type NodeParent struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Ref  string `json:"ref,omitempty"`
	NamedDocument
}

// GraphEdge is one typed, timestamped edge of graph_edges seen from the queried node: Node is
// the other end, Direction is "in" for edges pointing at the queried node and "out" for edges
// it writes. DependencyKind is the kind of a depends_on edge between components, build or
// runtime (graph_edges.dependency_kind), and absent on an edge a build from before the kinds
// stored and on every edge of another kind. SourceSeq is a mention's publication position in
// events.id; nil for structural edges. A late index publishes an unlisted mention at the event
// its own transaction appends. Block, on a document's read, names the document's block at the
// queried end: the block an inbound edge points at, or the block that holds an outbound link.
type GraphEdge struct {
	Kind           string        `json:"kind"`
	DependencyKind string        `json:"dependency_kind,omitempty" enum:"build,runtime"`
	Direction      string        `json:"direction"`
	Node           GraphNode     `json:"node"`
	Block          *GraphNode    `json:"block,omitempty"`
	Excerpt        *GraphExcerpt `json:"excerpt,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	SourceSeq      *int64        `json:"source_seq"`
}

// BlockLink is one link from a block of one document to a block of a document: its edge kind,
// both block nodes, and when and in which version of its document the source block first held
// it.
type BlockLink struct {
	Kind           string    `json:"kind"`
	From           GraphNode `json:"from"`
	To             GraphNode `json:"to"`
	CreatedAt      time.Time `json:"created_at"`
	CreatedVersion int       `json:"created_version"`
}

// BlockLinks is GET /api/v1/block-links: the two documents and the links from blocks of From to
// blocks of To, newest first.
type BlockLinks struct {
	From  GraphNode   `json:"from"`
	To    GraphNode   `json:"to"`
	Links []BlockLink `json:"links"`
}

// DecisionLink is one link from a decision to a spec node it shaped: its `shaped` tuple
// (internal/dispatch/decisionread). FromBlock is the decision's own block, To the node it names,
// CreatedVersion and CreatedAt when the tuple was written, Event the event that wrote it, and
// TextChangedEvent and TextChangedAt the event and the time that wrote the version the node's text
// last changed in; the three are absent where the store holds none. Stale is the release
// before's rule, which every reader of a link's `stale` reads: the decision's own words changed
// after the tuple was written, and the node's text has not changed since the decision's did.
// ChangedSinceTie is the other fact (R5): the node's text changed after the tuple was written. It
// is displaymodel.Decision's, and the Decisions read's `entries` answer it as each entry's `shaped`, so it
// stays when the old `decisions` member goes.
type DecisionLink struct {
	FromBlock        string     `json:"from_block"`
	To               GraphNode  `json:"to"`
	CreatedVersion   int        `json:"created_version"`
	CreatedAt        time.Time  `json:"created_at"`
	Stale            bool       `json:"stale"`
	ChangedSinceTie  bool       `json:"changed_since_tie"`
	Event            *int64     `json:"event,omitempty"`
	TextChangedEvent *int64     `json:"text_changed_event,omitempty"`
	TextChangedAt    *time.Time `json:"text_changed_at,omitempty"`
}
