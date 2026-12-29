package model

// NodeChangedEventType is the event one write of an issue's requirement and check nodes appends on
// the issue, in the write's own transaction: a batch of POST /api/v2/issues/{key}/node-operations,
// and a write of the v1 settle and state routes on a node of these two kinds. A write that changes
// no node appends none.
const NodeChangedEventType = "node.changed"

// The acts a node.changed names for a node. proposed is a node an agent wrote, or one a person's
// undo of an accept made a proposal again; accepted a proposal a person settled, or a node a person
// wrote, which is settled from the start; edited a change of its words, its check fields or what
// it serves; rejected a delete by anyone but its author; withdrawn its author's own delete;
// restored the undo of a delete; moved a change of the node it stands under.
const (
	NodeActProposed  = "proposed"
	NodeActAccepted  = "accepted"
	NodeActEdited    = "edited"
	NodeActRejected  = "rejected"
	NodeActWithdrawn = "withdrawn"
	NodeActRestored  = "restored"
	NodeActMoved     = "moved"
)

// NodeChangedEventPayload is the payload of node.changed: each node the write changed, in the
// order the write's ops first name it, at most one batch's worth (100). The words of all of them
// together are at most contracts.DispatchEventBodyMax UTF-16 units, the bound one comment's body
// rides an event under: a node's words ride whole while they fit their share of that bound, and a
// node whose words are longer is cut by EventBodyWithin and says so in TextCut.
type NodeChangedEventPayload struct {
	Nodes []ChangedNode `json:"nodes" nullable:"false"`
}

// ChangedNode is one node a node.changed names: its address and kind, its words as the write left
// them (cut where TextCut says so; the node's read has them whole), the canonical reference of the
// node it stands under, its state before the write (null for a node the write created) and after
// it, what the write did to it, and its author, who wrote the node first.
type ChangedNode struct {
	Address     string  `json:"address"`
	Kind        string  `json:"kind" enum:"requirement,check"`
	Text        string  `json:"text"`
	TextCut     bool    `json:"text_cut"`
	Under       string  `json:"under"`
	StateBefore *string `json:"state_before" enum:"proposed,settled,gone"`
	StateAfter  string  `json:"state_after" enum:"proposed,settled,gone"`
	Act         string  `json:"act" enum:"proposed,accepted,edited,rejected,withdrawn,restored,moved"`
	Author      Actor   `json:"author"`
}
