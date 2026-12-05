// Package askreplay reads the export of one Dispatch project that the ask repeat replay runs over
// (packages/envoy/scripts/ask-repeat-replay.sh; dispatch://INFRA-7188, plan Step 5), and answers
// what each item of it was at a past time: an ask's wording and answer, a post's text, a
// document's name and version, an issue's decisions document and its sections. It reads a file
// and holds no database: the replay test (internal/dispatch/api) and the judges' tools read the
// corpus through it, so they read one state timeline.
//
// # The format
//
// The export is JSON Lines, one record per line, each an object whose member "record" names its
// kind. Every time is RFC 3339 in UTC with six fraction digits. The reader (ReadCorpus) refuses a
// kind or a member it does not know, and a record that lacks a member it requires, naming the line
// and the member: a file another version of the export wrote is read whole or not at all.
//
//	corpus    the first line: the project ("project"), the replay's window ("from" inclusive, "to"
//	          exclusive) and "format", this file's path in the repository.
//	issue     an issue the token may read: "key", "project", "created_at", "titles" (each
//	          {"at","title"}: the title from that time on) and "parents" (each {"at","parent",
//	          "parent_project"}: the parent, or null, from that time on, with the project it is in).
//	ask       an ask the token may read, a question or an approval request ("kind"), as GET
//	          /api/v1/asks/{id} gives it: "id", "project", its owner ("issue_key", or the project
//	          document "artifact_id" with no issue), "block_id" and "block_artifact_id" where a
//	          document write opened it from an `:::ask` block, "author" ({"kind","id"}),
//	          "created_at", "opened" (the wording of its ask.opened, {"at","question","options",
//	          "multiple","urgency"}, or null where that event is gone), "row" (the wording and
//	          "state" of the present row), "edits" (each {"at","previous"}, the wording an edit
//	          replaced), "answers" (each {"at","user","selected","text"}, the replaced ones among
//	          them) and "resolution" (or null).
//	ask_event one event of an ask that asof.AskStateTypes names, from its owner's event log:
//	          "ask", "seq" (its place in that log), "type", "at", "restored" (a settlement's
//	          restoration of a retracted block ask), and the ask as the event left it: "question",
//	          "options", "multiple", "urgency", "state", "answer", "resolution", and for an
//	          ask.edited "previous", the wording the edit replaced. A member an older payload lacks
//	          is null, read as the asks shadow reads it (askWordingOf).
//	document  a document the token may read: "id", "project", "issue_key" (null for a project's
//	          own), "slug", "kind", "role", "created_at" and "names" (each {"at","name"}: the name
//	          from that time on, from its artifact.renamed events).
//	version   one version of a document: "document", "number", "at" (the later of its time and
//	          the document's), "form" (markdown; file, a file or an image, which holds no words;
//	          tied, the lower of versions sharing one time, which is never current; refused, a
//	          version the text route will not read, withheld whole with the code in "refused";
//	          unread, a version the export did not read), "markdown" (for form markdown: as
//	          stored, or where "cut" is true as the text route renders it with each withheld block
//	          cut out), "blocks" (for form markdown: checked where each block of it was read
//	          through its node, unchecked where it was read as stored with no block read) and
//	          "withheld" ({"hidden","unverified","unestablished"}: the blocks cut out for each
//	          reason). The export checks the blocks of each Markdown version of a decisions.md,
//	          as the Decisions view finds one at some time (an issue's document at the slug
//	          decisions-md, or one of kind doc named decisions.md), since the replay reads its
//	          sections at each trial. For another document it reads only versions current at a
//	          statistics pass (LastPass), from the last pass at or before "from" to the last
//	          before "to". It keeps stored Markdown with unchecked blocks, records a file's form
//	          without reading its bytes (it has no words), and writes all other versions unread.
//	          Asking for an unread version's text returns an error (MarkdownAt).
//	post      a comment or an issue message ("kind") the token may read: "id", "project",
//	          "issue_key", "artifact_id", "ask_id", "created_at", "deleted_at", "body" (its
//	          present body, null where the export did not read it: every event holds the post's
//	          text whole), "events" (each state event of it, asof.CommentStateTypes or
//	          asof.MessageStateTypes, as {"at","type","body","cut"}: the event's body, null where
//	          "cut" says the event holds only its first part, body_truncated, or where the event
//	          holds none) and "history" (each body its history keeps, {"at","body"}, oldest first:
//	          the body each of its edits and deletes replaced, from the time post_body_history
//	          began; null where the export did not read it: no event edited or deleted the post).
//	          The reader dates the post's texts from them (Post.Texts).
//	hidden    an item a listing or an event names and the token may not read: "kind" (issue,
//	          ask, comment, message, artifact or block), "ref" and "created_at" (or null).
//	end       the last line: the counts the export wrote ("issues", "asks", "ask_events",
//	          "documents", "versions", "posts", "hidden", "blocks_unverified",
//	          "blocks_unestablished", "versions_refused", "versions_read", which counts the
//	          versions whose Markdown it read, "versions_unread", which counts records of form
//	          unread, "posts_body_skipped" and "posts_history_skipped"). "requests" counts the
//	          GETs in the request log; "request_median_seconds" is their median time in seconds.
//	          A file without an end record was cut short.
package askreplay

import (
	"encoding/json"
	"time"
)

// The record kinds of the format.
const (
	recordCorpus   = "corpus"
	recordIssue    = "issue"
	recordAsk      = "ask"
	recordAskEvent = "ask_event"
	recordDocument = "document"
	recordVersion  = "version"
	recordPost     = "post"
	recordHidden   = "hidden"
	recordEnd      = "end"
)

// The forms of a version record.
const (
	FormMarkdown = "markdown"
	FormFile     = "file"
	FormTied     = "tied"
	FormRefused  = "refused"
	FormUnread   = "unread"
)

// The blocks of a version record of form markdown.
const (
	BlocksChecked   = "checked"
	BlocksUnchecked = "unchecked"
)

// CorpusRecord is the first line: the project and the replay's window.
type CorpusRecord struct {
	Record  string    `json:"record"`
	Format  string    `json:"format"`
	Project string    `json:"project"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

// Issue is an issue record.
type Issue struct {
	Record    string     `json:"record"`
	Key       string     `json:"key"`
	Project   string     `json:"project"`
	CreatedAt time.Time  `json:"created_at"`
	Titles    []TitleAt  `json:"titles"`
	Parents   []ParentAt `json:"parents"`
}

// TitleAt is an issue's title from At on.
type TitleAt struct {
	At    time.Time `json:"at"`
	Title string    `json:"title"`
}

// ParentAt is an issue's parent from At on, nil for none, and the project that parent is in.
type ParentAt struct {
	At            time.Time `json:"at"`
	Parent        *string   `json:"parent"`
	ParentProject *string   `json:"parent_project"`
}

// Author is who opened an ask.
type Author struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Wording is an ask's question, options, multiple and urgency, as an event, an edit's previous
// or a row holds them. Options is the JSON array as written, its part ids among them.
type Wording struct {
	Question *string         `json:"question"`
	Options  json.RawMessage `json:"options"`
	Multiple *bool           `json:"multiple"`
	Urgency  *string         `json:"urgency"`
}

// Opened is the wording an ask was opened with and when.
type Opened struct {
	At time.Time `json:"at"`
	Wording
}

// Row is the present row of an ask: its wording and state.
type Row struct {
	Wording
	State string `json:"state"`
}

// Edit is one edit of an ask: when, and the wording it replaced.
type Edit struct {
	At       time.Time `json:"at"`
	Previous Wording   `json:"previous"`
}

// Answer is one answer of an ask. Selected holds option labels.
type Answer struct {
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
}

// Ask is an ask record.
type Ask struct {
	Record          string          `json:"record"`
	ID              string          `json:"id"`
	Project         string          `json:"project"`
	IssueKey        *string         `json:"issue_key"`
	ArtifactID      *string         `json:"artifact_id"`
	BlockID         *string         `json:"block_id"`
	BlockArtifactID *string         `json:"block_artifact_id"`
	Author          Author          `json:"author"`
	Kind            string          `json:"kind"`
	CreatedAt       time.Time       `json:"created_at"`
	Opened          *Opened         `json:"opened"`
	Row             Row             `json:"row"`
	Edits           []Edit          `json:"edits"`
	Answers         []Answer        `json:"answers"`
	Resolution      json.RawMessage `json:"resolution"`
}

// AskEvent is an ask_event record: the ask as one of its state events left it.
type AskEvent struct {
	Record     string          `json:"record"`
	Ask        string          `json:"ask"`
	Seq        int64           `json:"seq"`
	Type       string          `json:"type"`
	At         time.Time       `json:"at"`
	Restored   bool            `json:"restored"`
	Question   *string         `json:"question"`
	Options    json.RawMessage `json:"options"`
	Multiple   *bool           `json:"multiple"`
	Urgency    *string         `json:"urgency"`
	State      *string         `json:"state"`
	Answer     *Answer         `json:"answer"`
	Resolution json.RawMessage `json:"resolution"`
	Previous   *Wording        `json:"previous"`
}

// Document is a document record.
type Document struct {
	Record    string    `json:"record"`
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	IssueKey  *string   `json:"issue_key"`
	Slug      string    `json:"slug"`
	Kind      string    `json:"kind"`
	Role      *string   `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	Names     []NameAt  `json:"names"`
}

// NameAt is a document's name from At on.
type NameAt struct {
	At   time.Time `json:"at"`
	Name string    `json:"name"`
}

// Withheld counts the blocks cut out of a version, by reason.
type Withheld struct {
	Hidden        int `json:"hidden"`
	Unverified    int `json:"unverified"`
	Unestablished int `json:"unestablished"`
}

// Version is a version record.
type Version struct {
	Record   string    `json:"record"`
	Document string    `json:"document"`
	Number   int       `json:"number"`
	At       time.Time `json:"at"`
	Form     string    `json:"form"`
	// Markdown is the text of a version of form markdown as the export wrote it, but a corpus
	// read from a file (ReadCorpus) holds here only the text of a version whose blocks were
	// checked: a stored version's (blocks unchecked) stays in the file, and Markdown is nil. Read
	// a version's text through the corpus (Corpus.MarkdownAt).
	Markdown *string  `json:"markdown"`
	Blocks   *string  `json:"blocks"`
	Cut      bool     `json:"cut"`
	Withheld Withheld `json:"withheld"`
	Refused  *string  `json:"refused"`
}

// Post is a post record, a comment or an issue message.
type Post struct {
	Record     string      `json:"record"`
	Kind       string      `json:"kind"`
	ID         string      `json:"id"`
	Project    string      `json:"project"`
	IssueKey   *string     `json:"issue_key"`
	ArtifactID *string     `json:"artifact_id"`
	AskID      *string     `json:"ask_id"`
	CreatedAt  time.Time   `json:"created_at"`
	DeletedAt  *time.Time  `json:"deleted_at"`
	Body       *string     `json:"body"`
	Events     []PostEvent `json:"events"`
	History    []KeptBody  `json:"history"`

	// Texts is the post's text after each of its events, which the reader dates (postTexts).
	Texts []TextAt `json:"-"`
}

// PostEvent is one state event of a post: its body, nil where Cut says the event holds only its
// first part or where it holds none.
type PostEvent struct {
	At   time.Time `json:"at"`
	Type string    `json:"type"`
	Body *string   `json:"body"`
	Cut  bool      `json:"cut"`
}

// KeptBody is a body a post's history keeps: the one the edit or the delete at At replaced.
type KeptBody struct {
	At   time.Time `json:"at"`
	Body string    `json:"body"`
}

// TextAt is a post's text after one of its state events, from At on; Body is nil where no
// record holds it.
type TextAt struct {
	At   time.Time
	Body *string
}

// Hidden is an item the export's token may not read.
type Hidden struct {
	Record    string     `json:"record"`
	Kind      string     `json:"kind"`
	Ref       string     `json:"ref"`
	CreatedAt *time.Time `json:"created_at"`
}

// End is the last line: the export's own counts.
type End struct {
	Record               string  `json:"record"`
	Issues               int     `json:"issues"`
	Asks                 int     `json:"asks"`
	AskEvents            int     `json:"ask_events"`
	Documents            int     `json:"documents"`
	Versions             int     `json:"versions"`
	Posts                int     `json:"posts"`
	Hidden               int     `json:"hidden"`
	BlocksUnverified     int     `json:"blocks_unverified"`
	BlocksUnestablished  int     `json:"blocks_unestablished"`
	VersionsRefused      int     `json:"versions_refused"`
	VersionsRead         int     `json:"versions_read"`
	VersionsUnread       int     `json:"versions_unread"`
	PostsBodySkipped     int     `json:"posts_body_skipped"`
	PostsHistorySkipped  int     `json:"posts_history_skipped"`
	Requests             int     `json:"requests"`
	RequestMedianSeconds float64 `json:"request_median_seconds"`
}
