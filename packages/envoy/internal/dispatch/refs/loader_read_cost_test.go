package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The sizes of the loaders' fixture (seedLoaderReads): the comments and the asks one document
// anchors, the messages of one issue, the issues the issue loader reads, the documents of one block
// each that the block loader reads one block of, the blocks of the document the block loader reads
// many blocks of, the documents of another issue and the blocks of each, which no list names, and
// the store's rows of other nodes beside them.
const (
	loaderComments            = 2000
	loaderAsks                = 1200
	loaderMessages            = 600
	loaderIssues              = 300
	loaderBlockDocuments      = 300
	loaderDocumentBlocks      = 1000
	loaderOtherDocuments      = 600
	loaderOtherDocumentBlocks = 50
	loaderOtherNodes          = 40000
)

// seedLoaderReads writes the loaders' fixture, the shape of the anchored document's read that the
// seeded timing test measures (TestStatementTimings): one document, LDR-1/doc, that anchors
// loaderComments comments and loaderAsks asks, each anchor naming the document and a block of
// its own; loaderMessages messages of LDR-1; loaderIssues issues LDR-2 on; loaderBlockDocuments
// documents of three blocks each; one document, LDR-1/many, of loaderDocumentBlocks blocks;
// loaderOtherDocuments documents of LDR-2 of loaderOtherDocumentBlocks blocks each, so that the
// table of blocks is too large to read whole for a list; and loaderOtherNodes nodes of the store of
// another kind. Every item, issue and block of LDR-1 has its node row,
// live and project-visible, but for every 50th, which is reserved for alice, every 70th from the
// 10th, which is gone, and every 90th from the 20th, which is proposed: an item or an issue is
// counted by its number, a block of a three-block document by its document's, and a block of
// LDR-1/many by its own.
func seedLoaderReads(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	node := func(kind, id, from string) string {
		return `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select '` + kind + `', ` + id + `, '` + kind + `',
				case when n % 50 = 0 then 'author' else 'project' end,
				case when n % 70 = 10 then 'gone' when n % 90 = 20 then 'proposed' else 'live' end,
				now(), '{"kind":"user","id":"alice"}', 0
			from ` + from
	}
	seedInOneTransaction(t, ctx, pool, "loaders' fixture", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('LDR', 'LDR', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'LDR-' || n, 'LDR', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, ` + strconv.Itoa(loaderIssues+1) + `) n`},
		{"create the documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('ldr-doc-' || n)::uuid, 'LDR-1', 'LDR', case n when 0 then 'doc' when -1 then 'many' else 'b' || n end, 'Document ' || n, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(-1, ` + strconv.Itoa(loaderBlockDocuments) + `) n`},
		{"version the documents", `
			insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts where issue_key = 'LDR-1'`},
		{"write the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'paragraph', 'sha', 'Block ' || b, 1, now()
			from artifacts a cross join generate_series(1, ` + strconv.Itoa(loaderDocumentBlocks) + `) b
			where a.issue_key = 'LDR-1' and (b <= 3 or a.slug = 'many') and a.slug <> 'doc'`},
		{"write other documents and their blocks", `
			with written as (
				insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
				select md5('ldr-other-doc-' || n)::uuid, 'LDR-2', 'LDR', 'other' || n, 'Other ' || n, 'doc', '{"kind":"user","id":"alice"}'
				from generate_series(1, ` + strconv.Itoa(loaderOtherDocuments) + `) n
				returning id, ref_key
			)
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select w.id, 'b' || b, w.ref_key || '#b' || b, 'paragraph', 'sha', 'Other block ' || b, 1, now()
			from written w cross join generate_series(1, ` + strconv.Itoa(loaderOtherDocumentBlocks) + `) b`},
		{"write the comments", `
			insert into comments (id, artifact_id, author, body, anchor)
			select md5('ldr-comment-' || n)::uuid, md5('ldr-doc-0')::uuid, '{"kind":"user","id":"alice"}', 'Comment ' || n,
				jsonb_build_object('artifact_id', md5('ldr-doc-0')::uuid::text, 'version', '1', 'block', 'b' || n)
			from generate_series(1, ` + strconv.Itoa(loaderComments) + `) n`},
		{"write the asks", `
			insert into asks (id, artifact_id, author, question, anchor)
			select md5('ldr-ask-' || n)::uuid, md5('ldr-doc-0')::uuid, '{"kind":"user","id":"alice"}', 'Ask ' || n,
				jsonb_build_object('artifact_id', md5('ldr-doc-0')::uuid::text, 'version', '1', 'block', 'b' || n)
			from generate_series(1, ` + strconv.Itoa(loaderAsks) + `) n`},
		{"write the messages", `
			insert into messages (id, issue_key, author, body)
			select md5('ldr-message-' || n)::uuid, 'LDR-1', '{"kind":"user","id":"alice"}', 'Message ' || n
			from generate_series(1, ` + strconv.Itoa(loaderMessages) + `) n`},
		{"store the comments' nodes", node("comment", `md5('ldr-comment-' || n)::uuid::text`, `generate_series(1, `+strconv.Itoa(loaderComments)+`) n`)},
		{"store the asks' nodes", node("ask", `md5('ldr-ask-' || n)::uuid::text`, `generate_series(1, `+strconv.Itoa(loaderAsks)+`) n`)},
		{"store the messages' nodes", node("message", `md5('ldr-message-' || n)::uuid::text`, `generate_series(1, `+strconv.Itoa(loaderMessages)+`) n`)},
		{"store the issues' nodes", node("issue", `'LDR-' || n`, `generate_series(2, `+strconv.Itoa(loaderIssues+1)+`) n`)},
		{"store the blocks' nodes", node("block", `d.node_id`, `(
			select d.node_id, case when a.slug = 'many' then substr(d.block_id, 2)::int else substr(a.slug, 2)::int end as n
			from document_blocks d join artifacts a on a.id = d.artifact_id where a.issue_key = 'LDR-1') d`)},
		{"store the documents' nodes", node("artifact", `a.ref_key`, `(
			select ref_key, row_number() over (order by ref_key) as n from artifacts where issue_key = 'LDR-1') a`)},
		{"store the other nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'interaction', md5('ldr-other-' || n), 'interaction', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, ` + strconv.Itoa(loaderOtherNodes) + `) n`},
	})
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the loaders' fixture: %v", err)
	}
}

// readCostList is one list of ids a loader reads in the test, and the documents its rows name.
type readCostList struct {
	name, kind string
	ids        []string
	documents  int
	frozen     string
}

// readCostLists answers the lists the test reads, read off the fixture: every comment, every ask
// and every message, each over its one document or issue; every issue but LDR-1; every document of
// LDR-1, by its ref_key; a block of each one-block document, 256 documents; and the blocks of
// LDR-1/many.
func readCostLists(t *testing.T, ctx context.Context, pool *store.Pool) []readCostList {
	t.Helper()
	read := func(sql string) []string {
		var ids []string
		if err := pool.QueryRow(ctx, `select array_agg(id order by id) from (`+sql+`) listed (id)`).Scan(&ids); err != nil {
			t.Fatalf("list %s: %v", sql, err)
		}
		return ids
	}
	frozen := refstest.Main2847aebbClosure(t)
	return []readCostList{
		{"every comment of LDR-1/doc", "comment", read(`select id::text from comments`), 1, frozen.Comment},
		{"every ask of LDR-1/doc", "ask", read(`select id::text from asks`), 1, frozen.Ask},
		{"every message of LDR-1", "message", read(`select id::text from messages`), 0, frozen.Message},
		{"every issue but LDR-1", "issue", read(`select key from issues where key <> 'LDR-1'`), 0, frozen.Issue},
		{"every document of LDR-1", "artifact", read(`select ref_key from artifacts where issue_key = 'LDR-1'`), 0, frozen.ArtifactMany},
		{"a block of each of 256 documents", "block", read(`select node_id from document_blocks where block_id = 'b1' and node_id like 'LDR-1/b%' order by node_id limit 256`), 0, ""},
		{"the blocks of LDR-1/many", "block", read(`select node_id from document_blocks where node_id like 'LDR-1/many#%'`), 0, ""},
	}
}

// storedUnlikeAbsentIndex is the partial index of the store's rows a loader reads: the rows that
// answer otherwise than a node the store holds no row of (migration 20261221080856).
const storedUnlikeAbsentIndex = "graph_nodes_unlike_absent"

// Each loader the graph's reads name their nodes with, but the block loader's, reads the store's
// rows of the nodes it answers in one read for the whole list, and only the rows that answer
// otherwise than a node the store holds no row of, through their partial index; the comment and
// ask loaders probe each document their rows are written on once, however many of them name it;
// and the block loader, which keeps its probe of each block's row since the index leaves blocks
// out, reads a block of each of many documents by its node id, not every block of those documents.
// Over the loaders' fixture (seedLoaderReads), each list of readCostLists is loaded as resolveNodes
// loads it, for bob, and its one statement is explained under each plan-cache mode
// (explaintest.ExplainBuffered):
//   - every scan of graph_nodes but the block loader's runs at most once and reads through
//     graph_nodes_unlike_absent, whose predicate the planner proves only from the loader's own word
//     for word (unlikeAbsentRow), so a drift of either fails here; and the expression that holds
//     those rows, stored_visible, is scanned once, not again for each node;
//   - under the plan made for the values, for a list of comments or asks of one document, the
//     scans of artifacts run at most twice: a generic plan, which reckons on a few comments, probes
//     the document for each, as main b459fa92's statement did, which joined the document the same
//     way (refstest.Main2847aebbClosure's Comment, load-comment.sql);
//   - no index scan of document_blocks reads more rows than the list holds ids. A sequential scan
//     is the planner's choice on a table as small as the fixture's, 31,900 blocks, where an index
//     reads more pages than the table holds.
//
// The answers hold to the store's rows: for bob the reserved nodes are absent, a gone node answers
// gone and a proposed one proposed, and every other node live and project-visible; for alice the
// reserved nodes answer reserved.
//
// Negative control: main 2847aebb's statements of the comment, ask, message, issue and artifact
// loaders (refstest.Main2847aebbClosure), which probe graph_nodes' primary key for each row and
// the document for each comment and ask, fail the check under each mode.
func TestEachLoaderReadsTheStoresUnusualRowsAndEachDocumentOncePerList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedLoaderReads(t, ctx, database.Pool)
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	for _, list := range readCostLists(t, ctx, database.Pool) {
		recorder := &statementRecorder{Queryer: database.Pool}
		nodes := map[[2]string]resolvedNode{}
		if err := nodeRegistry[list.kind].load(ctx, recorder, bob, list.kind, list.kind == "artifact", list.ids, nodes); err != nil {
			t.Fatalf("load %s: %v", list.name, err)
		}
		if len(recorder.statements) != 1 {
			t.Fatalf("the %s loader sent %d statements for %s, not one", list.kind, len(recorder.statements), list.name)
		}
		requireStoredRowsAnswered(t, ctx, database.Pool, list, nodes, alice)
		check := func(tb testing.TB, mode string, plan json.RawMessage) {
			tb.Helper()
			var faults []string
			artifactLoops := 0.0
			for _, read := range explaintest.ScanReads(t, plan) {
				switch read.Relation {
				case "graph_nodes":
					if list.kind != BlockNodeKind && (read.Node.Loops > 1 || read.Node.Index != storedUnlikeAbsentIndex && read.Node.Type != "Bitmap Heap Scan") {
						faults = append(faults, fmt.Sprintf("  %s ran %.0f times through %q", read.Node, read.Node.Loops, read.Node.Index))
					}
				case "artifacts":
					if read.Node.Type != "Bitmap Heap Scan" {
						artifactLoops += read.Node.Loops
					}
				case "document_blocks":
					if read.Node.Type != "Seq Scan" && read.RowsRead > float64(len(list.ids)) {
						faults = append(faults, fmt.Sprintf("  %s, more than the %d ids", read, len(list.ids)))
					}
				}
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Type == "CTE Scan" && node.CTE == "stored_visible" && node.Loops > 1 {
					faults = append(faults, fmt.Sprintf("  %s ran %.0f times", node, node.Loops))
				}
			}
			if most := 2 * float64(list.documents); mode == "force_custom_plan" && list.documents > 0 && artifactLoops > most {
				faults = append(faults, fmt.Sprintf("  the scans of artifacts ran %.0f times for the %d documents the rows name", artifactLoops, list.documents))
			}
			if len(faults) > 0 {
				tb.Errorf("under %s the %s loader's read of %s reads more than once a list:\n%s", mode, list.kind, list.name, strings.Join(faults, "\n"))
			}
		}
		var args []any
		for _, arg := range recorder.statements[0].args {
			if _, mode := arg.(pgx.QueryExecMode); !mode {
				args = append(args, arg)
			}
		}
		statement := explaintest.Statement{SQL: recorder.statements[0].sql, Args: args}
		for _, mode := range explaintest.PlanCacheModes {
			check(t, mode, explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json"))
			if list.frozen == "" {
				continue
			}
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: list.frozen, Args: []any{list.ids, VisibilityArg(bob)}}, mode, "json")
			explaintest.RequireControlFails(t, "main 2847aebb's "+list.kind+" loader over "+list.name+" under "+mode, "the control",
				"a read once a list from a read once a row", plan, func(tb testing.TB) { check(tb, mode, plan) })
		}
	}
}

// requireStoredRowsAnswered fails t unless the nodes the list loaded for bob answer the store's
// rows (seedLoaderReads): no node reserved for alice, a gone node gone, a proposed node proposed
// and every other node live and project-visible; and unless alice's load of the same list answers
// each reserved node, reserved.
func requireStoredRowsAnswered(t *testing.T, ctx context.Context, pool *store.Pool, list readCostList, bobs map[[2]string]resolvedNode, alice model.Actor) {
	t.Helper()
	rows, err := pool.Query(ctx, `select id, state, visibility from graph_nodes where kind = $1 and id = any($2)`, StoredKindOf(list.kind), list.ids)
	if err != nil {
		t.Fatalf("read the store's rows of %s: %v", list.name, err)
	}
	stored := map[string][2]string{}
	for rows.Next() {
		var id, state, visibility string
		if err := rows.Scan(&id, &state, &visibility); err != nil {
			t.Fatal(err)
		}
		stored[id] = [2]string{state, visibility}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	alices := map[[2]string]resolvedNode{}
	if err := nodeRegistry[list.kind].load(ctx, pool, alice, list.kind, list.kind == "artifact", list.ids, alices); err != nil {
		t.Fatalf("load %s for alice: %v", list.name, err)
	}
	counts := map[string]int{}
	for _, id := range list.ids {
		row, held := stored[id]
		if !held {
			t.Fatalf("the fixture holds no node row of %s %s", list.kind, id)
		}
		key := [2]string{list.kind, id}
		node, answered := bobs[key]
		switch {
		case row[1] == graphstore.VisibilityAuthor:
			counts["reserved"]++
			if answered {
				t.Errorf("the %s loader answers bob %s, reserved for alice", list.kind, id)
			}
			if mine, found := alices[key]; !found || mine.Visibility != graphstore.VisibilityAuthor {
				t.Errorf("the %s loader answers alice her reserved %s as %v (found %v)", list.kind, id, mine.Visibility, found)
			}
		case !answered:
			t.Errorf("the %s loader answers bob no %s, whose row is %v", list.kind, id, row)
		case node.State != row[0] || node.Visibility != row[1]:
			t.Errorf("the %s loader answers %s as %s and %s, where its row is %v", list.kind, id, node.State, node.Visibility, row)
		default:
			counts[row[0]]++
		}
	}
	if counts["reserved"] == 0 || counts[graphstore.StateGone] == 0 || counts[graphstore.StateProposed] == 0 || counts[graphstore.StateLive] == 0 {
		t.Errorf("the list %s holds %v nodes of each kind of row, so the comparison misses one", list.name, counts)
	}
}
