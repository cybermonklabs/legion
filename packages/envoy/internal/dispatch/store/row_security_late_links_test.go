package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	linkingDocument = "6e000000-0000-4000-8000-000000000001"
	linkingPost     = "6e000000-0000-4000-8000-000000000002"
	linkingMessage  = "6e000000-0000-4000-8000-000000000003"
	linkingAsk      = "6e000000-0000-4000-8000-000000000004"

	insertHiddenIssue = `insert into issues (key, project_key, number, title, rank, created_by)
		values ('HIDE-1', 'HIDE', 1, 'Hidden', 'U', '{"kind":"user","id":"dave"}')`
)

// lateLinks write, for each table of links, the row that a public text makes for a link to the kind $1 and the id $2.
var lateLinks = []struct{ table, insert string }{
	{"ask_block_refs", `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
		values ('` + linkingAsk + `', 'b1', 'ask/` + linkingAsk + `#b1', $1, $2)`},
	{"block_refs", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ('` + linkingDocument + `', 'b1', 'OPEN/text#b1', $1, $2, 1)`},
	{"comment_block_refs", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		values ('` + linkingPost + `', 'b1', 'comment/` + linkingPost + `#b1', $1, $2)`},
	{"graph_tuples", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('comment', '` + linkingPost + `', 'mentions', $1, $2, now(), '{"kind":"user","id":"carol"}', 0)`},
	{"message_block_refs", `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
		values ('` + linkingMessage + `', 'b1', 'message/` + linkingMessage + `#b1', $1, $2)`},
	{"refs", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '` + linkingPost + `', $1, $2)`},
}

// openLateLinkStore holds a public text of each kind that can link, and an empty private project.
func openLateLinkStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), graphPropagationClasses()
	installPropagation(t, database, classes, graphRowSecurityTables...)
	const writer = `{"kind":"user","id":"carol"}`
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('OPEN', 'Open', 'carol', 'public'), ('HIDE', 'Hide', 'dave', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('OPEN-1', 'OPEN', 1, 'Visible', 'U', $1)`, writer)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'OPEN', 'text', 'Text', 'doc', $2)`, linkingDocument, writer)
	changeRow(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'OPEN-1', $2, 'A comment.')`, linkingPost, writer)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'OPEN-1', $2, 'A message.')`, linkingMessage, writer)
	changeRow(t, database, `insert into asks (id, issue_key, author, question, options, urgency) values ($1, 'OPEN-1', $2, 'A question?', '[]', 'med')`, linkingAsk, writer)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment', $1, 'comment', 'project', 'live', now(), $2, 0)`, linkingPost, writer)
	return database, classes
}

type lateLinkState struct{ agrees, outside, member bool }

// readLateLink says whether the row of a link holds the keys that the comparison expects, and who can read the row: a full
// member of the deployment outside the private project, and one in it.
func readLateLink(t *testing.T, database *Store, classes RowSecurityList, table, kind, id string) lateLinkState {
	t.Helper()
	metadata, err := RowSecurityMetadataFor(classes, table)
	if err != nil {
		t.Fatal(err)
	}
	admits := func(projects string) string {
		predicate, err := RowSecurityPredicate(classes, table, "t", RowSecurityViewer{Projects: "'" + projects + "'::text[]", Open: "true", Parties: "'{}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		return "(" + predicate + ")"
	}
	var state lateLinkState
	if err := database.Pool.QueryRow(t.Context(), `select (`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`), `+
		admits("{OPEN}")+`, `+admits("{HIDE,OPEN}")+` from `+table+` t where to_kind = $1 and to_id = $2`, kind, id).
		Scan(&state.agrees, &state.outside, &state.member); err != nil {
		t.Fatalf("read the link from %s to %s %s: %v", table, kind, id, err)
	}
	return state
}

func TestALinkWrittenBeforeItsItemTakesTheItemsProtection(t *testing.T) {
	t.Parallel()
	const insertDocument = `insert into artifacts (project_key, slug, name, kind, created_by) values ('HIDE', $1, 'Hidden', 'doc', '{"kind":"user","id":"dave"}')`
	items := []struct {
		name, kind, id, table, insert string
		args                          []any
		private                       bool
	}{
		{name: "an issue", kind: "issue", id: "HIDE-1", table: "issues", insert: insertHiddenIssue, private: true},
		{name: "a document", kind: "artifact", id: "HIDE/plan", table: "artifacts", insert: insertDocument, args: []any{"plan"}, private: true},
		{name: "a block of a document", kind: "block", id: "HIDE/notes#b1", table: "artifacts", insert: insertDocument, args: []any{"notes"}, private: true},
		{name: "a component", kind: "component", id: "HIDE/api", table: "components", private: true,
			insert: `with source as (insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
					values ('HIDE', 'acme/hide', 'main', 1, '{"kind":"user","id":"dave"}') returning id),
				snapshot as (insert into architecture_snapshots (project_key, commit, files) values ('HIDE', 'c1', '{}') returning id)
				insert into components (project_key, id, title, prose, snapshot_id, source_id)
				select 'HIDE', 'api', 'Hidden', '', snapshot.id, source.id from source, snapshot`},
		{name: "a kind of lens", kind: "lens_kind", id: "later-kind", table: "graph_nodes",
			insert: `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('lens_kind', 'later-kind', 'lens_kind', 'project', 'live', now(), '{"kind":"system","id":"lens-catalogue"}', 0)`},
	}
	for _, passes := range []bool{true, false} {
		t.Run(map[bool]string{true: "the insert passes its keys", false: "the insert passes nothing"}[passes], func(t *testing.T) {
			t.Parallel()
			database, classes := openLateLinkStore(t)
			for _, item := range items {
				for _, link := range lateLinks {
					changeRow(t, database, link.insert, item.kind, item.id)
				}
				if !passes {
					changeRow(t, database, WithoutInsertStepForTest(item.table))
				}
			}
			for _, item := range items {
				changeRow(t, database, item.insert, item.args...)
				want := lateLinkState{agrees: passes, outside: !passes || !item.private, member: true}
				for _, link := range lateLinks {
					if state := readLateLink(t, database, classes, link.table, item.kind, item.id); state != want {
						t.Errorf("%s to %s: %+v, want %+v", link.table, item.name, state, want)
					}
				}
			}
		})
	}
}

// TestTheComparisonFindsALinkThatOverlapsTheInsertOfItsItem covers the one order that the insert cannot repair: neither
// transaction sees the other's row.
func TestTheComparisonFindsALinkThatOverlapsTheInsertOfItsItem(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name      string
		itemFirst bool
	}{
		{"the text writes first", false},
		{"the issue writes first", true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			database, classes := openLateLinkStore(t)
			ctx := testwait.Context(t)
			begin := func() pgx.Tx {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			text, item := begin(), begin()
			writeText := func() {
				for _, link := range lateLinks {
					if _, err := text.Exec(ctx, link.insert, "issue", "HIDE-1"); err != nil {
						t.Fatalf("link from %s: %v", link.table, err)
					}
				}
			}
			if !order.itemFirst {
				writeText()
			}
			if _, err := item.Exec(ctx, insertHiddenIssue); err != nil {
				t.Fatal(err)
			}
			if order.itemFirst {
				writeText()
			}
			for _, tx := range []pgx.Tx{text, item} {
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			want := lateLinkState{outside: true, member: true}
			for _, link := range lateLinks {
				if state := readLateLink(t, database, classes, link.table, "issue", "HIDE-1"); state != want {
					t.Errorf("%s: %+v, want %+v", link.table, state, want)
				}
			}
		})
	}
}
