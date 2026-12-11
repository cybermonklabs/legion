package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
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

// textVersionDocument is the text the fixture below indexes for each document: a passage before
// any heading and two headings with a passage under each, so a document's windows show the
// context of a passage under no heading and under each of two.
var textVersionDocument = []part{
	{"b1", "paragraph", "What the next set embeds."},
	{"b2", "heading", "## Requirements"},
	{"b3", "paragraph", "Each passage starts with its context."},
	{"b4", "heading", "## Design"},
	{"b5", "paragraph", "The window arm writes every set."},
}

// documentWindowTexts is the text of each window of textVersionDocument, by the id of the block
// it starts at, under context, the context a passage takes under the heading it is given (the
// empty heading for the passage before the first): one window before the first heading and one
// for each heading's section, each holding its heading and its passage.
func documentWindowTexts(context func(heading string) string) map[string]string {
	return map[string]string{
		"b1": withContext(context(""), "What the next set embeds."),
		"b2": withContext(context("## Requirements"), "## Requirements\n\nEach passage starts with its context."),
		"b4": withContext(context("## Design"), "## Design\n\nThe window arm writes every set."),
	}
}

// underHeading is a document's context at text version 2 for a passage under heading: the context
// of a passage before any heading, then the heading, or that context alone for no heading.
func underHeading(context, heading string) string {
	if heading == "" {
		return context
	}
	return withContext(context, heading)
}

// textVersionSet is a set of the new store a test of this file registers: its text version and
// its size.
type textVersionSet struct {
	version   itemblocks.TextVersion
	dimension int
}

// registerTextVersionSet records a live set of the new store at version and dimension in the
// catalog, as vectorsets.Register records one, and answers its id. The identity names the size, so
// two sets of one test are two identities or two text versions.
func registerTextVersionSet(t *testing.T, q store.Queryer, set textVersionSet) int64 {
	t.Helper()
	var id int64
	if err := q.QueryRow(context.Background(), `
		insert into embedding_sets (store, identity, text_version, dimension)
		values ('embedding_set_rows', $1, $2, $3) returning id
	`, fmt.Sprintf("test:embedder-%d", set.dimension), set.version.Number(), set.dimension).Scan(&id); err != nil {
		t.Fatalf("register a vector set at text version %d and %d dimensions: %v", set.version.Number(), set.dimension, err)
	}
	return id
}

// textVersionOwner is one owner of windows the fixture below writes, one for each row of
// textTwoContexts: the row, the owner's id and the owner key of its windows, its item kind (empty
// for a document), and the text its windows hold past their context: a document's markdown and
// blocks, an item's body or an ask's question.
type textVersionOwner struct {
	row      textTwoContext
	id       string
	ownerKey string
	item     ItemKind
	markdown string
	blocks   []model.ArtifactBlock
	text     string
}

// name names the owner as a failure names it.
func (owner textVersionOwner) name() string {
	return owner.row.kind + " " + string(owner.row.shape)
}

// textVersionFixture is one database holding the project CTX, its issue CTX-1 under
// textVersionIssueTitle, its project document CTX/notes, named notes.md, an owner of windows of
// each row of textTwoContexts - the issue's spec.md, that project document, a comment and a message
// on the issue, an ask on the issue, an ask and a comment on the project document and a direct
// message - each indexed by this package's own indexers and so owed its windows, and the sets of
// the new store the test asked for, registered before the owners were written.
type textVersionFixture struct {
	database *store.Store
	sets     []int64
	owners   []textVersionOwner
}

func newTextVersionFixture(t *testing.T, sets ...textVersionSet) textVersionFixture {
	t.Helper()
	ctx := context.Background()
	fixture := textVersionFixture{database: storetest.Open(t)}
	seed, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer seed.Rollback(ctx)
	createReferenceProject(t, seed, "CTX")
	execFixture(t, seed, "create the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CTX-1', 'CTX', 1, $1, '{"kind":"user","id":"alice"}', 'U')
	`, textVersionIssueTitle)
	execFixture(t, seed, "create the project document", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CTX', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
	`)
	for _, set := range sets {
		fixture.sets = append(fixture.sets, registerTextVersionSet(t, seed, set))
	}
	markdown, blocks := documentOf(textVersionDocument)
	for _, row := range textTwoContexts {
		owner := textVersionOwner{row: row, ownerKey: "", item: itemKindOfWindows(row.kind)}
		owner.id = scanFixture(t, seed, "write an owner of "+owner.name(), row.insert)
		if owner.item == "" {
			owner.ownerKey, owner.markdown, owner.blocks = owner.id, markdown, blocks
			if _, _, _, err := IndexBlocks(ctx, seed, owner.id, 1, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
				t.Fatalf("index the blocks of %s: %v", owner.name(), err)
			}
		} else {
			owner.ownerKey = owner.item.WindowOwnerKey(owner.id)
			text := `select body from comments where id = $1::uuid`
			switch owner.item {
			case ItemMessage:
				text = `select body from messages where id = $1::uuid`
			case ItemAsk:
				text = `select question from asks where id = $1::uuid`
			}
			owner.text = scanFixture(t, seed, "read the text of "+owner.name(), text, owner.id)
			if indexed, err := IndexItemIfOwed(ctx, seed, owner.item, owner.id, testOrigins); err != nil || !indexed {
				t.Fatalf("index the blocks of %s = %v (%v), want it indexed", owner.name(), indexed, err)
			}
		}
		fixture.owners = append(fixture.owners, owner)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	return fixture
}

// itemKindOfWindows is the item kind whose windows are of window kind kind, empty for the
// document kind.
func itemKindOfWindows(kind string) ItemKind {
	for _, item := range itemKinds {
		if item.WindowKind() == kind {
			return item
		}
	}
	return ""
}

// owner is the fixture's owner of window kind kind in shape.
func (f textVersionFixture) owner(t *testing.T, kind string, shape windowOwnerShape) textVersionOwner {
	t.Helper()
	for _, owner := range f.owners {
		if owner.row.kind == kind && owner.row.shape == shape {
			return owner
		}
	}
	t.Fatalf("the fixture holds no owner of %s %s", kind, shape)
	return textVersionOwner{}
}

// ownerOfKey is the fixture's owner whose windows are under ownerKey.
func (f textVersionFixture) ownerOfKey(t *testing.T, ownerKey string) textVersionOwner {
	t.Helper()
	for _, owner := range f.owners {
		if owner.ownerKey == ownerKey {
			return owner
		}
	}
	t.Fatalf("the fixture holds no owner whose windows are under %s", ownerKey)
	return textVersionOwner{}
}

// window writes owner's windows in a transaction of its own, as the block-index tick's window arm
// writes them (docs.windowDocument, docs.windowItem).
func (f textVersionFixture) window(t *testing.T, owner textVersionOwner) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, f.database.Pool, func(tx pgx.Tx) error {
		if owner.item == "" {
			return WriteDocumentWindows(ctx, tx, owner.id, owner.markdown, owner.blocks)
		}
		written, err := WriteItemWindows(ctx, tx, owner.item, owner.id)
		if err == nil && !written {
			err = fmt.Errorf("the write answered that it wrote no window")
		}
		return err
	}); err != nil {
		t.Fatalf("window %s: %v", owner.name(), err)
	}
}

// windowAll writes the windows of every owner of the fixture.
func (f textVersionFixture) windowAll(t *testing.T) {
	t.Helper()
	for _, owner := range f.owners {
		f.window(t, owner)
	}
}

// windowMarked is the window arm's walk over the owners a set of the new store is owed the windows
// of with no windows_owed_at set (DocumentsMarkedWindows, ItemsMarkedWindows), to the end: each
// listed owner windowed, until no kind lists one.
func (f textVersionFixture) windowMarked(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for pass := 0; ; pass++ {
		if pass > len(f.owners) {
			t.Fatalf("the window arm still lists marked owners after %d passes", pass)
		}
		listed, err := DocumentsMarkedWindows(ctx, f.database.Pool, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		owners := slices.Clone(listed)
		for _, item := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
			ids, err := ItemsMarkedWindows(ctx, f.database.Pool, item, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				owners = append(owners, item.WindowOwnerKey(id))
			}
		}
		if len(owners) == 0 {
			return
		}
		for _, ownerKey := range owners {
			f.window(t, f.ownerOfKey(t, ownerKey))
		}
	}
}

// setWindows is every window row of owner ownerKey of window kind kind in set setID of the new
// store, or in the embeddings store for setID 0, by the id suffix after the owner key, with xmin,
// which any write of a row moves.
func setWindows(t *testing.T, q store.Queryer, setID int64, kind, ownerKey string) map[string]windowRow {
	t.Helper()
	statement := `select id, covers, text_snapshot, content_hash, xmin::text from embedding_set_rows
		where set_id = $1 and kind = $2 and split_part(id, '#', 1) = $3`
	args := []any{setID, kind, ownerKey}
	if setID == 0 {
		statement = `select id, covers, text_snapshot, content_hash, xmin::text from embeddings
			where kind = $1 and split_part(id, '#', 1) = $2`
		args = args[1:]
	}
	rows, err := q.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read the windows of %s in set %d: %v", ownerKey, setID, err)
	}
	defer rows.Close()
	windows := map[string]windowRow{}
	for rows.Next() {
		var id string
		var row windowRow
		if err := rows.Scan(&id, &row.covers, &row.text, &row.hash, &row.xmin); err != nil {
			t.Fatalf("scan a window of %s in set %d: %v", ownerKey, setID, err)
		}
		windows[strings.TrimPrefix(id, ownerKey+"#")] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s in set %d: %v", ownerKey, setID, err)
	}
	return windows
}

// windowTexts is the text of each window of windows, by its id suffix.
func windowTexts(windows map[string]windowRow) map[string]string {
	texts := make(map[string]string, len(windows))
	for suffix, window := range windows {
		texts[suffix] = window.text
	}
	return texts
}

// setMarks is every mark set setID holds, as "<kind> <owner key>", in order.
func setMarks(t *testing.T, q store.Queryer, setID int64) []string {
	t.Helper()
	rows, err := q.Query(context.Background(),
		`select kind || ' ' || owner_key from embedding_windows_owed where set_id = $1 order by 1`, setID)
	if err != nil {
		t.Fatalf("read the marks of set %d: %v", setID, err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks of set %d: %v", setID, err)
	}
	return marks
}

// markGenerations is the generation of every mark the database holds, by "<set> <kind> <owner
// key>".
func markGenerations(t *testing.T, q store.Queryer) map[string]int64 {
	t.Helper()
	rows, err := q.Query(context.Background(),
		`select set_id::text || ' ' || kind || ' ' || owner_key, generation from embedding_windows_owed`)
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	defer rows.Close()
	generations := map[string]int64{}
	for rows.Next() {
		var mark string
		var generation int64
		if err := rows.Scan(&mark, &generation); err != nil {
			t.Fatalf("scan a mark: %v", err)
		}
		generations[mark] = generation
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	return generations
}

// markOf is the key markGenerations reads a mark of owner in set setID under.
func markOf(setID int64, owner textVersionOwner) string {
	return fmt.Sprintf("%d %s %s", setID, owner.row.kind, owner.ownerKey)
}

// owedOrMarked is every owner the window arm lists, by windows_owed_at or by a mark of a set of the
// new store, as "<kind> <owner key>", in order.
func owedOrMarked(t *testing.T, q store.Queryer) (owed, marked []string) {
	t.Helper()
	ctx := context.Background()
	documents, err := DocumentsOwedWindows(ctx, q, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	markedDocuments, err := DocumentsMarkedWindows(ctx, q, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range documents {
		owed = append(owed, DocumentWindowKind+" "+id)
	}
	for _, id := range markedDocuments {
		marked = append(marked, DocumentWindowKind+" "+id)
	}
	for _, item := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
		items, err := ItemsOwedWindows(ctx, q, item, "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		markedItems, err := ItemsMarkedWindows(ctx, q, item, "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range items {
			owed = append(owed, item.WindowKind()+" "+item.WindowOwnerKey(id))
		}
		for _, id := range markedItems {
			marked = append(marked, item.WindowKind()+" "+item.WindowOwnerKey(id))
		}
	}
	slices.Sort(owed)
	slices.Sort(marked)
	return owed, marked
}

// retitle changes the title of CTX-1 to title, committed, as PATCH /api/v1/issues/{key} writes it.
func retitle(t *testing.T, database *store.Store, title string) {
	t.Helper()
	if tag, err := database.Pool.Exec(context.Background(), `update issues set title = $1 where key = 'CTX-1'`, title); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("retitle CTX-1 to %q: %v (%d rows)", title, err, tag.RowsAffected())
	}
}

// Each owner's windows in a set of text version 2 start with the context RC1 of
// dispatch://INFRA-5538 names for its kind (textTwoContexts), written by the window arm's own
// writers from what they read: a document's passage under its owner issue's key and title where it
// has one, then its name and the nearest heading; a comment or a message on the issue under the
// issue's key and title; an ask's part on the issue under them and then the question; an ask's
// part on the project document under the project's key and the document's name and then the
// question; a comment on the project document under the document's name; a direct message under
// nothing. No passage of the spec stands under spec.md alone. The embeddings store's windows of the
// same owners hold main's text, text version 1, under the same ids and covers.
//
// The control is the window statement of main, which writes the embeddings store alone: the set
// holds no window, and every row below fails with it.
func TestEachWindowOfTheNextSetStartsWithItsContext(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextTwo, 1024})
	fixture.windowAll(t)
	next := fixture.sets[0]
	pool := fixture.database.Pool
	for _, owner := range fixture.owners {
		var two, one map[string]string
		if owner.item == "" {
			two = documentWindowTexts(func(heading string) string { return underHeading(owner.row.want, heading) })
			one = documentWindowTexts(func(heading string) string {
				return itemblocks.PassageContext(itemblocks.TextOne, owner.row.owner, heading)
			})
		} else {
			two = map[string]string{"b1": withContext(owner.row.want, owner.text)}
			one = map[string]string{"b1": withContext(itemblocks.PassageContext(itemblocks.TextOne, owner.row.owner, ""), owner.text)}
		}
		written := setWindows(t, pool, next, owner.row.kind, owner.ownerKey)
		if got := windowTexts(written); !maps.Equal(got, two) {
			t.Errorf("%s: the set at text version 2 holds the windows %q, want %q", owner.name(), got, two)
		}
		for suffix, window := range written {
			if owner.row.want != "" && !strings.HasPrefix(window.text, owner.row.want+"\n\n") {
				t.Errorf("%s: window %s opens with %q, want its context %q first", owner.name(), suffix, window.text, owner.row.want)
			}
			if owner.row.kind == DocumentWindowKind && owner.row.shape == onAnIssue &&
				(strings.HasPrefix(window.text, "spec.md\n\n") || !strings.HasPrefix(window.text, "CTX-1: "+textVersionIssueTitle+"\n\nspec.md")) {
				t.Errorf("%s: window %s of the spec opens with %q, want the issue's key and title before spec.md", owner.name(), suffix, window.text)
			}
		}
		main := setWindows(t, pool, 0, owner.row.kind, owner.ownerKey)
		if got := windowTexts(main); !maps.Equal(got, one) {
			t.Errorf("%s: the embeddings store holds the windows %q, want main's text %q", owner.name(), got, one)
		}
		if !maps.EqualFunc(main, written, func(a, b windowRow) bool { return slices.Equal(a.covers, b.covers) }) {
			t.Errorf("%s: the set's windows %v and the embeddings store's %v differ in their ids or covers", owner.name(), written, main)
		}
	}
	if marks := setMarks(t, pool, next); len(marks) != 0 {
		t.Errorf("the set still holds the marks %v once every owner is windowed", marks)
	}
}

// A change of the issue's title marks every passage under the issue owed in the set of text
// version 2 - the spec's, and those of the comment, the message and the ask on the issue - and
// marks nothing else: nothing in the set of text version 1 of the new store, no windows_owed_at,
// so nothing in the embeddings store, and no owner that stands on no issue. The window arm then
// writes those passages in the set of text version 2 under the new title and rewrites no row of
// the embeddings store or of the set of text version 1.
//
// The control is a trigger that marks nothing on a retitle: the marks below are empty, and the
// set's passages keep the old title.
func TestARetitleMarksPassagesOwedInTheTextTwoSetAlone(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextOne, 1024}, textVersionSet{itemblocks.TextTwo, 1024})
	fixture.windowAll(t)
	textOne, textTwo := fixture.sets[0], fixture.sets[1]
	pool := fixture.database.Pool
	if owed, marked := owedOrMarked(t, pool); len(owed) != 0 || len(marked) != 0 {
		t.Fatalf("the windowed fixture is owed %v and marked %v, want nothing", owed, marked)
	}
	before := map[string]map[string]windowRow{}
	for _, owner := range fixture.owners {
		before["main "+owner.ownerKey] = setWindows(t, pool, 0, owner.row.kind, owner.ownerKey)
		before["one "+owner.ownerKey] = setWindows(t, pool, textOne, owner.row.kind, owner.ownerKey)
		before["two "+owner.ownerKey] = setWindows(t, pool, textTwo, owner.row.kind, owner.ownerKey)
	}

	const title = "Embed each passage under its owner's new title"
	retitle(t, fixture.database, title)
	var underTheIssue []string
	for _, owner := range fixture.owners {
		if owner.row.shape == onAnIssue {
			underTheIssue = append(underTheIssue, owner.row.kind+" "+owner.ownerKey)
		}
	}
	slices.Sort(underTheIssue)
	if marks := setMarks(t, pool, textTwo); !slices.Equal(marks, underTheIssue) {
		t.Errorf("after the retitle the set at text version 2 is owed %v, want every passage under the issue %v", marks, underTheIssue)
	}
	if marks := setMarks(t, pool, textOne); len(marks) != 0 {
		t.Errorf("after the retitle the set at text version 1 is owed %v, want nothing", marks)
	}
	owed, marked := owedOrMarked(t, pool)
	if len(owed) != 0 {
		t.Errorf("after the retitle windows_owed_at owes the embeddings store %v, want nothing", owed)
	}
	if !slices.Equal(marked, underTheIssue) {
		t.Errorf("after the retitle the window arm lists the marked owners %v, want %v", marked, underTheIssue)
	}

	fixture.windowMarked(t)
	for _, owner := range fixture.owners {
		for _, kept := range []struct {
			name string
			set  int64
		}{{"main", 0}, {"one", textOne}} {
			after := setWindows(t, pool, kept.set, owner.row.kind, owner.ownerKey)
			if !maps.EqualFunc(before[kept.name+" "+owner.ownerKey], after, windowRow.untouched) {
				t.Errorf("%s: the retitle rewrote its windows in the %s set: %v, then %v", owner.name(), kept.name, before[kept.name+" "+owner.ownerKey], after)
			}
		}
		after := setWindows(t, pool, textTwo, owner.row.kind, owner.ownerKey)
		if owner.row.shape != onAnIssue {
			if !maps.EqualFunc(before["two "+owner.ownerKey], after, windowRow.untouched) {
				t.Errorf("%s, on no issue: the retitle rewrote its windows in the set at text version 2: %v, then %v", owner.name(), before["two "+owner.ownerKey], after)
			}
			continue
		}
		for suffix, window := range after {
			if !strings.HasPrefix(window.text, "CTX-1: "+title+"\n\n") {
				t.Errorf("%s: window %s of the set at text version 2 opens with %q after the arm, want the new title", owner.name(), suffix, window.text)
			}
		}
	}
	if marks := setMarks(t, pool, textTwo); len(marks) != 0 {
		t.Errorf("the set at text version 2 still holds the marks %v once the arm has windowed them", marks)
	}
}

// A retitle that commits between a window write's read step and its statement leaves its mark: the
// write deletes only the generation it read, so the mark the retitle renewed stays, the window arm
// still lists the comment, and its next write puts the new title in the set.
//
// The control is a write that deletes the owner's marks whatever their generation: the mark is gone
// after the write, and the set keeps the title the write read, which is no longer the issue's.
func TestARetitleCommittedBetweenTheArmsReadAndItsWriteKeepsItsMark(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextTwo, 1024})
	fixture.windowAll(t)
	next := fixture.sets[0]
	pool := fixture.database.Pool
	ctx := context.Background()
	comment := fixture.owner(t, ItemComment.WindowKind(), onAnIssue)

	retitle(t, fixture.database, "The title the write reads")
	read := markGenerations(t, pool)[markOf(next, comment)]
	if read == 0 {
		t.Fatalf("the retitle left the comment unmarked")
	}
	arm, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer arm.Rollback(ctx)
	write, found, aligned, err := readItemWindows(ctx, arm, ItemComment, comment.id)
	if err != nil || !found || !aligned {
		t.Fatalf("the read step of the comment's windows = found %v, aligned %v (%v)", found, aligned, err)
	}
	retitle(t, fixture.database, "The title committed after the read")
	renewed := markGenerations(t, pool)[markOf(next, comment)]
	if renewed == read {
		t.Fatalf("the second retitle left the mark at generation %d", read)
	}
	if err := write.write(ctx, arm); err != nil {
		t.Fatal(err)
	}
	if err := arm.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if got, ok := markGenerations(t, pool)[markOf(next, comment)]; !ok || got != renewed {
		t.Errorf("after the write that read generation %d the mark is %d (held %v), want generation %d kept", read, got, ok, renewed)
	}
	if _, marked := owedOrMarked(t, pool); !slices.Contains(marked, comment.row.kind+" "+comment.ownerKey) {
		t.Errorf("the window arm lists the marked owners %v, want the comment still among them", marked)
	}
	for suffix, window := range setWindows(t, pool, next, comment.row.kind, comment.ownerKey) {
		if !strings.HasPrefix(window.text, "CTX-1: The title the write reads\n\n") {
			t.Errorf("window %s holds %q, want the title the write read", suffix, window.text)
		}
	}
	fixture.window(t, comment)
	for suffix, window := range setWindows(t, pool, next, comment.row.kind, comment.ownerKey) {
		if !strings.HasPrefix(window.text, "CTX-1: The title committed after the read\n\n") {
			t.Errorf("after the next write window %s holds %q, want the title committed after the read", suffix, window.text)
		}
	}
	if _, held := markGenerations(t, pool)[markOf(next, comment)]; held {
		t.Errorf("the set still holds the comment's mark after the next write")
	}
}

// A write of an owner's windows that writes text version 1 alone - the embeddings store's set and a
// set of the new store at text version 1, which were all its read step found owed them - clears
// windows_owed_at and leaves the owner owed for text version 2: the mark a set of text version 2
// registered after that read holds stays, and the window arm lists the owner for it. Its next write
// writes that set alone, at text version 2.
//
// The control is a statement that deletes every mark of the owner: the set at text version 2 is
// owed nothing, and holds no window of the comment for ever.
func TestABuildThatWritesOnlyTextOneLeavesWindowsOwedAtForTextTwo(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextOne, 1024})
	textOne := fixture.sets[0]
	pool := fixture.database.Pool
	ctx := context.Background()
	comment := fixture.owner(t, ItemComment.WindowKind(), onAnIssue)
	owner := comment.row.kind + " " + comment.ownerKey

	arm, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer arm.Rollback(ctx)
	write, found, aligned, err := readItemWindows(ctx, arm, ItemComment, comment.id)
	if err != nil || !found || !aligned {
		t.Fatalf("the read step of the comment's windows = found %v, aligned %v (%v)", found, aligned, err)
	}
	if write.windows[1] != nil {
		t.Fatalf("the read step found text version 2 owed before any set of it was registered")
	}
	textTwo := registerTextVersionSet(t, pool, textVersionSet{itemblocks.TextTwo, 1024})
	if _, err := MarkSetWindowOwners(ctx, pool, textTwo, 100); err != nil {
		t.Fatal(err)
	}
	if err := write.write(ctx, arm); err != nil {
		t.Fatal(err)
	}
	if err := arm.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	owed, marked := owedOrMarked(t, pool)
	if slices.Contains(owed, owner) {
		t.Errorf("windows_owed_at still owes the comment after the write of text version 1: %v", owed)
	}
	if !slices.Contains(marked, owner) {
		t.Errorf("the window arm lists the marked owners %v, want the comment, owed for text version 2", marked)
	}
	if marks := setMarks(t, pool, textTwo); !slices.Contains(marks, owner) {
		t.Errorf("the set at text version 2 is owed %v, want the comment among them", marks)
	}
	if marks := setMarks(t, pool, textOne); slices.Contains(marks, owner) {
		t.Errorf("the set at text version 1 is still owed the comment it was written: %v", marks)
	}
	main := setWindows(t, pool, 0, comment.row.kind, comment.ownerKey)
	one := setWindows(t, pool, textOne, comment.row.kind, comment.ownerKey)
	if len(main) == 0 || len(one) == 0 {
		t.Fatalf("the write of text version 1 wrote %d windows in the embeddings store and %d in its set, want both written", len(main), len(one))
	}
	if !maps.Equal(windowTexts(main), windowTexts(one)) {
		t.Errorf("the set at text version 1 holds %q, want the embeddings store's text %q", windowTexts(one), windowTexts(main))
	}
	if two := setWindows(t, pool, textTwo, comment.row.kind, comment.ownerKey); len(two) != 0 {
		t.Errorf("the write of text version 1 wrote %v in the set at text version 2", two)
	}

	fixture.window(t, comment)
	want := map[string]string{"b1": withContext(comment.row.want, comment.text)}
	if got := windowTexts(setWindows(t, pool, textTwo, comment.row.kind, comment.ownerKey)); !maps.Equal(got, want) {
		t.Errorf("after the next write the set at text version 2 holds %q, want %q", got, want)
	}
	if after := setWindows(t, pool, 0, comment.row.kind, comment.ownerKey); !maps.EqualFunc(main, after, windowRow.untouched) {
		t.Errorf("the write for text version 2 rewrote the embeddings store's windows: %v, then %v", main, after)
	}
	if after := setWindows(t, pool, textOne, comment.row.kind, comment.ownerKey); !maps.EqualFunc(one, after, windowRow.untouched) {
		t.Errorf("the write for text version 2 rewrote the windows of the set at text version 1: %v, then %v", one, after)
	}
}

// mainItemWindowsStatement is main's statement for an item's windows, the one the build before
// this one sends (main's refs.writeWindows with clearItemWindowsOwed's state query): it writes the
// embeddings store alone, at text version 1, and clears windows_owed_at. %[1]s is the item's state
// table, %[2]s the column naming the item there, and %[3]s the literal list of window kinds.
const mainItemWindowsStatement = `
		with state as (
			update %[1]s s set windows_owed_at = null
		        where s.%[2]s = $5::uuid returning coalesce(s.body_sha256, '') as block_state
		),
		stamped as (
			insert into embedding_window_states (kind, owner_key, block_state, written_at)
			select $1::text, $2::text, state.block_state, now() from state
			on conflict (kind, owner_key) do update
			  set block_state = excluded.block_state, written_at = excluded.written_at
		),
		dropped as (
			delete from embeddings
			where kind = $1 and kind in %[3]s
			  and split_part(id, '#', 1) = $2 and id <> all($4::text[])
		)
		select embeddings_enqueue_window($1, $2 || '#' || w.suffix, w.text, w.covers)
		from jsonb_to_recordset($3::jsonb) as w (suffix text, text text, covers text[])
	`

// A write of the build before this one, which knows nothing of the new store, leaves the new
// store's marks: the trigger on the state tables marked the comment when its write set
// windows_owed_at, main's statement writes the embeddings store and clears windows_owed_at, and the
// mark stays, so the window arm lists the comment, and this build's write of it writes the set and
// rewrites nothing of the embeddings store.
//
// The control is an owed mark kept in windows_owed_at alone: main's statement clears it, and the
// set is owed nothing.
func TestAWriteOfTheBuildBeforeThisOneLeavesTheNewStoresMarks(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextTwo, 1024})
	next := fixture.sets[0]
	pool := fixture.database.Pool
	ctx := context.Background()
	comment := fixture.owner(t, ItemComment.WindowKind(), onAnIssue)
	owner := comment.row.kind + " " + comment.ownerKey
	marked := markGenerations(t, pool)[markOf(next, comment)]
	if marked == 0 {
		t.Fatalf("the write of the comment's text left it unmarked in the set: the trigger marks every live set")
	}

	tables, err := ItemComment.tables()
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		blocks, mainContext, _, err := itemWindowText(ctx, tx, ItemComment, tables, comment.id)
		if err != nil {
			return err
		}
		ids, _, err := currentItemBlockIDs(ctx, tx, ItemComment, tables, comment.id, blocks)
		if err != nil {
			return err
		}
		windows := ItemWindows(mainContext, blocks, ids)
		payload, err := windowPayload(comment.row.kind, comment.ownerKey, windows)
		if err != nil {
			return err
		}
		written := windowWrite{ownerKey: comment.ownerKey, windows: [len(textVersions)][]itemblocks.Window{windows}}
		_, err = tx.Exec(ctx, fmt.Sprintf(mainItemWindowsStatement, tables.state, tables.item, WindowKinds),
			comment.row.kind, comment.ownerKey, payload, written.ids(), comment.id)
		return err
	}); err != nil {
		t.Fatalf("write the comment's windows as main does: %v", err)
	}

	owed, listed := owedOrMarked(t, pool)
	if slices.Contains(owed, owner) {
		t.Errorf("windows_owed_at still owes the comment after main's write: %v", owed)
	}
	if got, ok := markGenerations(t, pool)[markOf(next, comment)]; !ok || got != marked {
		t.Errorf("after main's write the comment's mark is generation %d (held %v), want %d as the trigger left it", got, ok, marked)
	}
	if !slices.Contains(listed, owner) {
		t.Errorf("the window arm lists the marked owners %v, want the comment", listed)
	}
	main := setWindows(t, pool, 0, comment.row.kind, comment.ownerKey)
	if len(main) == 0 {
		t.Fatalf("main's write left the comment no window in the embeddings store")
	}
	if windows := setWindows(t, pool, next, comment.row.kind, comment.ownerKey); len(windows) != 0 {
		t.Fatalf("main's write wrote %v in the set", windows)
	}

	fixture.window(t, comment)
	want := map[string]string{"b1": withContext(comment.row.want, comment.text)}
	if got := windowTexts(setWindows(t, pool, next, comment.row.kind, comment.ownerKey)); !maps.Equal(got, want) {
		t.Errorf("this build's write left the set holding %q, want %q", got, want)
	}
	if after := setWindows(t, pool, 0, comment.row.kind, comment.ownerKey); !maps.EqualFunc(main, after, windowRow.untouched) {
		t.Errorf("this build's write of the marked comment rewrote the embeddings store's windows: %v, then %v", main, after)
	}
	if marks := setMarks(t, pool, next); slices.Contains(marks, owner) {
		t.Errorf("the set still holds the comment's mark after this build's write: %v", marks)
	}
}

// The delete of a post takes its windows out of every set: the embeddings store's, the new store's
// at text version 1 and at text version 2, with every mark of it, so no meaning search of any set
// finds it and no arm is owed it. The windows of the message beside it stay as they are.
//
// The control is the statement of main, which deletes the embeddings store's windows alone: the
// sets of the new store keep the deleted text.
func TestADeletedPostTakesItsRowsFromEverySet(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextOne, 1024}, textVersionSet{itemblocks.TextTwo, 1024})
	fixture.windowAll(t)
	pool := fixture.database.Pool
	ctx := context.Background()
	comment := fixture.owner(t, ItemComment.WindowKind(), onAnIssue)
	message := fixture.owner(t, ItemMessage.WindowKind(), onAnIssue)
	sets := append([]int64{0}, fixture.sets...)
	kept := map[int64]map[string]windowRow{}
	for _, set := range sets {
		if windows := setWindows(t, pool, set, comment.row.kind, comment.ownerKey); len(windows) == 0 {
			t.Fatalf("the comment holds no window in set %d before its delete", set)
		}
		kept[set] = setWindows(t, pool, set, message.row.kind, message.ownerKey)
	}

	deletedAt := time.Now().UTC()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			update comments set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid
		`, comment.id, deletedAt); err != nil {
			return err
		}
		// The delete's own writes, as api's clearDeletedPostBody makes them: the index of the
		// empty body, then the tombstone of what the index leaves of the old one.
		if _, err := IndexItem(ctx, tx, ItemComment, comment.id, "", text.Origins{}, deletedAt, nil, nil); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return TombstoneItem(b, ItemComment, comment.id)
		})
	}); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}

	for _, set := range sets {
		if windows := setWindows(t, pool, set, comment.row.kind, comment.ownerKey); len(windows) != 0 {
			t.Errorf("the deleted comment still holds the windows %v in set %d", windows, set)
		}
		if after := setWindows(t, pool, set, message.row.kind, message.ownerKey); !maps.EqualFunc(kept[set], after, windowRow.untouched) {
			t.Errorf("the comment's delete rewrote the message's windows in set %d: %v, then %v", set, kept[set], after)
		}
	}
	for mark := range markGenerations(t, pool) {
		if strings.HasSuffix(mark, " "+comment.ownerKey) {
			t.Errorf("the deleted comment is still marked: %s", mark)
		}
	}
	owed, marked := owedOrMarked(t, pool)
	if owner := comment.row.kind + " " + comment.ownerKey; slices.Contains(owed, owner) || slices.Contains(marked, owner) {
		t.Errorf("the window arm still lists the deleted comment: owed %v, marked %v", owed, marked)
	}
}

// itemTakenByTheArm reports whether the window arm would take an item in state for a set that holds
// none of its windows: the block index has reached it, its state row holding a sum or the item a
// current block (ItemsOwedWindows' predicate).
func itemTakenByTheArm(state windowState) bool {
	return state.sum != nil || state.block == currentBlock
}

// documentTakenByTheArm is itemTakenByTheArm for a document that needs windows in a new set:
// indexed at a version or holding a block. A retired document with neither is listed only to
// settle its obsolete marker and owes no window to backfill.
func documentTakenByTheArm(state documentWindowState) bool {
	return state.version != nil || state.block
}

// The backfill of a new set marks every owner the window arm would take for it, by the arm's own
// predicate, and no other: an owner the block index has reached, whatever the embeddings store
// holds of its windows and whatever windows_owed_at says, since the new set holds none of them. It
// does so for a set at text version 2 and for a set at text version 1 of another size alike, each
// in its own marks, paging past every page boundary. The arm, asked over the same rows, lists
// exactly those owners, by windows_owed_at or by the mark, and the retired unindexed document
// whose obsolete marker it must settle without writing windows.
//
// The control is a backfill that requires a current block, as the first window marker backfill
// did (INFRA-988): it marks no item indexed to no block, and the counts below fall short by those.
func TestTheBackfillMarksEveryOwnerTheArmWouldTakeForTheNewSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	items := newOwedWindowFixture(t, windowStates)
	documents := newOwedDocumentFixture(t, documentWindowStates)
	// The fixtures write no fillers of their own: the counts below take them in the first state,
	// which the arm takes, as the plan tests write them.
	for _, kind := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
		items.writeFillers(t, kind, windowStates[0])
	}
	documents.writeFillers(t, documentWindowStates[0])
	for _, set := range []textVersionSet{{itemblocks.TextTwo, 1536}, {itemblocks.TextOne, 1024}} {
		name := fmt.Sprintf("the set at text version %d and %d dimensions", set.version.Number(), set.dimension)

		itemSet := registerTextVersionSet(t, items.database.Pool, set)
		if _, err := MarkSetWindowOwners(ctx, items.database.Pool, itemSet, 7); err != nil {
			t.Fatalf("%s: backfill the items: %v", name, err)
		}
		marks := setMarks(t, items.database.Pool, itemSet)
		owed, marked := owedOrMarked(t, items.database.Pool)
		listed := slices.Concat(owed, marked)
		slices.Sort(listed)
		for _, kind := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
			taken := windowFixtureFillers
			for _, item := range items.items[kind] {
				mark := kind.WindowKind() + " " + kind.WindowOwnerKey(item.id)
				if itemTakenByTheArm(item.state) {
					taken++
				}
				if got := slices.Contains(marks, mark); got != itemTakenByTheArm(item.state) {
					t.Errorf("%s: the %s whose %s is marked = %v, want %v (%s)", name, kind, item.state.name, got, !got, item.state.comment)
				}
			}
			var ofKind int
			for _, mark := range marks {
				if strings.HasPrefix(mark, kind.WindowKind()+" ") {
					ofKind++
				}
			}
			if ofKind != taken {
				t.Errorf("%s: the backfill marked %d %ss, want the %d the arm would take, its fillers among them", name, ofKind, kind, taken)
			}
		}
		if !slices.Equal(listed, marks) {
			t.Errorf("%s: the window arm lists %d items owed or marked and the set holds %d marks, want the same owners", name, len(listed), len(marks))
		}

		documentSet := registerTextVersionSet(t, documents.database.Pool, set)
		if _, err := MarkSetWindowOwners(ctx, documents.database.Pool, documentSet, 7); err != nil {
			t.Fatalf("%s: backfill the documents: %v", name, err)
		}
		marks = setMarks(t, documents.database.Pool, documentSet)
		taken := documentWindowFillers
		wantListed := slices.Clone(marks)
		for _, document := range documents.documents {
			if documentTakenByTheArm(document.state) {
				taken++
			}
			if got := slices.Contains(marks, DocumentWindowKind+" "+document.id); got != documentTakenByTheArm(document.state) {
				t.Errorf("%s: the document %s is marked = %v, want %v", name, document.state.name, got, !got)
			}
			if document.state.owed && !documentTakenByTheArm(document.state) {
				wantListed = append(wantListed, DocumentWindowKind+" "+document.id)
			}
		}
		if len(marks) != taken {
			t.Errorf("%s: the backfill marked %d documents, want the %d the arm would take, its fillers among them", name, len(marks), taken)
		}
		owed, marked = owedOrMarked(t, documents.database.Pool)
		listed = slices.Concat(owed, marked)
		slices.Sort(listed)
		slices.Sort(wantListed)
		if !slices.Equal(listed, wantListed) {
			t.Errorf("%s: the window arm lists the documents %v owed or marked, want the set's marks and retired documents listed only to settle their markers %v", name, listed, wantListed)
		}
	}
}

// A backfill run twice rewrites nothing it marked, and the first run rewrites no mark a write made
// before it: a mark's generation is what a window write that read it deletes by, so a backfill that
// renewed it would keep an owner owed whose windows were just written. The second run marks nothing.
//
// The control is a backfill that renews a mark already there (on conflict do update): the trigger's
// mark takes a new generation, and the second run answers every owner again.
func TestTheBackfillRewritesNothingItMarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newOwedWindowFixture(t, windowStates)
	pool := fixture.database.Pool
	set := registerTextVersionSet(t, pool, textVersionSet{itemblocks.TextTwo, 1024})
	written := fixture.items[ItemComment][0]
	if _, err := pool.Exec(ctx, `update comment_block_state set windows_owed_at = now() where comment_id = $1::uuid`, written.id); err != nil {
		t.Fatalf("owe the comment its windows: %v", err)
	}
	byTheWrite := fmt.Sprintf("%d %s %s", set, ItemComment.WindowKind(), ItemComment.WindowOwnerKey(written.id))
	before := markGenerations(t, pool)[byTheWrite]
	if before == 0 {
		t.Fatalf("the write that owed the comment its windows left it unmarked in the set")
	}

	first, err := MarkSetWindowOwners(ctx, pool, set, 7)
	if err != nil {
		t.Fatal(err)
	}
	if first == 0 {
		t.Fatal("the first backfill marked nothing, so a second has nothing to leave alone and this test proves nothing")
	}
	marks := markGenerations(t, pool)
	if marks[byTheWrite] != before {
		t.Errorf("the backfill renewed the write's mark from generation %d to %d", before, marks[byTheWrite])
	}
	second, err := MarkSetWindowOwners(ctx, pool, set, 7)
	if err != nil {
		t.Fatal(err)
	}
	if second != 0 {
		t.Errorf("a second backfill marked %d owners, want none", second)
	}
	if again := markGenerations(t, pool); !maps.Equal(marks, again) {
		t.Errorf("a second backfill left the marks %v, want the %v it found", again, marks)
	}
}

// The backfill marks no owner a delete has taken. It marks from one snapshot of the state tables,
// so a delete that commits after that snapshot is one its insert cannot see and the owner's
// forget trigger cannot have cleaned up (embedding_windows_forget): the mark would be left for an
// owner the window arm never lists, since each of its reads joins the state row, and no write
// could clear it, so the set would never be recorded filled and search would never move to it.
// The page takes each owner's state row FOR KEY SHARE, so the delete and the backfill are
// ordered either way round (setOwnerPages).
//
// The two are held in lockstep: a delete of the comment takes its state row, by the cascade from
// the comment itself, and holds it; the backfill queues behind that row; the delete commits, and
// the backfill, under READ COMMITTED, finds the row gone and marks nothing of it. The control is
// a page that takes no row lock: it never queues, and it leaves a mark of the gone comment.
func TestTheBackfillMarksNoOwnerADeleteHasTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newTextVersionFixture(t)
	pool := fixture.database.Pool
	set := registerTextVersionSet(t, pool, textVersionSet{itemblocks.TextTwo, 1024})
	comment := fixture.owner(t, ItemComment.WindowKind(), onAnIssue)

	remove, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer remove.Rollback(ctx)
	if _, err := remove.Exec(ctx, `delete from comments where id = $1::uuid`, comment.id); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}

	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	var pid uint32
	if err := connection.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	backfilled := make(chan error, 1)
	go func() {
		_, err := MarkSetWindowOwners(ctx, connection, set, 7)
		backfilled <- err
	}()
	if err, answered := storetest.WaitForQueuedBehind(t, remove, pid, backfilled); answered {
		t.Fatalf("the backfill answered (%v) without waiting for the state row of the comment being deleted", err)
	}
	if err := remove.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the backfill", backfilled); err != nil {
		t.Fatalf("the backfill: %v", err)
	}
	marks := setMarks(t, pool, set)
	if len(marks) == 0 {
		t.Fatal("the backfill marked nothing at all, so a mark of the deleted comment would show nothing")
	}
	if slices.Contains(marks, comment.row.kind+" "+comment.ownerKey) {
		t.Errorf("the backfill marked the deleted comment: %v", marks)
	}
}

// A window write takes the marks it deletes in the mark order every statement takes them in,
// (set_id, kind, owner_key) (migration 20261130135509's header, embedding_windows_owed), so while
// it waits for an owner's mark in one set it holds none of that owner's marks in a later set, and
// a retitle, which renews both in that order, never waits on it while it waits on the retitle.
//
// The two transactions are held in lockstep. The window write reads the comment's marks in two
// sets at text version 2. A stand-in for a retitle then renews the mark of the first set, as a
// retitle's insert does, and holds it; the write's statement queues behind it. The stand-in then
// takes the mark of the second set with nowait, which fails if the waiting write holds it - the
// cycle Postgres breaks by failing one of the two - and commits. The write ends, deleting the
// mark of the second set, which it read and nothing renewed, and leaving the renewed one of the
// first.
//
// The control is the write's lock of its marks ordered the other way (`order by o.set_id desc`):
// it takes the second set's mark before it queues for the first, and the stand-in's nowait fails
// with "could not obtain lock on row in relation embedding_windows_owed".
func TestAWindowWriteTakesItsMarksInTheMarkOrder(t *testing.T) {
	t.Parallel()
	fixture := newTextVersionFixture(t, textVersionSet{itemblocks.TextTwo, 1024}, textVersionSet{itemblocks.TextTwo, 1536})
	first, second := fixture.sets[0], fixture.sets[1]
	pool := fixture.database.Pool
	ctx := context.Background()
	comment := fixture.owner(t, ItemComment.WindowKind(), onAnIssue)
	read := markGenerations(t, pool)
	if read[markOf(first, comment)] == 0 || read[markOf(second, comment)] == 0 {
		t.Fatalf("the comment's write left it marked %v, want a mark in each set", read)
	}

	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	var pid uint32
	if err := connection.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	arm, err := connection.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer arm.Rollback(ctx)
	write, found, aligned, err := readItemWindows(ctx, arm, ItemComment, comment.id)
	if err != nil || !found || !aligned || len(write.targets.sets) != 2 {
		t.Fatalf("the read step of the comment's windows = found %v, aligned %v, sets %+v (%v), want both sets owed", found, aligned, write.targets.sets, err)
	}

	retitle, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer retitle.Rollback(ctx)
	const theMark = `where set_id = $1 and kind = $2 and owner_key = $3`
	if _, err := retitle.Exec(ctx, `update embedding_windows_owed set generation = default `+theMark,
		first, comment.row.kind, comment.ownerKey); err != nil {
		t.Fatalf("renew the first set's mark: %v", err)
	}

	written := make(chan error, 1)
	go func() { written <- write.write(ctx, arm) }()
	if err, answered := storetest.WaitForQueuedBehind(t, retitle, pid, written); answered {
		t.Fatalf("the window write answered (%v) without waiting for the mark the stand-in renewed", err)
	}
	if _, err := retitle.Exec(ctx, `select 1 from embedding_windows_owed `+theMark+` for update nowait`,
		second, comment.row.kind, comment.ownerKey); err != nil {
		t.Errorf("while the window write waits for the first set's mark it holds the second set's: %v", err)
		// The failed statement leaves the stand-in aborted, holding its locks until it ends.
		_ = retitle.Rollback(ctx)
	} else if err := retitle.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the window write", written); err != nil {
		t.Fatalf("the window write: %v", err)
	}
	if err := arm.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	after := markGenerations(t, pool)
	if got, held := after[markOf(first, comment)]; !held || got == read[markOf(first, comment)] {
		t.Errorf("the first set's mark is generation %d (held %v) after the write, want the renewed one kept, not %d", got, held, read[markOf(first, comment)])
	}
	if got, held := after[markOf(second, comment)]; held {
		t.Errorf("the second set's mark is still held at generation %d after the write that read it", got)
	}
}
