package main

import "time"

type servedEvent struct {
	ID        int64       `json:"id"`
	IssueKey  *string     `json:"issue_key"`
	Seq       int         `json:"seq"`
	Type      string      `json:"type"`
	Actor     servedActor `json:"actor"`
	CreatedAt time.Time   `json:"created_at"`
}

type servedActor struct {
	Kind   string             `json:"kind"`
	ID     string             `json:"id"`
	Origin *servedActorOrigin `json:"origin,omitempty"`
}

type servedActorOrigin struct {
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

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

type servedIssueClaim struct {
	Actor servedActor `json:"actor"`
	At    time.Time   `json:"at"`
}

type servedIssueSummary struct {
	Key string `json:"key"`
}

type servedArtifact struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Slug      string          `json:"slug"`
	Kind      string          `json:"kind"`
	Primary   bool            `json:"primary"`
	CreatedAt time.Time       `json:"created_at"`
	Versions  []servedVersion `json:"versions"`
}

type servedVersion struct {
	Number    int       `json:"number"`
	Named     bool      `json:"named"`
	Summary   *string   `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
	Size      *int      `json:"size,omitempty"`
	MIME      *string   `json:"mime,omitempty"`
}

type servedArtifactBlock struct {
	ID    string            `json:"id"`
	Type  string            `json:"type"`
	From  int               `json:"from"`
	To    int               `json:"to"`
	Table *servedBlockTable `json:"table,omitempty"`
}

type servedBlockTable struct {
	Rows []servedBlockTableRow `json:"rows"`
}

type servedBlockTableRow struct {
	ID    string                 `json:"id"`
	Cells []servedBlockTableCell `json:"cells"`
}

type servedBlockTableCell struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type servedAnchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`
}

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

type servedAskBlockArtifact struct {
	ID string `json:"id"`
}

type servedAskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type servedAskAnswer struct {
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
}

type servedAskResolution struct {
	Kind   string      `json:"kind"`
	Reason string      `json:"reason"`
	Actor  servedActor `json:"actor"`
	At     time.Time   `json:"at"`
}

type servedAskApproval struct {
	ArtifactID       string `json:"artifact_id"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

type servedIssueEventPayload struct {
	servedIssue
}

type servedIssueClaimEventPayload struct {
	Status string            `json:"status"`
	Claim  *servedIssueClaim `json:"claim"`
}

type servedCommentEventPayload struct {
	servedComment
	ThreadRootID string `json:"thread_root_id,omitempty"`
}

type servedAskEventPayload struct {
	servedAsk
}
