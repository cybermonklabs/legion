package model

// NodeChangedEventType is the event one write of an issue's requirement, check and supersession nodes appends on
// the issue, in the write's own transaction: a batch of POST /api/v2/issues/{key}/node-operations,
// which also names each ask and each comment its moves gave a new place in the issue's tree, and a
// write of the v1 settle and state routes on a requirement or a check. A write that changes no node
// appends none.
const NodeChangedEventType = "node.changed"

// The acts a node.changed names for a node. proposed is a node an agent wrote, a supersession,
// which a person too writes proposed, or a node a person's undo of an accept made a proposal again; accepted a proposal a person settled, or a node a person
// wrote, which is settled from the start; edited a change of its words, its check fields, what it
// serves, or anything else that gave it a new revision, such as what informed it; withdrawn a delete by the writer that wrote the node (graphstore.SameWriter): through
// the same session or token, or the same person with nothing acting for them; rejected every other
// delete; restored the undo of a delete; moved a change of the node it stands under or of its
// place among its siblings. Of a change that waited beside an accepted version (ChangedNode.Accepted),
// accepted is the settle, withdrawn or rejected the delete that put the accepted version back, and
// restored the undo of either.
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
	Nodes    []ChangedNode `json:"nodes" nullable:"false"`
	ByPerson bool          `json:"by_person"`
}

// ChangedNode is one node a node.changed names: its address and kind, its words as the write left
// them (cut where TextCut says so; the node's read has them whole), the canonical reference of the
// node it stands under, its state before the write (null for a node the write created) and after
// it, what the write did to it, and its author, who wrote the node first. Fields holds the fields
// of a check that the write changed, and at every change of a supersession of an answer its of,
// since Under names the ask alone. The session that wrote it is the author's own
// (Actor.ActingSession) and has no member of its own: the listener's cut hides a session only where
// the author names it. An ask or a comment is named for a move alone (MovesPost), with the words
// its own read shows, the state its graph node holds, and the issue itself as what it stands under
// at the top of the tree; the move takes only a post every reader of the issue sees, so its words
// are no more private than the event.
//
// Accepted and ChangeAuthor are on a requirement or a check with a change that waits beside the
// version a person accepted, and on the write that decides such a change. The node's own members then
// tell the change, also where the write rejected it, and Accepted the version it was made of: the one
// in force while the change waits and after a reject, and the one an accept replaced. ChangeAuthor is
// who began the change, who need not be the node's author.
type ChangedNode struct {
	Address     string            `json:"address"`
	Kind        string            `json:"kind" enum:"requirement,check,supersession,ask,comment"`
	Text        string            `json:"text"`
	TextCut     bool              `json:"text_cut"`
	Under       string            `json:"under"`
	StateBefore *string           `json:"state_before" enum:"proposed,settled,gone,live,overtaken"`
	StateAfter  string            `json:"state_after" enum:"proposed,settled,gone,live,overtaken"`
	Act         string            `json:"act" enum:"proposed,accepted,edited,rejected,withdrawn,restored,moved"`
	Author      Actor             `json:"author"`
	Fields      map[string]string `json:"fields,omitempty"`
	FieldsCut   bool              `json:"fields_cut,omitempty"`
	Serves      []string          `json:"serves,omitempty"`

	Accepted     *AcceptedVersion `json:"accepted,omitempty"`
	ChangeAuthor *Actor           `json:"change_author,omitempty"`
}

// AcceptedVersion is the version of a node a person accepted, beside a change of it: its words, cut
// as the node's are, and the node it stands under. Fields and Serves are there where the change
// differs in them: each such field of a check, empty where the accepted version holds none, and every
// requirement it serves.
type AcceptedVersion struct {
	Text      string            `json:"text"`
	TextCut   bool              `json:"text_cut"`
	Under     string            `json:"under"`
	Fields    map[string]string `json:"fields,omitempty"`
	FieldsCut bool              `json:"fields_cut,omitempty"`
	Serves    []string          `json:"serves,omitempty"`
}

// MovesPost reports whether n is an ask or a comment a write moved, the one act a write does to a
// post: a move of a question or a post wakes nobody, so an event of such moves alone is quiet, and
// the author of the post hears nothing of it.
func (n ChangedNode) MovesPost() bool {
	return (n.Kind == "ask" || n.Kind == "comment") && n.Act == NodeActMoved
}

// ActingSession is the session that wrote as a: a session's own id, or the session a person's
// credential acted for, or "" for a person by their own hand and for a writer that names none.
func (a Actor) ActingSession() string {
	if a.Kind == "session" {
		return a.ID
	}
	if a.Act != nil {
		return a.Act.Session
	}
	return ""
}

// NodeChangedPagePayload is the payload of a node.changed as an open page's stream carries it:
// each node's address and act, and none of its words, fields or authors, which a page reads again
// through the conversation read, the route that checks who may read the issue.
type NodeChangedPagePayload struct {
	Nodes []ChangedNodeOnPage `json:"nodes" nullable:"false"`
}

// ChangedNodeOnPage is one node of a NodeChangedPagePayload.
type ChangedNodeOnPage struct {
	Address string `json:"address"`
	Act     string `json:"act" enum:"proposed,accepted,edited,rejected,withdrawn,restored,moved"`
}

// Page is the payload as an open page's stream carries it (NodeChangedPagePayload).
func (p NodeChangedEventPayload) Page() NodeChangedPagePayload {
	nodes := make([]ChangedNodeOnPage, len(p.Nodes))
	for index, node := range p.Nodes {
		nodes[index] = ChangedNodeOnPage{Address: node.Address, Act: node.Act}
	}
	return NodeChangedPagePayload{Nodes: nodes}
}
