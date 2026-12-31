package refs

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const (
	pointersIntoOneBlock = 2000
	pagesPerPointer      = 20
)

func withTargetsReadPerRow(t *testing.T, statement string) string {
	t.Helper()
	once := declaredPointerTargets("r")
	if count := strings.Count(statement, once); count != 2 {
		t.Fatalf("the in statement reads a pointer's declared targets at %d places, want its reads by key and by range of block_refs", count)
	}
	return strings.ReplaceAll(statement, once, blockPointerTargets("r"))
}

func TestTheInStatementListsAPointerByTheTargetsItsBlockTypeDeclares(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	createReferenceProject(t, tx, "PUB")
	createReferenceProject(t, tx, "PRIV")
	exec("make PRIV private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)

	declare := func(attribute, blockType, state, attributes string) {
		t.Helper()
		exec("declare "+attribute, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('attribute', $1, 'attribute', 'project', $2, $3::jsonb, now(), '{}', 0)`, attribute, state, attributes)
		exec("give "+attribute+" to "+blockType, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('attribute', $1, 'attribute_of', 'supertag', $2, now(), '{}', 0, true)`, attribute, blockType)
	}
	declare("narrow/shaped", "narrow", "live", `{"name": "shaped", "targets": ["wanted"]}`)
	declare("narrow/serves", "narrow", "live", `{"name": "serves", "targets": ["other"]}`)
	declare("open/shaped", "open", "live", `{"name": "shaped"}`)
	declare("none/shaped", "none", "live", `{"name": "shaped", "targets": []}`)
	declare("gone/shaped", "gone", "gone", `{"name": "shaped", "targets": ["wanted"]}`)
	declare("retracted/shaped", "retracted", "live", `{"name": "shaped", "targets": ["wanted"]}`)
	exec("take retracted/shaped back", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('attribute', 'retracted/shaped', 'attribute_of', 'supertag', 'retracted', now(), '{}', 0, false)`)
	declare("later/first", "later", "live", `{"name": "shaped", "targets": ["wanted"]}`)
	declare("later/second", "later", "live", `{"name": "shaped", "targets": ["other"]}`)

	block := func(artifact, id, node, blockType string) {
		t.Helper()
		exec("write the block "+node, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, $4, 'sha', 'excerpt', 1, now())`, artifact, id, node, blockType)
	}
	spec, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	block(spec, "wanted", specKey+"#wanted", "wanted")
	block(spec, "other", specKey+"#other", "other")
	const ask = "5e0c7d1a-2b3c-4d5e-8f90-a1b2c3d4e5f7"
	insertItemWithID(t, tx, ItemAsk, ask, "CORE-1")
	block(spec, "ask", ask, "other")

	wanted, other := [2]string{BlockNodeKind, specKey + "#wanted"}, [2]string{BlockNodeKind, specKey + "#other"}
	deleted, asked := [2]string{BlockNodeKind, specKey + "#deleted"}, [2]string{string(ItemAsk), ask}
	pointers := []struct {
		name   string
		types  []string
		kind   string
		to     [2]string
		listed bool
	}{
		{"to-a-declared-type", []string{"narrow"}, "shaped", wanted, true},
		{"to-another-type", []string{"narrow"}, "shaped", other, false},
		{"by-another-attribute", []string{"narrow"}, "serves", other, true},
		{"to-an-ask-of-another-type", []string{"narrow"}, "shaped", asked, false},
		{"to-an-ask-from-an-open-attribute", []string{"open"}, "shaped", asked, true},
		{"a-mention", []string{"narrow"}, "mentions", other, true},
		{"from-an-attribute-with-no-targets", []string{"open"}, "shaped", other, true},
		{"from-an-attribute-with-empty-targets", []string{"none"}, "shaped", wanted, false},
		{"from-a-type-with-no-attribute", []string{"bare"}, "shaped", other, true},
		{"from-a-gone-attribute", []string{"gone"}, "shaped", other, true},
		{"from-a-retracted-attribute", []string{"retracted"}, "shaped", other, true},
		{"the-later-declaration-allows", []string{"later"}, "shaped", other, true},
		{"the-later-declaration-refuses", []string{"later"}, "shaped", wanted, false},
		{"from-a-deleted-block", nil, "shaped", other, true},
		{"to-a-deleted-block", []string{"narrow"}, "shaped", deleted, false},
		{"two-rows-of-one-node-allow", []string{"narrow", "later"}, "shaped", other, true},
		{"two-rows-of-one-node-refuse", []string{"later", "narrow"}, "shaped", wanted, false},
		{"two-rows-and-one-declares", []string{"bare", "narrow"}, "shaped", other, false},
	}
	want := map[string][]string{}
	for _, project := range []string{"PUB", "PRIV"} {
		for _, pointer := range pointers {
			citing, citingKey := createReferenceArtifact(t, tx, "", project, pointer.name)
			node := citingKey + "#c1"
			for index, blockType := range pointer.types {
				block(citing, "c"+string(rune('1'+index)), node, blockType)
			}
			exec("name the block "+node, `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('block', $1, 'block', 'project', 'live', now(), '{}', 0)`, node)
			exec("point "+node, `
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
				values ($1::uuid, 'c1', $2, $3, $4, $5, 1, 'block', $2)`, citing, node, pointer.to[0], pointer.to[1], pointer.kind)
			if pointer.listed {
				want[project] = append(want[project], citingKey+" "+pointer.kind)
			}
		}
	}

	for _, reader := range []struct {
		name string
		who  model.Actor
		sees []string
	}{
		{"a reader who sees every row", model.ServerReader, []string{"PUB", "PRIV"}},
		{"a member of the private project", accessInsider, []string{"PUB", "PRIV"}},
		{"a reader who is no member of it", accessOutsider, []string{"PUB"}},
		{"a restricted reader", restrictedOutsider, []string{"PUB"}},
	} {
		argument, err := readerAccess(reader.who)
		if err != nil {
			t.Fatalf("%s: %v", reader.name, err)
		}
		statement, args := linksInQuery(), closureArgs("CORE-1", reader.who)
		if argument != nil {
			statement, args = heldLinksInQuery(), append(args, argument)
		}
		var listed []string
		for _, project := range reader.sees {
			listed = append(listed, want[project]...)
		}
		slices.Sort(listed)
		for _, form := range []struct{ name, statement string }{
			{"the in statement", statement},
			{"the in statement that asks block_pointer_targets", withTargetsReadPerRow(t, statement)},
		} {
			rows, err := readLinkRows(ctx, tx, form.statement, args)
			if err != nil {
				t.Fatalf("%s for %s: %v", form.name, reader.name, err)
			}
			got := make([]string, len(rows))
			for index, row := range rows {
				got[index] = row.id + " " + strings.Join(row.kinds, ",")
			}
			slices.Sort(got)
			if !slices.Equal(got, listed) {
				t.Errorf("%s lists for %s\n\t%s\nwant\n\t%s", form.name, reader.name, strings.Join(got, "\n\t"), strings.Join(listed, "\n\t"))
			}
		}
	}
}

func seedPointersIntoOneBlock(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	const alice = `'{"kind":"user","id":"alice"}'`
	seedInOneTransaction(t, ctx, database.Pool, "pointers into one block", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('POINT', 'POINT', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'POINT-' || n, 'POINT', n, 'Issue ' || n, ` + alice + `, 'U' from generate_series(1, 2) n`},
		{"create the comments of POINT-1", `
			insert into comments (id, issue_key, author, body)
			select md5('comment-' || n)::uuid, 'POINT-1', ` + alice + `, 'Comment ' || n from generate_series(1, 500) n`},
		{"create a document of POINT-1 and 40 of POINT-2", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('document-' || n)::uuid, case n when 0 then 'POINT-1' else 'POINT-2' end, 'POINT', 'd' || n, 'Document ' || n, 'doc', ` + alice + `
			from generate_series(0, 40) n`},
		{"declare 80 attributes of 8 block types", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'attribute', 'type' || n % 8 || '/' || n, 'attribute', 'project', 'live',
			       jsonb_build_object('name', case when n < 8 then 'serves' else 'name' || n end, 'targets', jsonb_build_array('wanted')), now(), '{}', 0
			from generate_series(0, 79) n`},
		{"give each attribute to its type", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'attribute', 'type' || n % 8 || '/' || n, 'attribute_of', 'supertag', 'type' || n % 8, now(), '{}', 0, true
			from generate_series(0, 79) n`},
		{"write the block of POINT-1", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values (md5('document-0')::uuid, 'b1', 'POINT-1/d0#b1', 'wanted', 'sha', 'Block', 1, now())`},
		{"write 50 blocks of each document of POINT-2", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select md5('document-' || n)::uuid, 'b' || b, 'POINT-2/d' || n || '#b' || b, 'type' || b % 8, 'sha', 'Block', 1, now()
			from generate_series(1, 40) n, generate_series(1, 50) b`},
		{"name those blocks", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', d.node_id, d.type, 'project', 'live', now(), '{}', 0 from document_blocks d where d.node_id like 'POINT-2/%'`},
		{"point each at the block of POINT-1", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select d.artifact_id, d.block_id, d.node_id, 'block', 'POINT-1/d0#b1', 'serves', 1, 'block', d.node_id
			from document_blocks d where d.node_id like 'POINT-2/%'`},
	})
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
	return database
}

func TestTheInStatementReadsTheDeclaredTargetsOnceForAllPointers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedPointersIntoOneBlock(t)
	args := closureArgs("POINT-1", model.ServerReader)
	rows, err := readLinkRows(ctx, database.Pool, linksInQuery(), args)
	if err != nil {
		t.Fatalf("read the links into POINT-1: %v", err)
	}
	if len(rows) != 40 {
		t.Fatalf("%d documents link into POINT-1, want the 40 of POINT-2", len(rows))
	}
	requireFewPages := func(check testing.TB, mode string, plan json.RawMessage) {
		check.Helper()
		whole := explaintest.Nodes(t, plan)[0]
		pages := whole.SharedHitBlocks + whole.SharedReadBlocks
		check.Logf("under %s the statement reads %.0f pages for %d pointers, %.1f for each", mode, pages, pointersIntoOneBlock, pages/pointersIntoOneBlock)
		if pages > pagesPerPointer*pointersIntoOneBlock {
			check.Errorf("under %s the in statement reads %.0f pages for %d pointers, more than %d for each", mode, pages, pointersIntoOneBlock, pagesPerPointer)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		sent := explaintest.Statement{SQL: linksInQuery(), Args: args}
		requireFewPages(t, mode, explaintest.ExplainBuffered(t, ctx, database.Pool, sent, mode, "json"))
		perRow := explaintest.Statement{SQL: withTargetsReadPerRow(t, linksInQuery()), Args: args}
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, perRow, mode, "json")
		explaintest.RequireControlFails(t, "the in statement that asks block_pointer_targets under "+mode, "the control",
			"the declared targets read once from the same read for each pointer", plan,
			func(check testing.TB) { requireFewPages(check, mode, plan) })
	}
}

func TestTheInStatementGivesItsLookupsTheOwnNodesInTheirIndexesOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedPointersIntoOneBlock(t)
	keys, _, found := strings.Cut(linksInQuery(), ",\n\t\t"+declaredTargets)
	if !found {
		t.Fatalf("the in statement holds no declared targets after its keys:\n%s", linksInQuery())
	}
	rows, err := database.Pool.Query(ctx, keys+`
		select k.kind, cardinality(k.ids), k.ids = array(select id from unnest(k.ids) id order by id) from keys k`, closureArgs("POINT-1", model.ServerReader)[:2]...)
	if err != nil {
		t.Fatalf("read the keys of POINT-1: %v", err)
	}
	defer rows.Close()
	longest := 0
	for rows.Next() {
		var kind string
		var nodes int
		var ordered bool
		if err := rows.Scan(&kind, &nodes, &ordered); err != nil {
			t.Fatalf("scan the keys of POINT-1: %v", err)
		}
		longest = max(longest, nodes)
		if !ordered {
			t.Errorf("the list of the %d own nodes of kind %s is not in the order of to_id, so each of the five lookups by it sorts it again", nodes, kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keys of POINT-1: %v", err)
	}
	if longest != 500 {
		t.Fatalf("the longest list holds %d own nodes, want the 500 comments of POINT-1", longest)
	}
}
