package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestEdgesIntoANodesBlocksListTheLinksWrittenIntoThem holds refs.Edges' in read of a document
// (WholeDocuments false, and true with Kinds mentions), a message, a comment and an ask (with no
// exclusion, and with AskBacklinkExclusions as its panel reads it) to the fixture's own links: the
// raw rows of the statement Edges sends first, run again, are the rows the fixture wrote for the
// read to list, in order, and no other. The rows are compared before Edges resolves them, because a
// source block with no position resolves to no node, so a comparison of resolved edges would miss a
// statement that lists one.
//
// The fixture writes a link of each kind that can end at a block into each read node's blocks. The
// plan of each of the six statements, read under explain (analyze) with sequential scans off and
// under the default settings, reads text_links by target, with an Index Cond on to_id, and no more
// of its rows than end at the node read or at one of its current blocks; reads no blocks table
// whole, and none into a hash join but by an index probe; and reads comments and messages by
// replies_to_block wherever it tests it. Every table the plans read holds at least
// edgesOutsideNodes rows, written by COPY and analyzed, so the default settings plan from real
// sizes. With -v the test logs the in statement of a document, on one line.
func TestEdgesIntoANodesBlocksListTheLinksWrittenIntoThem(t *testing.T) {
	t.Parallel()
	fixture := newEdgesFixture(t)
	pool := fixture.database.Pool
	every := append(append(slices.Clone(fixture.reads), fixture.cited), fixture.kinds...)
	for index := range every {
		every[index].statement = edgesStatement(t, pool, every[index].query)
	}
	reads, others := every[:len(fixture.reads)], every[len(fixture.reads):]
	for index := range reads {
		for setting, settings := range edgesPlanSettings {
			reads[index].plans[setting] = explainAnalyzed(t, pool, reads[index].statement, settings.settings...)
		}
	}
	keys := explaintest.NewIndexKeys(pool)

	t.Run("outside graph", func(t *testing.T) {
		for _, subject := range fixture.subjects {
			counts := blockLinkCounts(t, pool, subject)
			tables := slices.Clone(edgesLinkTables)
			if replies, ok := edgesReplyTables[subject.blockKind]; ok {
				tables = append(tables, replies)
			}
			for _, table := range tables {
				inside, outside := counts[table][0], counts[table][1]
				if inside == 0 || outside < 5*inside {
					t.Errorf("the fixture holds %d links of %s into the blocks of %s and %d into other blocks of kind %s; want at least one, and at least five times as many outside", inside, table, subject.node, outside, subject.blockKind)
				}
			}
		}
	})

	t.Run("edges", func(t *testing.T) {
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				if read.query.Kind == "artifact" && !read.query.WholeDocuments {
					t.Logf("in statement, document: %s", strings.Join(strings.Fields(read.statement.sql), " "))
				}
				requireListedRows(t, pool, read)
			})
		}
	})

	t.Run("plan", func(t *testing.T) {
		for _, read := range reads {
			for setting, settings := range edgesPlanSettings {
				t.Run(read.name+"/"+settings.name, func(t *testing.T) {
					requireKeyedReads(t, keys, read.plans[setting])
				})
			}
		}
	})

	t.Run("count", func(t *testing.T) {
		for _, read := range reads {
			counts := edgesTargetCounts(t, pool, read.query)
			for setting, settings := range edgesPlanSettings {
				t.Run(read.name+"/"+settings.name, func(t *testing.T) {
					requireCountedReads(t, read.plans[setting], counts)
				})
			}
		}
	})

	t.Run("other nodes", func(t *testing.T) {
		for _, read := range others {
			t.Run(read.name, func(t *testing.T) {
				requireListedRows(t, pool, read)
			})
		}
	})
}

// edgesOutsideNodes is how many issues the outside graph holds, and under them as many
// documents, asks, comments and messages, each with one block and one link from it: the least
// number of rows every table the statements read holds.
const edgesOutsideNodes = 10000

const edgesCitingDocuments = 100

// edgesWholeDocumentRead names, in the kinds case, the in read of a document with WholeDocuments
// true.
const edgesWholeDocumentRead = "whole document"

var edgesReadNodes = []string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component",
	graphstore.KindConstraint, graphstore.KindInteraction, "issue", graphstore.KindLens, graphstore.KindLensBlock,
	graphstore.KindLensKind, "message", "message_block", "page", "person", ResultNodeKind, graphstore.KindRisk, "role", "session",
	edgesWholeDocumentRead,
}

// edgesPlanSettings are the two settings each plan is read under: sequential scans off, which
// leaves the planner only the reads an index gives it, and the default settings, which plan from
// the fixture's analyzed sizes. JIT is off under both, as on production's database (D11 of the plan
// of the graph read's one-hop change): it changes how a plan runs, not which plan is chosen.
var edgesPlanSettings = [2]struct {
	name     string
	settings []string
}{
	{name: "enable_seqscan off", settings: []string{"set local jit = off", "set local enable_seqscan = off"}},
	{name: "default settings", settings: []string{"set local jit = off"}},
}

// edgesLinkTables are the tables that store a link, and edgesBlockTables the tables of the blocks
// a link starts or ends at, with edgesReplyTables, the table of the replies that can name a block of
// each kind: a comment answers a comment's block and an ask's part, a message a message's block,
// and nothing answers a document's block.
var (
	edgesLinkTables  = []string{"text_links"}
	edgesBlockTables = []string{"document_blocks", "ask_blocks", "comment_blocks", "message_blocks"}
	edgesReplyTables = map[string]string{"ask_block": "comments", "comment_block": "comments", "message_block": "messages"}
)

// edgesReplyIndexes are the indexes that key comments and messages by the block a reply names
// (migration 0142). Each is partial on replies_to_block is not null, so a scan through one tests
// replies_to_block though it may print no condition: the index's predicate holds it.
var edgesReplyIndexes = []string{"comments_replies_to_block", "messages_replies_to_block"}

// An Index Cond keys a column when one of its comparisons has that column on the left, which is
// where the plan writes an index's column, alone or under the scan's alias, each comparison in
// parentheses. namesRepliesToBlock finds a scan
// that tests the block a reply names at all, and condKeysOwnID an Index Cond that keys a row's own
// id, as text or not.
var (
	condKeysToID           = regexp.MustCompile(`\((?:[a-z_][a-z0-9_]*\.)?to_id = `)
	condKeysRepliesToBlock = regexp.MustCompile(`\((?:[a-z_][a-z0-9_]*\.)?replies_to_block = `)
	namesRepliesToBlock    = regexp.MustCompile(`\breplies_to_block\b`)
	condKeysOwnID          = regexp.MustCompile(`\(\(?(?:[a-z_][a-z0-9_]*\.)?id(?:\)::text)? = `)
)

// edgeKey is one row of an in statement, comparable: its edge kind, the node at its other end,
// the block of the node read that it is at (empty: the node itself), its created_at in
// microseconds and its source_seq (-1: null).
type edgeKey struct {
	kind, otherKind, otherID, atBlock string
	createdAt, sourceSeq              int64
}

func (key edgeKey) String() string {
	at := ""
	if key.atBlock != "" {
		at = " at " + key.atBlock
	}
	return fmt.Sprintf("%s from %s %s%s (%s)", key.kind, key.otherKind, key.otherID, at, time.UnixMicro(key.createdAt).UTC().Format(time.RFC3339Nano))
}

// edgeAt is the key of the edge kind from otherKind otherID, at block atBlock, of a fixture row
// written at `at`, which carries no source_seq.
func edgeAt(kind, otherKind, otherID, atBlock string, at time.Time) edgeKey {
	return edgeKey{kind: kind, otherKind: otherKind, otherID: otherID, atBlock: atBlock, createdAt: at.UnixMicro(), sourceSeq: -1}
}

func sortedEdgeKeys(keys []edgeKey) []edgeKey {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(left, right edgeKey) int {
		return strings.Compare(left.String(), right.String())
	})
	return sorted
}

// edgesRead is one in read of the test: the Query refs.Edges is given, the statement it sent and
// that statement's plan under each of edgesPlanSettings, and the answer it is held to: every key
// of listed and none of hidden.
type edgesRead struct {
	name           string
	query          Query
	listed, hidden []edgeKey
	statement      recordedStatement
	plans          [len(edgesPlanSettings)]json.RawMessage
}

// edgesStatement is query's in statement: the statement readEdgeRows sends, the first refs.Edges
// sends.
func edgesStatement(t *testing.T, q store.Queryer, query Query) recordedStatement {
	t.Helper()
	recorder := &statementRecorder{Queryer: q}
	if _, err := readEdgeRows(context.Background(), recorder, model.ServerReader, query); err != nil {
		t.Fatalf("read the edge rows of %+v: %v", query, err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("readEdgeRows sent %d statements for %+v; want its one", len(recorder.statements), query)
	}
	return recorder.statements[0]
}

func edgeStatementRows(t *testing.T, q store.Queryer, statement recordedStatement) (keys []edgeKey, kinds []*string) {
	t.Helper()
	rows, err := q.Query(context.Background(), statement.sql, statement.args...)
	if err != nil {
		t.Fatalf("run the in statement: %v\n%s", err, statement.sql)
	}
	defer rows.Close()
	for rows.Next() {
		var row edgeRow
		var kind *string
		if err := rows.Scan(&row.kind, &row.otherKind, &row.otherID, &row.createdAt, &row.sourceSeq, &row.atBlock, &kind); err != nil {
			t.Fatalf("scan a row of the in statement: %v", err)
		}
		key := edgeKey{kind: row.kind, otherKind: row.otherKind, otherID: row.otherID, createdAt: row.createdAt.UnixMicro(), sourceSeq: -1}
		if row.atBlock != nil {
			key.atBlock = *row.atBlock
		}
		if row.sourceSeq != nil {
			key.sourceSeq = *row.sourceSeq
		}
		keys, kinds = append(keys, key), append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the rows of the in statement: %v", err)
	}
	return keys, kinds
}

// requireListedRows holds the rows of read's statement to the keys of read.listed, in the order
// the statement sorts them, with none of read.hidden. The statement answers dependency_kind besides,
// which only a depends_on edge carries: a row of any other kind that carries one fails.
func requireListedRows(t *testing.T, q store.Queryer, read edgesRead) {
	t.Helper()
	got, kinds := edgeStatementRows(t, q, read.statement)
	for _, key := range read.hidden {
		if slices.Contains(got, key) {
			t.Errorf("the in statement lists %s, which the fixture wrote as a row no read lists", key)
		}
	}
	want := slices.Clone(read.listed)
	slices.SortFunc(want, func(left, right edgeKey) int {
		return cmp.Or(cmp.Compare(right.createdAt, left.createdAt), strings.Compare(left.kind, right.kind),
			strings.Compare(left.otherKind, right.otherKind), strings.Compare(left.otherID, right.otherID),
			strings.Compare(left.atBlock, right.atBlock))
	})
	if !slices.Equal(got, want) {
		t.Errorf("the in statement answered %d rows that are not the %d the fixture wrote for it, in order: %s", len(got), len(want), edgeRowsDifference(got, want))
	}
	for index, kind := range kinds {
		if kind != nil && got[index].kind != "depends_on" {
			t.Errorf("the in statement answers %s with the dependency kind %q, which only a depends_on edge carries", got[index], *kind)
		}
	}
}

// edgeRowsDifference names how got differs from want: the rows only one of them holds, or, when
// both hold the same rows, the first place their orders part.
func edgeRowsDifference(got, want []edgeKey) string {
	count := map[edgeKey]int{}
	for _, key := range got {
		count[key]++
	}
	for _, key := range want {
		count[key]--
	}
	var only []string
	for _, key := range sortedEdgeKeys(slices.Concat(got, want)) {
		switch n := count[key]; {
		case n > 0:
			only = append(only, fmt.Sprintf("\n\tnot written for the read (%d): %s", n, key))
		case n < 0:
			only = append(only, fmt.Sprintf("\n\tnot answered (%d): %s", -n, key))
		}
		count[key] = 0
	}
	if len(only) > 0 {
		return strings.Join(only, "")
	}
	for index := range got {
		if got[index] != want[index] {
			return fmt.Sprintf("the same rows, whose orders part at row %d: %s is answered, %s wanted", index, got[index], want[index])
		}
	}
	return "no difference"
}

// requireKeyedReads holds plan to one rule, over every scan that ran: a scan the
// executor never ran read no row and is not judged. Every scan of a link table reads the table by
// target, with an Index Cond on to_id, its own or its bitmap's: a scan keyed by to_kind alone
// reads every link of that kind in the database. No read of a blocks table is a sequential scan
// or a scan with no Index Cond, the two forms a read of the whole table takes; a read of a
// source's block by its item and its block id is keyed. No read of a blocks table is an input of
// a hash join unless it is an index probe (isIndexProbe): a hash join reads each of its inputs
// whole, once. And every scan of comments or messages that tests replies_to_block, in a condition
// or through an index whose predicate holds it, reads by replies_to_block in its Index Cond (D11 of
// the plan of this change): the reply arms read the replies to the node's blocks through
// comments_replies_to_block and messages_replies_to_block.
func requireKeyedReads(t *testing.T, keys *explaintest.IndexKeys, plan json.RawMessage) {
	t.Helper()
	failed := false
	fail := func(format string, args ...any) {
		t.Helper()
		failed = true
		t.Errorf(format, args...)
	}
	nodes := explaintest.Nodes(t, plan)
	for _, node := range nodes {
		link, blocks := slices.Contains(edgesLinkTables, node.Relation), slices.Contains(edgesBlockTables, node.Relation)
		switch {
		case !link && !blocks, node.Type == "Bitmap Heap Scan":
			// Not a table of the rule, or a bitmap scan, which is judged by its bitmap below.
		case node.Loops == 0:
			// A scan the executor never ran.
		case node.Type != "Index Scan" && node.Type != "Index Only Scan":
			fail("%s (loops %g) reads %s whole, through no index", node, node.Loops, node.Relation)
		case link && !condKeysToID.MatchString(node.IndexCond):
			fail("%s (loops %g, rows %g) reads %s with Index Cond %q, not by to_id", node, node.Loops, node.Rows, node.Relation, node.IndexCond)
		case blocks && node.IndexCond == "":
			fail("%s (loops %g) reads %s whole, with no Index Cond", node, node.Loops, node.Relation)
		}
	}
	for _, relation := range slices.Concat(edgesLinkTables, edgesBlockTables) {
		link := slices.Contains(edgesLinkTables, relation)
		for _, scan := range explaintest.BitmapHeapScans(t, plan, relation) {
			if scan.Scan.Loops == 0 {
				continue
			}
			if len(scan.BitmapIndexScans) == 0 {
				fail("%s (loops %g) reads %s through no Bitmap Index Scan", scan.Scan, scan.Scan.Loops, relation)
			}
			for _, index := range scan.BitmapIndexScans {
				switch {
				case link && !condKeysToID.MatchString(index.IndexCond):
					fail("%s (loops %g) reads %s through %s with Index Cond %q, not by to_id", scan.Scan, scan.Scan.Loops, relation, index, index.IndexCond)
				case !link && index.IndexCond == "":
					fail("%s (loops %g) reads %s whole, through %s with no Index Cond", scan.Scan, scan.Scan.Loops, relation, index)
				}
			}
		}
	}

	var tree edgesPlanTree
	if err := json.Unmarshal(plan, &tree); err != nil {
		t.Fatalf("decode the plan: %v", err)
	}
	for _, input := range hashJoinInputs(tree, nil) {
		if slices.Contains(edgesBlockTables, input.Relation) && input.Loops > 0 && !isIndexProbe(t, keys, input) {
			fail("%s (loops %g, Index Cond %q) is an input of a hash join, which reads %s whole: it is no probe of its index's first key column", input, input.Loops, input.IndexCond, input.Relation)
		}
	}

	repliesKeyed := func(scan string, loops, rows float64, indexes []string, cond, filter, recheck string) {
		t.Helper()
		tests := namesRepliesToBlock.MatchString(cond) || namesRepliesToBlock.MatchString(filter) || namesRepliesToBlock.MatchString(recheck) ||
			slices.ContainsFunc(indexes, func(index string) bool { return slices.Contains(edgesReplyIndexes, index) })
		switch {
		case !tests, condKeysRepliesToBlock.MatchString(cond):
		case condKeysOwnID.MatchString(cond):
			// The one exemption: a scan whose Index Cond keys the row's own id reads that one
			// row each time it runs, and tests replies_to_block on that row alone. That is the
			// exists foldsAnswers writes into a comment's read, which asks whether one answering
			// comment replies to the comment or to one of its blocks; it reads no reply arm, so
			// it has no replies_to_block to key.
		default:
			fail("%s (loops %g, rows %g) tests replies_to_block with Index Cond %q, Filter %q and Recheck Cond %q: it does not read by replies_to_block", scan, loops, rows, cond, filter, recheck)
		}
	}
	for _, node := range nodes {
		if (node.Relation != "comments" && node.Relation != "messages") || node.Type == "Bitmap Heap Scan" || node.Loops == 0 {
			continue
		}
		repliesKeyed(node.String(), node.Loops, node.Rows, []string{node.Index}, node.IndexCond, node.Filter, node.RecheckCond)
	}
	for _, relation := range []string{"comments", "messages"} {
		for _, scan := range explaintest.BitmapHeapScans(t, plan, relation) {
			if scan.Scan.Loops == 0 {
				continue
			}
			indexes, conds := make([]string, 0, len(scan.BitmapIndexScans)), make([]string, 0, len(scan.BitmapIndexScans))
			for _, index := range scan.BitmapIndexScans {
				indexes, conds = append(indexes, index.Index), append(conds, index.IndexCond)
			}
			repliesKeyed(scan.Scan.String(), scan.Scan.Loops, scan.Scan.Rows, indexes, strings.Join(conds, " AND "), scan.Scan.Filter, scan.Scan.RecheckCond)
		}
	}
	if failed {
		t.Logf("the plan's scans:%s", planScans(t, plan))
	}
}

// edgesPlanTree is one node of a plan's own JSON with the nodes under it. The plan case walks it
// for the inputs of each hash join, since explaintest answers a plan's nodes in a flat list and
// exports no node's parent.
type edgesPlanTree struct {
	Type               string          `json:"Node Type"`
	Relation           string          `json:"Relation Name"`
	Index              string          `json:"Index Name"`
	IndexCond          string          `json:"Index Cond"`
	ParentRelationship string          `json:"Parent Relationship"`
	Loops              float64         `json:"Actual Loops"`
	Plans              []edgesPlanTree `json:"Plans"`
}

func (n edgesPlanTree) String() string {
	return explaintest.Node{Type: n.Type, Relation: n.Relation, Index: n.Index}.String()
}

// hashJoinInputs appends to inputs every scan whose rows a hash join at or under node reads: on
// each side of the join (the inner side under its Hash), the scans reached through the nodes that
// pass rows on, as a Hash, a Sort, an Append or an Aggregate does (joinInputScans).
func hashJoinInputs(node edgesPlanTree, inputs []edgesPlanTree) []edgesPlanTree {
	if node.Type == "Hash Join" {
		for _, side := range node.Plans {
			inputs = joinInputScans(side, inputs)
		}
	}
	for _, child := range node.Plans {
		inputs = hashJoinInputs(child, inputs)
	}
	return inputs
}

// joinInputScans appends to scans the scans whose rows node passes on to the join above it. The
// walk stops at a scan, and at another join, whose inputs are that join's own; it leaves out a
// subplan and an initplan, which a node runs for a condition rather than for rows.
func joinInputScans(node edgesPlanTree, scans []edgesPlanTree) []edgesPlanTree {
	switch {
	case node.ParentRelationship == "SubPlan", node.ParentRelationship == "InitPlan":
		return scans
	case node.Relation != "":
		return append(scans, node)
	case node.Type == "Nested Loop", node.Type == "Hash Join", node.Type == "Merge Join":
		return scans
	}
	for _, child := range node.Plans {
		scans = joinInputScans(child, scans)
	}
	return scans
}

// isIndexProbe reports whether scan reads its relation through an index whose first key column
// its Index Cond names (explaintest.CondNamesFirstKey): its own Index Cond, or for a Bitmap Heap
// Scan the Index Cond of every Bitmap Index Scan of its bitmap. A scan with no Index Cond, or with
// one that names no column its index leads with, reads the whole of the index.
func isIndexProbe(t *testing.T, keys *explaintest.IndexKeys, scan edgesPlanTree) bool {
	t.Helper()
	probes := func(index edgesPlanTree) bool {
		return index.IndexCond != "" && explaintest.CondNamesFirstKey(index.IndexCond, keys.FirstKey(t, index.Index))
	}
	switch scan.Type {
	case "Index Scan", "Index Only Scan":
		return probes(scan)
	case "Bitmap Heap Scan":
		indexes := bitmapIndexScans(scan, nil)
		return len(indexes) > 0 && !slices.ContainsFunc(indexes, func(index edgesPlanTree) bool { return !probes(index) })
	}
	return false
}

// bitmapIndexScans appends to indexes the Bitmap Index Scans that the bitmap of node, a Bitmap Heap
// Scan, is built from: its child of parent relationship Outer, and through a BitmapOr or a
// BitmapAnd their children of parent relationship Member, as explaintest.BitmapHeapScans reads
// them.
func bitmapIndexScans(node edgesPlanTree, indexes []edgesPlanTree) []edgesPlanTree {
	for _, child := range node.Plans {
		switch {
		case child.ParentRelationship != "Outer" && child.ParentRelationship != "Member":
		case child.Type == "Bitmap Index Scan":
			indexes = append(indexes, child)
		default:
			indexes = bitmapIndexScans(child, indexes)
		}
	}
	return indexes
}

// requireCountedReads holds plan to the count case: the scans of each link table that ran read at most
// counts[table] rows in all, the rows that end at the node read or at one of its current blocks. Actual
// Rows is an average for each loop, rounded to two decimals, so the bound allows 0.005 times the loops
// beyond it.
func requireCountedReads(t *testing.T, plan json.RawMessage, counts map[string]int) {
	t.Helper()
	for _, table := range edgesLinkTables {
		var rows, loops float64
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == table {
				rows += node.Rows * node.Loops
				loops += node.Loops
			}
		}
		if rows > float64(counts[table])+0.005*loops {
			t.Errorf("the plan reads %g rows of %s in %g loops; the fixture holds %d that end at the node read or at one of its current blocks, and the read reads no other:%s",
				rows, table, loops, counts[table], planScans(t, plan))
		}
	}
}

// edgesTargetCounts is, for each link table, how many of its rows the fixture holds that end at
// the node query reads or at one of its current blocks, by one count(*) of each table: the rows
// the in read must read of it. A document's current blocks are its document_blocks rows; an
// item's are its blocks that hold a position. Each count must be above 0, since the fixture
// writes a link of each table into each read node's blocks, and a count of 0 would judge nothing.
func edgesTargetCounts(t *testing.T, q store.Queryer, query Query) map[string]int {
	t.Helper()
	blockKind, blocks := "block", `select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = $4`
	if query.Kind != "artifact" {
		item := ItemKind(query.Kind)
		tables, err := item.tables()
		if err != nil {
			t.Fatalf("the count case reads no blocks of kind %q: %v", query.Kind, err)
		}
		blockKind = item.BlockKind()
		blocks = `select b.node_id from ` + tables.blocks + ` b where b.` + tables.item + ` = $4::uuid and b.position is not null`
	}
	counts := make(map[string]int, len(edgesLinkTables))
	for _, table := range edgesLinkTables {
		var count int
		if err := q.QueryRow(context.Background(), `select count(*) from `+table+`
			where (to_kind = $1 and to_id = $2) or (to_kind = $3 and to_id in (`+blocks+`))`,
			query.Kind, query.ID, graphstore.StoredLinkKind(blockKind), query.ID).Scan(&count); err != nil {
			t.Fatalf("count the rows of %s that end at %s %s or at one of its current blocks: %v", table, query.Kind, query.ID, err)
		}
		if count == 0 {
			t.Errorf("the fixture holds no row of %s that ends at %s %s or at one of its current blocks, so the count case judges nothing of %s", table, query.Kind, query.ID, table)
		}
		counts[table] = count
	}
	return counts
}

// planScans is every node of plan that reads a relation or an index, one to a line, as a failure
// prints the plan it judged.
func planScans(t *testing.T, plan json.RawMessage) string {
	t.Helper()
	var lines strings.Builder
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "" && node.Index == "" {
			continue
		}
		fmt.Fprintf(&lines, "\n\t%s: loops %g, rows %g", node, node.Loops, node.Rows)
		if node.Subplan != "" {
			fmt.Fprintf(&lines, ", in %s", node.Subplan)
		}
		if node.IndexCond != "" {
			fmt.Fprintf(&lines, ", Index Cond %s", node.IndexCond)
		}
		if node.Filter != "" {
			fmt.Fprintf(&lines, ", Filter %s, removed %g", node.Filter, node.RowsRemovedByFilter)
		}
	}
	return lines.String()
}

// blockLinkCounts is, for each table that stores a link that can end at a block (each link table,
// and comments and messages, whose replies_to_block names a block), how many links of it the
// fixture holds into the blocks of subject, current or not, and how many into other blocks of the
// same kind.
func blockLinkCounts(t *testing.T, q store.Queryer, subject edgesSubject) map[string][2]int {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select link, count(*) filter (where to_id = any($2)), count(*) filter (where not to_id = any($2))
		from (
			select 'text_links', to_id from text_links where `+graphstore.FactKindSQL("to_kind", "to_id")+` = $1
			union all select 'comments', replies_to_block from comments
			where replies_to_block is not null
			and $1 = case when replies_to_block like 'ask/%' then 'ask_block' else 'comment_block' end
			union all select 'messages', replies_to_block from messages where replies_to_block is not null and $1 = 'message_block'
		) links (link, to_id)
		group by link`, subject.blockKind, []string{subject.blocks[0], subject.blocks[1], subject.gone})
	if err != nil {
		t.Fatalf("count the links into blocks of kind %s: %v", subject.blockKind, err)
	}
	defer rows.Close()
	counts := map[string][2]int{}
	for rows.Next() {
		var link string
		var count [2]int
		if err := rows.Scan(&link, &count[0], &count[1]); err != nil {
			t.Fatalf("scan the links into blocks of kind %s: %v", subject.blockKind, err)
		}
		counts[link] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the links into blocks of kind %s: %v", subject.blockKind, err)
	}
	return counts
}

// edgesFixture is the data the test reads: the outside graph, the four nodes of the five reads
// with the links written around each, the issue that many documents cite and the nodes of the kinds
// case, committed and analyzed, with each read the test makes of them.
type edgesFixture struct {
	database *store.Store
	subjects []edgesSubject
	reads    []edgesRead
	cited    edgesRead
	kinds    []edgesRead
}

// edgesFixtureActor is the actor every row of the fixture names.
const edgesFixtureActor = `{"kind":"user","id":"alice"}`

// edgesFixtureEpoch is the time of the fixture's first row; each later row is a millisecond
// after the one before (edgesFixtureWriter.at).
var edgesFixtureEpoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// edgesFixtureTables is every table the fixture copies rows into, with the columns its rows
// carry, in the order the copies run: each after the tables its foreign keys name.
var edgesFixtureTables = []copyTable{
	{name: "projects", columns: []string{"key", "name", "default_assignee", "created_at"}},
	{name: "architecture_sources", columns: []string{"id", "project_key", "repo", "branch", "installation_id", "created_by", "created_at"}},
	{name: "architecture_snapshots", columns: []string{"id", "project_key", "commit", "files", "imported_at"}},
	{name: "components", columns: []string{"project_key", "id", "title", "prose", "parent", "snapshot_id", "source_id"}},
	{name: "component_depends", columns: []string{"project_key", "from_id", "to_id"}},
	{name: "issues", columns: []string{"key", "project_key", "number", "title", "created_by", "rank", "created_at", "updated_at"}},
	{name: "issue_links", columns: []string{"issue_key", "kind", "target_key", "created_at"}},
	{name: "issue_components", columns: []string{"issue_key", "mode", "created_at", "updated_at"}},
	{name: "issue_component_members", columns: []string{"issue_key", "project_key", "component_id"}},
	{name: "artifacts", columns: []string{"id", "issue_key", "project_key", "slug", "name", "kind", "ref_key", "created_by", "created_at"}},
	{name: "asks", columns: []string{"id", "issue_key", "artifact_id", "anchor", "author", "question", "created_at", "block_artifact_id", "block_id"}},
	{name: "ask_followers", columns: []string{"ask_id", "session_id", "since"}},
	{name: "comments", columns: []string{"id", "issue_key", "artifact_id", "anchor", "author", "body", "reply_to", "answers", "ask_id", "replies_to_block", "created_at"}},
	{name: "messages", columns: []string{"id", "issue_key", "author", "body", "in_reply_to", "replies_to_block", "created_at"}},
	{name: "document_blocks", columns: []string{"artifact_id", "block_id", "node_id", "type", "text_sha256", "excerpt", "changed_version", "changed_at", "created_at"}},
	{name: "ask_blocks", columns: []string{"ask_id", "block_id", "node_id", "position", "type", "text_sha256", "excerpt", "made_at", "changed_revision", "changed_at", "removed_at", "created_at"}},
	{name: "comment_blocks", columns: []string{"comment_id", "block_id", "node_id", "position", "type", "text_sha256", "excerpt", "made_at", "changed_revision", "changed_at", "removed_at", "created_at"}},
	{name: "message_blocks", columns: []string{"message_id", "block_id", "node_id", "position", "type", "text_sha256", "excerpt", "made_at", "changed_at", "removed_at", "created_at"}},
	{name: "text_links", columns: []string{"from_kind", "from_id", "block_id", "kind", "to_kind", "to_id", "created_at"}},
	{name: "graph_nodes", columns: []string{"kind", "id", "supertag", "visibility", "state", "made_at", "made_by", "source_event"}},
	{name: "graph_tuples", columns: []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "legacy_source_seq", "asserted"}},
}

// newEdgesFixture writes the fixture in bulk (loadFixture), a COPY for each table.
func newEdgesFixture(t *testing.T) edgesFixture {
	t.Helper()
	w := &edgesFixtureWriter{rows: map[string][][]any{}, nodes: map[[2]string]bool{}}
	w.add("projects", "CORE", "CORE project", "alice", w.at())
	w.add("projects", "OUT", "OUT project", "alice", w.at())
	// CORE-1 holds the nodes of the five reads, CORE-2 the items that cite them, CORE-3 is the
	// issue of the probe case, CORE-4 the issue of the kinds case, and CORE-5 holds its items.
	for number := 1; number <= 5; number++ {
		w.issue("CORE-"+strconv.Itoa(number), "CORE", number)
	}
	w.outsideGraph()
	document, whole := w.subjectDocument()
	message, comment, ask := w.subjectItem(ItemMessage), w.subjectItem(ItemComment), w.subjectItem(ItemAsk)
	cited := w.citedIssue()
	kinds := w.kindsMembers(t)

	database := storetest.Open(t)
	loadFixture(t, database.Pool, edgesFixtureTables, w.rows)

	partOf, mentions := []string{"part_of"}, []string{"mentions"}
	reads := []edgesRead{
		document.read("document", Query{Direction: "in", Kind: "artifact", ID: document.node.ID, ExcludeKinds: partOf}),
		whole.read("whole document", Query{Direction: "in", Kind: "artifact", ID: document.node.ID, Kinds: mentions, WholeDocuments: true}),
		message.read("message", Query{Direction: "in", Kind: "message", ID: message.node.ID, ExcludeKinds: partOf}),
		comment.read("comment", Query{Direction: "in", Kind: "comment", ID: comment.node.ID, ExcludeKinds: partOf}),
		ask.read("ask", Query{Direction: "in", Kind: "ask", ID: ask.node.ID}),
		ask.read("ask panel", Query{Direction: "in", Kind: "ask", ID: ask.node.ID, ExcludeKinds: AskBacklinkExclusions}),
	}
	return edgesFixture{
		database: database, subjects: []edgesSubject{document, message, comment, ask},
		reads: reads, cited: cited, kinds: kinds,
	}
}

// edgesFixtureWriter gathers the fixture's rows, table by table, for one COPY of each. Every row
// takes a time of its own (at), so every read's rows are ordered by created_at alone and an order
// a statement got wrong shows, and every uuid and slug is its own too. nodes is every node of the
// store it has written, each once.
type edgesFixtureWriter struct {
	rows  map[string][][]any
	nodes map[[2]string]bool
	ticks int
	ids   int
}

func (w *edgesFixtureWriter) add(table string, values ...any) {
	w.rows[table] = append(w.rows[table], values)
}

func (w *edgesFixtureWriter) at() time.Time {
	w.ticks++
	return edgesFixtureEpoch.Add(time.Duration(w.ticks) * time.Millisecond)
}

func (w *edgesFixtureWriter) uuid() string {
	w.ids++
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", w.ids)
}

func (w *edgesFixtureWriter) slug(prefix string) string {
	w.ids++
	return prefix + "-" + strconv.Itoa(w.ids)
}

func (w *edgesFixtureWriter) issue(key, project string, number int) {
	at := w.at()
	w.add("issues", key, project, number, key, edgesFixtureActor, fmt.Sprintf("U%07d", number), at, at)
}

// edgesDocument is a document of the fixture: its uuid and its ref_key, which the copy writes as
// the artifacts_ref_key trigger does, from its issue, else its project, and its slug.
type edgesDocument struct{ id, refKey string }

func (w *edgesFixtureWriter) document(issue *string, project, slug string) edgesDocument {
	owner := project
	if issue != nil {
		owner = *issue
	}
	document := edgesDocument{id: w.uuid(), refKey: owner + "/" + slug}
	w.add("artifacts", document.id, issue, project, slug, slug, "doc", document.refKey, edgesFixtureActor, w.at())
	return document
}

// documentBlock writes a block of document that its current version holds, and answers its node
// id and the time of its part_of edge.
func (w *edgesFixtureWriter) documentBlock(document edgesDocument, blockID, blockType string) (string, time.Time) {
	node, at := document.refKey+"#"+blockID, w.at()
	w.add("document_blocks", document.id, blockID, node, blockType, "sha", "excerpt", 1, at, at)
	return node, at
}

// edgesItem is what the fixture writes of an ask, a comment or a message beside its id and its
// time: its owner, an issue or (an ask's, a comment's) a document; the document it is anchored
// to; and, for a reply, what it answers.
type edgesItem struct {
	issue, artifact, anchor                          *string
	replyTo, answers, ask, inReplyTo, repliesToBlock *string
}

func (w *edgesFixtureWriter) item(kind ItemKind, item edgesItem) (string, time.Time) {
	id, at := w.uuid(), w.at()
	switch kind {
	case ItemAsk:
		w.add("asks", id, item.issue, item.artifact, item.anchor, edgesFixtureActor, "Which?", at, nil, nil)
	case ItemComment:
		w.add("comments", id, item.issue, item.artifact, item.anchor, edgesFixtureActor, "A comment.", item.replyTo, item.answers, item.ask, item.repliesToBlock, at)
	case ItemMessage:
		w.add("messages", id, item.issue, edgesFixtureActor, "A message.", item.inReplyTo, item.repliesToBlock, at)
	}
	return id, at
}

// itemBlock writes a block of an item, current at position, or removed by a later revision when
// position is nil, and answers its node id and the time of its part_of edge.
func (w *edgesFixtureWriter) itemBlock(kind ItemKind, itemID, blockID string, position *int) (string, time.Time) {
	node, at := string(kind)+"/"+itemID+"#"+blockID, w.at()
	var removedAt any
	if position == nil {
		removedAt = at
	}
	tables, _ := kind.tables()
	if kind == ItemMessage {
		w.add(tables.blocks, itemID, blockID, node, position, "paragraph", "sha", "excerpt", at, at, removedAt, at)
	} else {
		w.add(tables.blocks, itemID, blockID, node, position, "paragraph", "sha", "excerpt", at, 1, at, removedAt, at)
	}
	return node, at
}

// link writes a link of kind from block blockID of the text fromKind fromID, or from the whole
// text where blockID is empty, and answers its time.
func (w *edgesFixtureWriter) link(fromKind, fromID, blockID, kind string, to Target) time.Time {
	at := w.at()
	w.add("text_links", fromKind, fromID, blockID, kind, graphstore.StoredLinkKind(to.Kind), to.ID, at)
	return at
}

// ref writes a mention in the text of the item fromKind fromID, which no block of the text holds,
// and answers its time.
func (w *edgesFixtureWriter) ref(fromKind, fromID string, to Target) time.Time {
	return w.link(fromKind, fromID, "", "mentions", to)
}

// blockRef writes a link of kind from block blockID of document, and answers its source node id
// and its time.
func (w *edgesFixtureWriter) blockRef(document edgesDocument, blockID, kind string, to Target) (string, time.Time) {
	return document.refKey + "#" + blockID, w.link("artifact", document.id, blockID, kind, to)
}

// storeNode writes the store's node of kind and id, in state, once. It records no event, as a
// write by no event does (graphstore.NoEvent).
func (w *edgesFixtureWriter) storeNode(kind, id, supertag, state string) {
	if w.nodes[[2]string{kind, id}] {
		return
	}
	w.nodes[[2]string{kind, id}] = true
	w.add("graph_nodes", kind, id, supertag, graphstore.VisibilityProject, state, w.at(), edgesFixtureActor, int(graphstore.NoEvent))
}

// storeTuple writes a tuple of the store, which asserts, or retracts where asserted is false, and
// records no event.
func (w *edgesFixtureWriter) storeTuple(fromKind, fromID, kind string, to Target, at time.Time, asserted bool) {
	w.add("graph_tuples", fromKind, fromID, kind, to.Kind, to.ID, at, edgesFixtureActor, int(graphstore.NoEvent), nil, strconv.FormatBool(asserted))
}

// shapedTie writes an answered ask's shaped tie to block to: the ask's node, the ask, which names
// block blockID of document as its question, and the shaped link of that block. It answers the
// ask's id and the tie's time.
func (w *edgesFixtureWriter) shapedTie(document edgesDocument, blockID string, to Target) (string, time.Time) {
	ask := w.uuid()
	w.storeNode(graphstore.KindAsk, ask, graphstore.KindAsk, graphstore.StateLive)
	w.add("asks", ask, nil, document.id, nil, edgesFixtureActor, "Which?", w.at(), document.id, blockID)
	_, at := w.blockRef(document, blockID, graphstore.TupleShaped, to)
	return ask, at
}

// itemBlockRef writes a mention from block blockID of an item, and answers its source node id
// and its time.
func (w *edgesFixtureWriter) itemBlockRef(kind ItemKind, itemID, blockID string, to Target) (string, time.Time) {
	return itemBlockNodeID(kind, itemID, blockID), w.link(string(kind), itemID, blockID, "mentions", to)
}

// outsideGraph writes edgesOutsideNodes issues of OUT, and under them as many documents, asks,
// comments and messages, each with one current block, b1, whose links no read of the test
// lists: a mention in the text of one item for each issue, and one from each block of a document,
// an ask or a comment, each to a block of another of them, to a document, comment, message or ask
// whole, or to an issue. The targets turn through these kinds, so text_links holds thousands of
// links into nodes of each, and a read of it by to_kind alone reads all of them. Replies name blocks
// too: a third of the comments reply to a block of the comment before them, a third answer a
// part of an ask in its thread, and every other message replies to a block of the message
// before it. Each issue is also blocked by the next, has a component that is part of the one
// before and depends on the next, and a session follows each ask, so the arms an issue's, a
// component's and a session's in read reads hold as many rows. The store holds each document's
// block's node, and a lens for each issue, invoked on one of the targets, so graph_nodes and
// graph_tuples, which the reads' predicates and keyedStoreArm read, hold as many rows.
func (w *edgesFixtureWriter) outsideGraph() {
	const n = edgesOutsideNodes
	documents := make([]edgesDocument, n)
	asks, comments, messages := make([]string, n), make([]string, n), make([]string, n)
	for index := range n {
		key := "OUT-" + strconv.Itoa(index+1)
		w.issue(key, "OUT", index+1)
		documents[index] = w.document(new(key), "OUT", "outside-md")
		w.documentBlock(documents[index], "b1", "paragraph")
		asks[index], _ = w.item(ItemAsk, edgesItem{issue: new(key)})
		w.itemBlock(ItemAsk, asks[index], "b1", new(0))
		comment := edgesItem{issue: new(key)}
		switch index % 3 {
		case 1:
			comment.replyTo, comment.repliesToBlock = new(comments[index-1]), new("comment/"+comments[index-1]+"#b1")
		case 2:
			comment.ask, comment.repliesToBlock = new(asks[index]), new("ask/"+asks[index]+"#b1")
		}
		comments[index], _ = w.item(ItemComment, comment)
		w.itemBlock(ItemComment, comments[index], "b1", new(0))
		message := edgesItem{issue: new(key)}
		if index%2 == 1 {
			message.inReplyTo, message.repliesToBlock = new(messages[index-1]), new("message/"+messages[index-1]+"#b1")
		}
		messages[index], _ = w.item(ItemMessage, message)
		w.itemBlock(ItemMessage, messages[index], "b1", new(0))
	}
	w.add("architecture_sources", 1, "OUT", "sjawhar/out", "main", 1, edgesFixtureActor, w.at())
	for index := range n {
		key, component := "OUT-"+strconv.Itoa(index+1), "component-"+strconv.Itoa(index)
		var parent *string
		if index > 0 {
			parent = new("component-" + strconv.Itoa(index-1))
		}
		w.add("architecture_snapshots", index+1, "OUT", "commit-"+strconv.Itoa(index), "{}", w.at())
		w.add("components", "OUT", component, component, "", parent, index+1, 1)
		w.add("component_depends", "OUT", component, "component-"+strconv.Itoa((index+1)%n))
		w.add("issue_links", key, "blocked_by", "OUT-"+strconv.Itoa((index+1)%n+1), w.at())
		attached := w.at()
		w.add("issue_components", key, "explicit", attached, attached)
		w.add("issue_component_members", key, "OUT", component)
		w.add("ask_followers", asks[index], "session-"+strconv.Itoa(index), w.at())
	}
	target := func(index int) Target {
		other := (index*7 + 3) % n
		switch index % 9 {
		case 0:
			return Target{Kind: "block", ID: documents[other].refKey + "#b1"}
		case 1:
			return Target{Kind: ItemComment.BlockKind(), ID: "comment/" + comments[other] + "#b1"}
		case 2:
			return Target{Kind: ItemMessage.BlockKind(), ID: "message/" + messages[other] + "#b1"}
		case 3:
			return Target{Kind: ItemAsk.BlockKind(), ID: "ask/" + asks[other] + "#b1"}
		case 4:
			return Target{Kind: "artifact", ID: documents[other].refKey}
		case 5:
			return Target{Kind: string(ItemComment), ID: comments[other]}
		case 6:
			return Target{Kind: string(ItemMessage), ID: messages[other]}
		case 7:
			return Target{Kind: string(ItemAsk), ID: asks[other]}
		}
		return Target{Kind: "issue", ID: "OUT-" + strconv.Itoa(other+1)}
	}
	for index := range n {
		switch index % 4 {
		case 0:
			w.ref("artifact", documents[index].id, target(index))
		case 1, 2:
			w.ref("comment", comments[index], target(index))
		case 3:
			w.ref("ask", asks[index], target(index))
		}
		w.storeNode(BlockNodeKind, documents[index].refKey+"#b1", BlockSupertag, graphstore.StateLive)
		w.blockRef(documents[index], "b1", "mentions", target(index+1))
		w.itemBlockRef(ItemAsk, asks[index], "b1", target(index+2))
		w.itemBlockRef(ItemComment, comments[index], "b1", target(index+3))
		lens := w.uuid()
		w.storeNode(graphstore.KindLens, lens, graphstore.KindLens, graphstore.StateLive)
		w.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, target(index+4), w.at(), true)
	}
}

// edgesSubject is a node of the five reads as the fixture wrote it: the target it is read as, the
// kind its blocks are stored under, its two current blocks, a block no read lists (one its item
// removed, or one no current version of its document holds), and the edges a read lists and must
// not list of the rows written around it, before its kind filters.
type edgesSubject struct {
	node           Target
	blockKind      string
	blocks         [2]string
	gone           string
	listed, hidden []edgeKey
}

func (s *edgesSubject) block(index int) Target {
	return Target{Kind: s.blockKind, ID: s.blocks[index]}
}

// read is the subject read by query: what it lists and must not list once query's Kinds and
// ExcludeKinds have dropped the edges of the kinds they drop.
func (s *edgesSubject) read(name string, query Query) edgesRead {
	read := edgesRead{name: name, query: query, hidden: slices.Clone(s.hidden)}
	for _, key := range s.listed {
		if (len(query.Kinds) == 0 || slices.Contains(query.Kinds, key.kind)) && !slices.Contains(query.ExcludeKinds, key.kind) {
			read.listed = append(read.listed, key)
		} else {
			read.hidden = append(read.hidden, key)
		}
	}
	return read
}

// edgesCiter is a document, an ask or a comment of CORE-2 that cites a subject, with two current
// blocks, b1 and b2.
type edgesCiter struct {
	kind, id, blockKind string
	document            edgesDocument
}

func (w *edgesFixtureWriter) citer(kind string) edgesCiter {
	if kind == "artifact" {
		document := w.document(new("CORE-2"), "CORE", w.slug("citer"))
		w.documentBlock(document, "b1", "paragraph")
		w.documentBlock(document, "b2", "paragraph")
		return edgesCiter{kind: kind, id: document.id, blockKind: "block", document: document}
	}
	item := ItemKind(kind)
	id, _ := w.item(item, edgesItem{issue: new("CORE-2")})
	w.itemBlock(item, id, "b1", new(0))
	w.itemBlock(item, id, "b2", new(1))
	return edgesCiter{kind: kind, id: id, blockKind: item.BlockKind()}
}

// blockLink writes a mention from block blockID of citer, and answers its source node id and its
// time.
func (w *edgesFixtureWriter) blockLink(citer edgesCiter, blockID string, to Target) (string, time.Time) {
	if citer.kind == "artifact" {
		return w.blockRef(citer.document, blockID, "mentions", to)
	}
	return w.itemBlockRef(ItemKind(citer.kind), citer.id, blockID, to)
}

// cite writes the links of two citers of each kind into subject, one row for each arm of the in
// statement that can end at a block, and records in whole what a whole-document read lists of
// them, which for an item is thrown away. The first citer mentions the node in its text alone;
// the first current block from its block b1, so a mention of its own beside the block's is hidden;
// the second current block in its text alone; and the gone block from its block b2, which no read
// lists. The second citer mentions the node from its block b1. A whole-document read lists each
// citer by one mention of its own, whichever block holds it, and no block.
func (w *edgesFixtureWriter) cite(subject, whole *edgesSubject) {
	gone := Target{Kind: subject.blockKind, ID: subject.gone}
	for _, kind := range []string{"artifact", "comment", "ask"} {
		citer := w.citer(kind)
		alone := edgeAt("mentions", citer.kind, citer.id, "", w.ref(citer.kind, citer.id, subject.node))
		subject.listed = append(subject.listed, alone)
		whole.listed = append(whole.listed, alone)

		node, at := w.blockLink(citer, "b1", subject.block(0))
		held := edgeAt("mentions", citer.kind, citer.id, subject.blocks[0], at)
		subject.hidden = append(subject.hidden, held)
		whole.listed = append(whole.listed, held)
		subject.listed = append(subject.listed, edgeAt("mentions", citer.blockKind, node, subject.blocks[0], at))
		whole.hidden = append(whole.hidden, edgeAt("mentions", citer.blockKind, node, subject.blocks[0], at))

		second := edgeAt("mentions", citer.kind, citer.id, subject.blocks[1], w.ref(citer.kind, citer.id, subject.block(1)))
		subject.listed = append(subject.listed, second)
		whole.listed = append(whole.listed, second)

		node, at = w.blockLink(citer, "b2", gone)
		goneLinks := []edgeKey{
			edgeAt("mentions", citer.kind, citer.id, subject.gone, at),
			edgeAt("mentions", citer.blockKind, node, subject.gone, at),
		}
		subject.hidden = append(subject.hidden, goneLinks...)
		whole.hidden = append(whole.hidden, goneLinks...)

		other := w.citer(kind)
		node, at = w.blockLink(other, "b1", subject.node)
		ownHeld := edgeAt("mentions", other.kind, other.id, "", at)
		subject.hidden = append(subject.hidden, ownHeld)
		whole.listed = append(whole.listed, ownHeld)
		subject.listed = append(subject.listed, edgeAt("mentions", other.blockKind, node, "", at))
		whole.hidden = append(whole.hidden, edgeAt("mentions", other.blockKind, node, "", at))
	}

	// A document of CORE-2 whose blocks have nodes in the store: b1's link to the first current
	// block is listed from b1, and b2's, whose node is gone, by no read but a whole-document one,
	// which lists the document once, at the older of its two links.
	stored := w.document(new("CORE-2"), "CORE", w.slug("stored"))
	for _, block := range []struct{ id, state string }{{"b1", graphstore.StateLive}, {"b2", graphstore.StateGone}} {
		node, _ := w.documentBlock(stored, block.id, "paragraph")
		w.storeNode(BlockNodeKind, node, BlockSupertag, block.state)
	}
	node, at := w.blockRef(stored, "b1", "mentions", subject.block(0))
	own := edgeAt("mentions", "artifact", stored.id, subject.blocks[0], at)
	subject.hidden = append(subject.hidden, own)
	whole.listed = append(whole.listed, own)
	subject.listed = append(subject.listed, edgeAt("mentions", "block", node, subject.blocks[0], at))
	whole.hidden = append(whole.hidden, edgeAt("mentions", "block", node, subject.blocks[0], at))
	node, at = w.blockRef(stored, "b2", "mentions", subject.block(0))
	subject.hidden = append(subject.hidden, edgeAt("mentions", "block", node, subject.blocks[0], at))
	whole.hidden = append(whole.hidden, edgeAt("mentions", "block", node, subject.blocks[0], at))

	// The store's own relations into the subject's blocks, which graph_ties answers from the
	// tuples alone (keyedStoreArm): a lens invoked on the first current block, by its part_of; a
	// risk whose check the second current block is, by its prevented_by; and a finding of a lens
	// by the same relation, which the view answers as lens_block. None of these is listed: a gone
	// risk's prevented_by at the second block, a risk's prevented_by a later tuple retracts, and a
	// lens invoked on the gone block. A whole-document read lists none, since it reads mentions
	// alone.
	stand := func(kind, id, state, relation string, to Target, retracted bool) edgeKey {
		stored := StoredKindOf(kind)
		w.storeNode(stored, id, stored, state)
		at := w.at()
		w.storeTuple(stored, id, relation, to, at, true)
		if retracted {
			w.storeTuple(stored, id, relation, to, w.at(), false)
		}
		key := edgeAt(relation, kind, id, to.ID, at)
		whole.hidden = append(whole.hidden, key)
		return key
	}
	subject.listed = append(subject.listed,
		stand(graphstore.KindLens, w.uuid(), graphstore.StateLive, graphstore.TuplePartOf, subject.block(0), false),
		stand(graphstore.KindRisk, w.uuid(), graphstore.StateLive, graphstore.TuplePreventedBy, subject.block(1), false),
		stand(graphstore.KindLensBlock, graphstore.KindLens+"/"+w.uuid()+"#b-finding", graphstore.StateLive, graphstore.TuplePreventedBy, subject.block(1), false))
	subject.hidden = append(subject.hidden,
		stand(graphstore.KindRisk, w.uuid(), graphstore.StateGone, graphstore.TuplePreventedBy, subject.block(1), false),
		stand(graphstore.KindRisk, w.uuid(), graphstore.StateLive, graphstore.TuplePreventedBy, subject.block(1), true),
		stand(graphstore.KindLens, w.uuid(), graphstore.StateLive, graphstore.TuplePartOf, gone, false))
}

// subjectDocument writes the document of the two document reads, of CORE-1, with two current
// blocks and the links of cite into it. Beside them it writes a typed pointer into its first block
// whose target type the pointer's attribute does not allow, which block_ref_listed hides and a
// whole-document read lists as the document's mention; an answered ask's shaped tie to its first
// block, which the question's block states (shapedTie); and the asks and comments anchored to it and
// owned by it. It answers the subject as the read with WholeDocuments false lists it, and as the
// read with WholeDocuments true does.
func (w *edgesFixtureWriter) subjectDocument() (edgesSubject, edgesSubject) {
	document := w.document(new("CORE-1"), "CORE", "subject-md")
	subject := edgesSubject{node: Target{Kind: "artifact", ID: document.refKey}, blockKind: "block", gone: document.refKey + "#b9"}
	whole := edgesSubject{node: subject.node}
	for index := range subject.blocks {
		node, at := w.documentBlock(document, "b"+strconv.Itoa(index+1), "paragraph")
		subject.blocks[index] = node
		subject.listed = append(subject.listed, edgeAt("part_of", "block", node, "", at))
		whole.listed = append(whole.listed, edgeAt("part_of", "block", node, "", at))
	}
	w.cite(&subject, &whole)

	pointer := w.document(new("CORE-2"), "CORE", w.slug("pointer"))
	w.documentBlock(pointer, "b1", "check")
	node, at := w.blockRef(pointer, "b1", "serves", subject.block(0))
	mention := edgeAt("mentions", "artifact", pointer.id, subject.blocks[0], at)
	subject.hidden = append(subject.hidden, mention)
	whole.listed = append(whole.listed, mention)
	subject.hidden = append(subject.hidden, edgeAt("serves", "block", node, subject.blocks[0], at))
	whole.hidden = append(whole.hidden, edgeAt("serves", "block", node, subject.blocks[0], at))

	decisions := w.document(new("CORE-2"), "CORE", w.slug("decisions"))
	ask, at := w.shapedTie(decisions, "q1", subject.block(0))
	own := edgeAt("mentions", "artifact", decisions.id, subject.blocks[0], at)
	subject.hidden = append(subject.hidden, own)
	whole.listed = append(whole.listed, own)
	subject.listed = append(subject.listed, edgeAt(graphstore.TupleShaped, "ask", ask, subject.blocks[0], at))
	whole.hidden = append(whole.hidden, edgeAt(graphstore.TupleShaped, "ask", ask, subject.blocks[0], at))

	anchor := new(`{"artifact_id":"` + document.id + `","version":1}`)
	for _, item := range []struct {
		kind ItemKind
		edge string
		row  edgesItem
	}{
		{kind: ItemAsk, edge: "anchored_to", row: edgesItem{issue: new("CORE-2"), anchor: anchor}},
		{kind: ItemComment, edge: "anchored_to", row: edgesItem{issue: new("CORE-2"), anchor: anchor}},
		{kind: ItemAsk, edge: "owned_by", row: edgesItem{artifact: new(document.id)}},
		{kind: ItemComment, edge: "owned_by", row: edgesItem{artifact: new(document.id)}},
	} {
		id, at := w.item(item.kind, item.row)
		subject.listed = append(subject.listed, edgeAt(item.edge, string(item.kind), id, "", at))
		whole.listed = append(whole.listed, edgeAt(item.edge, string(item.kind), id, "", at))
	}
	return subject, whole
}

// subjectItem writes the ask, comment or message of a read, of CORE-1, with two current blocks, a
// block a later revision removed and the links of cite into them. Beside them it writes three
// replies: one to its first block, which is listed under that block and not by its replies_to
// edge to the item; one to the item alone; and one to the removed block, which is listed by its
// edge to the item alone. A comment's replies also name it as the comment they answer, which the
// read folds into their replies_to edges (foldsAnswers). It writes a typed pointer into its second
// block too, which is listed: block_ref_listed reads document_blocks alone, so it hides no pointer
// into an item's block.
func (w *edgesFixtureWriter) subjectItem(kind ItemKind) edgesSubject {
	id, _ := w.item(kind, edgesItem{issue: new("CORE-1")})
	subject := edgesSubject{node: Target{Kind: string(kind), ID: id}, blockKind: kind.BlockKind()}
	for index := range subject.blocks {
		node, at := w.itemBlock(kind, id, "b"+strconv.Itoa(index+1), new(index))
		subject.blocks[index] = node
		subject.listed = append(subject.listed, edgeAt("part_of", subject.blockKind, node, "", at))
	}
	gone, at := w.itemBlock(kind, id, "b3", nil)
	subject.gone = gone
	subject.hidden = append(subject.hidden, edgeAt("part_of", subject.blockKind, gone, "", at))
	w.cite(&subject, &edgesSubject{})

	replies := repliesFrom(kind)
	for _, block := range []string{subject.blocks[0], "", subject.gone} {
		row := edgesItem{issue: new("CORE-1")}
		var named *string
		if block != "" {
			named = new(block)
		}
		switch kind {
		case ItemComment:
			row.replyTo, row.answers, row.repliesToBlock = new(id), new(id), named
		case ItemMessage:
			row.inReplyTo, row.repliesToBlock = new(id), named
		case ItemAsk:
			row.ask, row.repliesToBlock = new(id), named
		}
		reply, at := w.item(replies, row)
		toItem := edgeAt("replies_to", string(replies), reply, "", at)
		switch block {
		case subject.blocks[0]:
			subject.hidden = append(subject.hidden, toItem)
			subject.listed = append(subject.listed, edgeAt("replies_to", string(replies), reply, block, at))
		case "":
			subject.listed = append(subject.listed, toItem)
		default:
			subject.listed = append(subject.listed, toItem)
			subject.hidden = append(subject.hidden, edgeAt("replies_to", string(replies), reply, block, at))
		}
		if kind == ItemComment {
			subject.hidden = append(subject.hidden, edgeAt("answers", string(replies), reply, "", at))
		}
	}

	pointer := w.document(new("CORE-2"), "CORE", w.slug("pointer"))
	w.documentBlock(pointer, "b1", "check")
	node, at := w.blockRef(pointer, "b1", "serves", subject.block(1))
	subject.hidden = append(subject.hidden, edgeAt("mentions", "artifact", pointer.id, subject.blocks[1], at))
	subject.listed = append(subject.listed, edgeAt("serves", "block", node, subject.blocks[1], at))
	return subject
}

// citedIssue writes the issue CORE-3 and edgesCitingDocuments documents that mention it in two of
// their blocks each: the in read lists each block's mention, and no document's own.
func (w *edgesFixtureWriter) citedIssue() edgesRead {
	issue := Target{Kind: "issue", ID: "CORE-3"}
	read := edgesRead{
		name: "an issue that many documents cite", query: Query{Direction: "in", Kind: issue.Kind, ID: issue.ID},
	}
	for range edgesCitingDocuments {
		document := w.document(nil, "CORE", w.slug("probe"))
		for _, blockID := range []string{"b1", "b2"} {
			w.documentBlock(document, blockID, "paragraph")
			node, at := w.blockRef(document, blockID, "mentions", issue)
			read.hidden = append(read.hidden, edgeAt("mentions", "artifact", document.id, "", at))
			read.listed = append(read.listed, edgeAt("mentions", "block", node, "", at))
		}
	}
	return read
}

// kindsComponent writes the component of the kinds case, which no package helper writes, as
// backlink_counts_test.go inserts one: under an architecture source and a snapshot of CORE's.
func (w *edgesFixtureWriter) kindsComponent() Target {
	w.add("architecture_sources", 2, "CORE", "sjawhar/core", "main", 1, edgesFixtureActor, w.at())
	w.add("architecture_snapshots", edgesOutsideNodes+1, "CORE", "abc123", "{}", w.at())
	w.add("components", "CORE", "kinds-component", "Kinds", "", nil, edgesOutsideNodes+1, 2)
	return Target{Kind: "component", ID: "CORE/kinds-component"}
}

// kindsMembers writes a node n for each read of edgesReadNodes, with a document D that mentions n
// from its current block b1, and a document E that mentions n in its text alone; for a document, an
// ask, a comment and a message, D and E also mention a current block of n in the same two ways. Each
// read is the Query GET /api/v1/references?to=<n> sends with no ?kind= (graph.parseReferencesQuery), a
// session's, which no reference names, with no filter, and the whole-document read as
// refs.ReferencedBy sends it. Each lists E's mentions and those of D's block, and hides D's own; the
// whole-document read lists D and E by their own mentions and no block.
func (w *edgesFixtureWriter) kindsMembers(t *testing.T) []edgesRead {
	t.Helper()
	members := make([]edgesRead, 0, len(edgesReadNodes))
	for _, name := range edgesReadNodes {
		var node Target
		var blocks []Target
		switch name {
		case "issue":
			node = Target{Kind: "issue", ID: "CORE-4"}
		case "artifact", "block", edgesWholeDocumentRead:
			document := w.document(nil, "CORE", w.slug("kinds"))
			block, _ := w.documentBlock(document, "b1", "paragraph")
			node, blocks = Target{Kind: "artifact", ID: document.refKey}, []Target{{Kind: "block", ID: block}}
		case "ask", "comment", "message", "ask_block", "comment_block", "message_block":
			kind := ItemKind(strings.TrimSuffix(name, "_block"))
			id, _ := w.item(kind, edgesItem{issue: new("CORE-5")})
			block, _ := w.itemBlock(kind, id, "b1", new(0))
			node, blocks = Target{Kind: string(kind), ID: id}, []Target{{Kind: kind.BlockKind(), ID: block}}
		case "component":
			node = w.kindsComponent()
		case graphstore.KindSession, graphstore.KindPerson, graphstore.KindRole, graphstore.KindPage,
			graphstore.KindConstraint, graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensKind,
			ResultNodeKind, graphstore.KindRisk:
			node = Target{Kind: name, ID: name + "-kinds"}
		case graphstore.KindLensBlock:
			// A finding is addressed by its lens and its block id (graphstore.ParseFindingID).
			node = Target{Kind: name, ID: graphstore.KindLens + "/" + w.uuid() + "#b-kinds"}
		default:
			t.Fatalf("the kinds case writes no node for the read %q", name)
		}
		if strings.HasSuffix(name, "block") && name != graphstore.KindLensBlock {
			// The member is the block itself, which has no blocks of its own.
			node, blocks = blocks[0], nil
		}
		member := edgesRead{name: name, query: Query{Direction: "in", Kind: node.Kind, ID: node.ID}}
		switch name {
		case "artifact", "comment", "message":
			member.query.ExcludeKinds = []string{"part_of"}
		case "ask":
			member.query.ExcludeKinds = AskBacklinkExclusions
		case edgesWholeDocumentRead:
			member.query.Kinds, member.query.WholeDocuments = []string{"mentions"}, true
		}
		d := w.document(nil, "CORE", w.slug("kinds-d"))
		w.documentBlock(d, "b1", "paragraph")
		e := w.document(nil, "CORE", w.slug("kinds-e"))
		for _, target := range append([]Target{node}, blocks...) {
			atBlock := ""
			if target != node {
				atBlock = target.ID
			}
			source, at := w.blockRef(d, "b1", "mentions", target)
			own := edgeAt("mentions", "artifact", d.id, atBlock, at)
			byBlock := edgeAt("mentions", "block", source, atBlock, at)
			alone := edgeAt("mentions", "artifact", e.id, atBlock, w.ref("artifact", e.id, target))
			if member.query.WholeDocuments {
				member.listed = append(member.listed, own, alone)
				member.hidden = append(member.hidden, byBlock)
				continue
			}
			member.listed = append(member.listed, alone, byBlock)
			member.hidden = append(member.hidden, own)
		}
		members = append(members, member)
	}
	return members
}

func TestEdgesKeepTheirExcerptSourcesOffTheWire(t *testing.T) {
	t.Parallel()
	edge := Edge{GraphEdge: model.GraphEdge{Kind: "mentions", Direction: "in",
		Node: model.GraphNode{Kind: "artifact", ID: "origin"}}}
	head := model.GraphExcerpt{Text: "The document name"}
	edge.ReplaceExcerpt(&head, ExcerptSource{Head: head.Text})
	if edge.Excerpt != &head || edge.Source().Head != head.Text {
		t.Fatalf("the edge lost its head or source: %+v, %+v", edge.GraphEdge, edge.Source())
	}
	held := edge
	stored := model.GraphExcerpt{BlockID: "task", Text: "- [ ] <!-- -->"}
	edge.ReplaceExcerpt(&stored, ExcerptSource{})
	if edge.Excerpt != &stored || edge.Source() != (ExcerptSource{}) {
		t.Fatalf("replacing the excerpt retained its head's proof: %+v, %+v", edge.GraphEdge, edge.Source())
	}
	if held.Excerpt != &head || held.Source().Head != head.Text {
		t.Fatalf("replacing one edge changed a copy's excerpt or proof: %+v, %+v", held.GraphEdge, held.Source())
	}
	written := held
	other := model.GraphExcerpt{Text: "Another head"}
	written.Excerpt = &other
	if written.Source() != (ExcerptSource{}) {
		t.Fatalf("an excerpt written without ReplaceExcerpt kept the earlier excerpt's proof: %+v", written.Source())
	}
	for _, read := range []Edge{held, edge} {
		got, err := json.Marshal(read)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(read.GraphEdge)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("the edge's source changed its JSON:\n%s\nwant model.GraphEdge's JSON:\n%s", got, want)
		}
	}
}
