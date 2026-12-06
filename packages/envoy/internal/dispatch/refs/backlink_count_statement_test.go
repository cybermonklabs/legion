package refs

import (
	"context"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// issueCountBuffers is, for each plan, the most shared buffers the issue's count may read on
// TestIssueBacklinkCountReadsInProportionToItsSources's seed: 3,000 block mentions and 2,500
// document mentions the blocks hold. Measured on that seed in two Jobs of the builds namespace
// (Postgres 18.7), under the custom plan and the generic one: this statement read 12,468 buffers
// in both runs and 28,789 and 31,283; the same with the mentions' visibility test run before the
// rows a block holds are left out, 24,958 to 24,962 and 41,285; with the block-tuples arm of
// main's statement at 16d6d3e2, 1,188,316 to 1,188,336 and 1,207,566 to 1,207,578; main's
// statement at 16d6d3e2, about 1,200,820 and 1,220,000. Each bound stands between this
// statement's read and the nearest of the others.
var issueCountBuffers = map[string]float64{"custom": 18_000, "generic": 35_000}

// The issue's count reads buffers in proportion to the sources it counts, not to their square nor
// to every tuple's history. The seed is one issue cited by 3,000 blocks of 2,500 documents, each
// block's mention stated twice in the store and carried by its block_refs row, and by each of the
// 2,500 documents' own mentions, which the blocks hold; beside it, 10,000 other issues cited twice
// each, so the planner's statistics read a cited issue as the few rows production's do. The count
// answers 3,000, and `EXPLAIN (ANALYZE, BUFFERS)` of it reads at most issueCountBuffers under a
// custom plan and under a generic one. Main's statement at 16d6d3e2, which tests each tuple for
// being its relation's newest by sorting that relation's history, and runs the visibility test of
// each held mention before dropping it, reads more than the bound under each: that is the control
// the bound must fail.
func TestIssueBacklinkCountReadsInProportionToItsSources(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('COST', 'COST', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('COST-1', 'COST', 1, 'Cited', '{"kind":"user","id":"alice"}', 'U'),
			       ('COST-2', 'COST', 2, 'Citing', '{"kind":"user","id":"alice"}', 'U')`},
		{"create the citing documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'COST-2', 'COST', 'doc-' || n, 'doc-' || n, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 2500) n`},
		// One block for each document and a second for 500 of them: 3,000 blocks.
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
		// The other issues, each cited twice, in each relation the count reads.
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
	} {
		if _, err := tx.Exec(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze graph_tuples, block_refs, refs, graph_nodes, document_blocks, artifacts`); err != nil {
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
	seen, _ := VisibilityArg(reader).([]byte)
	// The second of backlinkAddressShapes is the one address, which the statement binds as itself.
	address := backlinkAddressShapes([]string{"COST-1"})[1]
	types := []string{address.sqlType, "text[]", "jsonb"}
	literals := []string{address.literal, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	// buffers is what text, run under mode's plan, reads in shared buffers, hit and read, with
	// the plan, whose outline a failure prints.
	buffers := func(mode, name, text string) (float64, []byte) {
		t.Helper()
		var plan []byte
		if mode == "generic" {
			plan = explaintest.AnalyzedGenericPlan(t, ctx, connection, name, text, types, literals)
		} else {
			plan = explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text, nil, args...)
		}
		root := explaintest.Nodes(t, plan)[0]
		return root.SharedHitBlocks + root.SharedReadBlocks, plan
	}
	for _, mode := range []string{"custom", "generic"} {
		read, plan := buffers(mode, "issue_count", statement)
		atMain, atMainPlan := buffers(mode, "issue_count_main", mainStatement)
		t.Logf("the issue's count under its %s plan reads %.0f buffers; main's statement at 16d6d3e2 reads %.0f", mode, read, atMain)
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

// liveLookupAlias is an alias a plan gives the graph_nodes read liveVisibleNode writes: Postgres
// names its first use in a statement live and each further use live_1, live_2 and on.
var liveLookupAlias = regexp.MustCompile(`^live(?:_[1-9][0-9]*)?$`)

// Each liveness lookup in the ask list's plan, custom and generic, is a subplan that probes a
// tuple's source after the tuple is found, and the plan holds just the block arm's two lookups,
// for the asks and for their parts, so a lookup a new arm adds is checked and counted too.
func TestAskBacklinkCountProbesLivenessAfterFindingTuples(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := t.Context()
	pool := fixture.database.Pool
	ids := viewBacklinkTargets(t, pool, "ask")
	statement, args, err := backlinkCountStatement(ctx, model.Actor{}, "ask", ids, AskBacklinkExclusions)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	custom := customPlan(t, conn, statement, args)
	generic := explaintest.GenericPlan(t, ctx, conn, "ask_count_liveness", statement,
		[]string{"text[]", "text[]", "jsonb", "text[]"},
		[]string{textArrayLiteral(ids), textArrayLiteral(nodeKinds), "null", textArrayLiteral(AskBacklinkExclusions)},
		planSettings...)
	for mode, plan := range map[string][]byte{"custom": custom, "generic": generic} {
		lookups := 0
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "graph_nodes" || !liveLookupAlias.MatchString(node.Alias) {
				continue
			}
			lookups++
			if node.Subplan == "" {
				t.Errorf("%s plan: %s can drive the tuple scan instead of probing its source", mode, node.Alias)
			}
		}
		if lookups != 2 {
			t.Errorf("%s plan has %d liveness lookups, want 2: the block arm's lookup for the asks and its lookup for their parts", mode, lookups)
		}
	}
}
