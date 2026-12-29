package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const pagesPerPointerOut = 30

func withOutTargetsReadPerRow(t *testing.T, statement string) string {
	t.Helper()
	once, perRow := declaredPointerTargets("r"), blockPointerTargets("r")
	if count := strings.Count(statement, once) + strings.Count(statement, perRow); count != 1 {
		t.Fatalf("the out statement reads a pointer's declared targets at %d places, want its one read of block_refs", count)
	}
	return strings.ReplaceAll(statement, once, perRow)
}

func TestTheOutStatementListsAPointerByTheTargetsItsBlockTypeDeclares(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	createReferenceProject(t, tx, "OTHER")
	createReferenceIssue(t, tx, "OTHER-1", "OTHER")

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

	pointers := []struct {
		name     string
		types    []string
		kind     string
		to       string
		listed   bool
		reserved bool
	}{
		{"to-a-declared-type", []string{"narrow"}, "shaped", "wanted", true, false},
		{"to-another-type", []string{"narrow"}, "shaped", "other", false, false},
		{"by-another-attribute", []string{"narrow"}, "serves", "other", true, false},
		{"to-an-ask-of-another-type", []string{"narrow"}, "shaped", "asked", false, false},
		{"to-an-ask-from-an-open-attribute", []string{"open"}, "shaped", "asked", true, false},
		{"a-mention", []string{"narrow"}, "mentions", "other", true, false},
		{"from-an-attribute-with-no-targets", []string{"open"}, "shaped", "other", true, false},
		{"from-an-attribute-with-empty-targets", []string{"none"}, "shaped", "wanted", false, false},
		{"from-a-type-with-no-attribute", []string{"bare"}, "shaped", "other", true, false},
		{"from-a-gone-attribute", []string{"gone"}, "shaped", "other", true, false},
		{"from-a-retracted-attribute", []string{"retracted"}, "shaped", "other", true, false},
		{"the-later-declaration-allows", []string{"later"}, "shaped", "other", true, false},
		{"the-later-declaration-refuses", []string{"later"}, "shaped", "wanted", false, false},
		{"from-a-deleted-block", nil, "shaped", "other", true, false},
		{"to-a-deleted-block", []string{"narrow"}, "shaped", "deleted", false, false},
		{"two-rows-of-one-node-allow", []string{"narrow", "later"}, "shaped", "other", true, false},
		{"two-rows-of-one-node-refuse", []string{"later", "narrow"}, "shaped", "wanted", false, false},
		{"two-rows-and-one-declares", []string{"bare", "narrow"}, "shaped", "other", false, false},
		{"from-a-block-reserved-for-its-author", []string{"narrow"}, "serves", "other", true, true},
	}
	var everyone, author []string
	for index, pointer := range pointers {
		target, targetKey := createReferenceArtifact(t, tx, "", "CORE", pointer.name)
		to, listedAs := [2]string{BlockNodeKind, targetKey + "#t"}, "artifact "+targetKey
		switch pointer.to {
		case "wanted", "other":
			block(target, "t", targetKey+"#t", pointer.to)
		case "asked":
			ask := fmt.Sprintf("5e0c7d1a-2b3c-4d5e-8f90-%012d", index)
			insertItemWithID(t, tx, ItemAsk, ask, "OTHER-1")
			block(target, "ask", ask, "other")
			to, listedAs = [2]string{string(ItemAsk), ask}, "ask "+ask
		}
		node := specKey + "#" + pointer.name
		for at, blockType := range pointer.types {
			block(spec, fmt.Sprintf("%s-%d", pointer.name, at+1), node, blockType)
		}
		if pointer.reserved {
			reserveForAuthor(t, tx, BlockNodeKind, node)
		} else {
			exec("name the block "+node, `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('block', $1, 'block', 'project', 'live', now(), '{}', 0)`, node)
		}
		exec("point "+node, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, $2, $3, $4, $5, $6, 1, 'block', $3)`, spec, pointer.name, node, to[0], to[1], pointer.kind)
		if !pointer.listed {
			continue
		}
		author = append(author, listedAs+" "+pointer.kind)
		if !pointer.reserved {
			everyone = append(everyone, listedAs+" "+pointer.kind)
		}
	}
	slices.Sort(everyone)
	slices.Sort(author)

	for _, reader := range []struct {
		name   string
		who    model.Actor
		listed []string
	}{
		{"the server's own read", model.ServerReader, everyone},
		{"the reserved block's author", privateAuthor, author},
		{"another person", privateReader, everyone},
	} {
		statement, args := linksOutQuery(), closureArgs("CORE-1", reader.who)
		for _, form := range []struct{ name, statement string }{
			{"the out statement", statement},
			{"the out statement that asks block_pointer_targets", withOutTargetsReadPerRow(t, statement)},
		} {
			rows, err := readLinkRows(ctx, tx, form.statement, args)
			if err != nil {
				t.Fatalf("%s for %s: %v", form.name, reader.name, err)
			}
			got := make([]string, len(rows))
			for index, row := range rows {
				got[index] = row.kind + " " + row.id + " " + strings.Join(row.kinds, ",")
			}
			slices.Sort(got)
			if !slices.Equal(got, reader.listed) {
				t.Errorf("%s lists for %s\n\t%s\nwant\n\t%s", form.name, reader.name, strings.Join(got, "\n\t"), strings.Join(reader.listed, "\n\t"))
			}
		}
	}
}

func TestTheOutStatementReadsTheDeclaredTargetsOnceForAllPointers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedPointersIntoOneBlock(t)
	seedInOneTransaction(t, ctx, database.Pool, "declarations beside the pointers' own", []struct{ what, statement string }{
		{"declare 160 more attributes of the 8 block types", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'attribute', 'type' || n % 8 || '/' || n, 'attribute', 'project', 'live',
			       jsonb_build_object('name', 'name' || n, 'targets', jsonb_build_array('wanted')), now(), '{}', 0
			from generate_series(80, 239) n`},
		{"give each attribute to its type", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'attribute', 'type' || n % 8 || '/' || n, 'attribute_of', 'supertag', 'type' || n % 8, now(), '{}', 0, true
			from generate_series(80, 239) n`},
	})
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
	args := closureArgs("POINT-2", model.ServerReader)
	rows, err := readLinkRows(ctx, database.Pool, linksOutQuery(), args)
	if err != nil {
		t.Fatalf("read the links out of POINT-2: %v", err)
	}
	if len(rows) != 1 || rows[0].kind != "artifact" || rows[0].id != "POINT-1/d0" || !slices.Equal(rows[0].kinds, []string{"serves"}) {
		t.Fatalf("POINT-2 links out to %+v, want POINT-1/d0 alone, by serves", rows)
	}
	requireFewPages := func(check testing.TB, mode string, plan json.RawMessage) {
		check.Helper()
		whole := explaintest.Nodes(t, plan)[0]
		pages := whole.SharedHitBlocks + whole.SharedReadBlocks
		check.Logf("under %s the statement reads %.0f pages for %d pointers, %.1f for each", mode, pages, pointersIntoOneBlock, pages/pointersIntoOneBlock)
		if pages > pagesPerPointerOut*pointersIntoOneBlock {
			check.Errorf("under %s the out statement reads %.0f pages for %d pointers, more than %d for each", mode, pages, pointersIntoOneBlock, pagesPerPointerOut)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		sent := explaintest.Statement{SQL: linksOutQuery(), Args: args}
		requireFewPages(t, mode, explaintest.ExplainBuffered(t, ctx, database.Pool, sent, mode, "json"))
		perRow := explaintest.Statement{SQL: withOutTargetsReadPerRow(t, linksOutQuery()), Args: args}
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, perRow, mode, "json")
		explaintest.RequireControlFails(t, "the out statement that asks block_pointer_targets under "+mode, "the control",
			"the declared targets read once from the same read for each pointer", plan,
			func(check testing.TB) { requireFewPages(check, mode, plan) })
	}
}
