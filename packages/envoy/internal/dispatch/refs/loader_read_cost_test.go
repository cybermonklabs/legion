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
	loaderComments       = 2000
	loaderAsks           = 2000
	loaderMessages       = 2000
	loaderIssues         = 300
	loaderDocuments      = 300
	loaderOtherDocuments = 600
	loaderOtherNodes     = 40000
	loaderOtherItems     = 500
	loaderSeenIssues     = 100
	loaderSeenDocuments  = 100
)

const (
	loaderSession     = "loader-reader"
	directReceived    = "0af00000-0000-4000-8000-000000000001"
	directAnswered    = "0af00000-0000-4000-8000-000000000002"
	directReply       = "0af00000-0000-4000-8000-000000000003"
	directNestedReply = "0af00000-0000-4000-8000-000000000004"
	directUnanswered  = "0af00000-0000-4000-8000-000000000005"
)

func itemTriggers(action string) string {
	var statements strings.Builder
	for _, table := range []string{"issues", "comments", "asks", "messages", "graph_nodes"} {
		statements.WriteString("alter table " + table + " " + action + " trigger user;")
	}
	return statements.String()
}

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
		{"turn the fixture's triggers off", itemTriggers("disable")},
		{"create a private and a public project", `insert into projects (key, name, default_assignee, owner, visibility) values ('LDR', 'LDR', 'alice', 'alice', 'private'), ('OPN', 'OPN', 'alice', 'alice', 'public')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'LDR-' || n, 'LDR', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, ` + strconv.Itoa(loaderIssues+1) + `) n`},
		{"create the public project's issues, every second one under an issue of the private project", `
			insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			select 'OPN-' || n, 'OPN', n, 'Seen issue ' || n, '{"kind":"user","id":"alice"}', 'U', case when n % 2 = 0 then 'LDR-2' when n > 1 then 'OPN-1' end
			from generate_series(1, ` + strconv.Itoa(loaderSeenIssues) + `) n`},
		{"create the documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('ldr-doc-' || n)::uuid, 'LDR-1', 'LDR', case n when 0 then 'doc' else 'b' || n end, 'Document ' || n, 'doc', '{"kind":"user","id":"alice"}'::jsonb
			from generate_series(0, ` + strconv.Itoa(loaderDocuments) + `) n
			union all
			select md5('opn-doc-' || n)::uuid, 'OPN-1', 'OPN', case n when 0 then 'doc' else 'b' || n end, 'Seen document ' || n, 'doc', '{"kind":"user","id":"alice"}'::jsonb
			from generate_series(0, ` + strconv.Itoa(loaderSeenDocuments) + `) n`},
		{"version the documents", `
			insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts where issue_key in ('LDR-1', 'OPN-1')`},
		{"write other documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('ldr-other-doc-' || n)::uuid, 'LDR-2', 'LDR', 'other' || n, 'Other ' || n, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, ` + strconv.Itoa(loaderOtherDocuments) + `) n`},
		{"write the comments, a third of them the public project's, every second one anchored in another document than its owner", `
			insert into comments (id, artifact_id, author, body, anchor)
			select md5('ldr-comment-' || n)::uuid, md5(owner || '0')::uuid, '{"kind":"user","id":"alice"}', 'Comment ' || n,
				case when n % 2 = 1 then jsonb_build_object('artifact_id', md5(owner || '1')::uuid::text, 'version', '1', 'block', 'b' || n) end
			from generate_series(1, ` + strconv.Itoa(loaderComments) + `) n cross join lateral (select case when n % 3 = 0 then 'opn-doc-' else 'ldr-doc-' end) document (owner)`},
		{"write the asks, a third of them the public project's, a quarter anchored in another document than their owner, a quarter from its block and a quarter to approve it", `
			insert into asks (id, artifact_id, author, question, anchor, block_artifact_id, block_id, kind, approval)
			select md5('ldr-ask-' || n)::uuid, md5(document.owner || '0')::uuid, '{"kind":"user","id":"alice"}', 'Ask ' || n,
				case when n % 4 = 1 then jsonb_build_object('artifact_id', document.id::text, 'version', '1', 'block', 'b' || n) end,
				case when n % 4 = 2 then document.id end, case when n % 4 = 2 then 'b' || n end,
				case when n % 4 = 3 then 'approval' else 'question' end,
				case when n % 4 = 3 then jsonb_build_object('artifact_id', document.id::text, 'name', 'doc', 'version', 1, 'requested_version', 1,
					'documents', jsonb_build_array(jsonb_build_object('artifact_id', document.id::text, 'name', 'doc', 'version', 1, 'requested_version', 1))) end
			from generate_series(1, ` + strconv.Itoa(loaderAsks) + `) n cross join lateral (
				select owner, md5(owner || n % 4)::uuid as id from (select case when n % 3 = 0 then 'opn-doc-' else 'ldr-doc-' end) owned (owner)) document`},
		{"write the messages, a third of them the public project's", `
			insert into messages (id, issue_key, author, body)
			select md5('ldr-message-' || n)::uuid, case when n % 3 = 0 then 'OPN-1' else 'LDR-1' end, '{"kind":"user","id":"alice"}', 'Message ' || n
			from generate_series(1, ` + strconv.Itoa(loaderMessages) + `) n`},
		{"write direct threads with a recipient, a nested reply by the reader, and neither", `
			insert into messages (id, in_reply_to, target, author, body) values
				('` + directReceived + `', null, 'session:` + loaderSession + `', '{"kind":"user","id":"alice"}', 'For the reader'),
				('` + directAnswered + `', null, 'session:another-reader', '{"kind":"user","id":"alice"}', 'Answered thread'),
				('` + directReply + `', '` + directAnswered + `', 'session:another-reader', '{"kind":"user","id":"alice"}', 'First reply'),
				('` + directNestedReply + `', '` + directReply + `', 'session:another-reader', '{"kind":"session","id":"` + loaderSession + `"}', 'Nested reply'),
				('` + directUnanswered + `', null, 'session:another-reader', '{"kind":"user","id":"alice"}', 'Unanswered thread')`},
		{"write other comments, asks and messages", `
			with numbered as (select n, md5('ldr-other-item-' || n)::uuid as id from generate_series(1, ` + strconv.Itoa(loaderOtherItems) + `) n),
			commented as (insert into comments (id, issue_key, author, body) select id, 'LDR-2', '{"kind":"user","id":"alice"}', 'Other comment ' || n from numbered),
			asked as (insert into asks (id, issue_key, author, question) select id, 'LDR-2', '{"kind":"user","id":"alice"}', 'Other ask ' || n from numbered)
			insert into messages (id, issue_key, author, body) select id, 'LDR-2', '{"kind":"user","id":"alice"}', 'Other message ' || n from numbered`},
		{"store the comments' nodes", node("comment", `md5('ldr-comment-' || n)::uuid::text`, `generate_series(1, `+strconv.Itoa(loaderComments)+`) n`)},
		{"store the asks' nodes", node("ask", `md5('ldr-ask-' || n)::uuid::text`, `generate_series(1, `+strconv.Itoa(loaderAsks)+`) n`)},
		{"store the messages' nodes", node("message", `md5('ldr-message-' || n)::uuid::text`, `generate_series(1, `+strconv.Itoa(loaderMessages)+`) n`)},
		{"store the issues' nodes", node("issue", `'LDR-' || n`, `generate_series(2, `+strconv.Itoa(loaderIssues+1)+`) n`)},
		{"store the public project's issues' nodes", node("issue", `'OPN-' || n`, `generate_series(1, `+strconv.Itoa(loaderSeenIssues)+`) n`)},
		{"store the documents' nodes", node("artifact", `a.ref_key`, `(
			select ref_key, row_number() over (order by ref_key) as n from artifacts where issue_key in ('LDR-1', 'OPN-1')) a`)},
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
	ids        []string
	frozen     string
}

func readCostLists(t *testing.T, ctx context.Context, pool *store.Pool) []readCostList {
	t.Helper()
	list := func(name, kind, sql, frozen string) readCostList {
		listed := readCostList{name: name, kind: kind, frozen: frozen}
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
	byUUID := readCostList{name: "every document of LDR-1 and OPN-1 by uuid", kind: "artifact", byUUID: true, frozen: mainsArtifactsByUUID(frozen.ArtifactMany)}
	if err := pool.QueryRow(ctx, `
		select array_agg(a.id::text order by stored.visibility, a.ref_key)
		from artifacts a join graph_nodes stored on stored.kind = 'artifact' and stored.id = a.ref_key where a.issue_key in ('LDR-1', 'OPN-1')
	`).Scan(&byUUID.ids); err != nil {
		t.Fatalf("list %s: %v", byUUID.name, err)
	}
	return []readCostList{
		list("every comment of a document", "comment", `select id::text from comments where artifact_id is not null`, frozen.Comment),
		list("every ask of a document", "ask", `select id::text from asks where artifact_id is not null`, frozen.Ask),
		list("every message of LDR-1 and OPN-1", "message", `select id::text from messages where issue_key in ('LDR-1', 'OPN-1')`, frozen.Message),
		list("every issue but LDR-1", "issue", `select key from issues where key <> 'LDR-1'`, frozen.Issue),
		list("every document of LDR-1 and OPN-1", "artifact", `select ref_key from artifacts where issue_key in ('LDR-1', 'OPN-1')`, frozen.ArtifactMany),
		byUUID,
	}
}

func requireListAsMain(t *testing.T, ctx context.Context, pool *store.Pool, list readCostList) {
	t.Helper()
	var some []string
	for at := 0; at < len(list.ids); at += 15 {
		some = append(some, list.ids[at])
	}
	every := 0
	for _, reader := range slices.Concat(loaderReaders, heldLoaderReaders("LDR", "OPN")) {
		scoped := []nodeScopes{noScopes, allScopes}
		if held := reader.who.Viewer.AnyPrivate; held {
			scoped = scoped[1:]
		}
		for _, scopes := range scoped {
			for _, ids := range [][]string{list.ids, some, list.ids[:1]} {
				mains := requireMainsNodes(t, ctx, pool, reader, !list.byUUID, scopes, edgeRowsAt(list.kind, ids), fmt.Sprintf("%d of %s", len(ids), list.name))
				if _, found := mains[[2]string{list.kind, ids[0]}]; found != (reader.who.ID == "alice") {
					t.Errorf("main's %s loader answers %s the first of %s: %v, so the list holds no node reserved for alice", list.kind, reader.name, list.name, found)
				}
				if len(ids) < len(list.ids) {
					continue
				}
				every = max(every, len(mains))
				switch sees := len(reader.who.Viewer.Sees); {
				case !reader.who.Viewer.AnyPrivate || sees == 2:
				case sees == 0 && len(mains) > 0:
					t.Errorf("main's %s loader answers %s %d of %s", list.kind, reader.name, len(mains), list.name)
				case sees == 1 && (len(mains) == 0 || len(mains) >= every):
					t.Errorf("main's %s loader answers %s %d of %s and another reader %d, so the list tells no withheld node from one it answers", list.kind, reader.name, len(mains), list.name, every)
				}
			}
		}
	}
}

const (
	storedUnlikeAbsentIndex = "graph_nodes_unlike_absent"
	listedStoredNodeAlias   = "listed_stored_node"
)

var growingTables = []string{"artifacts", "artifact_versions", "asks", "comments", "graph_nodes", "issues", "messages"}

func withItsListShown(t *testing.T, sql string) string {
	t.Helper()
	shown := strings.NewReplacer(listedTexts, "$1::text[]", listedUUIDs, "$1::uuid[]").Replace(sql)
	if shown == sql {
		t.Fatalf("the statement shows the planner its list already:\n%s", sql)
	}
	return shown
}

func TestEachLoaderReadsThroughAnIndexAndTheStoreOncePerList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedLoaderReads(t, ctx, database.Pool)
	bob, alice := openOutsider, openInsider
	readers := append([]statementReader{{"bob", bob}}, heldLoaderReaders("LDR", "OPN")...)
	for _, list := range readCostLists(t, ctx, database.Pool) {
		load := func(t *testing.T, ctx context.Context, who model.Actor, scopes nodeScopes, ids []string) (explaintest.Statement, map[[2]string]resolvedNode) {
			t.Helper()
			recorder := &statementRecorder{Queryer: database.Pool}
			nodes := map[[2]string]resolvedNode{}
			if err := loadNodes(ctx, recorder, nodeRegistry[list.kind].load, who, list.kind, !list.byUUID, scopes, ids, nodes); err != nil {
				t.Fatalf("load %s: %v", list.name, err)
			}
			if len(recorder.statements) != 1 {
				t.Fatalf("the %s loader sent %d statements for %s, not one", list.kind, len(recorder.statements), list.name)
			}
			return explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}, nodes
		}
		statement, nodes := load(t, ctx, bob, noScopes, list.ids)
		if !list.byUUID {
			requireStoredRowsAnswered(t, ctx, database.Pool, list, nodes, alice)
			requireUnusualRowsWithheld(t, ctx, database.Pool, list)
		}
		requireListAsMain(t, ctx, database.Pool, list)
		report := func(tb testing.TB, mode, reader, what string, faults []string) {
			tb.Helper()
			if len(faults) > 0 {
				tb.Errorf("under %s the %s loader's read of %s for %s %s:\n%s", mode, list.kind, list.name, reader, what, strings.Join(faults, "\n"))
			}
		}
		requireIndexed := func(tb testing.TB, mode, reader string, plan json.RawMessage) {
			tb.Helper()
			var faults []string
			for _, table := range growingTables {
				for _, scan := range explaintest.ScansWithoutIndexCondOf(tb, plan, table) {
					faults = append(faults, fmt.Sprintf("  %s reads %s whole", scan, table))
				}
			}
			for _, read := range explaintest.ScanReads(t, plan) {
				if strings.HasSuffix(read.Node.Index, "_id_text") && !list.byUUID {
					faults = append(faults, fmt.Sprintf("  %s reads by the text of an id", read))
				}
			}
			report(tb, mode, reader, "reads a table whole, or by the text of an id", faults)
		}
		requireStoreReadOnce := func(tb testing.TB, mode, reader string, plan json.RawMessage) {
			tb.Helper()
			var faults []string
			for _, read := range explaintest.ScanReads(t, plan) {
				if read.Relation == "graph_nodes" && !slices.Contains(ownRowRuleAliases, planAlias(read.Node)) && (read.Node.Loops > 1 || read.Node.Loops == 1 && read.Node.Index != storedUnlikeAbsentIndex && read.Node.Type != "Bitmap Heap Scan") {
					faults = append(faults, fmt.Sprintf("  %s ran %.0f times through %q", read.Node, read.Node.Loops, read.Node.Index))
				}
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Type == "CTE Scan" && node.Loops > 1 {
					faults = append(faults, fmt.Sprintf("  %s ran %.0f times", node, node.Loops))
				}
			}
			report(tb, mode, reader, "reads the store more than once a list", faults)
		}
		for _, mode := range explaintest.PlanCacheModes {
			for _, reader := range readers {
				for _, scopes := range []nodeScopes{noScopes, allScopes} {
					sent, _ := load(t, ctx, reader.who, scopes, list.ids)
					plan := explaintest.ExplainBuffered(t, ctx, database.Pool, sent, mode, "json")
					requireIndexed(t, mode, reader.name, plan)
					if scopes == noScopes {
						requireStoreReadOnce(t, mode, reader.name, plan)
					}
				}
			}
			if mode == "force_custom_plan" {
				shown := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: withItsListShown(t, statement.SQL), Args: statement.Args}, mode, "json")
				explaintest.RequireControlFails(t, "the "+list.kind+" loader with its list shown to the planner over "+list.name, "the control",
					"a list short enough to probe from one the planner reads a whole table for", shown, func(tb testing.TB) { requireIndexed(tb, mode, "bob", shown) })
			}
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: list.frozen, Args: []any{list.ids, VisibilityArg(bob)}}, mode, "json")
			explaintest.RequireControlFails(t, "main c38ec898's "+list.kind+" loader over "+list.name+" under "+mode, "the control",
				"a read of the store once a list from a read once a row", plan, func(tb testing.TB) { requireStoreReadOnce(tb, mode, "bob", plan) })
		}
		if list.kind == "message" {
			t.Run("named_session", func(t *testing.T) {
				named := WithConversations(ctx, Conversations{Session: loaderSession})
				ids := append(slices.Clone(list.ids), directReceived, directAnswered, directReply, directUnanswered)
				sent, nodes := load(t, named, bob, noScopes, ids)
				for _, id := range []string{directReceived, directAnswered, directReply} {
					if _, found := nodes[[2]string{"message", id}]; !found {
						t.Errorf("the participating session did not read %s", id)
					}
				}
				if _, found := nodes[[2]string{"message", directUnanswered}]; found {
					t.Error("the participating session read the unrelated direct thread")
				}
				for _, mode := range explaintest.PlanCacheModes {
					plan := explaintest.ExplainBuffered(t, ctx, database.Pool, sent, mode, "json")
					requireIndexed(t, mode, loaderSession, plan)
					requireStoreReadOnce(t, mode, loaderSession, plan)
				}
			})
		}
	}
}

const (
	replyChains        = 4
	replyChainDepth    = 75
	replyChainStrays   = 5000
	replyReadsPerTable = 5
)

func seedReplyChains(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	seedInOneTransaction(t, ctx, pool, "reply chains", []struct{ what, statement string }{
		{"turn the fixture's triggers off", itemTriggers("disable")},
		{"create the project", `insert into projects (key, name, default_assignee) values ('CHN', 'CHN', 'alice')`},
		{"create the issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('CHN-1', 'CHN', 1, 'Chains', '{"kind":"user","id":"alice"}', 'U')`},
		{"create the issue's spec and another document", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select md5('chn-doc-' || n)::uuid, 'CHN-1', 'CHN', 'doc' || n, 'Document ' || n, 'doc', n = 1, '{"kind":"user","id":"alice"}'::jsonb
			from generate_series(1, 2) n`},
		{"write the chains, the root of every second one anchored in the other document", `
			insert into comments (id, issue_key, author, body, reply_to, anchor)
			select md5('chn-' || chain || '-' || place)::uuid, 'CHN-1', '{"kind":"user","id":"alice"}', 'Reply ' || place,
				case when place > 1 then md5('chn-' || chain || '-' || place - 1)::uuid end,
				case when place = 1 and chain % 2 = 0 then jsonb_build_object('artifact_id', md5('chn-doc-2')::uuid::text, 'mark_id', 'm') end
			from generate_series(1, ` + strconv.Itoa(replyChains) + `) chain, generate_series(1, ` + strconv.Itoa(replyChainDepth) + `) place`},
		{"write comments of no chain", `
			insert into comments (id, issue_key, author, body)
			select md5('chn-stray-' || n)::uuid, 'CHN-1', '{"kind":"user","id":"alice"}', 'Stray ' || n
			from generate_series(1, ` + strconv.Itoa(replyChainStrays) + `) n`},
		{"store the comments' nodes, one of them reserved, so that each scope asks who may see it", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'comment', id::text, 'comment', case when id = md5('chn-stray-1')::uuid then 'author' else 'project' end, 'live', now(), '{"kind":"user","id":"alice"}', 0
			from comments`},
		{"turn the fixture's triggers on", itemTriggers("enable")},
	})
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the reply chains: %v", err)
	}
	rows, err := pool.Query(ctx, `select id::text from comments where body like 'Reply %' order by id`)
	if err != nil {
		t.Fatalf("list the replies: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the replies: %v", err)
	}
	if len(ids) != replyChains*replyChainDepth {
		t.Fatalf("the chains hold %d comments, not %d", len(ids), replyChains*replyChainDepth)
	}
	return ids
}

func TestTheCommentLoaderReadsEachReplyOfAChainAFewTimes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	ids := seedReplyChains(t, ctx, database.Pool)
	nodes := requireMainsNodes(t, ctx, database.Pool, statementReader{"bob", openOutsider}, false, allScopes, edgeRowsAt("comment", ids), "every reply of the chains")
	named := map[string]int{}
	for _, node := range nodes {
		if document := node.NamedDocument.QuestionDocument.Document; document != "" {
			named[document]++
		}
	}
	if len(named) != 2 {
		t.Fatalf("the chains name %d documents, not the spec and the other one: %v", len(named), named)
	}
	requireFewReads := func(tb testing.TB, mode string, plan json.RawMessage) {
		tb.Helper()
		read := map[string]float64{}
		for _, scan := range explaintest.ScanReads(t, plan) {
			read[scan.Relation] += scan.RowsRead
		}
		tb.Logf("under %s %d replies read %v, rows handled %.0f", mode, len(ids), read, explaintest.RowsHandled(explaintest.Nodes(t, plan)))
		for _, table := range growingTables {
			if most := float64(replyReadsPerTable * len(ids)); read[table] > most {
				tb.Errorf("under %s the comment loader reads %.0f rows of %s for %d replies in chains of %d, more than %.0f", mode, read[table], table, len(ids), replyChainDepth, most)
			}
		}
	}
	recorder := &statementRecorder{Queryer: database.Pool}
	if err := loadNodes(ctx, recorder, loadCommentNodes, openOutsider, "comment", false, allScopes, ids, map[[2]string]resolvedNode{}); err != nil {
		t.Fatalf("load the replies: %v", err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("the comment loader sent %d statements, not one", len(recorder.statements))
	}
	walked := mainC38ec898Statement(refstest.MainC38ec898Loaders(t), openOutsider, "comment", false, ids)
	walked.sql = withMainsScopes(t, walked.sql, "comment", allScopes)
	for _, mode := range explaintest.PlanCacheModes {
		sent := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
		requireFewReads(t, mode, explaintest.ExplainBuffered(t, ctx, database.Pool, sent, mode, "json"))
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: walked.sql, Args: walked.args}, mode, "json")
		explaintest.RequireControlFails(t, "a comment loader that walks up from each comment under "+mode, "the control",
			"one pass over a chain from a walk of it for each reply", plan, func(tb testing.TB) { requireFewReads(tb, mode, plan) })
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
	if err := loadNodes(ctx, pool, nodeRegistry[list.kind].load, alice, list.kind, list.kind == "artifact", noScopes, list.ids, alices); err != nil {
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

func requireUnusualRowsWithheld(t *testing.T, ctx context.Context, pool *store.Pool, list readCostList) {
	t.Helper()
	project := map[string]string{
		"issue":    `(select i.project_key from issues i where i.key = g.id)`,
		"artifact": `(select a.project_key from artifacts a where a.ref_key = g.id)`,
		"comment":  `(select a.project_key from comments c join artifacts a on a.id = c.artifact_id where c.id::text = g.id)`,
		"ask":      `(select a.project_key from asks k join artifacts a on a.id = k.artifact_id where k.id::text = g.id)`,
		"message":  `(select i.project_key from messages m join issues i on i.key = m.issue_key where m.id::text = g.id)`,
	}[list.kind]
	rows, err := pool.Query(ctx, `
		select g.id, g.state, g.visibility, `+project+` from graph_nodes g
		where g.kind = $1 and g.id = any($2) and (g.state = 'gone' or g.visibility <> 'project')
	`, list.kind, list.ids)
	if err != nil {
		t.Fatalf("read the gone and reserved rows of %s: %v", list.name, err)
	}
	type unusualRow struct{ ID, State, Visibility, Project string }
	unusual, err := pgx.CollectRows(rows, pgx.RowToStructByPos[unusualRow])
	if err != nil {
		t.Fatalf("read the gone and reserved rows of %s: %v", list.name, err)
	}
	for _, reader := range heldLoaderReaders("LDR", "OPN") {
		nodes := map[[2]string]resolvedNode{}
		if err := loadNodes(ctx, pool, nodeRegistry[list.kind].load, reader.who, list.kind, list.kind == "artifact", noScopes, list.ids, nodes); err != nil {
			t.Fatalf("load %s for %s: %v", list.name, reader.name, err)
		}
		counts := map[string]int{}
		for _, row := range unusual {
			sees := slices.Contains(reader.who.Viewer.Sees, row.Project)
			reserved := row.Visibility != graphstore.VisibilityProject
			node, answered := nodes[[2]string{list.kind, row.ID}]
			if want := sees && (!reserved || reader.who.ID == "alice"); answered != want {
				t.Errorf("the %s loader answers %s %s of %s, whose row is %s and %s: %v, want %v", list.kind, reader.name, row.ID, row.Project, row.State, row.Visibility, answered, want)
			}
			if answered && (node.State != row.State || node.Visibility != row.Visibility) {
				t.Errorf("the %s loader answers %s %s as %s and %s, where its row is %s and %s", list.kind, reader.name, row.ID, node.State, node.Visibility, row.State, row.Visibility)
			}
			switch {
			case reserved && !sees:
				counts["reserved in a project the reader may not see"]++
			case reserved:
				counts["reserved in a project the reader sees"]++
			case !sees:
				counts["gone in a project the reader may not see"]++
			default:
				counts["gone in a project the reader sees"]++
			}
		}
		if want := map[int]int{0: 2, 1: 4, 2: 2}[len(reader.who.Viewer.Sees)]; len(counts) != want {
			t.Errorf("the list %s holds %v for %s, so the check misses one", list.name, counts, reader.name)
		}
	}
}
