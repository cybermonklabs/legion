package refs

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var issueCountBuffers = map[string]float64{"custom": 8_000, "generic": 22_000}

func TestIssueBacklinkCountReadsInProportionToItsSources(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "seed", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('COST', 'COST', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('COST-1', 'COST', 1, 'Cited', '{"kind":"user","id":"alice"}', 'U'),
			       ('COST-2', 'COST', 2, 'Citing', '{"kind":"user","id":"alice"}', 'U')`},
		{"create the citing documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'COST-2', 'COST', 'doc-' || n, 'doc-' || n, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 2500) n`},
		{"list the citing blocks", `
			create temporary table cost_blocks on commit drop as
			select a.id as artifact_id, 'b' || b as block_id, a.ref_key || '#b' || b as node_id
			from artifacts a cross join generate_series(1, 2) b
			where a.issue_key = 'COST-2' and (b = 1 or substr(a.slug, 5)::int <= 500)`},
		{"index the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now() from cost_blocks`},
		{"store the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from cost_blocks`},
		{"state each block's mention twice", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'mentions', 'issue', 'COST-1', now(), '{"kind":"user","id":"alice"}', 0, true
			from cost_blocks cross join generate_series(1, 2) version order by version, node_id`},
		{"carry each block's mention", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, 'issue', 'COST-1', 'mentions', 1, 'block', node_id from cost_blocks`},
		{"mention the issue from each document", `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select 'artifact', id::text, 'issue', 'COST-1' from artifacts where issue_key = 'COST-2'`},
		{"state the other issues' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', 'COST-2/noise#b' || n || '-' || k, 'mentions', 'issue', 'OTHER-' || n, now(), '{"kind":"user","id":"alice"}', 0, true
			from generate_series(1, 10000) n cross join generate_series(1, 2) k`},
		{"carry the other issues' links", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select (select id from artifacts where ref_key = 'COST-2/doc-1'), 'noise-' || n || '-' || k, 'COST-2/doc-1#noise', 'issue', 'OTHER-' || n, 'mentions', 1
			from generate_series(1, 10000) n cross join generate_series(1, 2) k`},
		{"mention the other issues", `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select 'comment', md5(n::text || '-' || k), 'issue', 'OTHER-' || n
			from generate_series(1, 10000) n cross join generate_series(1, 2) k`},
	})
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze graph_tuples, block_refs, refs, graph_nodes, document_blocks, artifacts`); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}

	reader := model.Actor{Kind: "user", ID: "alice"}
	counts, err := BacklinkCounts(ctx, database.Pool, reader, "issue", []string{"COST-1"}, nil)
	if err != nil {
		t.Fatalf("count the issue's backlinks: %v", err)
	}
	if counts["COST-1"] != 3000 {
		t.Fatalf("the issue's count = %d; the seed's 3,000 blocks cite it once each, and their documents' own mentions are held", counts["COST-1"])
	}

	statement, args, err := backlinkCountStatement(ctx, reader, "issue", []string{"COST-1"}, nil)
	if err != nil {
		t.Fatalf("build the issue's count: %v", err)
	}
	mainStatement, ok := refstest.Main16d6d3e2BacklinkCountSQL("issue", nil, true)
	if !ok {
		t.Fatal("no statement of main's at 16d6d3e2 for an issue's count")
	}
	credential := VisibilityArg(reader)
	seen, ok := credential.(json.RawMessage)
	if !ok {
		t.Fatalf("visibility argument has type %T, want json.RawMessage", credential)
	}
	address := backlinkAddressShapes([]string{"COST-1"})[1]
	types := []string{address.sqlType, "text[]", "jsonb"}
	literals := []string{address.literal, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	buffers := func(mode, name, text string) (float64, json.RawMessage) {
		t.Helper()
		var read float64
		var plan json.RawMessage
		explain := func(tx pgx.Tx) error {
			read, plan = planBuffers(t, ctx, tx, tx, mode, name, text, types, literals, args...)
			return nil
		}
		var err error
		if mode == "generic" {
			err = storetest.WithoutStatementTimeout(ctx, connection, explain)
		} else {
			err = storetest.WithoutStatementTimeout(ctx, database.Pool, explain)
		}
		if err != nil {
			t.Fatalf("explain %s under its %s plan with the statement_timeout off: %v", name, mode, err)
		}
		return read, plan
	}
	target := backlinkTarget{kind: "issue", one: true}
	oldHeld := target.readOnce(func(toIDIs string) string {
		return `select r.to_id, r.from_kind, r.from_id from refs r
			where r.to_kind = 'issue' and r.to_id` + toIDIs + ` and r.from_kind = any($2)
			and not ` + heldByABlock("r") + `
			offset 0`
	}, VisibleEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen))
	newHeld := heldIssueMentionsArm(target, "")
	if strings.Count(statement, newHeld) != 1 {
		t.Fatal("the count does not contain exactly one issue held-mention arm")
	}
	oldStatement := strings.Replace(statement, newHeld, oldHeld, 1)
	for _, mode := range []string{"custom", "generic"} {
		read, plan := buffers(mode, "issue_count", statement)
		atMain, atMainPlan := buffers(mode, "issue_count_main", mainStatement)
		t.Logf("the issue's count under its %s plan reads %.0f buffers; main's statement at 16d6d3e2 reads %.0f", mode, read, atMain)
		if mode == "generic" {
			_, control := buffers(mode, "issue_count_old_held", oldStatement)
			loops := func(p json.RawMessage) float64 {
				var most float64
				for _, node := range explaintest.Nodes(t, p) {
					if node.Relation == "block_refs" && strings.HasPrefix(node.Subplan, "SubPlan") {
						most = max(most, node.Loops)
					}
				}
				return most
			}
			if got := loops(control); got < 2500 {
				t.Errorf("the old held-reference control probed block_refs %.0f times, want at least 2500", got)
			}
			if got := loops(plan); got > 1 {
				t.Errorf("the held-reference set read block_refs %.0f times, want at most once", got)
			}
		}
		if read > issueCountBuffers[mode] {
			t.Errorf("the issue's count under its %s plan reads %.0f buffers, more than %.0f, for 3,000 counted sources:\n%s",
				mode, read, issueCountBuffers[mode], explaintest.Outline(t, plan))
		}
		if atMain <= issueCountBuffers[mode] {
			t.Errorf("main's statement at 16d6d3e2 under its %s plan reads %.0f buffers, within the bound of %.0f, so the bound cannot tell it from this one:\n%s",
				mode, atMain, issueCountBuffers[mode], explaintest.Outline(t, atMainPlan))
		}
	}
}

var askCountBuffers = map[string]float64{"custom": 2_000, "generic": 2_000}

const askCountTimeout = "10s"

func TestAskBacklinkCountStaysKeyedUnderStaleStatistics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "asks", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('STAT', 'STAT', 'alice')`},
		{"create the issue", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('STAT-1', 'STAT', 1, 'Asked', '{"kind":"user","id":"alice"}', 'U')`},
		{"create the document", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('STAT-1', 'STAT', 'doc', 'doc', 'doc', '{"kind":"user","id":"alice"}')`},
		{"ask the six questions", `
			insert into asks (issue_key, author, question)
			select 'STAT-1', '{"kind":"user","id":"alice"}', 'question ' || n from generate_series(1, 6) n`},
		{"give each ask two current parts", `
			insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
			select k.id, 'b' || p, 'ask/' || k.id || '#b' || p, p - 1, 'paragraph', 'sha', 'excerpt', now(), 1, now()
			from asks k cross join generate_series(1, 2) p`},
	})
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	for _, statement := range []string{
		`alter table graph_nodes set (autovacuum_enabled = false)`,
		`alter table graph_tuples set (autovacuum_enabled = false)`,
		`alter table block_refs set (autovacuum_enabled = false)`,
		`alter table document_blocks set (autovacuum_enabled = false)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	seedInOneTransaction(t, ctx, database.Pool, "blocks", []struct{ what, statement string }{
		{"list the document's blocks", `
			create temporary table stat_blocks on commit drop as
			select a.id as artifact_id, a.ref_key, n, 'b' || n as block_id, a.ref_key || '#b' || n as node_id
			from artifacts a cross join generate_series(1, 20000) n
			where a.issue_key = 'STAT-1'`},
		{"store the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from stat_blocks`},
		{"index the blocks, each row naming its node", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now(), 'block', node_id from stat_blocks`},
		{"state each block's membership of the document", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'in_document', 'artifact', ref_key, now(), '{"kind":"user","id":"alice"}', 0, true from stat_blocks`},
		{"list the blocks' mentions", `
			create temporary table stat_mentions on commit drop as
			select b.artifact_id, b.block_id, b.node_id, 'ask' as to_kind, k.id::text as to_id
			from stat_blocks b join asks k on k.question = 'question 1'
			where b.n <= 3
			union all
			select b.artifact_id, b.block_id, b.node_id, 'ask_block', part.node_id
			from stat_blocks b join asks k on k.question = 'question 2' join ask_blocks part on part.ask_id = k.id and part.block_id = 'b1'
			where b.n in (4, 5)`},
		{"state each mention", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'mentions', to_kind, to_id, now(), '{"kind":"user","id":"alice"}', 0, true from stat_mentions`},
		{"carry each mention", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, to_kind, to_id, 'mentions', 1, 'block', node_id from stat_mentions`},
	})

	var asks []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(id::text order by question) from asks`).Scan(&asks); err != nil {
		t.Fatalf("read the asks: %v", err)
	}
	if len(asks) != 6 {
		t.Fatalf("the seed holds %d asks, want 6", len(asks))
	}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the count and its plans: %v", err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, `set statement_timeout = '`+askCountTimeout+`'`); err != nil {
		t.Fatalf("set the statement timeout: %v", err)
	}

	reader := model.Actor{Kind: "user", ID: "alice"}
	counts, err := BacklinkCounts(ctx, connection, reader, "ask", asks, AskBacklinkExclusions)
	if err != nil {
		t.Fatalf("count the asks' backlinks: %v", err)
	}
	if want := map[string]int{asks[0]: 3, asks[1]: 2}; !maps.Equal(counts, want) {
		t.Fatalf("the asks' counts = %v; want %v: three blocks mention the first ask and two the second's first part", counts, want)
	}

	statement, args, err := backlinkCountStatement(ctx, reader, "ask", asks, AskBacklinkExclusions)
	if err != nil {
		t.Fatalf("build the asks' count: %v", err)
	}
	seen, _ := VisibilityArg(reader).(json.RawMessage)
	address := backlinkAddressShapes(asks)[0]
	types := []string{address.sqlType, "text[]", "jsonb", "text[]"}
	literals := []string{address.literal, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`, textArrayLiteral(AskBacklinkExclusions)}
	for _, mode := range []string{"custom", "generic"} {
		read, plan := planBuffers(t, ctx, connection, connection, mode, "ask_count", statement, types, literals, args...)
		t.Logf("the asks' count under its %s plan reads %.0f buffers", mode, read)
		if read > askCountBuffers[mode] {
			t.Errorf("the asks' count under its %s plan reads %.0f buffers, more than %.0f, for five citing blocks of 20,000:\n%s",
				mode, read, askCountBuffers[mode], explaintest.Outline(t, plan))
		}
	}
}

func TestBacklinkCountsOfTheStoreStayKeyedUnderStaleStatistics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := t.Context()
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	for _, table := range []string{"graph_nodes", "graph_tuples"} {
		if _, err := database.Pool.Exec(ctx, `alter table `+table+` set (autovacuum_enabled = false)`); err != nil {
			t.Fatal(err)
		}
	}
	const few, many = 3, 20000
	seedInOneTransaction(t, ctx, database.Pool, "questions, comments, follows and lenses", []struct{ what, statement string }{
		{"store their nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select item.kind, n::text, item.kind, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, 20000) n cross join (values ('ask'), ('comment'), ('lens')) item (kind)`},
		{"state what each question points at", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select stated.from_kind, n::text, stated.kind, stated.to_kind, stated.name || case when n <= 3 then '-few' else '-many' end,
				now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, 20000) n cross join (values
				('ask', 'anchored_to', 'artifact', 'STAT/doc'), ('ask', 'owned_by', 'artifact', 'STAT/doc'), ('ask', 'followed_by', 'session', 'session')) stated (from_kind, kind, to_kind, name)`},
		{"state what each comment points at", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select stated.from_kind, n::text, stated.kind, stated.to_kind, stated.name || case when n <= 3 then '-few' else '-many' end,
				now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, 20000) n cross join (values
				('comment', 'anchored_to', 'artifact', 'STAT/doc'), ('comment', 'owned_by', 'artifact', 'STAT/doc')) stated (from_kind, kind, to_kind, name)`},
		{"state what each lens points at", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select stated.from_kind, n::text, stated.kind, stated.to_kind, stated.name || case when n <= 3 then '-few' else '-many' end,
				now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, 20000) n cross join (values
				('lens', 'part_of', 'issue', 'STAT'), ('lens', 'changed_by_run', 'interaction', 'run')) stated (from_kind, kind, to_kind, name)`},
	})

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	reader := model.Actor{Kind: "user", ID: "alice"}
	seen, _ := VisibilityArg(reader).(json.RawMessage)
	for _, statistics := range []string{"stale", "fresh"} {
		if statistics == "fresh" {
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
				t.Fatalf("analyze: %v", err)
			}
		}
		for _, target := range []struct {
			kind, id string
			arms     int
		}{
			{graphstore.KindArtifact, "STAT/doc-few", 4}, {graphstore.KindSession, "session-few", 1},
			{graphstore.KindIssue, "STAT-few", 1}, {graphstore.KindInteraction, "run-few", 1},
		} {
			ids := []string{target.id, "nothing-points-at-this"}
			counts, err := BacklinkCounts(ctx, connection, reader, target.kind, ids, nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]int{target.id: few * target.arms}; !maps.Equal(counts, want) {
				t.Fatalf("the %s backlinks are %v, want %v", target.kind, counts, want)
			}
			for _, shape := range backlinkAddressShapes(ids) {
				addressed := ids
				if shape.one {
					addressed = ids[:1]
				}
				statement, args, err := backlinkCountStatement(ctx, reader, target.kind, addressed, nil)
				if err != nil {
					t.Fatal(err)
				}
				types := []string{shape.sqlType, "text[]", "jsonb"}
				literals := []string{shape.literal, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`}
				for _, mode := range []string{"custom", "generic"} {
					name := strings.Join([]string{"few", statistics, target.kind, strings.ReplaceAll(shape.name, " ", "_"), mode}, "_")
					read, plan := planBuffers(t, ctx, connection, connection, mode, name, statement, types, literals, args...)
					t.Logf("%s reads %.0f buffers", name, read)
					if read > askCountBuffers[mode] {
						t.Errorf("%s reads %.0f buffers, more than %.0f, for %d sources of %d:\n%s",
							name, read, askCountBuffers[mode], few, many, explaintest.Outline(t, plan))
					}
				}
			}
		}
	}
}

func seedInOneTransaction(t *testing.T, ctx context.Context, pool *store.Pool, what string, steps []struct{ what, statement string }) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s's transaction: %v", what, err)
	}
	defer tx.Rollback(ctx)
	for _, step := range steps {
		if _, err := tx.Exec(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s: %v", what, err)
	}
}

func planBuffers(
	t *testing.T,
	ctx context.Context,
	connection explaintest.Session,
	db explaintest.Beginner,
	mode, name, statement string,
	types, literals []string,
	args ...any,
) (float64, json.RawMessage) {
	t.Helper()
	var plan json.RawMessage
	if mode == "generic" {
		plan = explaintest.AnalyzedGenericPlan(t, ctx, connection, name, statement, types, literals)
	} else {
		plan = explaintest.AnalyzedPlanUnder(t, ctx, db, statement, nil, args...)
	}
	root := explaintest.Nodes(t, plan)[0]
	return root.SharedHitBlocks + root.SharedReadBlocks, plan
}
