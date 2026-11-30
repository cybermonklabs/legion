package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// windowOwnerShape is where an owner of windows stands, which decides what the context of its
// windows names (itemblocks.PassageContext).
type windowOwnerShape string

const (
	onAnIssue          windowOwnerShape = "on an issue"
	onNoIssue          windowOwnerShape = "on no issue"
	onAProjectDocument windowOwnerShape = "on a project document"
	sentDirectly       windowOwnerShape = "sent directly"
)

// windowOwnerShapes is each shape an owner of each window kind takes, as the schema holds it and
// so as the kind's window writer takes it (WriteDocumentWindows, WriteItemWindows): a document is
// an issue's or no issue's (artifacts.issue_key is null for a project's document); a comment and
// an ask are written on an issue or on a project document (comments_one_owner, asks_one_owner,
// and api's documentOwnerFromRequest, which takes no document an issue owns); a message is
// written on an issue or sent directly (messages_issue_or_target).
var windowOwnerShapes = map[string][]windowOwnerShape{
	DocumentWindowKind:       {onAnIssue, onNoIssue},
	ItemComment.WindowKind(): {onAnIssue, onAProjectDocument},
	ItemMessage.WindowKind(): {onAnIssue, sentDirectly},
	ItemAsk.WindowKind():     {onAnIssue, onAProjectDocument},
}

// textVersionIssueTitle is the title of the issue CTX-1, which the owners on an issue of
// textTwoContexts stand on.
const textVersionIssueTitle = "Embed each passage with its owner"

// textTwoContext is one shape of window owner and the context of its windows at text version 2.
type textTwoContext struct {
	// kind is the owner's window kind.
	kind  string
	shape windowOwnerShape
	// insert writes an owner of this shape and returns its id, over the fixture of the read's
	// test: the project CTX, its issue CTX-1 and its project document CTX/notes, named notes.md.
	insert string
	// owner is what readWindowOwner reads for the owner insert writes.
	owner itemblocks.WindowOwner
	// want is the context of the owner's windows at text version 2: for a document, the context
	// of a passage before its first heading, which a passage under a heading takes and then the
	// heading.
	want string
}

// textTwoContexts is the context RC1 of dispatch://INFRA-5538 gives each shape of window owner at
// text version 2: a document's passage takes its owner issue's key and title where it has an
// owner issue, then the document's name and the nearest heading; a comment or a message on an
// issue takes the issue's key and title; an ask's part on an issue takes them and then the
// question; an ask's part on a project document takes the project's key and the document's name
// and then the question; a comment on a project document takes the document's name; a direct
// message takes nothing. TestEveryWindowOwnerKindHasATextTwoContext holds it to a row for each
// shape of each window kind.
var textTwoContexts = []textTwoContext{{
	kind: DocumentWindowKind, shape: onAnIssue,
	insert: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
	         values ('CTX-1', 'CTX', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.DocumentOwner, IssueKey: "CTX-1", IssueTitle: textVersionIssueTitle, DocumentName: "spec.md"},
	want:  "CTX-1: Embed each passage with its owner\n\nspec.md",
}, {
	kind: DocumentWindowKind, shape: onNoIssue,
	insert: `select id::text from artifacts where ref_key = 'CTX/notes'`,
	owner:  itemblocks.WindowOwner{Kind: itemblocks.DocumentOwner, DocumentName: "notes.md"},
	want:   "notes.md",
}, {
	kind: ItemComment.WindowKind(), shape: onAnIssue,
	insert: `insert into comments (issue_key, author, body)
	         values ('CTX-1', '{"kind":"user","id":"alice"}', 'A comment on the issue.') returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.CommentOwner, IssueKey: "CTX-1", IssueTitle: textVersionIssueTitle},
	want:  "CTX-1: Embed each passage with its owner",
}, {
	kind: ItemComment.WindowKind(), shape: onAProjectDocument,
	insert: `insert into comments (artifact_id, author, body)
	         select id, '{"kind":"user","id":"alice"}', 'A comment on the document.' from artifacts where ref_key = 'CTX/notes'
	         returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.CommentOwner, DocumentName: "notes.md", ProjectKey: "CTX"},
	want:  "notes.md",
}, {
	kind: ItemMessage.WindowKind(), shape: onAnIssue,
	insert: `insert into messages (issue_key, author, body)
	         values ('CTX-1', '{"kind":"session","id":"s1"}', 'A message on the issue.') returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.MessageOwner, IssueKey: "CTX-1", IssueTitle: textVersionIssueTitle},
	want:  "CTX-1: Embed each passage with its owner",
}, {
	kind: ItemMessage.WindowKind(), shape: sentDirectly,
	insert: `insert into messages (author, body, target)
	         values ('{"kind":"user","id":"alice"}', 'A direct message.', 'session:s1') returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.MessageOwner},
	want:  "",
}, {
	kind: ItemAsk.WindowKind(), shape: onAnIssue,
	insert: `insert into asks (issue_key, author, question)
	         values ('CTX-1', '{"kind":"user","id":"alice"}', 'Which region?') returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.AskOwner, IssueKey: "CTX-1", IssueTitle: textVersionIssueTitle, Question: "Which region?"},
	want:  "CTX-1: Embed each passage with its owner\n\nWhich region?",
}, {
	kind: ItemAsk.WindowKind(), shape: onAProjectDocument,
	insert: `insert into asks (artifact_id, author, question)
	         select id, '{"kind":"user","id":"alice"}', 'Which region?' from artifacts where ref_key = 'CTX/notes'
	         returning id::text`,
	owner: itemblocks.WindowOwner{Kind: itemblocks.AskOwner, DocumentName: "notes.md", ProjectKey: "CTX", Question: "Which region?"},
	want:  "CTX: notes.md\n\nWhich region?",
}}

// withContext is a window's text as windowText joins it: the context, a blank line, then the
// blocks' text, or the blocks' text alone under no context.
func withContext(context, text string) string {
	if context == "" {
		return text
	}
	return context + "\n\n" + text
}

// At text version 2 each owner's windows start with the context its shape takes
// (textTwoContexts), as the itemblocks builder gives it: a document's passage under a heading
// takes the row's context and then the heading. Every window of an owner on an issue opens with
// the issue's key and title, so no passage of a spec carries spec.md as its only context. And
// each owner's windows keep the ids and covers they have at text version 1, since the context
// moves no window's bounds.
func TestTextTwoContextOfEachKind(t *testing.T) {
	t.Parallel()
	const heading = "## Requirements"
	document := []itemblocks.WindowBlock{
		{ID: "b1", Type: "paragraph", Text: "Before any heading."},
		{ID: "b2", Type: "heading", Text: heading},
		{ID: "b3", Type: "paragraph", Text: "Under the heading."},
	}
	item := []itemblocks.WindowBlock{
		{ID: "b1", Type: "paragraph", Text: "The first paragraph."},
		{ID: "b2", Type: "paragraph", Text: "The second paragraph."},
	}
	for _, row := range textTwoContexts {
		name := row.kind + " " + string(row.shape)
		if got := itemblocks.PassageContext(itemblocks.TextTwo, row.owner, ""); got != row.want {
			t.Errorf("%s: the context at text version 2 is %q, want %q", name, got, row.want)
		}
		var one, two []itemblocks.Window
		var texts []string
		if row.kind == DocumentWindowKind {
			if got, want := itemblocks.PassageContext(itemblocks.TextTwo, row.owner, heading), withContext(row.want, heading); got != want {
				t.Errorf("%s: the context under %q at text version 2 is %q, want %q", name, heading, got, want)
			}
			one = itemblocks.DocumentWindows(itemblocks.TextOne, row.owner, document)
			two = itemblocks.DocumentWindows(itemblocks.TextTwo, row.owner, document)
			texts = []string{
				withContext(row.want, "Before any heading."),
				withContext(withContext(row.want, heading), heading+"\n\nUnder the heading."),
			}
		} else {
			one = itemblocks.Windows(itemblocks.PassageContext(itemblocks.TextOne, row.owner, ""), item)
			two = itemblocks.Windows(itemblocks.PassageContext(itemblocks.TextTwo, row.owner, ""), item)
			texts = []string{withContext(row.want, "The first paragraph.\n\nThe second paragraph.")}
		}
		got := make([]string, len(two))
		for i, window := range two {
			got[i] = window.Text
			if row.shape == onAnIssue && !strings.HasPrefix(window.Text, "CTX-1: Embed each passage with its owner\n\n") {
				t.Errorf("%s: window %s opens with %q, want the issue's key and title first", name, window.IDSuffix, window.Text)
			}
		}
		if !slices.Equal(got, texts) {
			t.Errorf("%s: the windows at text version 2 hold %q, want %q", name, got, texts)
		}
		if !slices.EqualFunc(one, two, func(a, b itemblocks.Window) bool {
			return a.IDSuffix == b.IDSuffix && slices.Equal(a.Covers, b.Covers)
		}) {
			t.Errorf("%s: the windows at text version 2 are %v, at text version 1 %v: the context moves no window's id or covers", name, two, one)
		}
	}
}

// Every window kind the window writers write - the document kind and each item kind of itemKinds,
// read from the Go lists since WindowKinds is a literal of SQL - has an owner shape listed for
// it (windowOwnerShapes), and each shape has a row of textTwoContexts, so a kind or a shape
// given no context at text version 2 fails here, named.
func TestEveryWindowOwnerKindHasATextTwoContext(t *testing.T) {
	t.Parallel()
	kinds := []string{DocumentWindowKind}
	for _, item := range itemKinds {
		kinds = append(kinds, item.WindowKind())
	}
	rows := map[string][]windowOwnerShape{}
	for _, row := range textTwoContexts {
		if !slices.Contains(kinds, row.kind) {
			t.Errorf("textTwoContexts has a row %s %s, a kind no window writer writes", row.kind, row.shape)
		}
		rows[row.kind] = append(rows[row.kind], row.shape)
	}
	for kind := range windowOwnerShapes {
		if !slices.Contains(kinds, kind) {
			t.Errorf("windowOwnerShapes lists %s, a kind no window writer writes", kind)
		}
	}
	for _, kind := range kinds {
		shapes := windowOwnerShapes[kind]
		if len(shapes) == 0 {
			t.Errorf("window kind %s lists no owner shape: list each shape its writer takes in windowOwnerShapes and give each a row of textTwoContexts", kind)
		}
		for _, shape := range shapes {
			if !slices.Contains(rows[kind], shape) {
				t.Errorf("window kind %s %s has no row of textTwoContexts: its context at text version 2 is held by no test", kind, shape)
			}
		}
	}
}

// readWindowOwner reads, for an owner of each shape of textTwoContexts written to the database,
// what that row's owner holds, so the builder gives the row's context from the read; it finds no
// owner that is gone; and it gives the transaction that sends it no id, so a window writer's read
// step can send it before the one statement that writes the windows
// (TestXidWindowBlockIndexWindowArm).
func TestTheWindowOwnerReadGivesEachShapeItsContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer seed.Rollback(ctx)
	createReferenceProject(t, seed, "CTX")
	if _, err := seed.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CTX-1', 'CTX', 1, $1, '{"kind":"user","id":"alice"}', 'U')
	`, textVersionIssueTitle); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	if _, err := seed.Exec(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CTX', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
	`); err != nil {
		t.Fatalf("create the project document: %v", err)
	}
	ids := make([]string, len(textTwoContexts))
	for i, row := range textTwoContexts {
		if err := seed.QueryRow(ctx, row.insert).Scan(&ids[i]); err != nil {
			t.Fatalf("write an owner of %s %s: %v", row.kind, row.shape, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}

	read, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read: %v", err)
	}
	defer read.Rollback(ctx)
	for i, row := range textTwoContexts {
		owner, found, err := readWindowOwner(ctx, read, row.kind, ids[i])
		if err != nil || !found {
			t.Fatalf("read the owner of %s %s = %t (%v), want it found", row.kind, row.shape, found, err)
		}
		if owner != row.owner {
			t.Errorf("%s %s: the read gives %+v, want %+v", row.kind, row.shape, owner, row.owner)
		}
		if got := itemblocks.PassageContext(itemblocks.TextTwo, owner, ""); got != row.want {
			t.Errorf("%s %s: the context of what the read gives is %q at text version 2, want %q", row.kind, row.shape, got, row.want)
		}
	}
	for kind := range windowOwnerShapes {
		if owner, found, err := readWindowOwner(ctx, read, kind, uuid.NewString()); err != nil || found {
			t.Errorf("read the owner of %s windows of no row = %+v, %t (%v), want none found", kind, owner, found, err)
		}
	}
	var xid *string
	if err := read.QueryRow(ctx, `select pg_current_xact_id_if_assigned()::text`).Scan(&xid); err != nil {
		t.Fatalf("read the transaction's id: %v", err)
	}
	if xid != nil {
		t.Errorf("the reads gave their transaction the id %s, want none until the write", *xid)
	}
}
