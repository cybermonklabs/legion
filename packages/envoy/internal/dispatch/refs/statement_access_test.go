package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	statementReservedDocument = "acce5500-0000-4000-8000-000000000609"
	statementReservedKey      = "PUB-2/reserved"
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
		{"create the reserved document", `insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, created_by) values
			('` + statementReservedDocument + `', 'PUB-2', 'PUB', null, 'reserved', 'reserved', 'doc', ` + alice + `)`},
		{"version the reserved document", `insert into artifact_versions (artifact_id, number, authors, markdown)
			values ('` + statementReservedDocument + `', 1, '[{"kind":"user","id":"alice"}]', null)`},
		{"index the reserved document's blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, b.block_id, a.ref_key || '#' || b.block_id, 'paragraph', 'sha', 'Block of reserved', 1, now()
			from artifacts a cross join (values ('b1'), ('b2')) b (block_id) where a.id = '` + statementReservedDocument + `'`},
		{"link X and its comment", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('issue', '` + accessIssue + `', 'issue', 'PRIV-1', 'mentions'),
			('issue', '` + accessIssue + `', 'block', '` + statementReservedKey + `#b1', 'mentions'),
			('comment', '` + accessPublicComment + `', 'block', '` + statementReservedKey + `#b1', 'mentions'),
			('comment', '` + accessPublicComment + `', 'issue', 'PRIV-2', 'decided_by'),
			('issue', 'PUB-2', 'issue', '` + accessIssue + `', 'mentions')`},
		{"link X's document's block", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values
			('` + accessPublicDocument + `', 'b1', 'PUB-1/open#b1', 'block', '` + statementReservedKey + `#b2', 'mentions', 1),
			('` + accessPublicDocument + `', 'b1', 'PUB-1/open#b1', 'block', 'PRIV-1/secret#b1', 'mentions', 1)`},
		{"place X under PRIV-1", `update issues set parent_key = 'PRIV-1' where key = '` + accessIssue + `'`},
		{"place PRIV-2 under X", `update issues set parent_key = '` + accessIssue + `' where key = 'PRIV-2'`},
		{"block X and by X", `insert into issue_links (issue_key, kind, target_key) values
			('` + accessIssue + `', 'blocked_by', 'PRIV-2'), ('PRIV-1', 'blocked_by', '` + accessIssue + `')`},
		{"place the lens of PUB on two blocks", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('lens', '` + accessPublicLens + `', 'part_of', 'block', '` + statementReservedKey + `#b1', now(), ` + alice + `, 0, true),
			('lens', '` + accessPublicLens + `', 'part_of', 'block', 'PRIV-1/secret#b1', now(), ` + alice + `, 0, true)`},
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reservation: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	reserveForAuthor(t, tx, graphstore.KindArtifact, statementReservedKey)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reservation: %v", err)
	}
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
// both closure statements send, before node resolution, for four readers: bob, who may not read
// PRIV and is not the reserved document's author, held (accessOutsider) and with a viewer that
// sees every row; and alice, who may read PRIV and wrote the reserved document, held and not. A row
// whose other end bob may not read is no row of his inbound read; on his outbound read a tie to
// such an end is none, while a text link to it stays, its far end withheld by the loaders. A tie
// to a block of the reserved document, and the links-out statement's row of a block of it, is no
// row of his on any read. alice's rows are main's, held or not.
func TestTheReferencesStatementsWithholdARowBeforeTheyFoldIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedStatementAccess(t, ctx, database.Pool)
	pool := database.Pool

	everyReader := func(rows ...string) map[string][]string {
		return map[string][]string{"bob, held": rows, "bob, not held": rows, "alice, held": rows, "alice, not held": rows}
	}
	reserved := statementReservedKey
	xIn := everyReader(
		"attached_to artifact "+accessPublicChecks, "attached_to artifact "+accessPublicDocument, "attached_to artifact "+accessPublicOwed,
		"blocked_by issue PRIV-1", "child_of issue PRIV-2",
		"mentions block PRIV-1/secret#b1", "mentions block PUB-2/moved#b1", "mentions comment "+accessPrivateComment,
		"mentions issue PUB-2")
	xIn["bob, held"] = []string{
		"attached_to artifact " + accessPublicChecks, "attached_to artifact " + accessPublicDocument, "attached_to artifact " + accessPublicOwed,
		"mentions issue PUB-2"}
	xOut := everyReader("blocked_by issue PRIV-2", "child_of issue PRIV-1", "mentions block "+reserved+"#b1", "mentions issue PRIV-1")
	xOut["bob, held"] = []string{"mentions block " + reserved + "#b1", "mentions issue PRIV-1"}
	lensOut := everyReader("part_of block PRIV-1/secret#b1", "part_of block "+reserved+"#b1")
	lensOut["bob, held"] = []string{}
	lensOut["bob, not held"] = []string{"part_of block PRIV-1/secret#b1"}
	edgeReads := []struct {
		name  string
		query Query
		want  map[string][]string
	}{
		{"the edge statement into X", Query{Direction: "in", Kind: "issue", ID: accessIssue}, xIn},
		{"the edge statement out of X", Query{Direction: "out", Kind: "issue", ID: accessIssue}, xOut},
		{"the edge statement out of the lens of PUB", Query{Direction: "out", Kind: graphstore.KindLens, ID: accessPublicLens}, lensOut},
	}

	linksOut := everyReader("artifact "+reserved+" [mentions]", "artifact PRIV-1/secret [mentions]", "issue PRIV-2 [decided_by]")
	linksOut["bob, held"] = []string{"artifact PRIV-1/secret [mentions]"}
	linksOut["bob, not held"] = []string{"artifact PRIV-1/secret [mentions]", "issue PRIV-2 [decided_by]"}
	linksIn := everyReader("artifact PRIV-1/secret [mentions]", "artifact PRIV-2/moved [mentions]",
		"comment "+accessPrivateComment+" [mentions]", "issue PUB-2 [mentions]")
	linksIn["bob, held"] = []string{"issue PUB-2 [mentions]"}

	for _, reader := range statementReaders {
		t.Run(reader.name, func(t *testing.T) {
			for _, read := range edgeReads {
				want := slices.Sorted(slices.Values(read.want[reader.name]))
				if got := edgeStatementLines(t, ctx, pool, reader.who, read.query); !slices.Equal(got, want) {
					t.Errorf("%s sends the rows\n\t%q\nwant\n\t%q", read.name, got, want)
				}
			}
			out, in := closureStatementLines(t, ctx, pool, reader.who, accessIssue)
			for _, read := range []struct {
				name      string
				got, want []string
			}{
				{"the links-out statement of X", out, linksOut[reader.name]},
				{"the links-in statement of X", in, linksIn[reader.name]},
			} {
				if want := slices.Sorted(slices.Values(read.want)); !slices.Equal(read.got, want) {
					t.Errorf("%s sends the rows\n\t%q\nwant\n\t%q", read.name, read.got, want)
				}
			}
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
		if want := []string{"issue PUB-2"}; !slices.Equal(linkedFrom, want) {
			t.Errorf("the references of X list linked_from %q for bob, want %q", linkedFrom, want)
		}
	})
}

var ruleProbedTables = []string{
	"issues", "artifacts", "document_blocks", "asks", "ask_blocks", "comments", "comment_blocks",
	"messages", "message_blocks", "check_results", "components", "graph_nodes", "graph_tuples",
}

var ruleAliases = []string{
	"source_document", "named_document", "source_block", "source_component", "source_result", "source_item",
	"owner_issue", "owner_document", "source_node", "clause_issue", "message_node", "holder", "later", "hidden_node",
}

var ownRowRuleAliases = []string{"source_node", "message_node"}

var (
	planAliasCopy = regexp.MustCompile(`_\d+$`)
	condNamesKind = regexp.MustCompile(`\bkind\b`)
	condNamesID   = regexp.MustCompile(`\bid\b`)

	itemBlockReserved = regexp.MustCompile(`hidden_node\.kind = '(ask|comment|message)_block' and hidden_node\.id = ([a-z_]+\.[a-z_]+)`)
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
		case alias == "stored_visible_node" && node.Index == storedUnlikeAbsentIndex:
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

// looksDocumentsUp is whether statement, sent by a read that is not held, holds a document's block
// to its document's reservation through blockSourceReadable, which looks the block's document up.
func looksDocumentsUp(statement explaintest.Statement) bool {
	return !strings.Contains(statement.SQL, access.Marker) && strings.Contains(statement.SQL, "document_blocks source_block")
}

// documentLookups is how many times a plan's nodes ran blockSourceReadable's lookup of a block's
// document, by document_blocks or by artifacts.
func documentLookups(nodes []explaintest.Node) float64 {
	var loops float64
	for _, node := range nodes {
		if slices.Contains([]string{"source_block", "source_document", "named_document"}, planAlias(node)) {
			loops += node.Loops
		}
	}
	return loops
}

// TestTheHeldReferencesStatementsReadEachRuleByItsKey reads the plan of every statement a held
// read sends - the edge statement of each arm, both closure statements, each loader's (the block
// loader's at batches below and above blockNodesKeptPlan) and the names pass's - and of each
// statement a read that is not held sends that binds an author reservation on every read - the
// edge statement of each direction (an inbound one holds a citing document's block to its own and
// its document's), both closure statements, the block loader's at both batches, the loader of each
// item kind's blocks, the reasoning loader's and the names pass's - each under both plan cache
// modes, with sequential and bitmap scans off, so a read no index can key shows as a sequential
// scan or an index scan under no condition. The loader of an item's blocks, held and not, holds
// each block to its item's author reservation, and so does every test of an item's block over the
// reserved rows, the closure statements' among them. The reasoning loader's part_of walks read
// graph_tuples by an index's key too. On a store that reserves no document, which is every store
// the server writes, a statement that is not held and holds a document's block to its document's
// reservation looks no block's document up.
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
	for _, who := range []model.Actor{accessOutsider, openOutsider} {
		if _, err := Closure(ctx, recorder, who, accessIssue, text.Origins{}); err != nil {
			t.Fatalf("read the references of X for %s: %v", who.ID, err)
		}
	}
	for _, query := range edgeQueries {
		if _, err := readEdgeRows(ctx, recorder, openOutsider, query); err != nil {
			t.Fatalf("read the edge rows of %+v for bob, not held: %v", query, err)
		}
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
	for _, who := range []model.Actor{accessOutsider, openOutsider} {
		if _, _, err := RemovedItemBlockNode(ctx, recorder, who, ItemComment, "comment/"+accessPrivateComment+"#b2", 2); err != nil {
			t.Fatalf("read the removed block for %s: %v", who.ID, err)
		}
	}
	for _, kindCase := range nodeAccessCases() {
		if !slices.Contains([]string{graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk,
			ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind()}, kindCase.kind) {
			continue
		}
		var rows []edgeRow
		for _, id := range slices.Concat(kindCase.hidden, kindCase.readable) {
			rows = append(rows, edgeRow{otherKind: kindCase.kind, otherID: id})
		}
		if _, err := resolveNodes(ctx, recorder, openOutsider, false, allScopes, rows); err != nil {
			t.Fatalf("resolve the %s nodes for bob, not held: %v", kindCase.kind, err)
		}
	}
	fewBlocks := []edgeRow{{otherKind: BlockNodeKind, otherID: "PRIV-1/secret#b1"}, {otherKind: BlockNodeKind, otherID: "PUB-1/open#b1"}}
	manyBlocks := slices.Clone(fewBlocks)
	for len(manyBlocks) <= blockNodesKeptPlan {
		manyBlocks = append(manyBlocks, edgeRow{otherKind: BlockNodeKind, otherID: fmt.Sprintf("PUB-1/open#b%d", len(manyBlocks)+1)})
	}
	for _, who := range []model.Actor{accessOutsider, openOutsider} {
		for _, rows := range [][]edgeRow{fewBlocks, manyBlocks} {
			if _, err := resolveNodes(ctx, recorder, who, false, allScopes, rows); err != nil {
				t.Fatalf("resolve %d blocks for %s: %v", len(rows), who.ID, err)
			}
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
	for _, marker := range []string{"sources (kind, id)", "targets (kind, id)"} {
		if got := len(held(marker)); got != 1 {
			t.Errorf("bob's held closure read sent %d statements holding %q that bind an access rule, want one", got, marker)
		}
	}
	for _, read := range []struct{ name, marker string }{
		{"the names pass", namesTag},
		{"the reasoning loader", "standing_ties"},
	} {
		var bound, unbound int
		for _, statement := range statements {
			switch {
			case !strings.Contains(statement.SQL, read.marker):
			case strings.Contains(statement.SQL, access.Marker):
				bound++
			default:
				unbound++
			}
		}
		if bound == 0 || unbound == 0 {
			t.Errorf("the reads sent %d statements of %s that bind an access rule and %d that bind none, want each of a held read and of one that is not", bound, read.name, unbound)
		}
	}
	documentReserved := documentBlockVisible("a.ref_key", "$2")
	for _, batch := range []struct{ name, predicate string }{
		{"below blockNodesKeptPlan", `d.node_id = any((select $1::text[])::text[])`},
		{"above blockNodesKeptPlan", `d.node_id = any($1::text[])`},
	} {
		var bound, unbound int
		for _, statement := range statements {
			switch {
			case !strings.Contains(statement.SQL, batch.predicate) || !strings.Contains(statement.SQL, documentReserved):
			case strings.Contains(statement.SQL, access.Marker):
				bound++
			default:
				unbound++
			}
		}
		if bound == 0 || unbound == 0 {
			t.Errorf("the reads sent %d block loader statements of a batch %s that bind an access rule and %d that bind none, each holding its block's document to its reservation; want each of a held read and of one that is not",
				bound, batch.name, unbound)
		}
	}
	citingReserved := "hidden_node.kind = '" + StoredKindOf(BlockNodeKind) + "' and hidden_node.id = e.other_id"
	citingDocumentReserved := "hidden_node.kind = '" + StoredKindOf(graphstore.KindArtifact) + "' and hidden_node.id = source_document.ref_key"
	var inbound, inboundReserved int
	for _, query := range edgeQueries {
		if query.Direction == "in" {
			inbound++
		}
	}
	for _, statement := range statements {
		if strings.Contains(statement.SQL, EdgesTag) && strings.Contains(statement.SQL, "g.to_id = (select ") && !strings.Contains(statement.SQL, access.Marker) &&
			strings.Contains(statement.SQL, citingReserved) && strings.Contains(statement.SQL, citingDocumentReserved) {
			inboundReserved++
		}
	}
	if inboundReserved != inbound {
		t.Errorf("bob's inbound reads that are not held sent %d edge statements that hold a citing document's block to its own and its document's reservation, want one for each of the %d inbound reads", inboundReserved, inbound)
	}
	for _, item := range itemKinds {
		tables, err := item.tables()
		if err != nil {
			t.Fatal(err)
		}
		alias := "t"
		if item == ItemMessage {
			alias = "m"
		}
		itemReserved := "hidden_node.kind = '" + StoredKindOf(string(item)) + "' and hidden_node.id = " + alias + ".id::text"
		var bound, unbound int
		for _, statement := range statements {
			switch {
			case !strings.Contains(statement.SQL, "from "+tables.blocks+" b") || !strings.Contains(statement.SQL, itemReserved):
			case strings.Contains(statement.SQL, access.Marker):
				bound++
			default:
				unbound++
			}
		}
		if bound == 0 || unbound == 0 {
			t.Errorf("the reads sent %d loader statements of %s blocks that bind an access rule and %d that bind none, each holding its block to the %s's reservation; want each of a held read and of one that is not",
				bound, item, unbound, item)
		}
	}
	itemBlockClosures := 0
	for index, statement := range statements {
		tests := itemBlockReserved.FindAllStringSubmatch(statement.SQL, -1)
		if strings.HasPrefix(statement.SQL, ClosureTag) && len(tests) > 0 {
			itemBlockClosures++
		}
		for _, test := range tests {
			itemReserved := "hidden_node.kind = '" + StoredKindOf(test[1]) + "' and hidden_node.id = split_part(split_part(" + test[2] + ", '#', 1), '/', 2)"
			if !strings.Contains(statement.SQL, itemReserved) {
				t.Errorf("statement %d (%s) holds a block of a %s to its own reservation at %s and not to its %s's", index+1, statementHead(statement.SQL), test[1], test[2], test[1])
			}
		}
	}
	if itemBlockClosures != 4 {
		t.Errorf("the reads sent %d closure statements that test an item's block off the reserved rows, want 4: links out and links in, held and not", itemBlockClosures)
	}

	scansOff := []explaintest.Statement{{SQL: "set local enable_seqscan = off"}, {SQL: "set local enable_bitmapscan = off"}}
	keys := explaintest.NewIndexKeys(pool)
	plan := func(statement explaintest.Statement, mode string) json.RawMessage {
		return explaintest.ExplainAfter(t, ctx, pool, scansOff, statement, mode, "json")
	}
	readAs := map[string]bool{}
	var lookupsWhileReserved float64
	for index, statement := range statements {
		name := fmt.Sprintf("statement %d (%s)", index+1, statementHead(statement.SQL))
		for _, mode := range explaintest.PlanCacheModes {
			planned := plan(statement, mode)
			requireRuleReadsKeyed(t, keys, name+" under "+mode, planned)
			if strings.Contains(statement.SQL, "standing_ties") {
				requireTupleReadsKeyed(t, keys, name+" under "+mode, planned)
			}
			nodes := explaintest.Nodes(t, planned)
			for _, node := range nodes {
				readAs[planAlias(node)] = true
			}
			if looksDocumentsUp(statement) {
				lookupsWhileReserved += documentLookups(nodes)
			}
			if strings.Contains(statement.SQL, "graph_nodes hidden_node") &&
				!slices.ContainsFunc(nodes, func(node explaintest.Node) bool { return node.Index == "graph_nodes_hidden" }) {
				t.Errorf("%s under %s binds the reserved-rows predicate and reads no graph_nodes_hidden:\n%s", name, mode, explaintest.Outline(t, planned))
			}
		}
	}
	for _, alias := range ruleAliases {
		if !readAs[alias] {
			t.Errorf("no plan reads a table as %s, so the test holds no read of that rule's", alias)
		}
	}

	lifted := []explaintest.Statement{{SQL: "update graph_nodes set visibility = '" + graphstore.VisibilityProject + "' where kind = '" + StoredKindOf(graphstore.KindArtifact) + "'"}}
	judged := 0
	for index, statement := range statements {
		if !looksDocumentsUp(statement) {
			continue
		}
		judged++
		name := fmt.Sprintf("statement %d (%s)", index+1, statementHead(statement.SQL))
		for _, mode := range explaintest.PlanCacheModes {
			planned := explaintest.ExplainAfter(t, ctx, pool, lifted, statement, mode, "json")
			if lookups := documentLookups(explaintest.Nodes(t, planned)); lookups > 0 {
				t.Errorf("%s under %s looks a block's document up %.0f times on a store that reserves no document, want none:\n%s", name, mode, lookups, explaintest.Outline(t, planned))
			}
		}
	}
	if judged < len(edgeQueries) {
		t.Errorf("the reads that are not held sent %d statements that hold a document's block to its document's reservation, want one at least for each of the %d edge reads", judged, len(edgeQueries))
	}
	if lookupsWhileReserved == 0 {
		t.Errorf("with a document reserved for alice, no statement that is not held looked a block's document up, so the check of a store that reserves none sees nothing")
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

	walks := held("standing_ties")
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
