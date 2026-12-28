package graphstore

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	conversationPlanIssues       = 120
	conversationPlanRequirements = 5
	conversationPlanChecks       = 10
	conversationPlanProbe        = "SEED-7"
)

func seedConversationPlan(t *testing.T, ctx context.Context, exec func(string) error) {
	t.Helper()
	issues, requirements, checks := strconv.Itoa(conversationPlanIssues), strconv.Itoa(conversationPlanRequirements), strconv.Itoa(conversationPlanChecks)
	for _, step := range []struct{ what, statement string }{
		{"list the requirements", `
			create temporary table seed_requirements on commit drop as
			select 'SEED-' || i as issue, md5('message-' || i)::uuid::text as source, md5('requirement-' || i || '-' || n)::uuid::text as id, n
			from generate_series(1, ` + issues + `) i cross join generate_series(1, ` + requirements + `) n`},
		{"list the checks", `
			create temporary table seed_checks on commit drop as
			select r.issue, r.id as requirement, md5('check-' || r.issue || '-' || r.n || '-' || k)::uuid::text as id, r.n, k
			from seed_requirements r cross join generate_series(1, ` + checks + `/` + requirements + `) k`},
		{"store the nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'requirement', id, 'requirement', 'project', case when n = ` + requirements + ` then 'gone' else 'settled' end,
			       now(), '{"kind":"user","id":"alice"}'::jsonb, 0 from seed_requirements
			union all
			select 'check', id, 'check', 'project', 'settled', now(), '{"kind":"user","id":"alice"}'::jsonb, 0 from seed_checks`},
		{"state the requirements' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'requirement', id, t.kind, t.to_kind, t.to_id, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
			from seed_requirements cross join lateral (values
				('of_issue', 'issue', issue), ('part_of', 'message', source),
				('text', 'value', 'Requirement ' || n), ('rank', 'value', 'U' || n)) t(kind, to_kind, to_id)
			order by id, t.kind`},
		{"state the checks' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'check', id, t.kind, t.to_kind, t.to_id, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
			from seed_checks cross join lateral (values
				('of_issue', 'issue', issue), ('part_of', 'requirement', requirement), ('serves', 'requirement', requirement),
				('text', 'value', 'Check ' || k), ('rank', 'value', 'U' || k), ('when', 'value', 'after_merge')) t(kind, to_kind, to_id)
			order by id, t.kind`},
	} {
		if err := exec(step.statement); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheConversationReadsRunThroughTheTupleIndexes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	seedConversationPlan(t, ctx, func(statement string) error {
		_, err := tx.Exec(ctx, statement)
		return err
	})
	var probeSource, probeGone string
	if err := tx.QueryRow(ctx, `
		select (select source from seed_requirements where issue = $1 limit 1),
		       (select string_agg(id, ',' order by id) from seed_checks where issue = $1 and n = $2)
	`, conversationPlanProbe, conversationPlanRequirements).Scan(&probeSource, &probeGone); err != nil {
		t.Fatalf("read the probe issue's source and stranded checks: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze graph_tuples, graph_nodes`); err != nil {
		t.Fatalf("analyze the seed: %v", err)
	}
	var tuples int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&tuples); err != nil {
		t.Fatal(err)
	}
	if tuples < planSeedFloor {
		t.Fatalf("the seed holds %d tuples, fewer than the %d the plans were measured at", tuples, planSeedFloor)
	}

	var highest string
	if err := database.Pool.QueryRow(ctx, SiblingRankSQL, conversationPlanProbe, KindMessage, probeSource).Scan(&highest); err != nil {
		t.Fatalf("read the highest rank under the probe's source: %v", err)
	}
	if want := "U" + strconv.Itoa(conversationPlanRequirements); highest != want {
		t.Fatalf("the highest rank under the probe's source is %q, want %q", highest, want)
	}
	stranded, err := ChecksServingNothing(ctx, database.Pool, conversationPlanProbe)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stranded, ","); got != probeGone {
		t.Fatalf("the probe issue's checks serving nothing are %q, want %q", got, probeGone)
	}

	check := func(tb testing.TB, name, mode string, plan json.RawMessage) {
		tb.Helper()
		for _, relation := range []string{"graph_tuples", "graph_nodes"} {
			if explaintest.SeqScansRelation(t, plan, relation) {
				tb.Errorf("under %s, %s scans %s sequentially", mode, name, relation)
			}
			if astray := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(astray) > 0 {
				tb.Errorf("under %s, %s reads %s with no index condition: %v", mode, name, relation, astray)
			}
		}
		keyed := 0
		for _, scan := range explaintest.IndexScans(t, plan) {
			if !strings.HasPrefix(scan.Index, "graph_tuples") {
				continue
			}
			if !strings.Contains(scan.Cond, "to_id =") && !strings.Contains(scan.Cond, "from_id =") {
				tb.Errorf("under %s, %s reads %s keyed on neither a node's id nor its far end: %s", mode, name, scan.Index, scan.Cond)
			}
			keyed++
		}
		if keyed == 0 {
			tb.Errorf("under %s, %s holds no scan of a tuple index, so the test judges none", mode, name)
		}
	}
	for _, read := range []struct {
		name      string
		statement explaintest.Statement
		blind     string
	}{
		{"SiblingRankSQL", explaintest.Statement{SQL: SiblingRankSQL, Args: []any{conversationPlanProbe, KindMessage, probeSource}}, "o.to_id = $1"},
		{"ChecksServingNothing", explaintest.Statement{SQL: checksServingNothingSQL, Args: []any{conversationPlanProbe}}, "o.to_id = $1"},
	} {
		if !strings.Contains(read.statement.SQL, read.blind) {
			t.Fatalf("%s holds no %q for the control to rewrite", read.name, read.blind)
		}
		control := explaintest.Statement{SQL: strings.Replace(read.statement.SQL, read.blind, "o.to_id || '' = $1", 1), Args: read.statement.Args}
		for _, mode := range explaintest.PlanCacheModes {
			plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, database.Pool, read.statement, mode, "json"))
			t.Logf("%s under %s:\n%s", read.name, mode, explaintest.ExplainBuffered(t, ctx, database.Pool, read.statement, mode, "text"))
			check(t, read.name, mode, plan)
			controlPlan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json"))
			explaintest.RequireControlFails(t, read.name+" finding the issue's nodes by an expression of to_id, under "+mode,
				"the control", "a read of the issue's nodes through the tuple indexes from one that reads the whole log",
				controlPlan, func(tb testing.TB) { check(tb, read.name+"'s control", mode, controlPlan) })
		}
	}
}
