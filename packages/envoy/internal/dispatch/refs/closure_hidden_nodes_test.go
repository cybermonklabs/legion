package refs

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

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
	who := recordedReader(t, read, model.Actor{Kind: "user", ID: "bob"})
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
	plan := func(statement explaintest.Statement, mode string) json.RawMessage {
		return explaintest.ExplainAfter(t, ctx, database.Pool, scansOff, statement, mode, "json")
	}
	for _, statement := range []struct {
		name string
		sent explaintest.Statement
	}{
		{"the out statement", recorded.Holding(t, "sources (kind, id)")},
		{"the in statement", recorded.Holding(t, "targets (kind, id)")},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			requireNoReadOfNodeRows(t, statement.name+" under "+mode, plan(statement.sent, mode))
		}
	}

	control := explaintest.Statement{
		SQL:  `select x.id from comments x where x.issue_key = $1 and ` + VisibleKind("comment", `x.id::text`, "$2"),
		Args: []any{"HIDE-1", VisibilityArg(who)},
	}
	for _, mode := range explaintest.PlanCacheModes {
		controlPlan := plan(control, mode)
		explaintest.RequireControlFails(t, "VisibleKind over HIDE-1's comments under "+mode, "the control",
			"a test of each node off its own row from one off the hidden nodes", controlPlan,
			func(check testing.TB) { requireNoReadOfNodeRows(check, "the control under "+mode, controlPlan) })
	}
}

func TestTheClosureVisibilityPredicatesKeepRequestProtectionAndBackgroundAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := prefixFixture(t)
	createReferenceProject(t, tx, "HIDE")
	createReferenceIssue(t, tx, "HIDE-1", "HIDE")
	for _, statement := range []string{
		`update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-2', 'CORE', 2, 'Visible copy', '{"kind":"user","id":"alice"}', 'V'),
			('CORE-3', 'CORE', 3, 'No copy', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Author only', '{"kind":"user","id":"alice"}', 'X')`,
		`delete from graph_nodes where kind = 'issue' and id in ('CORE-1', 'CORE-2', 'CORE-3', 'CORE-4', 'HIDE-1')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('issue', 'CORE-2', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("seed closure visibility: %v", err)
		}
	}
	reserveForAuthor(t, tx, "issue", "CORE-4")
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
			subject_project, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties) values
			('issue', 'CORE-1', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0,
			 'CORE', '{HIDE}', false, '{}', '{HIDE}', false, '{}')`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("seed copied closure protection: %v", err)
		}
	}
	forms := []struct {
		name, predicate string
		unknown         bool
	}{
		{"kind", unhiddenKind("issue", "$1::text", "$2") + ` and $3::text = 'issue'`, false},
		{"end", unhiddenEnd(AnyKind, "$3::text", "$1::text", true, "$2"), true},
		{"node", unhiddenNode("$3::text", "$1::text", "$2"), false},
	}
	for _, request := range []bool{false, true} {
		if request {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				t.Fatal(err)
			}
		}
		for _, person := range []string{"alice", "bob"} {
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', 'CORE', true),
				set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', $1, true),
				set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`, person); err != nil {
				t.Fatal(err)
			}
			who := VisibilityArg(model.Actor{Kind: "user", ID: person})
			for _, row := range []struct {
				id   string
				want bool
			}{
				{"CORE-1", !request},
				{"CORE-2", true},
				{"CORE-3", true},
				{"CORE-4", person == "alice"},
				{"HIDE-1", !request},
				{"MISSING-1", !request},
			} {
				for _, form := range forms {
					var got bool
					if err := tx.QueryRow(ctx, `select `+form.predicate, row.id, who, "issue").Scan(&got); err != nil {
						t.Fatalf("%s of %s as %s (request=%t): %v", form.name, row.id, person, request, err)
					}
					if got != row.want {
						t.Errorf("%s of %s as %s (request=%t) = %t, want %t", form.name, row.id, person, request, got, row.want)
					}
				}
			}
			for _, form := range forms {
				predicate := form.predicate
				if form.name == "kind" {
					predicate = unhiddenKind("unknown_closure_kind", "$1::text", "$2") + ` and $3::text = 'unknown_closure_kind' and $2::jsonb is not null and $1::text is not null`
				}
				var got bool
				if err := tx.QueryRow(ctx, `select `+predicate, "missing", who, "unknown_closure_kind").Scan(&got); err != nil {
					t.Fatalf("%s of an unknown kind as %s (request=%t): %v", form.name, person, request, err)
				}
				if want := form.unknown && !request; got != want {
					t.Errorf("%s of an unknown kind as %s (request=%t) = %t, want %t", form.name, person, request, got, want)
				}
			}
		}
	}
}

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
