package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type MyReplyRow struct {
	ThreadID         string                 `json:"thread_id"`
	Kind             string                 `json:"kind"`
	AskType          string                 `json:"ask_type,omitempty" enum:"question,decision,approval"`
	Ref              string                 `json:"ref"`
	Issue            *model.OpenAskIssue    `json:"issue,omitempty"`
	IssueStatus      *string                `json:"issue_status,omitempty" closedset:"issue_status"`
	Document         *model.OpenAskDocument `json:"document,omitempty"`
	ApprovalGate     []ApprovalGateLine     `json:"approval_gate,omitempty"`
	Priority         *int                   `json:"priority,omitempty"`
	ResolvedPriority *int                   `json:"resolved_priority"`
	PriorityFrom     *string                `json:"priority_from"`
	Project          *string                `json:"project,omitempty"`
	Subject          string                 `json:"subject"`
	SubjectPiece     bool                   `json:"subject_piece,omitempty" description:"True where subject is a piece of the root's text rather than its start, so a U+FEFF it starts with is its first character, as subject_tree reads it. Absent where subject starts the root's text, whose one leading U+FEFF is a byte order mark. Sent only beside subject_tree, for a caller that sent Dispatch-Trees: 1."`
	SubjectTree      DisplayTree            `json:"subject_tree,omitempty"`
	EditedAt         *time.Time             `json:"edited_at,omitempty"`
	DeletedAt        *time.Time             `json:"deleted_at,omitempty"`
	DeletedBy        *model.Actor           `json:"deleted_by,omitempty"`
	Reply            MyReplyReply           `json:"reply"`
	AgentReply       *MyReplyReply          `json:"agent_reply,omitempty" description:"The newest write by an agent session in the thread that is not deleted: a comment or a message with kind reply, or the ask itself with kind ask. It is reply itself where reply's author is a session. Absent where no session wrote in the thread, or where each write of a session is deleted."`
	RootAuthor       *model.Actor           `json:"root_author,omitempty"`
	ReadThrough      *time.Time             `json:"read_through,omitempty"`
	Unread           bool                   `json:"unread"`
	UnreadCount      int                    `json:"unread_count"`
	UnreadReplyIDs   []string               `json:"unread_reply_ids,omitzero"`
	Anchor           *model.Anchor          `json:"anchor,omitempty"`
	Session          *model.MyReplySession  `json:"session,omitempty"`
	DismissedAt      *time.Time             `json:"dismissed_at,omitempty"`
	Version          *int64                 `json:"version,omitempty"`
	CheckIn          *CheckInRowMark        `json:"check_in,omitempty" description:"The thread's check-in that is not removed, judged as GET /api/v2/issues/{key}?include=check_in judges it. Absent where the thread has none."`
	model.NamedDocument
}

// CheckInRowMark gives the check-in's standing and whether its latest report needs the reader.
type CheckInRowMark struct {
	ID        string            `json:"id"`
	State     string            `json:"state" enum:"active,paused"`
	NextDueAt *time.Time        `json:"next_due_at" description:"Null while the check-in is paused or its issue is closed."`
	Mark      model.CheckInMark `json:"mark"`
	FromYou   *bool             `json:"from_you,omitempty" description:"True when the latest report is visible to the reader and has a From you item asking them to do something."`
}

type MyReplyReply struct {
	ID            string       `json:"id"`
	Kind          string       `json:"kind"`
	Author        model.Actor  `json:"author"`
	FirstLine     string       `json:"first_line"`
	FirstLineTree DisplayTree  `json:"first_line_tree,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	DeletedAt     *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy     *model.Actor `json:"deleted_by,omitempty"`
	model.NamedDocument
}

type MyRepliesResponse struct {
	Rows       []MyReplyRow `json:"rows"`
	Total      int          `json:"total"`
	Limit      int          `json:"limit"`
	Offset     int          `json:"offset"`
	AsOf       time.Time    `json:"as_of"`
	NextCursor string       `json:"next_cursor,omitzero"`
}
