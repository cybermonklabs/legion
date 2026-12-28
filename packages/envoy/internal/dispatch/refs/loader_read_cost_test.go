package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

const (
	loaderComments            = 2000
	loaderAsks                = 2000
	loaderMessages            = 2000
	loaderIssues              = 300
	loaderBlockDocuments      = 300
	loaderDocumentBlocks      = 1000
	loaderOtherDocuments      = 600
	loaderOtherDocumentBlocks = 50
	loaderOtherNodes          = 40000
	loaderOtherItems          = 500
)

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
	itemTriggers := func(action string) string {
		var statements strings.Builder
		for _, table := range []string{"issues", "document_blocks", "comments", "asks", "messages", "graph_nodes"} {
			statements.WriteString("alter table " + table + " " + action + " trigger user;")
		}
		return statements.String()
	}
	seedInOneTransaction(t, ctx, pool, "loaders' fixture", []struct{ what, statement string }{
		{"turn the fixture's triggers off", itemTriggers("disable")},
		{"create the project", `insert into projects (key, name, default_assignee, owner, visibility) values ('LDR', 'LDR', 'alice', 'alice', 'private')`},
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
		{"write the comments, every second one anchored in another document than its owner", `
			insert into comments (id, artifact_id, author, body, anchor)
			select md5('ldr-comment-' || n)::uuid, md5('ldr-doc-0')::uuid, '{"kind":"user","id":"alice"}', 'Comment ' || n,
				case when n % 2 = 1 then jsonb_build_object('artifact_id', md5('ldr-doc-1')::uuid::text, 'version', '1', 'block', 'b' || n) end
			from generate_series(1, ` + strconv.Itoa(loaderComments) + `) n`},
		{"write the asks, a quarter anchored in another document than their owner, a quarter from its block and a quarter to approve it", `
			insert into asks (id, artifact_id, author, question, anchor, block_artifact_id, block_id, kind, approval)
			select md5('ldr-ask-' || n)::uuid, md5('ldr-doc-0')::uuid, '{"kind":"user","id":"alice"}', 'Ask ' || n,
				case when n % 4 = 1 then jsonb_build_object('artifact_id', document.id::text, 'version', '1', 'block', 'b' || n) end,
				case when n % 4 = 2 then document.id end, case when n % 4 = 2 then 'b' || n end,
				case when n % 4 = 3 then 'approval' else 'question' end,
				case when n % 4 = 3 then jsonb_build_object('artifact_id', document.id::text, 'name', 'doc', 'version', 1, 'requested_version', 1,
					'documents', jsonb_build_array(jsonb_build_object('artifact_id', document.id::text, 'name', 'doc', 'version', 1, 'requested_version', 1))) end
			from generate_series(1, ` + strconv.Itoa(loaderAsks) + `) n cross join lateral (select md5('ldr-doc-' || n % 4)::uuid as id) document`},
		{"write the messages", `
			insert into messages (id, issue_key, author, body)
			select md5('ldr-message-' || n)::uuid, 'LDR-1', '{"kind":"user","id":"alice"}', 'Message ' || n
			from generate_series(1, ` + strconv.Itoa(loaderMessages) + `) n`},
		{"write other comments, asks and messages", `
			with numbered as (select n, md5('ldr-other-item-' || n)::uuid as id from generate_series(1, ` + strconv.Itoa(loaderOtherItems) + `) n),
			commented as (insert into comments (id, issue_key, author, body) select id, 'LDR-2', '{"kind":"user","id":"alice"}', 'Other comment ' || n from numbered),
			asked as (insert into asks (id, issue_key, author, question) select id, 'LDR-2', '{"kind":"user","id":"alice"}', 'Other ask ' || n from numbered)
			insert into messages (id, issue_key, author, body) select id, 'LDR-2', '{"kind":"user","id":"alice"}', 'Other message ' || n from numbered`},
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
		{"turn the fixture's triggers on", itemTriggers("enable")},
	})
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the loaders' fixture: %v", err)
	}
}

type readCostList struct {
	name, kind string
	byUUID     bool
	ids, apart []string
	documents  int
	frozen     string
}

func readCostLists(t *testing.T, ctx context.Context, pool *store.Pool) []readCostList {
	t.Helper()
	list := func(name, kind, sql string, documents int, frozen string) readCostList {
		listed := readCostList{name: name, kind: kind, documents: documents, frozen: frozen}
		if err := pool.QueryRow(ctx, `
			select array_agg(listed.id order by stored.visibility, listed.id)
			from (`+sql+`) listed (id) join graph_nodes stored on stored.kind = $1 and stored.id = listed.id
		`, StoredKindOf(kind)).Scan(&listed.ids); err != nil {
			t.Fatalf("list %s: %v", name, err)
		}
		if len(listed.ids) == 0 {
			t.Fatalf("the fixture holds none of %s", name)
		}
		return listed
	}
	frozen := refstest.MainC38ec898Loaders(t)
	byUUID := readCostList{name: "every document of LDR-1 by uuid", kind: "artifact", byUUID: true, frozen: mainsArtifactsByUUID(frozen.ArtifactMany)}
	if err := pool.QueryRow(ctx, `
		select array_agg(a.id::text order by stored.visibility, a.ref_key)
		from artifacts a join graph_nodes stored on stored.kind = 'artifact' and stored.id = a.ref_key where a.issue_key = 'LDR-1'
	`).Scan(&byUUID.ids); err != nil {
		t.Fatalf("list %s: %v", byUUID.name, err)
	}
	comments := list("every comment of LDR-1/doc", "comment", `select id::text from comments where artifact_id is not null`, 2, frozen.Comment)
	comments.apart = list("the comments anchored in another document", "comment", `select id::text from comments where artifact_id is not null and anchor is not null`, 0, "").ids
	asks := list("every ask of LDR-1/doc", "ask", `select id::text from asks where artifact_id is not null`, 4, frozen.Ask)
	asks.apart = list("the asks of another document", "ask", `
		select id::text from asks where artifact_id is not null and (anchor is not null or block_artifact_id is not null or kind = 'approval')`, 0, "").ids
	return []readCostList{
		comments,
		asks,
		list("every message of LDR-1", "message", `select id::text from messages where issue_key = 'LDR-1'`, 0, frozen.Message),
		list("every issue but LDR-1", "issue", `select key from issues where key <> 'LDR-1'`, 0, frozen.Issue),
		list("every document of LDR-1", "artifact", `select ref_key from artifacts where issue_key = 'LDR-1'`, 0, frozen.ArtifactMany),
		byUUID,
		list("a block of each of 256 documents", BlockNodeKind, `select node_id from document_blocks where block_id = 'b1' and node_id like 'LDR-1/b%' order by node_id limit 256`, 0, ""),
		list("the blocks of LDR-1/many", BlockNodeKind, `select node_id from document_blocks where node_id like 'LDR-1/many#%'`, 0, ""),
	}
}

func requireListAsMain(t *testing.T, ctx context.Context, pool *store.Pool, list readCostList) {
	t.Helper()
	var some []string
	for at := 0; at < len(list.ids); at += 15 {
		some = append(some, list.ids[at])
	}
	for _, who := range loaderReaders {
		for _, scopes := range []nodeScopes{noScopes, allScopes} {
			for _, ids := range [][]string{list.ids, some, list.ids[:1]} {
				mains := requireMainsNodes(t, ctx, pool, who, !list.byUUID, scopes, edgeRowsAt(list.kind, ids), fmt.Sprintf("%d of %s", len(ids), list.name))
				if _, found := mains[[2]string{list.kind, ids[0]}]; found != (who.ID == "alice") {
					t.Errorf("main's %s loader answers %q the first of %s: %v, so the list holds no node reserved for alice", list.kind, who.ID, list.name, found)
				}
			}
			if len(list.apart) > 0 {
				requireMainsNodes(t, ctx, pool, who, true, scopes, edgeRowsAt(list.kind, list.apart), fmt.Sprintf("the %d of %s whose document is not their owner", len(list.apart), list.name))
			}
		}
	}
}

const storedUnlikeAbsentIndex = "graph_nodes_unlike_absent"

var growingTables = []string{"artifacts", "artifact_versions", "asks", "comments", "document_blocks", "graph_nodes", "issues", "messages"}

func withItsListShown(t *testing.T, sql string) string {
	t.Helper()
	shown := strings.NewReplacer(listedTexts, "$1::text[]", listedUUIDs, "$1::uuid[]", " = named.id offset 0)", " = named.id)").Replace(sql)
	if shown == sql {
		t.Fatalf("the statement shows the planner its list already:\n%s", sql)
	}
	return shown
}

func TestEachLoaderReadsTheStoresUnusualRowsAndEachDocumentOncePerList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedLoaderReads(t, ctx, database.Pool)
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	for _, list := range readCostLists(t, ctx, database.Pool) {
		recorder := &statementRecorder{Queryer: database.Pool}
		nodes := map[[2]string]resolvedNode{}
		if err := nodeRegistry[list.kind].load(ctx, recorder, bob, list.kind, !list.byUUID, noScopes, list.ids, nodes); err != nil {
			t.Fatalf("load %s: %v", list.name, err)
		}
		if len(recorder.statements) != 1 {
			t.Fatalf("the %s loader sent %d statements for %s, not one", list.kind, len(recorder.statements), list.name)
		}
		if !list.byUUID {
			requireStoredRowsAnswered(t, ctx, database.Pool, list, nodes, alice)
		}
		requireListAsMain(t, ctx, database.Pool, list)
		check := func(tb testing.TB, mode string, plan json.RawMessage) {
			tb.Helper()
			var faults []string
			for _, table := range growingTables {
				for _, scan := range explaintest.ScansWithoutIndexCondOf(tb, plan, table) {
					faults = append(faults, fmt.Sprintf("  %s reads %s whole", scan, table))
				}
			}
			artifactRows := 0.0
			for _, read := range explaintest.ScanReads(t, plan) {
				if strings.HasSuffix(read.Node.Index, "_id_text") && !list.byUUID {
					faults = append(faults, fmt.Sprintf("  %s reads by the text of an id", read))
				}
				switch read.Relation {
				case "graph_nodes":
					if list.kind != BlockNodeKind && (read.Node.Loops > 1 || read.Node.Index != storedUnlikeAbsentIndex && read.Node.Type != "Bitmap Heap Scan") {
						faults = append(faults, fmt.Sprintf("  %s ran %.0f times through %q", read.Node, read.Node.Loops, read.Node.Index))
					}
				case "artifacts":
					if read.Node.Type != "Bitmap Heap Scan" {
						artifactRows += read.RowsRead
					}
				case "document_blocks":
					if read.RowsRead > float64(len(list.ids)) {
						faults = append(faults, fmt.Sprintf("  %s, more than the %d ids", read, len(list.ids)))
					}
				}
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Type == "CTE Scan" && node.Loops > 1 {
					faults = append(faults, fmt.Sprintf("  %s ran %.0f times", node, node.Loops))
				}
			}
			if list.kind == BlockNodeKind && !strings.Contains(string(plan), "hashed SubPlan") {
				faults = append(faults, "  each block is compared with every document the list names")
			}
			if list.documents > 0 && artifactRows > float64(list.documents) {
				faults = append(faults, fmt.Sprintf("  the scans of artifacts read %.0f rows for the %d documents the rows name", artifactRows, list.documents))
			}
			if len(faults) > 0 {
				tb.Errorf("under %s the %s loader's read of %s reads a table whole, or more than once a list:\n%s", mode, list.kind, list.name, strings.Join(faults, "\n"))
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
			if mode == "force_custom_plan" {
				shown := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: withItsListShown(t, statement.SQL), Args: args}, mode, "json")
				whole := func(tb testing.TB) {
					for _, table := range growingTables {
						if scans := explaintest.ScansWithoutIndexCondOf(tb, shown, table); len(scans) > 0 {
							tb.Errorf("%v read %s whole", scans, table)
						}
					}
				}
				explaintest.RequireControlFails(t, "the "+list.kind+" loader with its list shown to the planner over "+list.name, "the control",
					"a list short enough to probe from one the planner reads a whole table for", shown, whole)
			}
			if list.frozen == "" {
				continue
			}
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: list.frozen, Args: []any{list.ids, VisibilityArg(bob)}}, mode, "json")
			explaintest.RequireControlFails(t, "main c38ec898's "+list.kind+" loader over "+list.name+" under "+mode, "the control",
				"a read once a list from a read once a row", plan, func(tb testing.TB) { check(tb, mode, plan) })
		}
	}
}

func TestItemIDsKeepsTheCanonicalUUIDsAndTheListItWasPassed(t *testing.T) {
	t.Parallel()
	if got := itemIDs(nil); got != nil {
		t.Errorf("itemIDs(nil) = %#v, want nil", got)
	}
	canonical := []string{"00000000-0000-4000-8000-000000000001", "7c9e6679-7425-40de-944b-e07fc1f90ae7"}
	if got := itemIDs(canonical); len(got) != 2 || &got[0] != &canonical[0] {
		t.Errorf("itemIDs of two canonical uuids = %#v, want the list it was passed", got)
	}
	mixed := []string{
		"00000000-0000-4000-8000-000000000001",
		"not-a-uuid",
		"7C9E6679-7425-40DE-944B-E07FC1F90AE7",
		"7c9e6679742540de944be07fc1f90ae7",
		"",
		"7c9e6679-7425-40de-944b-e07fc1f90ae7",
	}
	if got, want := itemIDs(mixed), []string{"00000000-0000-4000-8000-000000000001", "7c9e6679-7425-40de-944b-e07fc1f90ae7"}; !slices.Equal(got, want) {
		t.Errorf("itemIDs(%q) = %q, want %q", mixed, got, want)
	}
}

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
	if err := nodeRegistry[list.kind].load(ctx, pool, alice, list.kind, list.kind == "artifact", noScopes, list.ids, alices); err != nil {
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
