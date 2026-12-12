package refs

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The references read (Closure) tests whether the acting person may see each node of the issue's
// own content, and each block a link of that content is read at, off graph_nodes_hidden: the
// store's rows of the nodes a predicate may refuse (unhiddenKind), which hold no node of this
// fixture. It reads no node's own row through graph_nodes' primary key, which costs a probe of the
// whole store for every comment and every block of the issue, two for each comment of the in
// statement, which reads the comments once for themselves and once for their blocks.
//
// The issue holds 20 comments of 3 blocks each, a document of 10 blocks and a message of 2. One
// comment links a document of the project, a block of that document links the issue's document and
// a block of one comment, and a comment of another issue links the issue, so each statement reads
// link rows. Each statement is explained as Closure sent it, under each plan-cache mode, with
// sequential scans off because a fixture this small is read fastest whole, and bitmap scans off so
// each scan names its index. Hash and merge joins are also off (explaintest.ExplainAfter).
//
// Control: the check fails on VisibleKind over the issue's comments, whose plan probes
// graph_nodes_pkey once for each comment.
func TestTheReferencesReadTestsItsOwnNodesOffTheHiddenNodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "HIDE")
	createReferenceIssue(t, tx, "HIDE-1", "HIDE")
	spec, specKey := createReferenceArtifact(t, tx, "HIDE-1", "HIDE", "spec")
	for block := range 10 {
		id := "b" + strconv.Itoa(block)
		insertDocumentBlock(t, tx, spec, id, specKey+"#"+id)
	}
	cited, citedKey := createReferenceArtifact(t, tx, "", "HIDE", "cited-md")
	insertDocumentBlock(t, tx, cited, "c1", citedKey+"#c1")
	var comments []string
	for range 20 {
		comment := createReferenceComment(t, tx, "HIDE-1")
		for block := range 3 {
			insertHiddenFixtureCommentBlock(t, tx, comment, "b"+strconv.Itoa(block), block)
		}
		comments = append(comments, comment)
	}
	insertReference(t, tx, "comment", comments[0], "artifact", citedKey)
	insertHiddenFixtureBlockLink(t, tx, cited, "c1", citedKey+"#c1", "block", specKey+"#b0")
	insertHiddenFixtureBlockLink(t, tx, cited, "c1", citedKey+"#c1", "comment_block", "comment/"+comments[1]+"#b0")
	createReferenceProject(t, tx, "CITE")
	createReferenceIssue(t, tx, "CITE-1", "CITE")
	insertReference(t, tx, "comment", createReferenceComment(t, tx, "CITE-1"), "issue", "HIDE-1")
	var message string
	if err := tx.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ('HIDE-1', '{"kind":"user","id":"alice"}', 'a message')
		returning id::text
	`).Scan(&message); err != nil {
		t.Fatalf("create the message: %v", err)
	}
	for block := range 2 {
		id := "b" + strconv.Itoa(block)
		if _, err := tx.Exec(ctx, `
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, $2, 'message/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt', now(), now())
		`, message, id, block); err != nil {
			t.Fatalf("index block %s of the message: %v", id, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}

	read, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references read: %v", err)
	}
	defer read.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: read}
	who := model.Actor{Kind: "user", ID: "bob"}
	references, err := Closure(ctx, recorded, who, "HIDE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the references of HIDE-1: %v", err)
	}
	if len(references.Links) == 0 || len(references.LinkedFrom) == 0 {
		t.Fatalf("the references of HIDE-1 = %d links and %d linked from; the fixture writes a link out and links in, so a plan read over no link row would prove nothing",
			len(references.Links), len(references.LinkedFrom))
	}
	_ = read.Rollback(ctx)

	scansOff := []explaintest.Statement{
		{SQL: "set local enable_seqscan = off"},
		{SQL: "set local enable_bitmapscan = off"},
	}
	request := storetest.Request(t, database)
	plan := func(statement explaintest.Statement, mode string, requestRole bool) json.RawMessage {
		queryCtx, pool := ctx, database.Pool
		if requestRole {
			queryCtx = store.WithViewer(ctx, model.Viewer{Person: "bob", Open: true, Sees: []string{"HIDE", "CITE"}, AnyPrivate: true})
			pool = request.Pool
		}
		return explaintest.ExplainAfter(t, queryCtx, pool, scansOff, statement, mode, "json")
	}
	for _, statement := range []struct {
		name string
		sent explaintest.Statement
	}{
		{"the out statement", recorded.Holding(t, "sources (kind, id)")},
		{"the in statement", recorded.Holding(t, "targets (kind, id)")},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			for _, requestRole := range []bool{false, true} {
				name := statement.name + " under " + mode
				if requestRole {
					name += " as dispatch_app with a private project"
				}
				requireNoReadOfNodeRows(t, name, plan(statement.sent, mode, requestRole))
			}
		}
	}

	control := explaintest.Statement{
		SQL:  `select x.id from comments x where x.issue_key = $1 and ` + VisibleKind("comment", `x.id::text`, "$2"),
		Args: []any{"HIDE-1", VisibilityArg(who)},
	}
	for _, mode := range explaintest.PlanCacheModes {
		for _, requestRole := range []bool{false, true} {
			controlPlan := plan(control, mode, requestRole)
			explaintest.RequireControlFails(t, "VisibleKind over HIDE-1's comments under "+mode, "the control",
				"a test of each node off its own row from one off the hidden nodes", controlPlan,
				func(check testing.TB) { requireNoReadOfNodeRows(check, "the control under "+mode, controlPlan) })
		}
	}
}

// requireNoReadOfNodeRows fails t for each scan of graph_nodes in plan that ran and read the
// store's rows other than through graph_nodes_hidden.
func requireNoReadOfNodeRows(t testing.TB, name string, plan json.RawMessage) {
	t.Helper()
	for _, scan := range explaintest.Scans(t, plan) {
		if scan.Relation == "graph_nodes" && scan.Index != "graph_nodes_hidden" && scan.Loops > 0 {
			t.Errorf("%s reads graph_nodes through %q %v times, under %q: a test of a node reads graph_nodes_hidden\n%s",
				name, scan.Index, scan.Loops, scan.Subplan, explaintest.Outline(t, plan))
		}
	}
}

func insertHiddenFixtureCommentBlock(t *testing.T, tx pgx.Tx, comment, block string, position int) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
		values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt', 1, now())
	`, comment, block, position); err != nil {
		t.Fatalf("index block %s of comment %s: %v", block, comment, err)
	}
}

func insertHiddenFixtureBlockLink(t *testing.T, tx pgx.Tx, artifact, block, fromNode, toKind, toID string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, $2, $3, $4, $5, 1)
	`, artifact, block, fromNode, toKind, toID); err != nil {
		t.Fatalf("link %s to %s %s: %v", fromNode, toKind, toID, err)
	}
}
