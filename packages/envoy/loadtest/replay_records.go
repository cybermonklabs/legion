package main

import "time"

// The records below are what the replay and the reference seed read of Dispatch's answers and
// event payloads, each named for the server type it reads (servedIssue for model.Issue) and holding
// only the fields the load test reads or a bundle keeps, under the server's JSON names. The load
// test does not import the server, so TestTheReplayDecodesOnlyFieldsOfTheServersShapes holds each
// record that a decoder reads into to the server's own type: a field the server stops carrying
// fails it by name. A bundle keeps what these records carry; a bundle written with more fields
// still reads, since a decode passes over every field a record does not name.

// servedEvent is a served event (model.Event) without its payload.
type servedEvent struct {
	ID        int64       `json:"id"`
	IssueKey  *string     `json:"issue_key"`
	Seq       int         `json:"seq"`
	Type      string      `json:"type"`
	Actor     servedActor `json:"actor"`
	CreatedAt time.Time   `json:"created_at"`
}

// servedActor is an event's or a record's actor (model.Actor).
type servedActor struct {
	Kind   string             `json:"kind"`
	ID     string             `json:"id"`
	Origin *servedActorOrigin `json:"origin,omitempty"`
}

// servedActorOrigin is the part of a session's origin (model.ActorOrigin) that the replay sends
// again.
type servedActorOrigin struct {
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

// servedIssue is an issue (model.Issue): the fields the seed writes, the replay compares and a
// bundle keeps.
type servedIssue struct {
	Key               string            `json:"key"`
	Number            int               `json:"number"`
	Title             string            `json:"title"`
	Status            string            `json:"status"`
	Priority          *int              `json:"priority"`
	Labels            []string          `json:"labels"`
	Parent            *string           `json:"parent"`
	BlockedBy         []string          `json:"blocked_by"`
	Claim             *servedIssueClaim `json:"claim"`
	Route             *string           `json:"route"`
	CreatedBy         *servedActor      `json:"created_by"`
	CreatedAt         time.Time         `json:"created_at"`
	PrimaryArtifactID string            `json:"primary_artifact_id"`
}

// servedIssueClaim is an issue's claim (model.IssueClaim).
type servedIssueClaim struct {
	Actor servedActor `json:"actor"`
	At    time.Time   `json:"at"`
}

// servedIssueSummary is one row of the issue list (model.IssueSummary).
type servedIssueSummary struct {
	Key string `json:"key"`
}

// servedArtifact is a listed artifact (model.Artifact).
type servedArtifact struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Slug      string          `json:"slug"`
	Kind      string          `json:"kind"`
	Primary   bool            `json:"primary"`
	CreatedAt time.Time       `json:"created_at"`
	Versions  []servedVersion `json:"versions"`
}

// servedVersion is one version of an artifact (model.Version).
type servedVersion struct {
	Number    int       `json:"number"`
	Named     bool      `json:"named"`
	Summary   *string   `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
	Size      *int      `json:"size,omitempty"`
	MIME      *string   `json:"mime,omitempty"`
}

// servedArtifactBlock is one top-level block of a document (model.ArtifactBlock): its place in the
// markdown and a table's rows and cells.
type servedArtifactBlock struct {
	ID    string            `json:"id"`
	Type  string            `json:"type"`
	From  int               `json:"from"`
	To    int               `json:"to"`
	Table *servedBlockTable `json:"table,omitempty"`
}

// servedBlockTable is a table block's rows (model.BlockTable).
type servedBlockTable struct {
	Rows []servedBlockTableRow `json:"rows"`
}

// servedBlockTableRow is one row of a table block (model.BlockTableRow).
type servedBlockTableRow struct {
	ID    string                 `json:"id"`
	Cells []servedBlockTableCell `json:"cells"`
}

// servedBlockTableCell is one cell of a table block (model.BlockTableCell).
type servedBlockTableCell struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// servedAnchor is a comment's or an ask's anchor (model.Anchor).
type servedAnchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`
}

// servedComment is a comment (model.Comment).
type servedComment struct {
	ID         string        `json:"id"`
	ArtifactID *string       `json:"artifact_id"`
	Body       string        `json:"body"`
	Anchor     *servedAnchor `json:"anchor"`
	ReplyTo    *string       `json:"reply_to"`
	AskID      *string       `json:"ask_id"`
	Resolved   bool          `json:"resolved"`
	ResolvedBy *servedActor  `json:"resolved_by"`
	ResolvedAt *string       `json:"resolved_at"`
	DeletedAt  *time.Time    `json:"deleted_at"`
	CreatedAt  time.Time     `json:"created_at"`
}

// servedAsk is an ask (model.Ask).
type servedAsk struct {
	ID            string                  `json:"id"`
	ArtifactID    *string                 `json:"artifact_id"`
	BlockID       *string                 `json:"block_id"`
	BlockArtifact *servedAskBlockArtifact `json:"block_artifact,omitempty"`
	Author        servedActor             `json:"author"`
	Kind          string                  `json:"kind"`
	Question      string                  `json:"question"`
	Options       []servedAskOption       `json:"options"`
	Multiple      bool                    `json:"multiple"`
	Urgency       string                  `json:"urgency"`
	Anchor        *servedAnchor           `json:"anchor"`
	State         string                  `json:"state"`
	Answer        *servedAskAnswer        `json:"answer"`
	Resolution    *servedAskResolution    `json:"resolution,omitempty"`
	EditedAt      *string                 `json:"edited_at"`
	Approval      *servedAskApproval      `json:"approval,omitempty"`
	CreatedAt     time.Time               `json:"created_at"`
}

// servedAskBlockArtifact is the document a typed ask block lives in (model.AskBlockArtifact).
type servedAskBlockArtifact struct {
	ID string `json:"id"`
}

// servedAskOption is one option of an ask (model.AskOption).
type servedAskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// servedAskAnswer is an ask's answer (model.AskAnswer).
type servedAskAnswer struct {
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
}

// servedAskResolution is an ask's resolution (model.AskResolution).
type servedAskResolution struct {
	Kind   string      `json:"kind"`
	Reason string      `json:"reason"`
	Actor  servedActor `json:"actor"`
	At     time.Time   `json:"at"`
}

// servedAskApproval is the document version an approval ask asks about and the version whose
// review was requested (model.AskApproval).
type servedAskApproval struct {
	ArtifactID       string `json:"artifact_id"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

// servedIssueEventPayload is the payload of issue.created, issue.updated and issue.closed
// (model.IssueEventPayload): the issue.
type servedIssueEventPayload struct {
	servedIssue
}

// servedIssueClaimEventPayload is the payload of issue.claimed and issue.released
// (model.IssueClaimEventPayload).
type servedIssueClaimEventPayload struct {
	Status string            `json:"status"`
	Claim  *servedIssueClaim `json:"claim"`
}

// servedCommentEventPayload is the payload of a comment.* event (model.CommentEventPayload): the
// comment and its thread's root.
type servedCommentEventPayload struct {
	servedComment
	ThreadRootID string `json:"thread_root_id,omitempty"`
}

// servedAskEventPayload is the payload of an ask.* event (model.AskEventPayload): the ask.
type servedAskEventPayload struct {
	servedAsk
}
