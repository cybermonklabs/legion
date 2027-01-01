package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var (
	openOutsider = model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Open: true}}
	openInsider  = model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", Open: true}}
)

func seedStatementAccess(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedNodeAccess(t, ctx, pool)
	const alice = `'{"kind":"user","id":"alice"}'`
	seedInOneTransaction(t, ctx, pool, "statement access fixture", []struct{ what, statement string }{
		{"link X and its comment", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('issue', '` + accessIssue + `', 'issue', 'PRIV-1', 'mentions'),
			('comment', '` + accessPublicComment + `', 'issue', 'PRIV-2', 'mentions'),
			('issue', 'PUB-2', 'issue', '` + accessIssue + `', 'mentions')`},
		{"link X's document's block", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values
			('` + accessPublicDocument + `', 'b1', 'PUB-1/open#b1', 'block', 'PRIV-1/secret#b1', 'mentions', 1)`},
		{"place X under PRIV-1", `update issues set parent_key = 'PRIV-1' where key = '` + accessIssue + `'`},
		{"place PRIV-2 under X", `update issues set parent_key = '` + accessIssue + `' where key = 'PRIV-2'`},
		{"block X and by X", `insert into issue_links (issue_key, kind, target_key) values
			('` + accessIssue + `', 'blocked_by', 'PRIV-2'), ('PRIV-1', 'blocked_by', '` + accessIssue + `')`},
		{"place the lens of PUB on the result PRIV-1 recorded against PUB-1's check", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('lens', '` + accessPublicLens + `', 'part_of', 'result', '` + accessResultOnPrivate + `', now(), ` + alice + `, 0, true)`},
	})
}

type ownBlockLinks struct{ rows, nodes []string }

func linkToOwnBlocks(t *testing.T, ctx context.Context, pool *store.Pool, issue, project string) ownBlockLinks {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the links from %s: %v", issue, err)
	}
	defer tx.Rollback(ctx)
	var links ownBlockLinks
	add := func(kind, id, rowID string) {
		links.rows = append(links.rows, kind+" "+rowID+" [mentions]")
		links.nodes = append(links.nodes, kind+" "+id)
	}
	for _, target := range []struct{ slug, kind, node string }{
		{"links-to-a-documents-block", BlockNodeKind, "PUB-1/open#b1"},
		{"links-to-a-comments-block", ItemComment.BlockKind(), itemBlockNodeID(ItemComment, accessPublicComment, "b1")},
	} {
		for _, kind := range itemKinds {
			tables, err := kind.tables()
			if err != nil {
				t.Fatal(err)
			}
			made, value := "changed_revision", "1"
			if kind == ItemMessage {
				made, value = "made_at", "now()"
			}
			id := uuid.NewString()
			node := itemBlockNodeID(kind, id, "b1")
			insertItemWithID(t, tx, kind, id, issue)
			if _, err := tx.Exec(ctx, `
				insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, `+made+`, changed_at)
				values ($1::uuid, 'b1', $2, 0, 'paragraph', 'sha', 'cites', `+value+`, now())
			`, id, node); err != nil {
				t.Fatalf("index the block of the %s of %s: %v", kind, issue, err)
			}
			if _, err := tx.Exec(ctx, `
				insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind) values ($1::uuid, 'b1', $2, $3, $4, 'mentions')
			`, id, node, target.kind, target.node); err != nil {
				t.Fatalf("link the %s of %s to %s: %v", kind, issue, target.node, err)
			}
			add(string(kind), id, id)
		}
		document, refKey := createReferenceArtifact(t, tx, "", project, target.slug)
		insertDocumentBlock(t, tx, document, "b1", refKey+"#b1")
		insertHiddenFixtureBlockLink(t, tx, document, "b1", refKey+"#b1", target.kind, target.node)
		add("artifact", document, refKey)
		whole := uuid.NewString()
		insertItemWithID(t, tx, ItemComment, whole, issue)
		insertReference(t, tx, "comment", whole, target.kind, target.node)
		add("comment", whole, whole)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the links from %s: %v", issue, err)
	}
	return links
}

type statementReader struct {
	name string
	who  model.Actor
}

var statementReaders = []statementReader{
	{"bob, held", accessOutsider},
	{"bob, not held", openOutsider},
	{"alice, held", accessInsider},
	{"alice, not held", openInsider},
}

func edgeStatementLines(t *testing.T, ctx context.Context, q BatchQueryer, who model.Actor, query Query) []string {
	t.Helper()
	rows, err := readEdgeRows(ctx, q, who, query)
	if err != nil {
		t.Fatalf("read the edge rows of %+v for %s: %v", query, who.ID, err)
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, row.kind+" "+row.otherKind+" "+row.otherID)
	}
	slices.Sort(lines)
	return lines
}

func closureStatementLines(t *testing.T, ctx context.Context, pool *store.Pool, who model.Actor, issue string) (out, in []string) {
	t.Helper()
	recorder := &statementRecorder{Queryer: pool}
	if _, err := Closure(ctx, recorder, who, issue, text.Origins{}); err != nil {
		t.Fatalf("read the references of %s for %s: %v", issue, who.ID, err)
	}
	lines := func(marker string) []string {
		var found []recordedStatement
		for _, statement := range recorder.statements {
			if strings.HasPrefix(statement.sql, ClosureTag) && strings.Contains(statement.sql, marker) {
				found = append(found, statement)
			}
		}
		if len(found) != 1 {
			t.Fatalf("Closure of %s for %s sent %d statements holding %q, want one", issue, who.ID, len(found), marker)
		}
		rows, err := readLinkRows(ctx, pool, found[0].sql, found[0].args)
		if err != nil {
			t.Fatalf("run the statement holding %q: %v", marker, err)
		}
		lines := make([]string, 0, len(rows))
		for _, row := range rows {
			lines = append(lines, row.kind+" "+row.id+" ["+strings.Join(row.kinds, ",")+"]")
		}
		slices.Sort(lines)
		return lines
	}
	return lines("sources (kind, id)"), lines("targets (kind, id)")
}

// TestTheReferencesStatementsWithholdARowBeforeTheyFoldIt reads the rows the edge statement and
// both closure statements send, before node resolution, for bob, who may not read PRIV, and alice,
// who may, each held (accessOutsider, accessInsider) and with a viewer that sees every row. A row
// whose other end bob may not read is no row of his held inbound read. On his held outbound edge
// read a tie to such an end is none and a text link to it stays. A link to a block of X's own is
// held as a link to X is, though the links-in statement finds it by the block's range and not by
// X's key. His outbound closure statement
// answers every row. The loaders withhold the far end of each that stays, as his answers show.
// Every other read answers every row.
func TestTheReferencesStatementsWithholdARowBeforeTheyFoldIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedStatementAccess(t, ctx, database.Pool)
	pool := database.Pool
	hidden, readable := linkToOwnBlocks(t, ctx, pool, "PRIV-1", "PRIV"), linkToOwnBlocks(t, ctx, pool, "PUB-2", "PUB")

	type rows struct{ every, bobHeld []string }
	edgeReads := []struct {
		name  string
		query Query
		want  rows
	}{
		{"the edge statement into X", Query{Direction: "in", Kind: "issue", ID: accessIssue}, rows{
			every: []string{
				"attached_to artifact " + accessPublicChecks, "attached_to artifact " + accessPublicDocument, "attached_to artifact " + accessPublicOwed,
				"blocked_by issue PRIV-1", "child_of issue PRIV-2",
				"mentions block PRIV-1/secret#b1", "mentions comment " + accessPrivateComment, "mentions issue PUB-2"},
			bobHeld: []string{
				"attached_to artifact " + accessPublicChecks, "attached_to artifact " + accessPublicDocument, "attached_to artifact " + accessPublicOwed,
				"mentions issue PUB-2"},
		}},
		{"the edge statement out of X", Query{Direction: "out", Kind: "issue", ID: accessIssue}, rows{
			every:   []string{"blocked_by issue PRIV-2", "child_of issue PRIV-1", "mentions issue PRIV-1"},
			bobHeld: []string{"mentions issue PRIV-1"},
		}},
		{"the edge statement out of the lens of PUB", Query{Direction: "out", Kind: graphstore.KindLens, ID: accessPublicLens}, rows{
			every: []string{"part_of result " + accessResultOnPrivate},
		}},
	}
	linksOut := rows{
		every:   []string{"artifact PRIV-1/secret [mentions]", "issue PRIV-2 [mentions]"},
		bobHeld: []string{"artifact PRIV-1/secret [mentions]", "issue PRIV-2 [mentions]"},
	}
	linksIn := rows{
		every: slices.Concat([]string{"artifact PRIV-1/secret [mentions]", "comment " + accessPrivateComment + " [mentions]", "issue PUB-2 [mentions]"},
			hidden.rows, readable.rows),
		bobHeld: slices.Concat([]string{"issue PUB-2 [mentions]"}, readable.rows),
	}

	for _, reader := range statementReaders {
		t.Run(reader.name, func(t *testing.T) {
			require := func(name string, got []string, want rows) {
				t.Helper()
				sent := want.every
				if reader.name == "bob, held" {
					sent = want.bobHeld
				}
				if sent = slices.Sorted(slices.Values(sent)); !slices.Equal(got, sent) {
					t.Errorf("%s sends the rows\n\t%q\nwant\n\t%q", name, got, sent)
				}
			}
			for _, read := range edgeReads {
				require(read.name, edgeStatementLines(t, ctx, pool, reader.who, read.query), read.want)
			}
			out, in := closureStatementLines(t, ctx, pool, reader.who, accessIssue)
			require("the links-out statement of X", out, linksOut)
			require("the links-in statement of X", in, linksIn)
		})
	}

	t.Run("bob's answers", func(t *testing.T) {
		edges, err := Edges(ctx, pool, accessOutsider, Query{Direction: "out", Kind: "issue", ID: accessIssue})
		if err != nil {
			t.Fatalf("read the edges out of X for bob: %v", err)
		}
		for _, edge := range edges {
			t.Errorf("the edges out of X list %s to %s %s for bob, whose every far end is one he may not read", edge.Kind, edge.Node.Kind, edge.Node.ID)
		}
		references, err := Closure(ctx, pool, accessOutsider, accessIssue, text.Origins{})
		if err != nil {
			t.Fatalf("read the references of X for bob: %v", err)
		}
		for _, member := range references.Members {
			t.Errorf("the references of X list the member %s %s for bob, who may not read it", member.Kind, member.RefKey)
		}
		for _, link := range references.Links {
			t.Errorf("the references of X list the link to %s %s for bob, who may not read it", link.Node.Kind, link.Node.ID)
		}
		var linkedFrom []string
		for _, link := range references.LinkedFrom {
			linkedFrom = append(linkedFrom, link.Node.Kind+" "+link.Node.ID)
		}
		slices.Sort(linkedFrom)
		if want := slices.Sorted(slices.Values(append(readable.nodes, "issue PUB-2"))); !slices.Equal(linkedFrom, want) {
			t.Errorf("the references of X list linked_from %q for bob, want %q", linkedFrom, want)
		}
	})
}

var ruleProbedTables = []string{
	"issues", "artifacts", "document_blocks", "asks", "ask_blocks", "comments", "comment_blocks",
	"messages", "message_blocks", "check_results", "components", "graph_nodes", "graph_tuples",
}

var ruleAliases = []string{
	"source_document", "source_block", "source_component", "source_result", "source_item",
	"owner_document", "source_node", "clause_issue", "post_node", "hidden_node",
}

var ownRowRuleAliases = []string{"source_node", "post_node"}

var (
	planAliasCopy = regexp.MustCompile(`_\d+$`)
	condNamesKind = regexp.MustCompile(`\bkind\b`)
	condNamesID   = regexp.MustCompile(`\bid\b`)
)

func planAlias(node explaintest.Node) string {
	return planAliasCopy.ReplaceAllString(node.Alias, "")
}

func requireRuleReadsKeyed(tb testing.TB, keys *explaintest.IndexKeys, name string, plan json.RawMessage) {
	tb.Helper()
	var faults []string
	for _, node := range explaintest.Nodes(tb, plan) {
		alias := planAlias(node)
		if !slices.Contains(ruleProbedTables, node.Relation) || node.Relation != "graph_nodes" && !slices.Contains(ruleAliases, alias) {
			continue
		}
		read := fmt.Sprintf("%s as %s", node, node.Alias)
		switch fault := unkeyedRead(tb, keys, node); {
		case fault != "":
			faults = append(faults, fault)
		case node.Relation != "graph_nodes":
		case alias == "hidden_node" && node.Index != "graph_nodes_hidden":
			faults = append(faults, read+": the reserved-rows predicate reads other than graph_nodes_hidden")
		case alias == listedStoredNodeAlias:
			if node.Index != storedUnlikeAbsentIndex || !condNamesID.MatchString(node.IndexCond) {
				faults = append(faults, read+" under `"+node.IndexCond+"`: a loader reads its list's stored rows other than by (kind, id) of "+storedUnlikeAbsentIndex)
			}
		case node.Index == typedAddressIndex:
			if !condNamesKind.MatchString(node.IndexCond) || !condNamesID.MatchString(node.IndexCond) {
				faults = append(faults, read+" under `"+node.IndexCond+"`: a read of a decision or a reading by other than (kind, id)")
			}
		case alias != "hidden_node" && node.Index != "graph_nodes_pkey":
			faults = append(faults, read+": reads other than graph_nodes' primary key")
		case slices.Contains(ownRowRuleAliases, alias) && !(condNamesKind.MatchString(node.IndexCond) && condNamesID.MatchString(node.IndexCond)):
			faults = append(faults, read+" under `"+node.IndexCond+"`: an access rule reads its node's own row other than by (kind, id)")
		}
	}
	if len(faults) > 0 {
		tb.Errorf("%s reads a table a rule probes, or graph_nodes, other than by an index's key: %s\n%s", name, strings.Join(faults, "; "), explaintest.Outline(tb, plan))
	}
}

func requireTupleReadsKeyed(tb testing.TB, keys *explaintest.IndexKeys, name string, plan json.RawMessage) {
	tb.Helper()
	var faults []string
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Relation != "graph_tuples" {
			continue
		}
		if fault := unkeyedRead(tb, keys, node); fault != "" {
			faults = append(faults, fault)
		}
	}
	if len(faults) > 0 {
		tb.Errorf("%s reads graph_tuples other than by an index's key: %s\n%s", name, strings.Join(faults, "; "), explaintest.Outline(tb, plan))
	}
}

func unkeyedRead(tb testing.TB, keys *explaintest.IndexKeys, node explaintest.Node) string {
	tb.Helper()
	read := fmt.Sprintf("%s as %s", node, node.Alias)
	switch {
	case node.Type != "Index Scan" && node.Type != "Index Only Scan":
		return read + ": no probe of an index"
	case node.IndexCond == "":
		return read + ": under no index condition"
	case !explaintest.CondNamesFirstKey(node.IndexCond, keys.FirstKey(tb, node.Index)):
		return read + " under `" + node.IndexCond + "`: names nothing of the index's first key column"
	}
	return ""
}

func TestAnItemsRuleReadsItsProjectFromItsIssuesKeyWithNoReadOfTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	argument := access.VisibilityArgument(model.Viewer{Person: "bob", Open: true, Sees: []string{"PUB"}, AnyPrivate: true})
	for _, item := range []ItemKind{ItemAsk, ItemComment, ItemMessage} {
		for _, kind := range []string{string(item), item.BlockKind()} {
			statement := explaintest.Statement{
				SQL:  "select " + nodeRegistry[kind].access("$1::text", false, func() string { return "$2" }),
				Args: []any{accessPublicComment, argument},
			}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "json")
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Relation == "issues" {
						t.Errorf("the %s rule under %s reads issues once for each %s it holds to a reader\n%s", kind, mode, kind, explaintest.Outline(t, plan))
					}
				}
			}
		}
	}
}

func TestTheLinksInStatementLooksACitingDocumentUpOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedStatementAccess(t, ctx, database.Pool)
	const issue = "PUB-2"
	seedInOneTransaction(t, ctx, database.Pool, "citing documents", []struct{ what, statement string }{
		{"cite PUB-2 from a document of PUB and one of PRIV", `insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'artifact', id::text, 'issue', '` + issue + `', 'mentions' from artifacts where ref_key in ('PUB-1/open', 'PRIV-1/secret')`},
	})
	if _, in := closureStatementLines(t, ctx, database.Pool, accessOutsider, issue); len(in) != 1 || !strings.Contains(in[0], "PUB-1/open") {
		t.Fatalf("the documents that cite %s are answered to bob as %q, want PUB-1/open alone", issue, in)
	}
	argument, err := readerAccess(accessOutsider)
	if err != nil {
		t.Fatalf("bind bob's access: %v", err)
	}
	statement := explaintest.Statement{SQL: ClosureTag + heldLinksInQuery(), Args: append(closureArgs(issue, accessOutsider), argument)}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "json")
		for _, node := range explaintest.Nodes(t, plan) {
			if planAlias(node) == "source_document" && node.Loops > 0 {
				t.Errorf("under %s the rule looks a citing document up again, %v times\n%s", mode, node.Loops, explaintest.Outline(t, plan))
			}
		}
	}
}

func TestALoaderHoldsARowToItsRuleWithNoSecondReadOfIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	kinds := []string{"issue", "artifact", "block"}
	for _, item := range itemKinds {
		kinds = append(kinds, string(item), item.BlockKind())
	}
	covered := map[string]bool{}
	for _, kindCase := range nodeAccessCases() {
		if !slices.Contains(kinds, kindCase.kind) {
			continue
		}
		covered[kindCase.kind] = true
		var rows []edgeRow
		for _, id := range slices.Concat(kindCase.hidden, kindCase.readable) {
			rows = append(rows, edgeRow{otherKind: kindCase.kind, otherID: id})
		}
		recorder := &statementRecorder{Queryer: database.Pool}
		if _, err := resolveNodes(ctx, recorder, kindCase.outsider, kindCase.byRefKey, allScopes, rows); err != nil {
			t.Fatalf("resolve the %s nodes for %s: %v", kindCase.kind, kindCase.outsider.ID, err)
		}
		held := 0
		for _, sent := range recorder.statements {
			if !strings.Contains(sent.sql, access.Marker) {
				continue
			}
			held++
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainAfter(t, ctx, database.Pool, nil, explaintest.Statement{SQL: sent.sql, Args: sent.args}, mode, "json")
				for _, node := range explaintest.Nodes(t, plan) {
					if slices.Contains([]string{"source_document", "source_block", "source_item", "clause_issue"}, planAlias(node)) {
						t.Errorf("the %s loader under %s reads %s again as %s to hold a row to its rule\n%s",
							kindCase.kind, mode, node.Relation, node.Alias, explaintest.Outline(t, plan))
					}
				}
			}
		}
		if held == 0 {
			t.Errorf("the %s loader (by ref_key: %t) sends no statement that binds its rule", kindCase.kind, kindCase.byRefKey)
		}
	}
	for _, kind := range kinds {
		if !covered[kind] {
			t.Errorf("the table holds no case of the kind %s", kind)
		}
	}
}

// TestTheHeldReferencesStatementsReadEachRuleByItsKey reads the plan of every statement a held
// read sends - the edge statement of each arm, both closure statements and each loader's (the block
// loader's at batches below and above blockNodesKeptPlan) - under both plan cache modes, with
// sequential and bitmap scans off, so a read no index can key shows as a sequential scan or an index
// scan under no condition. The reasoning loader's part_of walk reads graph_tuples by an index's key
// too. The issue, artifact, ask, comment and message loaders read the stored rows of their list
// through graph_nodes_unlike_absent, which holds every row of those kinds that is not live or not
// project-visible, so a node it lacks is live and reserved for nobody.
func TestTheHeldReferencesStatementsReadEachRuleByItsKey(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedStatementAccess(t, ctx, database.Pool)
	analyzeRelations(t, database, "graph_nodes")
	pool := database.Pool

	recorder := &statementRecorder{Queryer: pool}
	edgeQueries := []Query{
		{Direction: "in", Kind: "issue", ID: accessIssue},
		{Direction: "out", Kind: "issue", ID: accessIssue},
		{Direction: "out", Kind: graphstore.KindLens, ID: accessPublicLens},
		{Direction: "in", Kind: "artifact", ID: "PUB-1/open"},
		{Direction: "out", Kind: "artifact", ID: accessPublicDocument},
		{Direction: "in", Kind: "comment", ID: accessPublicComment},
		{Direction: "out", Kind: "comment", ID: accessPublicComment},
	}
	for _, query := range edgeQueries {
		if _, err := Edges(ctx, recorder, accessOutsider, query); err != nil {
			t.Fatalf("read the edges of %+v for bob: %v", query, err)
		}
	}
	if _, err := Closure(ctx, recorder, accessOutsider, accessIssue, text.Origins{}); err != nil {
		t.Fatalf("read the references of X for bob: %v", err)
	}
	for _, kindCase := range nodeAccessCases() {
		var rows []edgeRow
		for _, id := range slices.Concat(kindCase.hidden, kindCase.readable) {
			rows = append(rows, edgeRow{otherKind: kindCase.kind, otherID: id})
		}
		if _, err := resolveNodes(ctx, recorder, kindCase.outsider, kindCase.byRefKey, allScopes, rows); err != nil {
			t.Fatalf("resolve the %s nodes for %s: %v", kindCase.kind, kindCase.outsider.ID, err)
		}
	}
	if _, _, err := OwedBlockNode(ctx, recorder, accessOutsider, "PRIV-1/owed#b1"); err != nil {
		t.Fatalf("read the owed block for bob: %v", err)
	}
	if _, _, err := RemovedItemBlockNode(ctx, recorder, accessOutsider, ItemComment, "comment/"+accessPrivateComment+"#b2", 2); err != nil {
		t.Fatalf("read the removed block for bob: %v", err)
	}
	fewBlocks := []edgeRow{{otherKind: BlockNodeKind, otherID: "PRIV-1/secret#b1"}, {otherKind: BlockNodeKind, otherID: "PUB-1/open#b1"}}
	manyBlocks := slices.Clone(fewBlocks)
	for len(manyBlocks) <= blockNodesKeptPlan {
		manyBlocks = append(manyBlocks, edgeRow{otherKind: BlockNodeKind, otherID: fmt.Sprintf("PUB-1/open#b%d", len(manyBlocks)+1)})
	}
	for _, rows := range [][]edgeRow{fewBlocks, manyBlocks} {
		if _, err := resolveNodes(ctx, recorder, accessOutsider, false, allScopes, rows); err != nil {
			t.Fatalf("resolve %d blocks for bob: %v", len(rows), err)
		}
	}

	var statements []explaintest.Statement
	sent := map[string]bool{}
	for _, statement := range recorder.statements {
		if sent[statement.sql] {
			continue
		}
		sent[statement.sql] = true
		args := statement.args
		if len(args) > 0 {
			if _, mode := args[0].(pgx.QueryExecMode); mode {
				args = args[1:]
			}
		}
		statements = append(statements, explaintest.Statement{SQL: statement.sql, Args: args})
	}
	held := func(marker string) []explaintest.Statement {
		var found []explaintest.Statement
		for _, statement := range statements {
			if strings.Contains(statement.SQL, marker) && strings.Contains(statement.SQL, access.Marker) {
				found = append(found, statement)
			}
		}
		return found
	}
	if got := len(held(EdgesTag)); got != len(edgeQueries) {
		t.Errorf("bob's reads sent %d edge statements that bind an access rule, want one for each of the %d edge reads", got, len(edgeQueries))
	}
	for _, marker := range []string{"targets (kind, id)", `d.node_id = any((select $1::text[])::text[])`, `d.node_id = any($1)`} {
		if len(held(marker)) == 0 {
			t.Errorf("bob's reads sent no statement holding %q that binds an access rule", marker)
		}
	}

	scansOff := []explaintest.Statement{{SQL: "set local enable_seqscan = off"}, {SQL: "set local enable_bitmapscan = off"}}
	keys := explaintest.NewIndexKeys(pool)
	plan := func(statement explaintest.Statement, mode string) json.RawMessage {
		return explaintest.ExplainAfter(t, ctx, pool, scansOff, statement, mode, "json")
	}
	const walk = "with recursive standing ("
	readAs := map[string]bool{}
	for index, statement := range statements {
		name := fmt.Sprintf("statement %d (%s)", index+1, statementHead(statement.SQL))
		for _, mode := range explaintest.PlanCacheModes {
			planned := plan(statement, mode)
			requireRuleReadsKeyed(t, keys, name+" under "+mode, planned)
			if strings.Contains(statement.SQL, walk) {
				requireTupleReadsKeyed(t, keys, name+" under "+mode, planned)
			}
			for _, node := range explaintest.Nodes(t, planned) {
				readAs[planAlias(node)] = true
			}
		}
	}
	for _, alias := range ruleAliases {
		if !readAs[alias] {
			t.Errorf("no plan reads a table as %s, so the test holds no read of that rule's", alias)
		}
	}

	inStatements := held("targets (kind, id)")
	if len(inStatements) != 1 {
		t.Fatalf("no held links-in statement to splice the controls into")
	}
	in := inStatements[0]
	for _, control := range []struct {
		name, from, to, cannotTell string
	}{
		{"the artifact rule probed by an expression no index holds", "source_document.ref_key = ", "lower(source_document.ref_key) = ",
			"a probe of artifacts by its key from a read of every row"},
		{"the store node rule probed by its id alone", "source_node.kind = '", "source_node.kind || '' = '",
			"a probe of a node's own row by (kind, id) from one by its id alone"},
		{"the store node rule through the loaders' index", "source_node.kind = '", "(source_node.state <> 'live' or source_node.visibility <> 'project') and source_node.kind = '",
			"a rule's probe of graph_nodes' primary key from one of the index that lacks the live, project-visible rows"},
		{"the reserved-rows predicate over an expression of visibility", "hidden_node.visibility", "(hidden_node.visibility || '')",
			"a read of the reserved rows from a read of graph_nodes' primary key"},
	} {
		if !strings.Contains(in.SQL, control.from) {
			t.Fatalf("the held links-in statement holds no %q to splice %s into", control.from, control.name)
		}
		spliced := explaintest.Statement{SQL: strings.ReplaceAll(in.SQL, control.from, control.to), Args: in.Args}
		for _, mode := range explaintest.PlanCacheModes {
			planned := plan(spliced, mode)
			explaintest.RequireControlFails(t, control.name+" under "+mode, "the control", control.cannotTell, planned,
				func(tb testing.TB) { requireRuleReadsKeyed(tb, keys, control.name+" under "+mode, planned) })
		}
	}

	ownBlock := "n.kind = '" + BlockNodeKind + "' and n.id = $1 and " + writeStatedBlock("n")
	owedReads := held(ownBlock)
	if len(owedReads) == 0 {
		t.Fatalf("no held statement reads an owed block by %q", ownBlock)
	}
	byKind := explaintest.Statement{SQL: strings.ReplaceAll(owedReads[0].SQL, ownBlock, strings.Replace(ownBlock, "n.id = ", "n.id || '' = ", 1)), Args: owedReads[0].Args}
	for _, mode := range explaintest.PlanCacheModes {
		name := "the owed block read by its kind alone under " + mode
		planned := plan(byKind, mode)
		explaintest.RequireControlFails(t, name, "the control", "a read of one decision by (kind, id) from one of every decision and reading", planned,
			func(tb testing.TB) { requireRuleReadsKeyed(tb, keys, name, planned) })
	}

	loaders := held(listedStoredNodeAlias)
	for _, kind := range []string{"issue", "artifact", "ask", "comment", "message"} {
		if !slices.ContainsFunc(loaders, func(statement explaintest.Statement) bool {
			return strings.Contains(statement.SQL, listedStoredNodeAlias+".kind = '"+kind+"'")
		}) {
			t.Errorf("no held statement of the %s loader reads %s", kind, listedStoredNodeAlias)
		}
	}
	for index, statement := range loaders {
		for _, control := range []struct {
			name  string
			parts [][2]string
		}{
			{"with no condition on (kind, id)", [][2]string{{".kind = '", ".kind || '' = '"}, {".id = any(", ".id || '' = any("}}},
			{"by kind alone", [][2]string{{".id = any(", ".id || '' = any("}}},
		} {
			reads := strings.Count(statement.SQL, listedStoredNodeAlias+".kind = '")
			if reads == 0 {
				t.Fatalf("loader statement %d reads no stored rows by their kind: %s", index+1, statementHead(statement.SQL))
			}
			for read := range reads {
				sql := statement.SQL
				for _, part := range control.parts {
					pieces := strings.Split(sql, listedStoredNodeAlias+part[0])
					if read+1 >= len(pieces) {
						t.Fatalf("loader statement %d holds %q %d times, not once in each read of its stored rows: %s", index+1, listedStoredNodeAlias+part[0], len(pieces)-1, statementHead(sql))
					}
					sql = strings.Join(pieces[:read+1], listedStoredNodeAlias+part[0]) + listedStoredNodeAlias + part[1] + strings.Join(pieces[read+1:], listedStoredNodeAlias+part[0])
				}
				for _, mode := range explaintest.PlanCacheModes {
					name := fmt.Sprintf("loader statement %d making its read %d of stored rows %s under %s", index+1, read+1, control.name, mode)
					planned := plan(explaintest.Statement{SQL: sql, Args: statement.Args}, mode)
					explaintest.RequireControlFails(t, name, "the control", "a read of the list's stored rows by (kind, id) from one of every row of the index", planned,
						func(tb testing.TB) { requireRuleReadsKeyed(tb, keys, name, planned) })
				}
			}
		}
	}

	walks := held(walk)
	if len(walks) == 0 {
		t.Fatalf("no held reasoning loader statement to splice the walk's control into")
	}
	const from, to = "t.from_kind = ", "t.from_kind || '' = "
	if !strings.Contains(walks[0].SQL, from) {
		t.Fatalf("the held reasoning loader statement holds no %q to splice the walk's control into", from)
	}
	spliced := explaintest.Statement{SQL: strings.ReplaceAll(walks[0].SQL, from, to), Args: walks[0].Args}
	for _, mode := range explaintest.PlanCacheModes {
		planned := plan(spliced, mode)
		explaintest.RequireControlFails(t, "the part_of walk probed by an expression of its kind under "+mode, "the control",
			"a probe of graph_tuples by its key from one by a later column", planned,
			func(tb testing.TB) { requireTupleReadsKeyed(tb, keys, "the walk's control under "+mode, planned) })
	}
}

func statementHead(sql string) string {
	head := strings.Join(strings.Fields(sql), " ")
	if len(head) > 80 {
		head = head[:80]
	}
	return head
}
