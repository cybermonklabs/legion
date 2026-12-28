package refs

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var heldParentsBuildingTheKeyInTheStatement = `
		select block.ordinality,
		       array_agg(current.to_kind) filter (where not current.wanted),
		       array_agg(current.to_id) filter (where not current.wanted),
		       coalesce(bool_or(current.wanted), false)
		from unnest($1::text[], $2::text[], $8::text[]) with ordinality as block (id, parent, ask)
		left join lateral (
			select held.to_kind, held.to_id,
			       held.to_kind = case when block.ask is not null then $9 when block.parent is null then $6 else $3 end
			       and held.to_id = case when block.ask is not null then block.ask
			                             when block.parent is null then $7 else $7 || '#' || block.parent end
			         as wanted
			from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = $3 and t.from_id = $7 || '#' || block.id and t.kind = $4
				  and t.to_kind <> $5`) + `
			) held
			where held.asserted
		) current on true
		group by block.ordinality
		having not coalesce(bool_or(current.wanted), false)
		    or count(*) filter (where not current.wanted) > 0
		order by block.ordinality
	`

func TestTheIndexCheckPassesTheHeldParentReadAndNamesTheOneThatBuildsItsKey(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	viewer := store.WithViewer(t.Context(), store.Viewer{Open: true})
	const document = "TEST-1/spec"
	blocks, parents := []string{"b1"}, []*string{nil}

	ctx, sent := storetest.WithOwnRequestStatements(viewer)
	if _, err := heldBlockParentDifferences(ctx, request.Pool, document, blocks, parents, nil); err != nil {
		t.Fatalf("read the parents that the block holds: %v", err)
	}
	if faults := sent.LostIndexes(t); len(faults) != 0 {
		t.Errorf("the check answered %v, want no fault of the read of held parents", faults)
	}

	controlled, control := storetest.WithOwnRequestStatements(viewer)
	rows, err := request.Pool.Query(controlled, heldParentsBuildingTheKeyInTheStatement, blocks, parents, BlockNodeKind,
		graphstore.TuplePartOf, graphstore.KindValue, "artifact", document, []*string(nil), graphstore.KindAsk)
	if err != nil {
		t.Fatalf("send the control: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the control: %v", err)
	}
	faults := control.LostIndexes(t)
	if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && fault.Table == "graph_tuples" && slices.Contains(fault.Without, "from_id")
	}) {
		t.Errorf("the check answered %v of the control, want graph_tuples searched without from_id", faults)
	}
	for _, fault := range faults {
		if !strings.Contains(fault.Place, "refs."+t.Name()+" (request_index_test.go:") {
			t.Errorf("the place is %q, want the function that sent the control", fault.Place)
		}
	}
}

func TestCitedBlocksKeepBothInboundLookupKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CITED")
	createReferenceIssue(t, tx, "CITED-1", "CITED")
	document, refKey := createReferenceArtifact(t, tx, "CITED-1", "CITED", "spec")
	insertReference(t, tx, "artifact", document, "block", refKey+"#b1")
	if _, err := tx.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, 'source', $2 || '#source', 'block', $2 || '#b2', 1)`, document, refKey); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database).Pool
	viewer := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true})
	observed, statements := storetest.WithOwnRequestStatements(viewer)
	found, err := citedBlocks(observed, requests, document, []string{"b1", "b2", "b3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || !slices.Contains(found, Target{Kind: "block", ID: refKey + "#b1"}) ||
		!slices.Contains(found, Target{Kind: "block", ID: refKey + "#b2"}) {
		t.Fatalf("cited blocks = %+v, want b1 through refs and b2 through block_refs", found)
	}
	if faults := statements.LostIndexes(t); len(faults) != 0 {
		t.Errorf("cited-block lookup loses its inbound key: %v", faults)
	}
	controlCtx, control := storetest.WithOwnRequestStatements(viewer)
	rows, err := requests.Query(controlCtx, `
		select 'block', b.node_id
		from (
			select a.ref_key || '#' || t.id as node_id
			from unnest($2::text[]) as t (id)
			cross join (select ref_key from artifacts where id = $1::uuid) a
		) b
		where exists (select 1 from refs r where r.to_kind = 'block' and r.to_id = b.node_id)
		   or exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = b.node_id)
	`, document, []string{"b1", "b2", "b3"})
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	faults := control.LostIndexes(t)
	for _, table := range []string{"refs", "block_refs"} {
		if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
			return fault.Refused == nil && fault.Table == table && slices.Contains(fault.Without, "to_id")
		}) {
			t.Errorf("key-building control faults = %v, want %s searched without to_id", faults, table)
		}
	}
}

func TestCanonicalSourceExpressionsKeepTheirLookupKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// A reader who sees every project passes without any source lookup, so one project stays out of this reader's sight.
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('UNSEEN', 'Unseen', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true})
	observed, statements := storetest.WithOwnRequestStatements(ctx)
	for _, kind := range []string{"issue", "artifact", "ask", "comment", "message", "component", "result", "project", "handoff", "block", "ask_block", "comment_block", "message_block"} {
		rows, err := request.Pool.Query(observed, `select `+sourceVisibility("'"+kind+"'", `asked.prefix || asked.id`)+`
			from unnest($1::text[], $2::text[]) asked(prefix, id)`, []string{""}, []string{"missing"})
		if err != nil {
			t.Fatalf("read the canonical %s source: %v", kind, err)
		}
		var seen bool
		for rows.Next() {
			if err := rows.Scan(&seen); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if seen {
				t.Errorf("the missing %s source is visible", kind)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	for _, fault := range statements.LostIndexes(t) {
		if fault.Function == "" {
			t.Errorf("canonical source expressions lose lookup parity: %v", fault)
		}
	}
}

func TestHeldBlockProbesKeepTheirPlainSourceAndTargetKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	refstest.SeedGraphArms(t, database)
	request := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	observed, statements := storetest.WithOwnRequestStatements(ctx)
	for _, probe := range []struct {
		kind, table, column string
	}{
		{"artifact", "block_refs", "artifact_id"},
		{"ask", "ask_block_refs", "ask_id"},
		{"comment", "comment_block_refs", "comment_id"},
		{"message", "message_block_refs", "message_id"},
	} {
		var id, toKind, toID string
		if err := database.Pool.QueryRow(t.Context(), `select `+probe.column+`::text, to_kind, to_id
			from `+probe.table+` order by `+probe.column+`, to_kind, to_id limit 1`).Scan(&id, &toKind, &toID); err != nil {
			t.Fatal(err)
		}
		for _, input := range []struct {
			kind, id, targetKind, targetID string
			want                           bool
		}{
			{probe.kind, id, toKind, toID, true},
			{probe.kind, "not-a-uuid", toKind, toID, false},
			{probe.kind, id, "missing-kind", toID, false},
			{probe.kind, id, toKind, "missing-target", false},
			{"missing-kind", id, toKind, toID, false},
		} {
			var held bool
			if err := request.Pool.QueryRow(observed, `select `+blockHolds("g", probe.kind, probe.table, probe.column)+`
				from (select $1::text as from_kind, $2::text as from_id, $3::text as to_kind, $4::text as to_id) g`,
				input.kind, input.id, input.targetKind, input.targetID).Scan(&held); err != nil {
				t.Fatalf("%s probe: %v", probe.table, err)
			}
			if held != input.want {
				t.Errorf("%s probe of %+v = %t", probe.table, input, held)
			}
		}
		controlCtx, control := storetest.WithOwnRequestStatements(ctx)
		var held bool
		if err := request.Pool.QueryRow(controlCtx, `select exists (
			select 1 from `+probe.table+` b
			where b.`+probe.column+`::text = g.from_id and b.to_kind = g.to_kind and b.to_id = g.to_id)
			from (select $1::text as from_id, $2::text as to_kind, $3::text as to_id) g`,
			id, toKind, toID).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Errorf("%s cast-on-indexed-side control missed its seeded link", probe.table)
		}
		faults := control.LostIndexes(t)
		if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
			return fault.Refused == nil && fault.Table == probe.table && slices.Contains(fault.Without, probe.column)
		}) {
			t.Errorf("%s cast-on-indexed-side control faults = %v, want lost %s", probe.table, faults, probe.column)
		}
	}
	if faults := statements.LostIndexes(t); len(faults) != 0 {
		t.Errorf("held-block probes lose lookup parity: %v", faults)
	}
}

func TestAskCountsKeepTheKeysOfTheLinksToEachAskAndItsParts(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	first, second := uuid.NewString(), uuid.NewString()
	for _, asks := range [][]string{{first}, {first, second}} {
		ctx, sent := storetest.WithOwnRequestStatements(viewer)
		batch := &pgx.Batch{}
		if err := QueueAskBacklinkCounts(ctx, batch, model.BrowserActor("alice"), asks, map[string]int{}); err != nil {
			t.Fatal(err)
		}
		if err := request.Pool.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("count %d asks: %v", len(asks), err)
		}
		for _, fault := range sent.LostIndexes(t) {
			if fault.Function == "" {
				t.Errorf("the count of %d asks: %s", len(asks), fault)
			}
		}
	}
}

func TestScopeReadsKeepTheKeyOfTheIssuesSpec(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	ctx, sent := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
	id := uuid.NewString()
	for _, kind := range []string{"ask", "comment", "message"} {
		if _, err := ScopeOf(ctx, request.Pool, model.BrowserActor("alice"), kind, id); err != nil {
			t.Fatalf("read the scope of the %s: %v", kind, err)
		}
	}
	rows, err := request.Pool.Query(ctx, `select `+AskScopeColumn("a", "sp")+`::text from asks a `+AskScopeJoin("a", "sp")+`
		where a.id = any($1::uuid[])`, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.Table == "artifacts" {
			t.Errorf("the read of an issue's spec: %s", fault)
		}
	}
}

func TestReadsOfANodesRowKeepTheKeyThatACastMakes(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	const address = `asked.id::text`
	lost := func(expressions []string) []storetest.IndexFault {
		t.Helper()
		ctx, sent := storetest.WithOwnRequestStatements(viewer)
		for _, expression := range expressions {
			rows, err := request.Pool.Query(ctx, `select `+expression+` from unnest($1::uuid[], array[$2::text]) asked(id, reader)`,
				[]string{uuid.NewString()}, VisibilityArg(model.BrowserActor("alice")))
			if err != nil {
				t.Fatalf("send %s: %v", expression, err)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("read %s: %v", expression, err)
			}
		}
		return slices.DeleteFunc(sent.LostIndexes(t), func(fault storetest.IndexFault) bool {
			return fault.Function != "" || fault.Table != "graph_nodes"
		})
	}

	var reads []string
	for _, kind := range []string{"ask", "comment", "message"} {
		reads = append(reads, VisibleKind(kind, address, "$2"), unhiddenKind(kind, address, "$2"),
			visibilityEvidence(kind, address), reservedNode(kind, address))
	}
	if faults := lost(reads); len(faults) != 0 {
		t.Errorf("the reads of a node's row: %v", faults)
	}

	control := `(select visible_node.visibility from graph_nodes visible_node
		where visible_node.kind = 'comment' and visible_node.id = ` + address + `)`
	if faults := lost([]string{control}); !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && slices.Contains(fault.Without, "id")
	}) {
		t.Errorf("the check answered %v of the control, want graph_nodes searched without id", faults)
	}
}

// The index check cannot judge these two tests, since over an empty partial index the owner's plan leaves out the id too.
func TestARequestSearchesAPrivateNodeByItsID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	insert := `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'interaction', gen_random_uuid()::text, 'interaction', $1, 'live', now(), '{"kind":"user","id":"bob"}', 0 from generate_series(1, 3000)`
	if _, err := tx.Exec(ctx, insert, graphstore.VisibilityProject); err != nil {
		t.Fatal(err)
	}
	// Analyzed before the private nodes exist, so that Postgres takes their partial index for empty.
	if _, err := tx.Exec(ctx, `analyze graph_nodes`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, insert, graphstore.VisibilityAuthor); err != nil {
		t.Fatal(err)
	}
	if err := store.SetViewer(ctx, tx, store.Viewer{Person: "alice", Open: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local enable_bitmapscan = off; set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}

	ids := make([]string, 60)
	for index := range ids {
		ids[index] = uuid.NewString()
	}
	const address = `asked.id::text`
	for _, test := range []struct{ name, alias, expression, control string }{
		{"hidden", "hidden_node", unhiddenKind(graphstore.KindInteraction, address, "$2"),
			`not exists (select 1 from graph_nodes hidden_node
				where hidden_node.kind = 'interaction' and hidden_node.id = ` + address + ` and hidden_node.visibility <> 'project')`},
		{"reserved", "visible_node", reservedNode(graphstore.KindInteraction, address),
			`exists (select 1 from (select (` + address + `)::text as id offset 0) reserved_key
				join graph_nodes visible_node on visible_node.kind = 'interaction' and visible_node.id = reserved_key.id and visible_node.visibility = 'author')`},
	} {
		searchedByID := func(expression string) bool {
			t.Helper()
			var raw []byte
			if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) select count(`+expression+`) from unnest($1::uuid[], array[$2::text]) asked(id, reader)`,
				ids, VisibilityArg(model.BrowserActor("alice"))).Scan(&raw); err != nil {
				t.Fatalf("explain %s: %v", expression, err)
			}
			nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
			scans, byID := 0, 0
			for _, node := range nodes {
				if node.Relation == "graph_nodes" && node.Alias == test.alias {
					scans++
					if strings.Contains(node.IndexCond, "(id = ") {
						byID++
					}
				}
			}
			if scans == 0 {
				t.Fatalf("the plan of the %s test scans no %s:\n%s", test.name, test.alias, raw)
			}
			t.Logf("%s test of %d agent runs: %d of %d scans by id, %.0f shared buffers", test.name, len(ids), byID, scans, nodes[0].SharedHitBlocks+nodes[0].SharedReadBlocks)
			return byID == scans
		}
		if !searchedByID(test.expression) {
			t.Errorf("a request searches the node of the %s test without its id", test.name)
		}
		if searchedByID(test.control) {
			t.Errorf("the control of the %s test searches by the id too, so it controls nothing", test.name)
		}
	}
}

func TestEdgeReadsKeepTheKeysOfTheNodeTheyRead(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	queries := []Query{
		{Direction: "in", Kind: "artifact", ID: "CORE-1/spec"},
		{Direction: "in", Kind: "ask", ID: uuid.NewString()},
		{Direction: "in", Kind: "comment", ID: uuid.NewString()},
		{Direction: "in", Kind: "message", ID: uuid.NewString()},
		{Direction: "in", Kind: "component", ID: "CORE/api"},
		{Direction: "out", Kind: "artifact", ID: uuid.NewString()},
		{Direction: "out", Kind: "ask", ID: uuid.NewString()},
		{Direction: "out", Kind: "comment", ID: uuid.NewString()},
		{Direction: "out", Kind: "message", ID: uuid.NewString()},
		{Direction: "out", Kind: "component", ID: "CORE/api"},
	}
	ctx, sent := storetest.WithOwnRequestStatements(viewer)
	for _, query := range queries {
		if _, err := readEdgeRows(ctx, request.Pool, model.BrowserActor("alice"), query); err != nil {
			t.Fatalf("read the edges %s of the %s: %v", query.Direction, query.Kind, err)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" {
			t.Errorf("the reads %+v: %s", queries, fault)
		}
	}
}

// readByTheViewAlone is read, the statement of a node's edges, with edges left to graph_edges.
func readByTheViewAlone(t *testing.T, read recordedStatement, edges []plainKeyEdge) recordedStatement {
	t.Helper()
	view := recordedStatement{sql: strings.Replace(read.sql, outsideTheView(edges), "", 1), args: read.args}
	if view.sql == read.sql {
		t.Fatal("the read leaves no edge out of the view")
	}
	for _, edge := range edges {
		before := view.sql
		view.sql = strings.Replace(view.sql, edge.rows, `select null, null, null::timestamptz, null::bigint, null where false`, 1)
		if view.sql == before {
			t.Fatalf("the read has no arm of its own for the %s of a %s", edge.kind, edge.fromKind)
		}
	}
	return view
}

// A request for a document's edges reads only the questions and comments anchored to it, where the view reads every one
// that names no node. The owner-run function that finds them gives the request no row that its policy hides.
func TestADocumentsEdgesReadOnlyTheRowsAnchoredToIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const others = 20000
	for _, statement := range []string{
		`set local statement_timeout = 0`,
		`set local session_replication_role = replica`,
		`insert into projects (key, name, default_assignee, visibility) values ('ANCH', 'Open', 'alice', 'public'), ('HUSH', 'Hidden', 'carol', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank) select key || '-1', key, 1, 'An issue', '{"kind":"user","id":"alice"}', 'U' from projects`,
		`insert into artifacts (id, issue_key, project_key, subject_project, slug, ref_key, name, kind, created_by)
			select md5('document' || n)::uuid, 'ANCH-1', 'ANCH', 'ANCH', 'd' || n, 'ANCH-1/d' || n, 'd', 'doc', '{"kind":"user","id":"alice"}' from generate_series(1, 2000) n`,
		`insert into comments (issue_key, project_key, author, body, anchor)
			select 'ANCH-1', 'ANCH', '{"kind":"user","id":"alice"}'::jsonb, 'A comment', jsonb_build_object('artifact_id', md5('document' || n % 2000 + 1)::uuid) from generate_series(1, 20000) n
			union all select 'ANCH-1', 'ANCH', '{"kind":"user","id":"alice"}', 'On no document', null
			union all select 'HUSH-1', 'HUSH', '{"kind":"user","id":"carol"}', 'Hidden', jsonb_build_object('artifact_id', md5('document8')::uuid)`,
		`insert into asks (issue_key, project_key, author, question, anchor)
			select 'ANCH-1', 'ANCH', '{"kind":"user","id":"alice"}'::jsonb, 'A question?', jsonb_build_object('artifact_id', md5('document' || n % 2000 + 1)::uuid) from generate_series(1, 20000) n
			union all select 'HUSH-1', 'HUSH', '{"kind":"user","id":"carol"}', 'Hidden?', jsonb_build_object('artifact_id', md5('document8')::uuid)`,
		`analyze artifacts, asks, comments`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	query := Query{Direction: "in", Kind: "artifact", ID: "ANCH-1/d8"}
	read := edgesStatement(t, tx, query)
	view := readByTheViewAlone(t, read, plainKeyEdges(query, "$1"))
	answers := func(reader string, wanted int) {
		t.Helper()
		got, _ := edgeStatementRows(t, tx, read)
		want, _ := edgeStatementRows(t, tx, view)
		if !slices.Equal(got, want) {
			t.Errorf("%s reads %d edges that are not the view's %d: %s", reader, len(got), len(want), edgeRowsDifference(got, want))
		}
		if len(got) != wanted {
			t.Errorf("%s reads %d edges, want %d", reader, len(got), wanted)
		}
	}
	answers("the owner", 22)

	if err := store.SetViewer(ctx, tx, store.Viewer{Sees: []string{"ANCH"}, Person: "alice", Open: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	answers("a request", 20)

	rowsRead := func(name string, statement recordedStatement) float64 {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) `+statement.sql, statement.args...).Scan(&raw); err != nil {
			t.Fatalf("explain the read by %s: %v", name, err)
		}
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		var most float64
		for _, node := range nodes {
			if node.Relation == "asks" || node.Relation == "comments" {
				most = max(most, node.Loops*(node.Rows+node.RowsRemovedByFilter+node.RowsRemovedByIndexRecheck))
			}
		}
		t.Logf("by %s: at most %.0f rows of a table, %.0f shared buffers", name, most, nodes[0].SharedHitBlocks+nodes[0].SharedReadBlocks)
		return most
	}
	if most := rowsRead("the anchors", read); most > 100 {
		t.Errorf("a request for a document's edges reads %.0f questions or comments, want at most 100", most)
	}
	if most := rowsRead("the view", view); most < others {
		t.Errorf("the control reads %.0f questions or comments, want the %d that name no node", most, others)
	}
}

// Each read of a node's edges answers the rows that the same statement answers where graph_edges alone
// reads them, for each node of the fixture that a plainKeyEdge serves, while its rows name no node and
// again once they name one.
func TestPlainKeyEdgesAnswerWhatTheViewAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	refstest.SeedBacklinks(t, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	compare := func(rowsState string) {
		rows, err := tx.Query(ctx, `select 'in', to_kind, to_id from graph_edges union select 'out', from_kind, from_id from graph_edges`)
		if err != nil {
			t.Fatal(err)
		}
		reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (query Query, err error) {
			return query, row.Scan(&query.Direction, &query.Kind, &query.ID)
		})
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]int{}
		for _, query := range reads {
			edges := plainKeyEdges(query, "$1")
			if len(edges) == 0 {
				continue
			}
			read := edgesStatement(t, tx, query)
			view := readByTheViewAlone(t, read, edges)
			for _, edge := range edges {
				var count int
				if err := tx.QueryRow(ctx, `select count(*) from (`+edge.rows+`) edge`, query.ID).Scan(&count); err != nil {
					t.Fatal(err)
				}
				found[strings.Join([]string{query.Direction, edge.fromKind, edge.kind, edge.toKind}, " ")] += count
			}
			got, gotKinds := edgeStatementRows(t, tx, read)
			want, wantKinds := edgeStatementRows(t, tx, view)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the read %s of the %s %s answered %d rows that are not the view's %d: %s",
					rowsState, query.Direction, query.Kind, query.ID, len(got), len(want), edgeRowsDifference(got, want))
			}
			if !slices.EqualFunc(gotKinds, wantKinds, func(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }) {
				t.Errorf("%s: the read %s of the %s %s answered other dependency kinds than the view", rowsState, query.Direction, query.Kind, query.ID)
			}
		}
		if len(found) != 27 {
			t.Errorf("%s: the reads served %d kinds of edges, want 27: %v", rowsState, len(found), found)
		}
		for edge, count := range found {
			if count == 0 {
				t.Errorf("%s: the fixture holds no edge %s, so the comparison decides nothing of it", rowsState, edge)
			}
		}
	}

	compare("rows that name no node")
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select kind, id, kind, 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0
			from (select 'ask' as kind, id::text as id from asks union all select 'comment', id::text from comments) item
			on conflict do nothing`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select from_kind, from_id, kind, to_kind, to_id, created_at, '{"kind":"user","id":"alice"}', 0 from graph_edges
			where from_kind in ('ask', 'comment') and kind in ('anchored_to', 'owned_by', 'followed_by')`,
		`update asks set node_kind = 'ask', node_address = id::text`,
		`update comments set node_kind = 'comment', node_address = id::text`,
		`update ask_followers set node_kind = 'ask', node_address = ask_id::text`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	compare("rows that name their node")
}
