package model

import (
	"encoding/json"
	"strings"
	"time"
)

// Ask is a question with either a human answer or a recorded closure reason.
type Ask struct {
	ID              string             `json:"id"`
	IssueKey        *string            `json:"issue_key"`
	ArtifactID      *string            `json:"artifact_id"`
	BlockID         *string            `json:"block_id"`
	BlockArtifactID *string            `json:"-"`
	AnchorArtifact  *AskAnchorArtifact `json:"anchor_artifact,omitempty"`
	BlockArtifact   *AskBlockArtifact  `json:"block_artifact,omitempty"`
	Author          Actor              `json:"author"`
	Kind            string             `json:"kind"`
	Question        string             `json:"question"`
	Attachments     *AskAttachments    `json:"-"`
	Options         []AskOption        `json:"options"`
	Multiple        bool               `json:"multiple"`
	Urgency         string             `json:"urgency" closedset:"urgency"`
	Anchor          *Anchor            `json:"anchor"`
	AnchorPosition
	State             string             `json:"state" closedset:"ask_state"`
	Answer            *AskAnswer         `json:"answer"`
	Resolution        *AskResolution     `json:"resolution,omitempty"`
	OpenedEventID     *int64             `json:"opened_event_id,omitempty"`
	CreatedAt         time.Time          `json:"created_at"`
	ReferencedByCount *int               `json:"referenced_by_count,omitempty"`
	Revision          int                `json:"revision,omitempty"`
	EditedAt          *string            `json:"edited_at"`
	Approval          *AskApproval       `json:"approval,omitempty"`
	ApprovalArtifact  *AskAnchorArtifact `json:"approval_artifact,omitempty"`
	AskedOf           *string            `json:"asked_of"`
	AskedOfBy         *string            `json:"asked_of_by"`
	AskedOfAt         *time.Time         `json:"asked_of_at"`
	WaitingOn         string             `json:"waiting_on,omitempty"`
	WaitingOnPerson   string             `json:"waiting_on_person,omitempty"`
	Scope             TextScope          `json:"-"`
	Rewrite           *TextRewrite       `json:"rewrite,omitempty"`
}

// AskAttachments records what an ask's author attached apart from its wording, and where in the
// stored question Dispatch rendered it, so that a later edit takes back what Dispatch added and none
// of what the author wrote. An empty Ref records that the author attached no reference, and no
// Pictures that the author attached no picture.
type AskAttachments struct {
	Ref string
	// FooterAt is the byte offset of the footer that Dispatch added for Ref, or nil where the wording
	// cites Ref itself or Ref is empty.
	FooterAt *int
	// Pictures are the picture lines of the attached pictures, in order.
	Pictures []string
	// PicturesAt is the byte offset where the paragraph of picture lines that Dispatch added begins,
	// the end of what comes before it, or nil where the wording shows every picture.
	PicturesAt *int
}

// AskAnchorArtifact is the document containing an ask's quoted anchor.
type AskAnchorArtifact struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	Primary bool   `json:"primary"`
}

// AskBlockArtifact is the document containing a typed ask block.
type AskBlockArtifact struct {
	ID      string `json:"id"`
	Slug    string `json:"slug"`
	Primary bool   `json:"primary"`
}

// AskApproval is what an approval ask names: Documents, one entry per document the request
// covers, each at the version it names. A request opened on a spec with its issue's Verification
// document names two; every other request names one. Each document's Version follows that
// document's latest settled version while the ask remains open, and its RequestedVersion is the
// version of it the agent most recently handed to a human, so a lower value means the agent is
// revising the moved request. Approved names the first document's newest approval as the request
// was opened, so a request to approve again says which approval it follows; a request on a
// document nobody has approved carries none. A version move re-encodes the whole approval, so it
// survives it unchanged.
//
// ArtifactID, Name, Version and RequestedVersion repeat Documents[0], the document the request
// was opened on: the stored JSON stays the one-document shape the release before this one reads,
// and asks.approval's check constraint, its indexes and every join that resolves an approval
// ask's document go on finding that first document. MarshalJSON writes them from Documents[0]
// on every encode, so no writer can store a lead that disagrees with the list; nothing else
// writes them.
type AskApproval struct {
	ArtifactID       string                `json:"artifact_id"`
	Name             string                `json:"name"`
	Version          int                   `json:"version"`
	RequestedVersion int                   `json:"requested_version"`
	Approved         *AskApprovalApproved  `json:"approved,omitempty"`
	Documents        []AskApprovalDocument `json:"documents"`
}

// AskApprovalDocument is one document an approval request names.
type AskApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

// MarshalJSON writes the approval with its four lead fields taken from Documents[0], whatever
// the struct in hand carries: every writer changes Documents alone, and the stored row's lead
// follows it. An approval naming no document is written as it stands, which
// asks_approval_kind_check refuses — a request names at least one document.
func (approval AskApproval) MarshalJSON() ([]byte, error) {
	type encoded AskApproval
	shape := encoded(approval)
	if len(approval.Documents) > 0 {
		lead := approval.Documents[0]
		shape.ArtifactID = lead.ArtifactID
		shape.Name = lead.Name
		shape.Version = lead.Version
		shape.RequestedVersion = lead.RequestedVersion
	}
	return json.Marshal(shape)
}

// Document is the entry naming artifactID, or nil when the request does not name that document.
func (approval *AskApproval) Document(artifactID string) *AskApprovalDocument {
	for index := range approval.Documents {
		if approval.Documents[index].ArtifactID == artifactID {
			return &approval.Documents[index]
		}
	}
	return nil
}

// AskEditPrevious is the mutable content of an ask before an edit.
type AskEditPrevious struct {
	Question string      `json:"question"`
	Options  []AskOption `json:"options"`
	Multiple bool        `json:"multiple"`
	Urgency  string      `json:"urgency" closedset:"urgency"`
}

// AskEdit is one recorded rewording of an ask, read back from its ask.edited
// events: the question as it stood before the edit, who edited it, and when.
type AskEdit struct {
	Previous AskEditPrevious `json:"previous"`
	EditedBy Actor           `json:"edited_by"`
	At       string          `json:"at"`
}

// AskFollower is a session that receives an ask's answer, edits, resolution, and
// replies on its own topic: the asker, every session that replied, and any session
// a human added. A session may leave; a human may add or remove any session.
type AskFollower struct {
	SessionID string    `json:"session_id"`
	Since     time.Time `json:"since"`
}

// AskFollowerEventPayload is the payload of ask.follower_added and
// ask.follower_removed: which session joined or left which ask, and who did it, and the ask's
// question map document (AskEventPayload.ScopeArtifactID).
type AskFollowerEventPayload struct {
	AskID           string `json:"ask_id"`
	SessionID       string `json:"session_id"`
	By              Actor  `json:"by"`
	ScopeArtifactID string `json:"scope_artifact_id,omitempty"`
}

// AskLastReply is the newest comment in an ask's thread, carried on inbox rows and on the issue
// detail's open asks so a human can see who spoke last. Its Turn decides an ordinary ask's
// WaitingOn; a moved approval request and one handed back after this reply override it.
type AskLastReply struct {
	Author    Actor  `json:"author"`
	CreatedAt string `json:"created_at"`
}

// AskEventPayload is the wire payload of every `ask.*` event that carries the ask row: the ask
// itself, flat, plus what the write moved in the reference graph. NewAskEventPayload is the only
// way to build one, and it takes the changes, so a producer whose question text can cite
// something cannot append an event that stays silent about it. Restored marks the `ask.opened` or
// `ask.answered` settlement appends when a person's edit restores an ask block it retracted:
// the ask returns to the state it had, and the event records no new answer (an `ask.answered`
// restore carries the answer given before the retraction, credited to the editor who restored it).
// NoQuestion marks a payload read from a stored one whose question is absent or null.
// Under is the canonical dispatch:// address of the node of its issue's conversation tree an
// `ask.opened` names as the place its ask was written under, and empty on every other event.
type AskEventPayload struct {
	Ask
	NoQuestion bool `json:"-"`
	ReferenceChangesPayload
	Restored        bool     `json:"restored,omitempty"`
	Quiet           bool     `json:"quiet,omitempty"`
	ThreadLogins    []string `json:"thread_logins,omitzero"`
	ScopeArtifactID string   `json:"scope_artifact_id,omitempty"`
	ClearedBlockID  string   `json:"cleared_block_id,omitempty"`
	OrphanedBefore  *bool    `json:"orphaned_before,omitempty"`
	Under           string   `json:"under,omitempty"`
}

// NewAskEventPayload builds the payload of an `ask.*` event. A transition that writes no text
// (answered, resolved, an anchor refresh) passes an empty ReferenceChanges. scopeArtifactID is the
// ask's scope at the write (AskEventPayload.ScopeArtifactID), "" for an ask on no document.
func NewAskEventPayload(ask Ask, changes ReferenceChanges, scopeArtifactID string) AskEventPayload {
	return AskEventPayload{
		Ask:                     ask,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
		ScopeArtifactID:         scopeArtifactID,
	}
}

// AskAnsweredEventPayload is an ask.answered payload. PreviousAnswer is set only when a human
// replaces their earlier answer; the asker and every follower receive it through the same event
// path as the first answer.
//
// NamedTargets is the route of each agent (`session:<id>`) and each role (`role:<token>`) the
// answer's text names, each once and in the order the text names them, read by the rules of a
// comment's body (asking.Answer.Named): a reference inside code names nobody, a person is not
// told, and a reference no route reads names nobody. The outbox sends the event to each of them
// as it sends it to a follower, and every copy carries the list, the
// stand-in for an event the bus refused among them (it keeps this list whole, whatever
// its size: StandInFrame). Only a person's answer records them
// (asking.Asks.Answer, behind POST /api/v1/asks/{id}/answer and PUT /api/v2/asks/{id}/state), and
// not one an approve-only token makes, so the review route's answer of an approval request, a
// settlement's restored answer and a carried approval tell no party their text names. Absent when
// the answer names nobody.
type AskAnsweredEventPayload struct {
	AskEventPayload
	PreviousAnswer *AskAnswer `json:"previous_answer,omitempty"`
	NamedTargets   []string   `json:"named_targets,omitempty"`
}

// AskEditEventPayload is the full edited ask plus its prior mutable content, the actor who made
// the edit, and what the new question text moved in the reference graph. NoQuestion marks a payload
// read from a stored one whose question is absent or null.
type AskEditEventPayload struct {
	Ask
	NoQuestion bool `json:"-"`
	ReferenceChangesPayload
	Previous        AskEditPrevious `json:"previous"`
	EditedBy        Actor           `json:"edited_by"`
	Quiet           bool            `json:"quiet,omitempty"`
	Rewrite         *AskRewriteEdit `json:"rewrite,omitempty"`
	ScopeArtifactID string          `json:"scope_artifact_id,omitempty"`
}

// TextWording is a text's wording in its kind's fields: an issue's title and spec (Body), an
// ask's question (Body), options and choice, and any other kind's body.
type TextWording struct {
	Title    string      `json:"title,omitempty"`
	Body     string      `json:"body"`
	Options  []AskOption `json:"options,omitempty"`
	Multiple bool        `json:"multiple,omitempty"`
}

// NewAskEditEventPayload builds the payload of an `ask.edited` event; scopeArtifactID is the ask's
// scope at the write (AskEventPayload.ScopeArtifactID).
func NewAskEditEventPayload(
	ask Ask,
	previous AskEditPrevious,
	editedBy Actor,
	changes ReferenceChanges,
	scopeArtifactID string,
) AskEditEventPayload {
	return AskEditEventPayload{
		Ask:                     ask,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
		Previous:                previous,
		EditedBy:                editedBy,
		ScopeArtifactID:         scopeArtifactID,
	}
}

// AskOption is an answer choice. ID is the id of the block this option is stored as - the part
// `dispatch://<key>/ask/<ask id>#b-<id>` names (refs.PlanAskParts) - which every read that shows
// an ask's options carries (asks.Reads) and no write accepts: a caller that sends an
// option back as it read it has its id emptied (asks/routes). Absent on a write's own
// response and while the ask's parts are not indexed yet.
type AskOption struct {
	ID          string `json:"id,omitempty"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskAnswer is a human response to an ask. ID is the id of the block the ask's current answer is
// stored as, read as an option's is and never written by a caller; a superseded answer, which no
// part of the ask holds, carries none. Act names the agent that made this answer for the person
// User names, and is absent when the person answered themselves at a browser; the answer is the
// person's either way, which every reader that matches User against the answering actor relies
// on. The asks row's answer is jsonb, so an answer stored before this field existed simply
// carries no act.
type AskAnswer struct {
	ID       string    `json:"id,omitempty"`
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
	Act      *ActorAct `json:"act,omitempty"`
}

// UnmarshalJSON decodes an answer and reads a null or absent selected as an empty list: an answer
// that chose no option sends `"selected":[]`, never null, though rows and ask.answered events
// written before answers stored an empty list hold null there.
func (a *AskAnswer) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	type plain AskAnswer
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.Selected == nil {
		value.Selected = []string{}
	}
	*a = AskAnswer(value)
	return nil
}

// Line is the answer as one line of text, the one rendering of an answer Dispatch's server
// shows: the labels it selected, ", " between them, then " - " and the text it was given, with
// either half alone where the other is empty, and nothing where both are. An ask's answer part
// (refs.AskParts), whose text and identity hash its index stores, the summary of an ask.answered
// event (outbox's payloadSummary) and the Inbox's reply row of an answer (api's answerReplyRows)
// are each this line. The TypeScript client renders its own copy (askAnswerText in
// packages/envoy-client/src/ask-answer.ts); the shared cases of
// testdata/cases/ask-answer-lines.json hold both to the same line.
func (a AskAnswer) Line() string {
	selected := strings.Join(a.Selected, ", ")
	written := ""
	if a.Text != nil {
		written = *a.Text
	}
	switch {
	case written == "":
		return selected
	case selected == "":
		return written
	default:
		return selected + " - " + written
	}
}

// OpenAskIssue is the issue shape an ask-owned list row needs.
type OpenAskIssue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// OpenAskDocument is the project document shape an ask-owned list row needs.
type OpenAskDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

// AskResolution records why a question no longer needs a human answer. Reason holds the
// person's own note alone and DispatchWords the words Dispatch writes beside it, so no reader
// has to cut one out of the other.
type AskResolution struct {
	Kind          string    `json:"kind"`
	Reason        string    `json:"reason"`
	DispatchWords string    `json:"dispatch_words,omitempty"`
	Actor         Actor     `json:"actor"`
	At            time.Time `json:"at"`
}

// AskResolutionDeclined is the AskResolution kind a person's decline of an ask records, and the
// one kind that carries DeclineDispatchWords, which asks.Resolution writes under it. It
// is a constant of this package because the four places that write or read it sit in three
// packages - the write of every resolution (asks), the decline route and the reminder of an
// issue's declined asks (api), and the list of what people wrote to a session
// (sessionanswers) - and api imports the other two, so neither can import api.
const AskResolutionDeclined = "declined"
