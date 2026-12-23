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
	ThreadID string `json:"thread_id"`
	// Kind is ask | comment | message for a Reply row, or agent for an Agent row.
	Kind string `json:"kind"`
	// AskType is the type of the ask an ask's thread starts from, as the Inbox types the ask's
	// own row: decision for an ask written as a document's ask block (its block and the block's
	// document both named), else approval for an approval request, else question. Only a row of
	// kind ask carries it.
	AskType  string                 `json:"ask_type,omitempty" enum:"question,decision,approval"`
	Ref      string                 `json:"ref"`
	Issue    *model.OpenAskIssue    `json:"issue,omitempty"`
	Document *model.OpenAskDocument `json:"document,omitempty"`
	// IssueStatus is the owning issue's status, absent on rows without an issue.
	IssueStatus *string `json:"issue_status,omitempty"`
	// ApprovalGate is present only for issue threads in the Inbox and Dismissed states.
	ApprovalGate []ApprovalGateLine `json:"approval_gate,omitempty"`
	// Priority is the owning issue's coarse priority, absent on a row with no issue or none set.
	Priority *int `json:"priority,omitempty"`
	// ResolvedPriority and PriorityFrom are the owning issue's (Issue's), null on a row with no
	// issue and on an issue that resolves none; unlike Priority they are never left out.
	ResolvedPriority *int    `json:"resolved_priority"`
	PriorityFrom     *string `json:"priority_from"`
	// Project is the thread owner's project key, absent on an Agent row, which has no owner.
	Project *string `json:"project,omitempty"`
	// Subject is the thread root's first line, cut by refs.FirstLine: the line the
	// Inbox draws for the row. SubjectTree is that line read as the document a reader is shown,
	// present only for a caller that sent `Dispatch-Trees: 1` - the Inbox draws the row's line
	// through the one renderer every body is drawn with, so without the tree beside it the
	// browser would parse the line itself (web/src/features/inbox/ThreadTitle.tsx). The tree
	// stands on this row rather than on a read shape of its own because no event payload
	// carries a reply row: this shape is the replies read's alone. SubjectPiece is whether
	// Subject is read as a piece of the root's text, a U+FEFF it starts with being its first
	// character, rather than as the whole text it starts (refs.FirstLine): the rule the line was
	// cut by, carried to the read of SubjectTree, which reads a piece through
	// pmdoc.PieceMarkdown. The replies read sends it only beside SubjectTree, so the page reads
	// the line's references by the rule the tree was read by, and a caller that asked for no
	// trees reads the bytes it read before (readMyReplies).
	Subject      string      `json:"subject"`
	SubjectPiece bool        `json:"subject_piece,omitempty" description:"True where subject is a piece of the root's text rather than its start, so a U+FEFF it starts with is its first character, as subject_tree reads it. Absent where subject starts the root's text, whose one leading U+FEFF is a byte order mark. Sent only beside subject_tree, for a caller that sent Dispatch-Trees: 1."`
	SubjectTree  DisplayTree `json:"subject_tree,omitempty"`
	// EditedAt is the time the author of the thread's root post last edited it, absent on a root
	// never edited. An ask's thread has no such root and never carries it.
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// DeletedAt and DeletedBy mark a thread whose root post its author deleted: Subject is then
	// empty, and the row says that the post is deleted rather than showing an empty line. An
	// ask's thread has no such root and never carries them.
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
	Reply     MyReplyReply `json:"reply"`
	// RootAuthor is the actor who wrote the thread's root, in the shape of Reply.Author and as it
	// is stored: an ask's asker, a comment thread's root comment's author or a message thread's
	// root message's author, so a root the Legion daemon wrote reads as its session,
	// legion-daemon:<PROJECT>. Only the Reply scan sets it (readMyReplyRows, api/replies.go); an
	// Agent row, whose root is always the caller's own message, carries none.
	RootAuthor *model.Actor `json:"root_author,omitempty"`
	// ReadThrough is the caller's read mark on the thread (user_threads.read_through), absent on
	// an Agent row, whose replies are read by id rather than by a mark.
	ReadThrough *time.Time `json:"read_through,omitempty"`
	// Unread says whether the row still holds a write the caller has not read: always true under
	// state=unread, either way under state=inbox and state=dismissed.
	Unread bool `json:"unread"`
	// UnreadCount is how many writes in the thread the caller has not read: for a Reply row the
	// comments, messages and answers somebody else wrote after ReadThrough, for an Agent row the
	// session replies in UnreadReplyIDs.
	UnreadCount int `json:"unread_count"`
	// UnreadReplyIDs are an Agent row's unread session replies, which the Inbox marks read by id.
	UnreadReplyIDs []string `json:"unread_reply_ids,omitzero"`
	// Anchor is the document mark the thread's root is anchored to, when it has one.
	Anchor *model.Anchor `json:"anchor,omitempty"`
	// Session is the agent session an Agent row's thread was sent to.
	Session *model.MyReplySession `json:"session,omitempty"`
	// DismissedAt is when the caller dismissed the thread out of their Inbox, absent on a thread
	// that is in it. It is the order state=dismissed answers in and the cursor it resumes from.
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`
	// Version is a Reply row's user_threads.version, which counts the writes somebody else has
	// made in the thread: a dismissal of the row carries it back and the route writes the mark
	// only while the row still holds it, so a press can bury no write the page never drew. Only
	// the Reply scan sets it (readMyReplyRows, api/replies.go), so an Agent row - which has no
	// user_threads row and no version at all - sends no version key, and a Reply row's own 0
	// still goes out. What a dismissal of an Agent row carries instead is the reply it drew and
	// the ids it drew as unread (api/inbox_dismiss.go).
	Version *int64 `json:"version,omitempty"`
	// NamedDocument names, for the reader, the document a `#id` in Subject resolves against:
	// the scope of the thread's root, and null on an Agent row's direct message, which has none.
	model.NamedDocument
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
	// NamedDocument names, for the reader, the document a `#id` in FirstLine resolves against:
	// the reply's own scope, or for an answer the ask's.
	model.NamedDocument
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
