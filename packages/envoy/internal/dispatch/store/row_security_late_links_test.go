package store

import (
	"fmt"
	"slices"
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

func openLateLinkStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), graphPropagationClasses()
	installPropagation(t, database, classes, graphRowSecurityTables...)
	const writer = `{"kind":"user","id":"carol"}`
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('OPEN', 'Open', 'carol', 'public'), ('HIDE', 'Hide', 'dave', 'private'), ('FAR', 'Far', 'dave', 'private')`)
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

func readLateLink(t *testing.T, database *Store, classes RowSecurityList, table, kind, id string) lateLinkState {
	t.Helper()
	metadata, err := RowSecurityMetadataFor(classes, table)
	if err != nil {
		t.Fatal(err)
	}
	admits := func(projects string) string { return admitsLink(t, classes, table, projects) }
	var state lateLinkState
	if err := database.Pool.QueryRow(t.Context(), `select (`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`), `+
		admits("{OPEN}")+`, `+admits("{HIDE,OPEN}")+` from `+table+` t where to_kind = $1 and to_id = $2`, kind, id).
		Scan(&state.agrees, &state.outside, &state.member); err != nil {
		t.Fatalf("read the link from %s to %s %s: %v", table, kind, id, err)
	}
	return state
}

func admitsLink(t *testing.T, classes RowSecurityList, table, projects string) string {
	t.Helper()
	predicate, err := RowSecurityPredicate(classes, table, "t", RowSecurityViewer{Projects: "'" + projects + "'::text[]", Open: "true", Parties: "'{}'::text[]"})
	if err != nil {
		t.Fatal(err)
	}
	return "(" + predicate + ")"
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

// TestTheComparisonFindsALinkThatOverlapsTheInsertOfItsItem stores a link from each table and the issue that it names in two
// transactions at once, in both orders. The later one waits for the other and sees its row, so the link takes the issue's
// project. In the control the insert of the issue takes no lock on its name: neither transaction then sees the other's row,
// and the comparison finds each link.
func TestTheComparisonFindsALinkThatOverlapsTheInsertOfItsItem(t *testing.T) {
	t.Parallel()
	const insertIssue = `insert into issues (key, project_key, number, title, rank, created_by)
		values ($1, 'HIDE', split_part($1, '-', 2)::int, 'Hidden', 'V', '{"kind":"user","id":"dave"}')`
	for _, issueFirst := range []bool{false, true} {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("issue first %t, control %t", issueFirst, control), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database, classes := openLateLinkStore(t)
				if control {
					changeRow(t, database, `drop trigger issues_value_lock on issues`)
				}
				for place, link := range lateLinks {
					issue := fmt.Sprintf("HIDE-%d", place+1)
					statements := []storedStatement{{link.insert, []any{"issue", issue}}, {insertIssue, []any{issue}}}
					if issueFirst {
						slices.Reverse(statements)
					}
					first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					if _, err := first.Exec(ctx, statements[0].sql, statements[0].args...); err != nil {
						t.Fatalf("%s: the first transaction: %v", link.table, err)
					}
					stored := startRowSecurityStatement(t, ctx, second, statements[1].sql, statements[1].args...)
					err, early := awaitBlockedBy(t, database, firstPID, secondPID, stored)
					if early != control || err != nil {
						t.Fatalf("%s: the second statement answered before the first transaction ended: %t (%v), want %t", link.table, early, err, control)
					}
					if err := first.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if !early {
						if err := testwait.Receive(t, "the second statement", stored); err != nil {
							t.Fatalf("%s: the second transaction: %v", link.table, err)
						}
					}
					if err := second.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if state, want := readLateLink(t, database, classes, link.table, "issue", issue), (lateLinkState{agrees: !control, outside: control, member: true}); state != want {
						t.Errorf("%s: %+v, want %+v", link.table, state, want)
					}
				}
			})
		}
	}
}
