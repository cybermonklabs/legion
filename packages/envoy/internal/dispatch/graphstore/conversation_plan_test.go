package graphstore

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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
		{"store the issues", `
			insert into projects (key, name, default_assignee) values ('SEED', 'Seed', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'SEED-' || i, 'SEED', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U' || i from generate_series(1, ` + issues + `) i`},
		{"store the nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, project_key, state, made_at, made_by, source_event)
			select 'requirement', id, 'requirement', 'project', 'SEED', case when n = ` + requirements + ` then 'gone' else 'settled' end,
			       now(), '{"kind":"user","id":"alice"}'::jsonb, 0 from seed_requirements
			union all
			select 'check', id, 'check', 'project', 'SEED', 'settled', now(), '{"kind":"user","id":"alice"}'::jsonb, 0 from seed_checks`},
		{"state the requirements' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'requirement', id, t.kind, t.to_kind, t.to_id, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
			from seed_requirements cross join lateral (values
				('of_issue', 'issue', issue), ('part_of', 'message', source),
				('text', 'value', 'Requirement ' || n), ('` + AttributePlace + `', 'value', 'U' || n)) t(kind, to_kind, to_id)
			order by id, t.kind`},
		{"state the checks' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'check', id, t.kind, t.to_kind, t.to_id, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
			from seed_checks cross join lateral (values
				('of_issue', 'issue', issue), ('part_of', 'requirement', requirement), ('serves', 'requirement', requirement),
				('text', 'value', 'Check ' || k), ('` + AttributePlace + `', 'value', 'U' || k), ('when', 'value', 'after_merge')) t(kind, to_kind, to_id)
			order by id, t.kind`},
		{"store a constraint of each issue", `
			insert into graph_nodes (kind, id, supertag, visibility, project_key, state, made_at, made_by, source_event)
			select 'constraint', md5('constraint-' || i)::uuid::text, 'constraint', 'project', 'SEED', 'live',
			       now(), '{"kind":"user","id":"alice"}'::jsonb, 0
			from generate_series(1, ` + issues + `) i`},
		{"state the constraints' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'constraint', md5('constraint-' || i)::uuid::text, 'part_of', 'issue', 'SEED-' || i,
			       now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
			from generate_series(1, ` + issues + `) i`},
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
	var probeSource, probeGone, probeRequirement, probeCheck, probeConstraint string
	if err := tx.QueryRow(ctx, `
		select (select source from seed_requirements where issue = $1 limit 1),
		       (select string_agg(id, ',' order by id) from seed_checks where issue = $1 and n = $2),
		       (select id from seed_requirements where issue = $1 and n = 1),
		       (select id from seed_checks where issue = $1 and n = 1 and k = 1),
		       md5('constraint-' || substr($1, length('SEED-') + 1))::uuid::text
	`, conversationPlanProbe, conversationPlanRequirements).Scan(&probeSource, &probeGone, &probeRequirement, &probeCheck, &probeConstraint); err != nil {
		t.Fatalf("read the probe issue's nodes: %v", err)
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

	siblings, err := Siblings(ctx, database.Pool, KindComment, probeSource)
	if err != nil {
		t.Fatalf("read the nodes under the probe's source: %v", err)
	}
	var places []string
	for _, sibling := range siblings {
		places = append(places, sibling.Place)
	}
	slices.Sort(places)
	if got, want := strings.Join(places, ","), "U1,U2,U3,U4,U5"; got != want {
		t.Fatalf("the places under the probe's source are %s, want %s", got, want)
	}
	keys := []any{[]string{KindRequirement, KindCheck}, []string{probeRequirement, probeCheck}}
	rows, err := database.Pool.Query(ctx, conversationStrandedSQL, keys...)
	if err != nil {
		t.Fatal(err)
	}
	var stranded []string
	var strandedIssue, strandedCheck string
	if _, err := pgx.ForEachRow(rows, []any{&strandedIssue, &strandedCheck}, func() error {
		stranded = append(stranded, strandedCheck)
		return nil
	}); err != nil {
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
	link := func(kind, id, tuple, toKind, toID string) []any {
		return []any{[]string{kind}, []string{id}, []string{tuple}, []string{toKind}, []string{toID}, []string{""}}
	}
	unheld := "00000000-0000-4000-8000-000000000001"
	beneath := func(kind, id string) explaintest.Statement {
		return explaintest.Statement{SQL: nodesBeneathStatement, Args: []any{kind, id, StateGone}}
	}
	links := func(args []any) explaintest.Statement {
		return explaintest.Statement{SQL: conversationLinksSQL, Args: args}
	}
	checkKey := []any{KindCheck, probeCheck}
	for _, read := range []struct {
		name      string
		statement explaintest.Statement
		blinds    []string
		nested    bool
	}{
		{"siblingsSQL", explaintest.Statement{SQL: siblingsSQL, Args: []any{KindComment, probeSource}}, []string{"t.to_id = $2::text"}, false},
		{"conversationStrandedSQL", explaintest.Statement{SQL: conversationStrandedSQL, Args: keys}, []string{"n.from_id = written.id", "o.to_id = issue.key"}, false},
		{"checksUnservedSQL", explaintest.Statement{SQL: checksUnservedSQL, Args: []any{[]string{probeCheck}}}, []string{"t.from_id = key.id", "s.from_id = key.id"}, false},
		{"NodeRevisionSQL", explaintest.Statement{SQL: `select ` + NodeRevisionSQL("$1::text", "$2::text"), Args: checkKey}, []string{"revision.from_id = $2::text"}, false},
		{"CurrentValuesSQL", explaintest.Statement{SQL: CurrentValuesSQL, Args: checkKey}, []string{"t.from_id = $2"}, false},
		{"NewestWritersSQL", explaintest.Statement{SQL: NewestWritersSQL, Args: []any{KindCheck, probeCheck, []string{AttributeText, TupleServes}}}, []string{"t.from_id = $2"}, false},
		{"conversationHeldSQL", explaintest.Statement{SQL: conversationHeldSQL, Args: keys}, []string{"o.from_id = key.id", "s.from_id = key.id"}, false},
		{"conversationShapeSQL", explaintest.Statement{SQL: conversationShapeSQL, Args: keys}, []string{"t.from_id = key.id"}, false},
		{"conversationLinksSQL of a part_of to an ask", links(link(KindRequirement, probeRequirement, TuplePartOf, KindAsk, unheld)), []string{"o.from_id = linked.id"}, false},
		{"conversationLinksSQL of a part_of to a comment", links(link(KindRequirement, probeRequirement, TuplePartOf, KindComment, unheld)), []string{"o.from_id = linked.id"}, false},
		{"conversationLinksSQL of a part_of to a message", links(link(KindRequirement, probeRequirement, TuplePartOf, KindMessage, probeSource)), []string{"o.from_id = linked.id"}, false},
		{"conversationRestoredSQL", explaintest.Statement{SQL: conversationRestoredSQL, Args: keys}, []string{"t.from_id = key.id", "o.from_id = linked.id"}, false},
		{"conversationLinksSQL of a part_of to a constraint", links(link(KindRequirement, probeRequirement, TuplePartOf, KindConstraint, probeConstraint)), []string{"p.from_id = k.id", "p.to_id = issue.key"}, false},
		{"conversationLinksSQL of a check's part_of to a requirement", links(link(KindCheck, probeCheck, TuplePartOf, KindRequirement, probeRequirement)), []string{"o.from_id = q.id", "o.to_id = issue.key"}, false},
		{"conversationLinksSQL of a serves", links(link(KindCheck, probeCheck, TupleServes, KindRequirement, probeRequirement)), []string{"o.from_id = q.id", "o.to_id = issue.key"}, false},
		{"nodesBeneath a requirement, as WriteState writes it gone, joined by nested loops", beneath(KindRequirement, probeRequirement), []string{"t.to_id = walked.node_id"}, true},
		{"nodesBeneath the requirements' source, as WriteState writes it gone, joined by nested loops", beneath(KindMessage, probeSource), []string{"t.to_id = walked.node_id"}, true},
	} {
		control := explaintest.Statement{SQL: read.statement.SQL, Args: read.statement.Args}
		for _, blind := range read.blinds {
			if !strings.Contains(control.SQL, blind) {
				t.Fatalf("%s holds no %q for the control to rewrite", read.name, blind)
			}
			column, key, _ := strings.Cut(blind, " = ")
			control.SQL = strings.ReplaceAll(control.SQL, blind, column+" || '' = "+key)
		}
		explain := func(statement explaintest.Statement, mode, format string) []byte {
			if read.nested {
				return explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, format)
			}
			return explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, format)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := json.RawMessage(explain(read.statement, mode, "json"))
			t.Logf("%s under %s:\n%s", read.name, mode, explain(read.statement, mode, "text"))
			check(t, read.name, mode, plan)
			controlPlan := json.RawMessage(explain(control, mode, "json"))
			explaintest.RequireControlFails(t, read.name+" with "+strings.Join(read.blinds, " and ")+" read through an expression, under "+mode,
				"the control", "a read through the tuple indexes from one that reads the whole log",
				controlPlan, func(tb testing.TB) { check(tb, read.name+"'s control", mode, controlPlan) })
		}
	}
}
