package model

import (
	"encoding/json"
	"time"
)

// Where meaning search stands on one block (displaymodel.ItemBlock.Embedding,
// ArtifactBlock.Embedding): every window of blocks covering it is embedded at the text it holds
// now, one of them is still waiting for its vector, or no window covers the block at all - a
// block the indexer leaves out of every window, and every block of an item whose windows are not
// written yet.
const (
	BlockEmbedded         = "embedded"
	BlockEmbeddingPending = "pending"
	BlockNotEmbedded      = "none"
)

// ReferencedBy identifies a post or artifact that mentions an artifact.
type ReferencedBy struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
	Project  string  `json:"project"`
	Excerpt  string  `json:"excerpt"`
	RefKey   string  `json:"ref_key,omitempty"`
}

// ReferenceVia identifies the item or artifact through which a reference was reached.
type ReferenceVia struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ReferenceMember is one member of an issue's references read, always at depth 1: Artifact is a
// document its own content links to, through Via, and Kind and Address are the member's own kind
// and dispatch:// address - `artifact` and that document's address, or `lens` and the lens's
// address where the link names the address of a document that moved to a lens, as the pre-mortem
// conversion moves the address of the document it retires to the lens it writes in its place.
// Artifact is then that retired document, whose versions stay readable. It stays for the clients
// that read members, beside Links. A server of the release before answers neither Kind nor
// Address during a roll, so the OpenAPI document marks them optional (`omitempty`, which drops
// neither from a member of this build, every member holding both) and a reader takes a member that
// carries neither as the document Artifact names.
type ReferenceMember struct {
	Artifact Artifact     `json:"artifact"`
	Kind     string       `json:"kind,omitempty" enum:"artifact,lens"`
	Address  string       `json:"address,omitempty"`
	Depth    int          `json:"depth"`
	Via      ReferenceVia `json:"via"`
}

// IssueReferences is an issue's references read, one hop in each direction: Links and LinkedFrom,
// with Members, the documents of Links, and Truncated, always false, kept for the clients that
// read them.
type IssueReferences struct {
	Members    []ReferenceMember `json:"members"`
	Truncated  bool              `json:"truncated"`
	Links      []ReferenceLink   `json:"links"`
	LinkedFrom []ReferenceLink   `json:"linked_from"`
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
	Sequence int                        `json:"sequence"`
	Name     string                     `json:"name"`
	Data     map[string]json.RawMessage `json:"data"`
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

// BlockPin is a block reference pinned to a version of its document (`#b-<id>@v<N>`): the
// pinned reference, the block's whole text at that version, and how the block stands now. State
// is "unchanged" when its current text equals Text, "changed" when it differs, and "removed"
// when no current version holds the block; RemovedVersion is then the version that deleted it.
// "saved" names text addressed in a saved version without a current block identity.
// The tree of Text stands on the read shape that shows it (api's blockPinRead), as GraphNode's
// does.
type BlockPin struct {
	Version        int    `json:"version"`
	Ref            string `json:"ref"`
	Text           string `json:"text"`
	State          string `json:"state"`
	RemovedVersion int    `json:"removed_version,omitempty"`
}

const BlockPinSaved = "saved"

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

// DecisionKeep is one person's agreement with a decision: the decision's heading block, the sum
// of its whole text when they pressed Keep, the version it then stood at, and who did when. The
// sum, not the version, is what tells a kept decision from one waiting for review again: a
// decision's ChangedVersion is the greatest of the blocks it holds now, so it does not move when
// a block is removed from the decision or moved into or out of it, where the text changes and
// every remaining block keeps its version.
type DecisionKeep struct {
	ArtifactID     string    `json:"artifact_id"`
	BlockID        string    `json:"block_id"`
	ChangedVersion int       `json:"changed_version"`
	KeptBy         string    `json:"kept_by"`
	KeptAt         time.Time `json:"kept_at"`
	TextSHA256     string    `json:"-"`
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
