package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// MyReplyRow is one thread the caller is reading in the Inbox: a Reply row - an ask's thread, a
// comment thread by its root, or an issue message thread by its root, which somebody else has
// written in - or an Agent row, one of the caller's direct messages to an agent session with a
// reply from that session. Ref is the SPA route of the thread's root, never the reply's; for an
// Agent row it is the session's live view.
type MyReplyRow struct {
	ThreadID         string                 `json:"thread_id"`
	Kind             string                 `json:"kind"`
	AskType          string                 `json:"ask_type,omitempty" enum:"question,decision,approval"`
	Ref              string                 `json:"ref"`
	Issue            *model.OpenAskIssue    `json:"issue,omitempty"`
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
	RootAuthor       *model.Actor           `json:"root_author,omitempty"`
	ReadThrough      *time.Time             `json:"read_through,omitempty"`
	Unread           bool                   `json:"unread"`
	UnreadCount      int                    `json:"unread_count"`
	UnreadReplyIDs   []string               `json:"unread_reply_ids,omitzero"`
	Anchor           *model.Anchor          `json:"anchor,omitempty"`
	Session          *model.MyReplySession  `json:"session,omitempty"`
	DismissedAt      *time.Time             `json:"dismissed_at,omitempty"`
	Version          *int64                 `json:"version,omitempty"`
}

// MyReplyReply is the newest write someone else made in a thread on the Replies page: a reply (a
// comment or a message), or the ask's answer, whose ID is the ask's, whose author is the answerer
// and whose first line is the answer's options and text. DeletedAt and DeletedBy mark a reply
// its author deleted, whose FirstLine is then empty.
//
// FirstLineTree is that line read as the document a reader is shown, present only for a caller
// that sent `Dispatch-Trees: 1`: the Inbox draws the line through the one renderer every body is
// drawn with, as it draws the row's subject (MyReplyRow.SubjectTree).
type MyReplyReply struct {
	ID            string       `json:"id"`
	Kind          string       `json:"kind"`
	Author        model.Actor  `json:"author"`
	FirstLine     string       `json:"first_line"`
	FirstLineTree DisplayTree  `json:"first_line_tree,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	DeletedAt     *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy     *model.Actor `json:"deleted_by,omitempty"`
}

// MyRepliesResponse is the caller's Inbox threads in one state's own order, and how many there are
// in all - except under state=dismissed, where Total is the page it answers: that view reads 200
// rows at a time from a cursor and nothing reads a total of it, and counting every thread a person
// has ever dismissed is the most expensive read the Inbox has. AsOf is the
// database time of the one snapshot every row was read in, which is what a mark-all passes back as
// its read mark. NextCursor is where the next state=dismissed page resumes, empty when the page
// that answered it was the last.
type MyRepliesResponse struct {
	Rows       []MyReplyRow `json:"rows"`
	Total      int          `json:"total"`
	Limit      int          `json:"limit"`
	Offset     int          `json:"offset"`
	AsOf       time.Time    `json:"as_of"`
	NextCursor string       `json:"next_cursor,omitzero"`
}
