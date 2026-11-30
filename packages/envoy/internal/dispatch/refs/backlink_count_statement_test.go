package refs

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// todaysStatement is ctx reading every count with the statement the count sent before its arms
// read each link once (refstest.TodaysBacklinkCountSQL): the oracle the count's statement is held
// to.
func todaysStatement(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	return WithCountStatement(ctx, func(_ string, toKind string, excludeKinds []string, one bool) string {
		today, ok := refstest.TodaysBacklinkCountSQL(toKind, excludeKinds, one)
		if !ok {
			t.Fatalf("no statement of today's for a %s count excluding %v", toKind, excludeKinds)
		}
		return today
	})
}

// blockTuplesTwice is ctx reading every count with this build's statement, its block-tuples arm
// read twice (refstest.WithBlockTupleArmTwice): the control a comparison with the oracle must fail
// on, which it can only where the seed fills that arm.
func blockTuplesTwice(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	return WithCountStatement(ctx, func(statement string, toKind string, _ []string, _ bool) string {
		twice, ok := refstest.WithBlockTupleArmTwice(statement)
		if !ok {
			t.Fatalf("the %s count's statement holds no one block-tuples arm to read twice", toKind)
		}
		return twice
	})
}

// The count answers what today's statement answers. Over a seed that fills every arm, the store's
// tuples among them - stated once, stated twice, retracted, retracted and stated again, carried by
// no block_refs row, from a block that is gone and from one only its author sees - and for a
// person who sees that block and a person who does not, the issue's count and each of its open
// asks' counts, over one address and over all of them, are today's. Today's statement itself
// counts the issue differently for the two readers, so the readers do see different sources. The
// control, this build's statement with its block-tuples arm read twice, must answer otherwise
// for the issue and for the cited ask, or the seed would not tell a count that reads that arm
// once from one that reads it wrong.
func TestBacklinkCountEqualsTodaysStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	seed := refstest.WriteLinkSeed(t, tx, refstest.WriteLinkSeedIssues(t, tx, "SEED"))
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	cited, citing := seed.Asks[0], seed.Asks[1]
	todaysIssueCounts := map[string]int{}
	today, twice := todaysStatement(t, ctx), blockTuplesTwice(t, ctx)
	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, count := range []struct {
			kind     string
			ids      []string
			excluded []string
		}{
			{kind: "issue", ids: []string{seed.Issue}},
			{kind: "ask", ids: []string{cited, citing}, excluded: AskBacklinkExclusions},
			{kind: "ask", ids: []string{cited}, excluded: AskBacklinkExclusions},
			{kind: "ask", ids: []string{citing}, excluded: AskBacklinkExclusions},
		} {
			subject := fmt.Sprintf("%s's count of %s %v", reader.ID, count.kind, count.ids)
			counted := func(ctx context.Context) map[string]int {
				t.Helper()
				counts, err := BacklinkCounts(ctx, database.Pool, reader, count.kind, count.ids, count.excluded)
				if err != nil {
					t.Fatalf("%s: %v", subject, err)
				}
				return counts
			}
			got, oracle, control := counted(ctx), counted(today), counted(twice)
			if !maps.Equal(got, oracle) {
				t.Errorf("%s = %v; today's statement counts %v", subject, got, oracle)
			}
			if count.kind == "issue" {
				todaysIssueCounts[reader.ID] = oracle[seed.Issue]
			}
			if count.ids[0] != citing && maps.Equal(control, oracle) {
				t.Errorf("%s with the block-tuples arm read twice = %v, today's count, so the seed fills no block-tuples arm the comparison can tell", subject, control)
			}
		}
	}
	if todaysIssueCounts[seed.Author.ID] == todaysIssueCounts[seed.Reader.ID] {
		t.Errorf("today's statement counts the issue %d for its author and for the other reader alike, so the seed shows no source one of them may not see",
			todaysIssueCounts[seed.Author.ID])
	}
	t.Logf("today's statement counts the issue %d for its author and %d for the other reader",
		todaysIssueCounts[seed.Author.ID], todaysIssueCounts[seed.Reader.ID])
}

// issueCountBuffers is, for each plan, the most shared buffers the issue's count may read on
// TestIssueBacklinkCountReadsInProportionToItsSources's seed: 3,000 block mentions and 2,500
// document mentions the blocks hold. Measured on that seed in a Job of the builds namespace
// (Postgres 18.7) on 2026-11-30, under the custom plan and the generic one: this statement read
// 12,468 and 28,789 buffers; the same with the mentions' visibility test run before the rows a
// block holds are left out, 24,958 and 41,285; with today's block-tuples arm, 1,188,316 and
// 1,207,566; today's statement, 1,200,822 and 1,220,090. Each bound stands between this
// statement's read and the nearest of the others. The seed's tables are smaller than ANALYZE's
// sample, so their statistics, the plans and the buffers they read are the same on every run.
var issueCountBuffers = map[string]float64{"custom": 18_000, "generic": 35_000}

// The issue's count reads buffers in proportion to the sources it counts, not to their square nor
// to every tuple's history. The seed is one issue cited by 3,000 blocks of 2,500 documents, each
// block's mention stated twice in the store and carried by its block_refs row, and by each of the
// 2,500 documents' own mentions, which the blocks hold; beside it, 10,000 other issues cited twice
// each, so the planner's statistics read a cited issue as the few rows production's do. The count
// answers 3,000, and `EXPLAIN (ANALYZE, BUFFERS)` of it reads at most issueCountBuffers under a
// custom plan and under a generic one. Today's statement, which tested each tuple for being its
// relation's newest by sorting that relation's history, and ran the visibility test of each held
// mention before dropping it, reads more than the bound under each: that is the control the bound
// must fail, and the case that fails on main.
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
	today, ok := refstest.TodaysBacklinkCountSQL("issue", nil, true)
	if !ok {
		t.Fatal("no statement of today's for an issue's count")
	}
	seen, _ := args[2].([]byte)
	types := []string{"text", "text[]", "jsonb"}
	literals := []string{`'COST-1'::text`, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	// buffers is what text, run under mode's plan, reads in shared buffers, hit and read, with
	// the plan's outline for a failure to print.
	buffers := func(mode, name, text string) (float64, string) {
		t.Helper()
		var plan []byte
		if mode == "generic" {
			plan = explaintest.AnalyzedGenericPlan(t, ctx, connection, name, text, types, literals)
		} else {
			plan = explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text, nil, args...)
		}
		root := explaintest.Nodes(t, plan)[0]
		return root.SharedHitBlocks + root.SharedReadBlocks, explaintest.Outline(t, plan)
	}
	for _, mode := range []string{"custom", "generic"} {
		read, outline := buffers(mode, "issue_count", statement)
		was, wasOutline := buffers(mode, "issue_count_today", today)
		t.Logf("the issue's count under its %s plan reads %.0f buffers; today's statement reads %.0f", mode, read, was)
		if read > issueCountBuffers[mode] {
			t.Errorf("the issue's count under its %s plan reads %.0f buffers, more than %.0f, for 3,000 counted sources:\n%s",
				mode, read, issueCountBuffers[mode], outline)
		}
		if was <= issueCountBuffers[mode] {
			t.Errorf("today's statement under its %s plan reads %.0f buffers, within the bound of %.0f, so the bound cannot tell it from this one:\n%s",
				mode, was, issueCountBuffers[mode], wasOutline)
		}
	}
}
