package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// plansBaseCommit is the commit of cybermonklabs/legion baseIssuesPlansStatement and
// baseIssuesPlans were copied from: main at fa1a7917.
const plansBaseCommit = "fa1a7917"

// baseIssuesPlansStatement is IssuesPlans' statement at fa1a7917 of cybermonklabs/legion
// (workflowstore/read.go), as it was sent, with the constants and PlanTuplesOf's term written in,
// frozen verbatim but for its tables: it reads graph_tuples and graph_nodes where it read
// workflow_tuples and workflow_nodes, the store the move of dispatch://INFRA-1098's R32 keeps the
// plans in. It is the oracle a rewrite of the read answers the same versions and counts as. It
// answers one row for each `tasks` value tuple of each plan node of the issues, with the `version`
// tuples of the same moment, or one row from the node itself where it holds no `tasks` tuple, and
// counts the issue's plan tuples on every row.
const baseIssuesPlansStatement = `
		select t.to_id, n.id,
			n.attributes || coalesce(jsonb_build_object('tasks', v.to_id::jsonb), '{}'::jsonb)
				|| coalesce(jsonb_build_object('version', w.to_id::bigint), '{}'::jsonb),
			coalesce(v.at, n.made_at), (select count(*)
		from graph_tuples part, lateral (select 1 from graph_tuples v
			where v.from_kind = part.from_kind and v.from_id = part.from_id and v.to_kind = 'value'
			union all
			select 1 from graph_tuples r
			where r.from_kind = part.from_kind and r.from_id = part.from_id and r.to_kind <> 'value') tuples
		where part.to_kind = 'issue' and part.to_id = t.to_id and part.kind = 'part_of'
			and part.from_kind = 'plan' and part.asserted)
		from graph_tuples t join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join graph_tuples v on v.from_kind = n.kind and v.from_id = n.id and v.kind = 'tasks'
			and v.to_kind = 'value' and v.asserted
		left join graph_tuples w on w.from_kind = n.kind and w.from_id = n.id and w.kind = 'version'
			and w.to_kind = 'value' and w.asserted and w.at = v.at
		where t.to_kind = 'issue' and t.to_id = any($1) and t.kind = 'part_of'
			and t.from_kind = 'plan' and t.asserted
	`

// baseIssuesPlans is IssuesPlans at fa1a7917 of cybermonklabs/legion, its statement
// (baseIssuesPlansStatement) and its loop both frozen: each row is one version of its node's plan
// at its moment, the issue's count is the one its rows carry, and each issue's versions are sorted
// oldest first in MadePlan.compare's order, which leaves two versions of one node at one moment in
// either order.
func baseIssuesPlans(ctx context.Context, q store.Queryer, keys []string) (map[string]IssuePlans, error) {
	rows, err := q.Query(ctx, baseIssuesPlansStatement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	plans := map[string]IssuePlans{}
	for rows.Next() {
		var issue, id string
		var attributes []byte
		var made time.Time
		var tuples int64
		if err := rows.Scan(&issue, &id, &attributes, &made, &tuples); err != nil {
			return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
		}
		plan, err := planFrom(id, attributes)
		if err != nil {
			return nil, err
		}
		held := plans[issue]
		held.Versions = append(held.Versions, MadePlan{Plan: plan, Made: made.UTC()})
		held.Tuples = tuples
		plans[issue] = held
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	for _, held := range plans {
		slices.SortFunc(held.Versions, MadePlan.compare)
	}
	return plans, nil
}

// versionGroup is the versions of one place in compare's order: of one generation, one moment and
// one plan id, each written whole (its plan and its moment) and sorted, since compare leaves the
// order of versions at one place open.
type versionGroup struct {
	place    string
	versions []string
}

// versionGroups is versions, already in compare's order, as the run of groups of one place each
// (versionGroup), so two reads compare in order between places and as sets within one.
func versionGroups(t *testing.T, versions []MadePlan) []versionGroup {
	t.Helper()
	var groups []versionGroup
	for index, version := range versions {
		text, err := json.Marshal(struct {
			Plan Plan
			Made string
		}{version.Plan, version.Made.UTC().Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatalf("write version %d of plan %s: %v", index, version.Plan.ID, err)
		}
		if index == 0 || versions[index-1].compare(version) != 0 {
			groups = append(groups, versionGroup{
				place: fmt.Sprintf("generation %d made %s plan %s", version.Plan.Generation,
					version.Made.UTC().Format(time.RFC3339Nano), version.Plan.ID),
			})
		}
		last := &groups[len(groups)-1]
		last.versions = append(last.versions, string(text))
	}
	for index := range groups {
		slices.Sort(groups[index].versions)
	}
	return groups
}

// groupsText is groups one place a line, each with its versions, for a failure to print whole.
func groupsText(groups []versionGroup) string {
	lines := make([]string, 0, len(groups))
	for _, group := range groups {
		lines = append(lines, group.place+": "+strings.Join(group.versions, " | "))
	}
	return strings.Join(lines, "\n    ")
}

// TestIssuesPlansAnswersTheBasesVersionsAndCounts (R2, the same facts): IssuesPlans answers, issue
// by issue, the versions and the count of plan tuples the base's read (baseIssuesPlans, fa1a7917)
// answers: each version's plan and moment in order, two versions of one node at one moment as a
// set, and Tuples, which also equals PlanTuplesOf read alone for the issue. LEG-1 holds two plan
// nodes of two generations written as the daemon writes them, the first of four versions and the
// second of two, to which the log adds a `tasks` tuple with no `version` tuple at its moment, two
// `version` tuples at one moment beside one `tasks` tuple, a `version` tuple with no `tasks` tuple
// at its moment and a `reports` relation, and a third node, of a third generation, that holds no
// `tasks` tuple at all; LEG-1's run of a step stands beside its plans. LEG-2 holds one default plan,
// LEG-3, which the read asks about, holds none, and LEG-4, which it does not ask about, holds one.
func TestIssuesPlansAnswersTheBasesVersionsAndCounts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	who, err := json.Marshal(daemon)
	if err != nil {
		t.Fatalf("write the daemon's actor: %v", err)
	}
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	tuple := func(plan, kind, toKind, toID string, at time.Time) {
		t.Helper()
		exec("append a "+kind+" tuple of plan "+plan, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, true)
		`, KindPlan, plan, kind, toKind, toID, at, string(who), NoEvent)
	}
	tasks := func(steps ...string) string {
		text, err := json.Marshal([]PlanTask{{ID: "a", Steps: steps}})
		if err != nil {
			t.Fatalf("write the tasks %v: %v", steps, err)
		}
		return string(text)
	}

	// LEG-1's first run: one node, four versions of the owner's document.
	first, document := uuid.NewString(), uuid.NewString()
	for version, steps := range [][]string{
		{"implementer"},
		{"implementer", "tester"},
		{"implementer", "tester", "reviewer"},
		{"implementer", "reviewer", "tester"},
	} {
		putPlan(t, pool, PlanWrite{ID: first, Issue: "LEG-1", Project: new("LEG"), Generation: new(int64(1)), Source: new(PlanSourceOwner),
			Document: PlanDocument{ArtifactID: document, Version: version + 1},
			Tasks:    []PlanTask{{ID: "a", Steps: steps}}}, minute(10*(version+1)))
	}
	// LEG-1's second run: a default plan, then the owner's version 1, then what the log adds.
	second := uuid.NewString()
	putPlan(t, pool, defaultPlan(second, "LEG-1", 2), minute(50))
	putPlan(t, pool, PlanWrite{ID: second, Issue: "LEG-1", Project: new("LEG"), Generation: new(int64(2)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: document, Version: 1},
		Tasks:    []PlanTask{{ID: "a", Steps: []string{"planner", "implementer"}}}}, minute(60))
	tuple(second, AttributeTasks, KindValue, tasks("implementer", "reviewer"), minute(70))
	tuple(second, AttributeTasks, KindValue, tasks("implementer", "tester", "reviewer"), minute(80))
	tuple(second, AttributeVersion, KindValue, "2", minute(80))
	tuple(second, AttributeVersion, KindValue, "3", minute(80))
	tuple(second, AttributeVersion, KindValue, "4", minute(90))
	tuple(second, RelationReports, KindHandoff, uuid.NewString(), minute(95))
	// LEG-1's third run: a node with no `tasks` tuple.
	third := uuid.NewString()
	exec("make LEG-1's third plan", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $1, $3, $4, $5::jsonb, $6, $7::jsonb, $8)
	`, KindPlan, third, VisibilityProject, StateLive, `{"issue":"LEG-1","generation":3,"source":"default"}`,
		minute(100), string(who), NoEvent)
	tuple(third, AttributeIssue, KindValue, "LEG-1", minute(100))
	tuple(third, AttributeGeneration, KindValue, "3", minute(100))
	tuple(third, AttributeSource, KindValue, PlanSourceDefault, minute(100))
	tuple(third, RelationPartOf, KindIssue, "LEG-1", minute(100))
	put(t, pool, startOf(implementer(uuid.NewString()), minute(15)), minute(15))
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-2", 1), minute(5))
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-4", 1), minute(6))

	keys := []string{"LEG-1", "LEG-2", "LEG-3"}
	want, err := baseIssuesPlans(ctx, pool, keys)
	if err != nil {
		t.Fatalf("the base's read (%s): %v", plansBaseCommit, err)
	}
	// The base's answer holds each case the fixture states, so the comparison covers each of them:
	// LEG-1's four versions of its first node, its second node's default, its owner's version 1,
	// the `tasks` tuple with no version, the two versions at one moment and its third node, and
	// LEG-2's one plan.
	leg1 := versionGroups(t, want["LEG-1"].Versions)
	if len(want) != 2 || len(want["LEG-1"].Versions) != 10 || len(leg1) != 9 || len(want["LEG-2"].Versions) != 1 {
		t.Fatalf("the base's read (%s) answers %d issues, %d versions of LEG-1 in %d places and %d of LEG-2, and the fixture states 2 issues, 10 versions of LEG-1 in 9 places (two at one) and 1 of LEG-2:\n    %s",
			plansBaseCommit, len(want), len(want["LEG-1"].Versions), len(leg1), len(want["LEG-2"].Versions), groupsText(leg1))
	}

	got, err := IssuesPlans(ctx, pool, keys)
	if err != nil {
		t.Fatalf("IssuesPlans: %v", err)
	}
	if gotKeys, wantKeys := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(gotKeys, wantKeys) {
		t.Errorf("IssuesPlans answers the issues %v, and the base's read (%s) answers %v", gotKeys, plansBaseCommit, wantKeys)
	}
	for _, key := range keys {
		gotGroups, wantGroups := versionGroups(t, got[key].Versions), versionGroups(t, want[key].Versions)
		if gotText, wantText := groupsText(gotGroups), groupsText(wantGroups); gotText != wantText {
			t.Errorf("IssuesPlans answers %s's versions\n    %s\nand the base's read (%s) answers\n    %s", key, gotText, plansBaseCommit, wantText)
		}
		var alone int64
		if err := pool.QueryRow(ctx, `select `+PlanTuplesOf("$1::text"), key).Scan(&alone); err != nil {
			t.Fatalf("count %s's plan tuples alone: %v", key, err)
		}
		if got[key].Tuples != want[key].Tuples || got[key].Tuples != alone {
			t.Errorf("IssuesPlans counts %d tuples of %s's plans, the base's read (%s) %d and PlanTuplesOf read alone %d",
				got[key].Tuples, key, plansBaseCommit, want[key].Tuples, alone)
		}
	}
	t.Logf("both reads answer LEG-1's %d versions in %d places with %d plan tuples:\n    %s",
		len(got["LEG-1"].Versions), len(leg1), got["LEG-1"].Tuples, groupsText(versionGroups(t, got["LEG-1"].Versions)))
}
