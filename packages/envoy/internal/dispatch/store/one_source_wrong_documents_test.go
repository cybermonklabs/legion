package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOneSourceFactsRefuseANewItemWithAnotherDocument(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	quotes := func(document string) string { return `'{"artifact_id":"` + document + `","quote":"q"}'` }
	comment := func(columns, values string) string {
		return `insert into comments (id, node_kind, node_address, body, author, created_at, ` + columns + `) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'b', ` + authorAndTimeGiven + `, ` + values + `);`
	}
	ask := func(columns, values string) string {
		return `insert into asks (id, node_kind, node_address, question, author, created_at, ` + columns + `) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'q', ` + authorAndTimeGiven + `, ` + values + `);`
	}
	for _, test := range []struct {
		name, kind, id, constraint string
		relations                  []string
		row                        func(document string) string
	}{
		{"the document of a comment", "comment", factsNewComment, factsCommentGuard, []string{"owned_by"}, func(document string) string { return comment("artifact_id", `'`+document+`'`) }},
		{"the document that a comment quotes", "comment", factsNewComment, factsCommentGuard, []string{"anchored_to"}, func(document string) string {
			return comment("issue_key, anchor", `'BAR-1', `+quotes(document))
		}},
		{"the document of a question", "ask", factsNewAsk, factsAskGuard, []string{"owned_by"}, func(document string) string { return ask("artifact_id", `'`+document+`'`) }},
		{"the document that a question quotes", "ask", factsNewAsk, factsAskGuard, []string{"anchored_to"}, func(document string) string {
			return ask("issue_key, anchor", `'BAR-1', `+quotes(document))
		}},
		{"the document of a question's block", "ask", factsNewAsk, factsAskGuard, []string{"owned_by", "part_of"}, func(document string) string {
			return ask("artifact_id, block_id, block_artifact_id", `'`+factsDocument+`', 'q9', '`+document+`'`)
		}},
		{"the document that a question in a block quotes", "ask", factsNewAsk, factsAskGuard, []string{"part_of", "anchored_to"}, func(document string) string {
			return ask("issue_key, block_id, block_artifact_id, anchor", `'BAR-1', 'q9', '`+factsDocument+`', `+quotes(document))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			graph := itemNodeSQL(test.kind, test.id)
			for _, relation := range test.relations {
				graph += documentFactSQL(test.kind, test.id, relation, "BAR-1/a", true)
			}
			before := itemsOf(t, database)
			undone := errors.New("undone")
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), graph+test.row(factsDocument)+`set constraints all immediate`); err != nil {
					return err
				}
				return undone
			}); !errors.Is(err, undone) {
				t.Fatalf("the row with the graph's document: %v", err)
			}
			requireGuardRefused(t, commitOf(t.Context(), database, graph+test.row(factsOtherDocument)), test.constraint, test.id)
			if after := itemsOf(t, database); after != before {
				t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestOneSourceFactsHoldWhereANodeIsWrittenAgainWithAnotherAuthor(t *testing.T) {
	t.Parallel()
	const differences = `select (select count(*) from comments c where not exists (select from graph_nodes n where n.kind = 'comment' and n.id = c.id::text and n.made_by = c.author and n.made_at = c.created_at))
		+ (select count(*) from asks a where not exists (select from graph_nodes n where n.kind = 'ask' and n.id = a.id::text and n.made_by = a.author and n.made_at = a.created_at))`
	otherAuthor := strings.Replace(factsAsker, "s1", "s2", 1)
	for _, item := range []struct{ name, kind, id, stored, constraint string }{
		{"a comment", "comment", factsNewComment, factsDocumentComment, factsCommentGuard},
		{"a question", "ask", factsNewAsk, factsBlockAsk, factsAskGuard},
	} {
		again := func(id string) string {
			return `delete from graph_nodes where id = '` + id + `';` + strings.Replace(itemNodeSQL(item.kind, id), factsAsker, otherAuthor, 1)
		}
		insert := func(authorAndTime string) string {
			if item.kind == "comment" {
				return commentRowSQL(item.id, authorAndTime)
			}
			return askRowSQL(item.id, authorAndTime)
		}
		byHand := `update ` + item.kind + `s set author = '` + otherAuthor + `' where id = '` + item.stored + `'`
		for _, test := range []struct {
			name, row, node string
			commits         int
		}{
			{"a new row that says its author", insert(authorAndTimeGiven), again(item.id), 1},
			{"a new row that gets its author", insert(authorAndTimeFilled), again(item.id), 1},
			{"a row changed by hand to the new author", byHand, again(item.stored), 0},
		} {
			for _, rowFirst := range []bool{true, false} {
				order := "the node is judged first"
				if rowFirst {
					order = "the row is judged first"
				}
				t.Run(item.name+", "+test.name+", "+order, func(t *testing.T) {
					t.Parallel()
					database := openTestStore(t)
					seedCommandBar(t, database)
					seedItems(t, database)
					execFixture(t, t.Context(), database, "seed a node without a row",
						dropNodeKeySQL(item.kind)+itemNodeSQL(item.kind, item.id)+documentFactSQL(item.kind, item.id, "owned_by", "BAR-1/a", true))
					first, second := openFactsWriter(t, database, test.row), openFactsWriter(t, database, test.node)
					if !rowFirst {
						first, second = second, first
					}
					ctx := context.WithoutCancel(t.Context())
					first.untilItEndsOrWaits(t, database, func() error {
						_, err := first.tx.Exec(ctx, `set constraints all immediate`)
						return err
					})
					second.untilItEndsOrWaits(t, database, func() error { return second.tx.Commit(ctx) })
					<-first.ended
					if first.err == nil {
						first.err = first.tx.Commit(ctx)
					} else {
						_ = first.tx.Rollback(ctx)
					}
					<-second.ended
					commits := 0
					for _, err := range []error{first.err, second.err} {
						if err == nil {
							commits++
							continue
						}
						id := item.id
						if test.commits == 0 {
							id = item.stored
						}
						requireGuardRefused(t, err, item.constraint, id)
					}
					var left int
					if err := database.Pool.QueryRow(ctx, differences).Scan(&left); err != nil {
						t.Fatal(err)
					}
					if commits != test.commits || left != 0 {
						t.Errorf("%d of the two commit and %d rows differ from their nodes; want %d and 0 (first: %v; second: %v)", commits, left, test.commits, first.err, second.err)
					}
				})
			}
		}
		t.Run(item.name+" on the unchanged tables, its node written again alone", func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			seedItems(t, database)
			before := itemsOf(t, database)
			if err := commitOf(t.Context(), database, again(item.stored)); err == nil {
				t.Error("the commit passed; want a refusal")
			} else {
				t.Logf("refused: %v", err)
			}
			if after := itemsOf(t, database); after != before {
				t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestOneSourceFactsHoldWhereTwoWritersChangeOneColumn(t *testing.T) {
	t.Parallel()
	const later = `'2026-12-01T11:00:00Z'`
	timed := func(kind, id string) string {
		return `update graph_nodes set made_at = ` + later + ` where kind = '` + kind + `' and id = '` + id + `'`
	}
	quotes := func(document string) string {
		return `anchor = jsonb_set(anchor, '{artifact_id}', '"` + document + `"')`
	}
	const quoted = `(anchor ->> 'artifact_id')::uuid`
	for _, item := range []struct{ name, kind, id, set, relation, from, to, document, constraint string }{
		{"the time of a comment", "comment", factsDocumentComment, `created_at = ` + later, "", "", "", "", factsCommentGuard},
		{"the time of a question", "ask", factsAsk, `created_at = ` + later, "", "", "", "", factsAskGuard},
		{"the document of a comment", "comment", factsDocumentComment, `artifact_id = '` + factsOtherDocument + `'`, "owned_by", "BAR-1/a", "BAR-1/b", "artifact_id", factsCommentGuard},
		{"the document that a comment quotes", "comment", factsComment, quotes(factsOtherDocument), "anchored_to", "BAR-1/a", "BAR-1/b", quoted, factsCommentGuard},
		{"the document of a question", "ask", factsBlockAsk, `artifact_id = '` + factsOtherDocument + `'`, "owned_by", "BAR-1/a", "BAR-1/b", "artifact_id", factsAskGuard},
		{"the document that a question quotes", "ask", factsAsk, quotes(factsOtherDocument), "anchored_to", "BAR-1/a", "BAR-1/b", quoted, factsAskGuard},
		{"the document that a question in a block quotes", "ask", factsQuotingBlockAsk, quotes(factsOtherDocument), "anchored_to", "BAR-1/a", "BAR-1/b", quoted, factsAskGuard},
		{"the document of a question's block", "ask", factsQuotingBlockAsk, `block_artifact_id = '` + factsDocument + `'`, "part_of", "BAR-1/b", "BAR-1/a", "block_artifact_id", factsAskGuard},
	} {
		row := `update ` + item.kind + `s set ` + item.set + ` where id = '` + item.id + `';`
		graph := timed(item.kind, item.id)
		if item.relation != "" {
			graph = documentFactSQL(item.kind, item.id, item.relation, item.from, false) + documentFactSQL(item.kind, item.id, item.relation, item.to, true)
		}
		pairs := []struct {
			name, first, second string
			commits             int
		}{{"one writes the row and one the graph", row, graph, 0}}
		if item.relation != "" {
			pairs = append(pairs, struct {
				name, first, second string
				commits             int
			}{"one writes both and one states the former document again", graph + row, documentFactSQL(item.kind, item.id, item.relation, item.from, true), 1})
		}
		for _, pair := range pairs {
			for _, turned := range []bool{false, true} {
				order := "the first is judged first"
				if turned {
					order = "the second is judged first"
				}
				t.Run(item.name+", "+pair.name+", "+order, func(t *testing.T) {
					t.Parallel()
					database := openTestStore(t)
					seedCommandBar(t, database)
					seedItems(t, database)
					before := itemsOf(t, database)
					first, second := openFactsWriter(t, database, pair.first), openFactsWriter(t, database, pair.second)
					if turned {
						first, second = second, first
					}
					ctx := context.WithoutCancel(t.Context())
					first.untilItEndsOrWaits(t, database, func() error {
						_, err := first.tx.Exec(ctx, `set constraints all immediate`)
						return err
					})
					second.untilItEndsOrWaits(t, database, func() error { return second.tx.Commit(ctx) })
					<-first.ended
					if first.err == nil {
						first.err = first.tx.Commit(ctx)
					} else {
						_ = first.tx.Rollback(ctx)
					}
					<-second.ended
					commits := 0
					for _, err := range []error{first.err, second.err} {
						if err == nil {
							commits++
							continue
						}
						requireGuardRefused(t, err, item.constraint, item.id)
					}
					if commits != pair.commits {
						t.Errorf("%d of the two commit; want %d (first: %v; second: %v)", commits, pair.commits, first.err, second.err)
					}
					if pair.commits == 0 {
						if after := itemsOf(t, database); after != before {
							t.Errorf("the refused commits left\n%s\nwant\n%s", after, before)
						}
						return
					}
					var same bool
					if err := database.Pool.QueryRow(ctx, `select (select array_agg(to_id) from (select distinct on (to_id) to_id, asserted from graph_tuples
							where from_kind = $1 and from_id = $2 and kind = $3 order by to_id, seq desc) newest where asserted)
						= array[(select ref_key from artifacts where id = (select `+item.document+` from `+item.kind+`s where id = $2::uuid))]`, item.kind, item.id, item.relation).Scan(&same); err != nil {
						t.Fatal(err)
					}
					if !same {
						t.Error("the row and the graph name different documents")
					}
				})
			}
		}
	}
}

func TestOneSourceFactsAreTriedWithThisLogin(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var who string
	if err := database.Pool.QueryRow(t.Context(), `select current_user || ', superuser ' || rolsuper || ', past the row rules ' || rolbypassrls || ', owns comments ' || (pg_get_userbyid(c.relowner) = current_user)
		from pg_roles, pg_class c where rolname = current_user and c.oid = 'public.comments'::regclass`).Scan(&who); err != nil {
		t.Fatal(err)
	}
	t.Log("LOGIN", who)
}
