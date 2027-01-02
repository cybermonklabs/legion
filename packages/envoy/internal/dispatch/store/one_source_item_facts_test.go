package store

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const (
	factsDocument        = "70000000-0000-4000-8000-00000000000a"
	factsOtherDocument   = "70000000-0000-4000-8000-00000000000b"
	factsMovedDocument   = "70000000-0000-4000-8000-00000000000c"
	factsComment         = "80000000-0000-4000-8000-000000000001"
	factsDocumentComment = "80000000-0000-4000-8000-000000000002"
	factsDirectPost      = "80000000-0000-4000-8000-000000000003"
	factsNewComment      = "80000000-0000-4000-8000-000000000004"
	factsAsk             = "90000000-0000-4000-8000-000000000001"
	factsBlockAsk        = "90000000-0000-4000-8000-000000000002"
	factsNewAsk          = "90000000-0000-4000-8000-000000000003"
	factsQuotingBlockAsk = "90000000-0000-4000-8000-000000000004"
	factsCommentGuard    = "comments_follow_graph"
	factsAskGuard        = "asks_follow_graph"
)

func itemNodeSQL(kind, id string) string {
	return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('` + kind + `', '` + id + `', '` + kind + `', 'project', 'live', '` + factsAskedAt + `', '` + factsAsker + `', 0, 'BAR');`
}

func documentFactSQL(kind, id, relation, address string, asserted bool) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
		('` + kind + `', '` + id + `', '` + relation + `', 'artifact', '` + address + `', '` + factsAskedAt + `', '{}', 0, ` + strconv.FormatBool(asserted) + `);`
}

func statedDocumentSQL(kind, id, relation string) string {
	return documentFactSQL(kind, id, relation, "BAR-1/a", false) + documentFactSQL(kind, id, relation, "BAR-1/a", true)
}

func commentRowSQL(id, authorAndTime string) string {
	return `insert into comments (id, node_kind, node_address, artifact_id, body, author, created_at) values ('` + id + `', 'comment', '` + id + `', '` + factsDocument + `', 'b', ` + authorAndTime + `);`
}

func askRowSQL(id, authorAndTime string) string {
	return `insert into asks (id, node_kind, node_address, artifact_id, question, author, created_at) values ('` + id + `', 'ask', '` + id + `', '` + factsDocument + `', 'q', ` + authorAndTime + `);`
}

func withoutLink(kind, id, row string) string {
	return strings.Replace(row, `'`+kind+`', '`+id+`'`, `null, null`, 1)
}

func dropNodeKeySQL(kind string) string {
	return `alter table ` + kind + `s drop constraint ` + kind + `s_node;`
}

func linkItemSQL(kind, id string) string {
	return `update ` + kind + `s set node_kind = '` + kind + `', node_address = '` + id + `' where id = '` + id + `';`
}

const (
	movedDocumentRowSQL  = `insert into artifacts (id, issue_key, project_key, slug, name, kind, ref_key, created_by) values ('` + factsMovedDocument + `', 'BAR-1', 'BAR', 'c', 'c.md', 'doc', 'BAR-1/c', '{}');`
	moveDocumentSQL      = `update artifacts set slug = 'moved' where id = '` + factsMovedDocument + `';`
	renumberDocumentSQL  = `update artifacts set id = '70000000-0000-4000-8000-00000000000d' where id = '` + factsMovedDocument + `';`
	newQuotingCommentSQL = `insert into comments (id, node_kind, node_address, issue_key, body, anchor, author, created_at) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'BAR-1', 'b', '{"artifact_id":"` + factsMovedDocument + `"}', ` + authorAndTimeGiven + `);`
)

func quotingCommentSQL() string {
	return itemNodeSQL("comment", factsNewComment) + documentFactSQL("comment", factsNewComment, "anchored_to", "BAR-1/c", true) + newQuotingCommentSQL
}

func seedItems(t *testing.T, database *Store) {
	t.Helper()
	const quote = `{"artifact_id":"{70000000-0000-4000-8000-00000000000A}","quote":"q"}`
	execFixture(t, t.Context(), database, "seed comments and questions", `
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('BAR-1', 'BAR', 1, 't', 'todo', '{}', 'a0');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, ref_key, created_by) values
			('`+factsDocument+`', 'BAR-1', 'BAR', 'a', 'a.md', 'doc', 'BAR-1/a', '{}'),
			('`+factsOtherDocument+`', 'BAR-1', 'BAR', 'b', 'b.md', 'doc', 'BAR-1/b', '{}');`+
		itemNodeSQL("comment", factsComment)+statedDocumentSQL("comment", factsComment, "anchored_to")+`
		insert into comments (id, node_kind, node_address, issue_key, body, anchor, author, created_at) values ('`+factsComment+`', 'comment', '`+factsComment+`', 'BAR-1', 'b', '`+quote+`', `+authorAndTimeGiven+`);`+
		itemNodeSQL("comment", factsDocumentComment)+statedDocumentSQL("comment", factsDocumentComment, "owned_by")+commentRowSQL(factsDocumentComment, authorAndTimeGiven)+
		itemNodeSQL("comment", factsDirectPost)+documentFactSQL("comment", factsDirectPost, "mentions", "BAR-1/a", true)+`
		insert into comments (id, node_kind, node_address, direct_session_id, body, author, created_at) values ('`+factsDirectPost+`', 'comment', '`+factsDirectPost+`', 's1', 'b', `+authorAndTimeGiven+`);`+
		itemNodeSQL("ask", factsAsk)+statedDocumentSQL("ask", factsAsk, "anchored_to")+`
		insert into asks (id, node_kind, node_address, issue_key, question, anchor, author, created_at) values ('`+factsAsk+`', 'ask', '`+factsAsk+`', 'BAR-1', 'q', '`+quote+`', `+authorAndTimeGiven+`);`+
		itemNodeSQL("ask", factsBlockAsk)+statedDocumentSQL("ask", factsBlockAsk, "owned_by")+statedDocumentSQL("ask", factsBlockAsk, "part_of")+
		statedDocumentSQL("ask", factsBlockAsk, "anchored_to")+`
		insert into asks (id, node_kind, node_address, artifact_id, question, block_id, block_artifact_id, author, created_at) values
			('`+factsBlockAsk+`', 'ask', '`+factsBlockAsk+`', '`+factsDocument+`', 'q', 'q1', '`+factsDocument+`', `+authorAndTimeGiven+`);`+
		itemNodeSQL("ask", factsQuotingBlockAsk)+documentFactSQL("ask", factsQuotingBlockAsk, "part_of", "BAR-1/b", true)+statedDocumentSQL("ask", factsQuotingBlockAsk, "anchored_to")+`
		insert into asks (id, node_kind, node_address, issue_key, question, block_id, block_artifact_id, anchor, author, created_at) values
			('`+factsQuotingBlockAsk+`', 'ask', '`+factsQuotingBlockAsk+`', 'BAR-1', 'q', 'q2', '`+factsOtherDocument+`', '`+quote+`', `+authorAndTimeGiven+`)`)
}

func itemsOf(t *testing.T, database *Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(E'\n',
		(select string_agg(to_jsonb(c)::text, E'\n' order by c.id) from comments c),
		(select string_agg(to_jsonb(a)::text, E'\n' order by a.id) from asks a),
		(select string_agg(to_jsonb(n)::text, E'\n' order by n.kind, n.id) from graph_nodes n where n.kind in ('ask', 'comment')),
		(select string_agg(to_jsonb(f)::text, E'\n' order by f.seq) from graph_tuples f where f.from_kind in ('ask', 'comment')))`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestOneSourceFactsRefuseAnItemWhereOneSideChangesAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	comment, ask := ` where id = '`+factsComment+`'`, ` where id = '`+factsAsk+`'`
	elsewhere := `anchor = jsonb_set(anchor, '{artifact_id}', '"` + factsOtherDocument + `"')`
	type refusal struct{ name, write, constraint, id string }
	refusals := []refusal{
		{"a comment without a node", `insert into comments (id, issue_key, author, body) values ('` + factsNewComment + `', 'BAR-1', '{}', 'b')`, factsCommentGuard, factsNewComment},
		{"a new comment of another author", itemNodeSQL("comment", factsNewComment) + `insert into comments (id, node_kind, node_address, issue_key, author, body, created_at) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'BAR-1', '{}', 'b', null)`, factsCommentGuard, factsNewComment},
		{"a new comment that names no time", itemNodeSQL("comment", factsNewComment) + `insert into comments (id, node_kind, node_address, issue_key, body) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'BAR-1', 'b')`, factsCommentGuard, factsNewComment},
		{"a new comment on a document that the graph lacks", itemNodeSQL("comment", factsNewComment) + commentRowSQL(factsNewComment, authorAndTimeFilled), factsCommentGuard, factsNewComment},
		{"the author of a comment", `update comments set author = '{}'` + comment, factsCommentGuard, factsComment},
		{"the time of a comment", `update comments set created_at = created_at + interval '1 microsecond'` + comment, factsCommentGuard, factsComment},
		{"the document of a comment", `update comments set artifact_id = '` + factsOtherDocument + `' where id = '` + factsDocumentComment + `'`, factsCommentGuard, factsDocumentComment},
		{"the document that a comment quotes", `update comments set ` + elsewhere + comment, factsCommentGuard, factsComment},
		{"a comment that quotes nothing any more", `update comments set anchor = null` + comment, factsCommentGuard, factsComment},
		{"the id of a comment", `delete from comment_block_state; update comments set id = '` + factsNewComment + `'` + comment, factsCommentGuard, factsNewComment},
		{"a question without a node", `insert into asks (id, issue_key, author, question) values ('` + factsNewAsk + `', 'BAR-1', '{}', 'q')`, factsAskGuard, factsNewAsk},
		{"a new question of another author", itemNodeSQL("ask", factsNewAsk) + `insert into asks (id, node_kind, node_address, issue_key, author, question, created_at) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', '{}', 'q', null)`, factsAskGuard, factsNewAsk},
		{"a new question that names no time", itemNodeSQL("ask", factsNewAsk) + `insert into asks (id, node_kind, node_address, issue_key, question) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', 'q')`, factsAskGuard, factsNewAsk},
		{"a new question on a document that the graph lacks", itemNodeSQL("ask", factsNewAsk) + askRowSQL(factsNewAsk, authorAndTimeFilled), factsAskGuard, factsNewAsk},
		{"the author of a question", `update asks set author = '{}'` + ask, factsAskGuard, factsAsk},
		{"the time of a question", `update asks set created_at = created_at + interval '1 microsecond'` + ask, factsAskGuard, factsAsk},
		{"the document of a question", `update asks set artifact_id = '` + factsOtherDocument + `' where id = '` + factsBlockAsk + `'`, factsAskGuard, factsBlockAsk},
		{"the document of a question's block", `update asks set block_artifact_id = '` + factsOtherDocument + `' where id = '` + factsBlockAsk + `'`, factsAskGuard, factsBlockAsk},
		{"the document that a question quotes", `update asks set ` + elsewhere + ask, factsAskGuard, factsAsk},
		{"the document that a question in a block quotes", `update asks set ` + elsewhere + ` where id = '` + factsQuotingBlockAsk + `'`, factsAskGuard, factsQuotingBlockAsk},
		{"a word for the document that a question in a block quotes", `update asks set anchor = jsonb_set(anchor, '{artifact_id}', '"word"') where id = '` + factsQuotingBlockAsk + `'`, factsAskGuard, factsQuotingBlockAsk},
		{"the block of a question that quotes another document", `update asks set block_artifact_id = '` + factsDocument + `' where id = '` + factsQuotingBlockAsk + `'`, factsAskGuard, factsQuotingBlockAsk},
		{"the id of a question", `delete from ask_block_state; update asks set id = '` + factsNewAsk + `'` + ask, factsAskGuard, factsNewAsk},
		{"a document for a post that has none", documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/a", true), factsCommentGuard, factsDirectPost},
		{"two documents for a post that has none", documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/a", true) + documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/b", true), factsCommentGuard, factsDirectPost},
		{"a second document, of a lower id, for the block of a question", documentFactSQL("ask", factsQuotingBlockAsk, "part_of", "BAR-1/a", true), factsAskGuard, factsQuotingBlockAsk},
		{"an address without a document for a post that has none", documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/gone", true), factsCommentGuard, factsDirectPost},
		{"a mention that becomes the document of a post", `update graph_tuples set kind = 'owned_by' where from_id = '` + factsDirectPost + `'`, factsCommentGuard, factsDirectPost},
	}
	for _, item := range []struct{ name, kind, id, another, newRow, newID, constraint string }{
		{"a comment", "comment", factsDirectPost, factsComment, commentRowSQL(factsNewComment, authorAndTimeGiven), factsNewComment, factsCommentGuard},
		{"a question", "ask", factsAsk, factsBlockAsk, askRowSQL(factsNewAsk, authorAndTimeGiven), factsNewAsk, factsAskGuard},
	} {
		node := ` where kind = '` + item.kind + `' and id = '` + item.id + `'`
		row := ` where id = '` + item.id + `'`
		refusals = append(refusals,
			refusal{"no node named by " + item.name, `update ` + item.kind + `s set node_kind = null, node_address = null` + row, item.constraint, item.id + " differs from the graph: node_kind, node_address"},
			refusal{"the node of another item named by " + item.name, `update ` + item.kind + `s set node_address = '` + item.another + `'` + row, item.constraint, item.id + " differs from the graph: node_address"},
			refusal{"a node of another kind named by " + item.name, `update ` + item.kind + `s set node_kind = 'interaction', node_address = '` + factsRun + `'` + row, item.constraint, item.id + " differs from the graph: node_kind, node_address"},
			refusal{"no node named by " + item.name + " that is new", itemNodeSQL(item.kind, item.newID) + documentFactSQL(item.kind, item.newID, "owned_by", "BAR-1/a", true) + withoutLink(item.kind, item.newID, item.newRow),
				item.constraint, item.newID + " differs from the graph: node_kind, node_address"},
			refusal{"the author on the node of " + item.name, `update graph_nodes set made_by = '{}'` + node, item.constraint, item.id},
			refusal{"the time on the node of " + item.name, `update graph_nodes set made_at = made_at + interval '1 microsecond'` + node, item.constraint, item.id},
			refusal{"the node of " + item.name + " removed", dropNodeKeySQL(item.kind) + `delete from graph_nodes` + node, item.constraint, item.id},
			refusal{"the node of " + item.name + " under another id", dropNodeKeySQL(item.kind) + `update graph_nodes set id = '` + factsOther + `'` + node, item.constraint, item.id},
			refusal{"the node of " + item.name + " under another kind", dropNodeKeySQL(item.kind) + `update graph_nodes set kind = 'x'` + node, item.constraint, item.id})
	}
	for _, document := range []struct{ name, kind, id, relation, constraint string }{
		{"the document of a comment", "comment", factsDocumentComment, "owned_by", factsCommentGuard},
		{"the document that a comment quotes", "comment", factsComment, "anchored_to", factsCommentGuard},
		{"the document of a question", "ask", factsBlockAsk, "owned_by", factsAskGuard},
		{"the document of a question's block", "ask", factsBlockAsk, "part_of", factsAskGuard},
		{"the document that a question quotes", "ask", factsAsk, "anchored_to", factsAskGuard},
		{"the document that a question in a block quotes", "ask", factsQuotingBlockAsk, "anchored_to", factsAskGuard},
	} {
		facts := ` where from_kind = '` + document.kind + `' and from_id = '` + document.id + `' and kind = '` + document.relation + `' and to_kind = 'artifact'`
		for _, change := range []struct{ name, write string }{
			{"a second one", documentFactSQL(document.kind, document.id, document.relation, "BAR-1/b", true)},
			{"another one", `update graph_tuples set to_id = 'BAR-1/b'` + facts + ` and asserted`},
			{"ended by a newer fact", documentFactSQL(document.kind, document.id, document.relation, "BAR-1/a", false)},
			{"ended by an older fact that becomes the newest", `update graph_tuples set seq = nextval('graph_tuples_seq_seq')` + facts + ` and not asserted`},
			{"ended in place", `update graph_tuples set asserted = false` + facts},
			{"given to another item", `update graph_tuples set from_id = '` + factsOther + `'` + facts},
			{"given to another kind of item", `update graph_tuples set from_kind = 'x'` + facts},
			{"under another relation", `update graph_tuples set kind = 'mentions'` + facts},
			{"as another kind of thing", `update graph_tuples set to_kind = 'issue'` + facts},
			{"removed", `delete from graph_tuples` + facts},
		} {
			refusals = append(refusals, refusal{document.name + ", " + change.name, change.write, document.constraint, document.id})
		}
	}
	for _, item := range []struct{ name, kind, id, relation, row, constraint string }{
		{"that a comment quotes", "comment", factsNewComment, "anchored_to", newQuotingCommentSQL, factsCommentGuard},
		{"of a comment", "comment", factsNewComment, "owned_by", strings.Replace(commentRowSQL(factsNewComment, authorAndTimeGiven), factsDocument, factsMovedDocument, 1), factsCommentGuard},
		{"that a question quotes", "ask", factsNewAsk, "anchored_to", `insert into asks (id, node_kind, node_address, issue_key, question, anchor, author, created_at) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', 'q', '{"artifact_id":"` + factsMovedDocument + `"}', ` + authorAndTimeGiven + `);`, factsAskGuard},
		{"of a question", "ask", factsNewAsk, "owned_by", strings.Replace(askRowSQL(factsNewAsk, authorAndTimeGiven), factsDocument, factsMovedDocument, 1), factsAskGuard},
		{"of a question's block", "ask", factsNewAsk, "part_of", `insert into asks (id, node_kind, node_address, issue_key, question, block_id, block_artifact_id, author, created_at) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', 'q', 'q9', '` + factsMovedDocument + `', ` + authorAndTimeGiven + `);`, factsAskGuard},
	} {
		stored := movedDocumentRowSQL + itemNodeSQL(item.kind, item.id) + documentFactSQL(item.kind, item.id, item.relation, "BAR-1/c", true) + item.row + `set constraints all immediate; set constraints all deferred;`
		refusals = append(refusals, refusal{"another address of the document " + item.name, stored + moveDocumentSQL, item.constraint, item.id})
		if item.relation == "anchored_to" {
			refusals = append(refusals, refusal{"another id of the document " + item.name, stored + renumberDocumentSQL, item.constraint, item.id})
			refusals = append(refusals, refusal{"the document " + item.name + " removed", stored + `delete from artifacts where id = '` + factsMovedDocument + `'`, item.constraint, item.id})
		}
	}
	const noDocument = "00000000-0000-0000-0000-000000000000"
	refusals = append(refusals, refusal{"a document at an address that a comment names without one", movedDocumentRowSQL + itemNodeSQL("comment", factsNewComment) +
		documentFactSQL("comment", factsNewComment, "anchored_to", "BAR-1/moved", true) + strings.Replace(newQuotingCommentSQL, factsMovedDocument, noDocument, 1) +
		`set constraints all immediate; set constraints all deferred;` + moveDocumentSQL, factsCommentGuard, factsNewComment})
	endsQuote := documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false)
	for _, quoted := range []struct{ name, write string }{
		{"another document", endsQuote + documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true)},
		{"a second document", documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true)},
		{"an address without a document", endsQuote + documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/gone", true)},
	} {
		refusals = append(refusals, refusal{quoted.name + " that a question in a block quotes in the graph alone", quoted.write, factsAskGuard, factsBlockAsk})
	}
	for _, test := range refusals {
		t.Run(test.name, func(t *testing.T) {
			before := itemsOf(t, database)
			requireGuardRefused(t, commitOf(t.Context(), database, test.write), test.constraint, test.id)
			if after := itemsOf(t, database); after != before {
				t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestOneSourceFactsHoldWhereADocumentChangesBesideANewComment(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ name, write string }{
		{"another address", moveDocumentSQL}, {"the document removed", `delete from artifacts where id = '` + factsMovedDocument + `';`},
	} {
		for _, order := range []struct {
			name   string
			writes [2]string
		}{
			{"the comment is judged first", [2]string{quotingCommentSQL(), change.write}},
			{"the document is judged first", [2]string{change.write, quotingCommentSQL()}},
		} {
			t.Run(change.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a document that no item names", movedDocumentRowSQL)
				ctx := context.WithoutCancel(t.Context())
				writers := [2]*factsWriter{openFactsWriter(t, database, `select 1`), openFactsWriter(t, database, `select 1`)}
				for i, writer := range writers {
					writer.untilItEndsOrWaits(t, database, func() error {
						_, err := writer.tx.Exec(ctx, order.writes[i]+`set constraints all immediate`)
						return err
					})
				}
				for _, writer := range writers {
					<-writer.ended
					if writer.err == nil {
						writer.err = writer.tx.Commit(ctx)
					}
				}
				if writers[0].err != nil {
					t.Fatalf("the first writer answered %v, want it to commit", writers[0].err)
				}
				requireGuardRefused(t, writers[1].err, factsCommentGuard, factsNewComment)
			})
		}
	}
}

// TestOneSourceFactsLetAnOldDocumentChangeBesideASaveOfItsItem has an item that quoted the document once and
// quotes another one now. Of the document's writer and the item's, each has written before either is judged.
func TestOneSourceFactsLetAnOldDocumentChangeBesideASaveOfItsItem(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, kind, id, change string }{
		{"a comment, the document removed", "comment", factsComment, `delete from artifacts where id = '` + factsMovedDocument + `';`},
		{"a question, another address", "ask", factsAsk, moveDocumentSQL},
	} {
		quotes := func(address string, asserted bool) string {
			return documentFactSQL(test.kind, test.id, "anchored_to", address, asserted)
		}
		for _, order := range []struct {
			name   string
			writes [2]string
		}{
			{"the item is judged first", [2]string{quotes("BAR-1/a", true), test.change}},
			{"the document is judged first", [2]string{test.change, quotes("BAR-1/a", true)}},
		} {
			t.Run(test.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a document that the item quoted once", movedDocumentRowSQL+quotes("BAR-1/c", true)+quotes("BAR-1/c", false))
				ctx := context.WithoutCancel(t.Context())
				writers := [2]*factsWriter{openFactsWriter(t, database, order.writes[0]), openFactsWriter(t, database, order.writes[1])}
				for i, writer := range writers {
					writer.untilItEndsOrWaits(t, database, func() error {
						_, err := writer.tx.Exec(ctx, `set constraints all immediate`)
						return err
					})
					select {
					case <-writer.ended:
					default:
						t.Errorf("writer %d waits for the other one, want no wait", i+1)
					}
				}
				for i, writer := range writers {
					<-writer.ended
					if writer.err == nil {
						writer.err = writer.tx.Commit(ctx)
					}
					if writer.err != nil {
						t.Errorf("writer %d answered %v, want it to commit", i+1, writer.err)
					}
				}
			})
		}
	}
}

func TestOneSourceFactsLetTheSecondWriterOfAnItemSeeTheFirst(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, kind, id  string
		relations       []string
		row, constraint string
	}{
		{"a comment", "comment", factsDocumentComment, []string{"owned_by"}, `update comments set artifact_id`, factsCommentGuard},
		{"a question", "ask", factsBlockAsk, []string{"part_of", "anchored_to"}, `update asks set block_artifact_id`, factsAskGuard},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			seedItems(t, database)
			var moved string
			for _, relation := range test.relations {
				moved += documentFactSQL(test.kind, test.id, relation, "BAR-1/a", false) + documentFactSQL(test.kind, test.id, relation, "BAR-1/b", true)
			}
			first := openFactsWriter(t, database, moved+test.row+` = '`+factsOtherDocument+`' where id = '`+test.id+`'; set constraints all immediate`)
			second := openFactsWriter(t, database, documentFactSQL(test.kind, test.id, test.relations[0], "BAR-1/a", true))
			second.untilItEndsOrWaits(t, database, func() error { return second.tx.Commit(context.WithoutCancel(t.Context())) })
			if err := first.tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			<-second.ended
			requireGuardRefused(t, second.err, test.constraint, test.id)
		})
	}
}

func TestOneSourceFactsLetTwoWritersOfTwoItemsEnd(t *testing.T) {
	t.Parallel()
	for _, items := range []struct{ name, kind, one, other, seed string }{
		{"comments", "comment", factsDocumentComment, factsNewComment, commentRowSQL(factsNewComment, authorAndTimeGiven)}, {"questions", "ask", factsBlockAsk, factsNewAsk, askRowSQL(factsNewAsk, authorAndTimeGiven)},
	} {
		for _, turns := range []struct {
			name  string
			locks []Owner
		}{{"under the lock of their owner", []Owner{IssueOwner("BAR-1")}}, {"without it", nil}} {
			t.Run(items.name+", "+turns.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a second item", itemNodeSQL(items.kind, items.other)+documentFactSQL(items.kind, items.other, "owned_by", "BAR-1/a", true)+items.seed)
				ctx := context.WithoutCancel(t.Context())
				restate := func(id string) string {
					return documentFactSQL(items.kind, id, "owned_by", "BAR-1/a", true) + `set constraints all immediate;`
				}
				first, second := openFactsWriter(t, database, ""), openFactsWriter(t, database, "")
				if err := LockOwners(ctx, first.tx, turns.locks...); err != nil {
					t.Fatal(err)
				}
				if _, err := first.tx.Exec(ctx, restate(items.one)); err != nil {
					t.Fatal(err)
				}
				second.untilItEndsOrWaits(t, database, func() error {
					if err := LockOwners(ctx, second.tx, turns.locks...); err != nil {
						return err
					}
					return second.execAndCommit(ctx, restate(items.other)+restate(items.one))
				})
				first.err = first.execAndCommit(ctx, restate(items.other))
				<-second.ended
				for _, err := range []error{first.err, second.err} {
					if err != nil && (!ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || turns.locks != nil) {
						t.Errorf("a writer of two items: %v", err)
					}
				}
				execFixture(t, t.Context(), database, "compare each item with the graph", `select comment_guard(id) from comments; select ask_guard(id) from asks`)
			})
		}
	}
}

func TestOneSourceFactsWaitForNoWriterOfAnItemOrItsNode(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	execFixture(t, t.Context(), database, "seed a node without a row", itemNodeSQL("comment", factsNewComment)+documentFactSQL("comment", factsNewComment, "owned_by", "BAR-1/a", true))
	openFactsWriter(t, database, `update graph_nodes set state = 'gone' where kind in ('ask', 'comment'); update comments set body = 'x'; update asks set question = 'x'`)
	for _, test := range []struct{ name, write string }{
		{"a fact about a comment", documentFactSQL("comment", factsComment, "anchored_to", "BAR-1/a", true)},
		{"a fact about a question", documentFactSQL("ask", factsAsk, "anchored_to", "BAR-1/a", true)},
		{"a new comment", commentRowSQL(factsNewComment, authorAndTimeFilled)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := commitOf(t.Context(), database, `set local lock_timeout = '1s';`+test.write); err != nil {
				t.Errorf("a write beside an open writer of the nodes and the rows: %v", err)
			}
		})
	}
}
