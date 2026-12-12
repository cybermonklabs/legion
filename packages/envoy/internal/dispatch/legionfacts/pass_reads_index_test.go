package legionfacts

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// workflowInboundIndex is the index the reads of an issue's plans and runs probe an issue's part_of
// tuples through (workflowstore's issueParts, which IssuesPlans, readSteps, NewestPlan and
// issueTuplesOf read by): keyed by the issue, the relation and the near end's kind, so a probe
// reads the part_of tuples of one kind's nodes of the issue alone, where graph_tuples_as_of_in,
// keyed by the issue and the relation alone, reads every part_of tuple into it and filters the
// other kind's out row by row.
const workflowInboundIndex = "graph_tuples_workflow_inbound"

// TestThePlansAndRunsReadsProbeAnIssueThroughTheWorkflowInboundIndex holds the plans and runs reads
// of a pass to the index the bound of TestEachGrowingTableReadOfAPassStaysWithinItsBound assumes:
// on that test's history, after a whole read and `analyze`, the narrow page and the admission page
// are traced, and each statement of the plans read and of the runs read (boundedRead.sends) is
// explained with the arguments it was sent with, under the plan for its values and under the
// generic plan, both with sequential scans off. Every scan of graph_tuples whose index condition
// names to_id - each probe of an issue's part_of tuples - must read through
// graph_tuples_workflow_inbound, and each statement must hold such a probe. No pass sends
// workflowstore's NewestPlan or IssueRunsRevision, the API's reads of one issue's newest plan and
// of its runs' revision, so after the pages each reads each of the first tree's three issues on a
// traced pool, and each statement of graph_tuples it sent is held to the same check under both
// plans.
func TestThePlansAndRunsReadsProbeAnIssueThroughTheWorkflowInboundIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	fixture := legiontest.Seed(t, database.Pool, legiontest.Spec{
		Project: "LEGION", Trees: 2, Now: now, Queued: true, Merged: true, Filings: true, PlannedTree: true, CheckedTree: true,
	})
	run := startConsumer(history{database: database, fixture: fixture, now: now}, testBuild, now)
	root, implemented, open := treeIssue(fixture, 0, 0), treeIssue(fixture, 0, implementedChild), treeIssue(fixture, 0, openChild)
	treeStart := now.Add(-60 * time.Hour)

	// The plans and runs of the bound test's history: the first tree's, and those of LEGION's other
	// issues and of the project OTHER, ten times the pages' and more.
	writeRuns(t, database.Pool, fixture.Project, []plannedRun{
		{issue: implemented, generation: 1, versions: 3, at: treeStart.Add(4 * time.Hour), runs: 2},
		{issue: implemented, generation: 2, at: treeStart.Add(18 * time.Hour)},
		{issue: open, generation: 1, versions: 2, at: treeStart.Add(12 * time.Hour), runs: 1},
		{issue: root, generation: 1, at: treeStart.Add(time.Hour)},
	})
	run.exec(t, "write the project OTHER", `insert into projects (key, name, default_assignee) values ('OTHER', 'OTHER', 'alice')`)
	otherStart := now.Add(-100 * time.Hour)
	for _, other := range []struct {
		project string
		first   int
	}{{fixture.Project, 101}, {"OTHER", 1}} {
		writeOtherIssues(t, run, other.project, other.first, otherIssues, otherStart)
		var planned []plannedRun
		for number := other.first; number < other.first+otherIssues; number += 2 {
			issue := fmt.Sprintf("%s-%d", other.project, number)
			planned = append(planned,
				plannedRun{issue: issue, generation: 1, at: otherStart.Add(time.Duration(number) * time.Minute)},
				plannedRun{issue: issue, generation: 2, versions: 2, at: otherStart.Add(time.Duration(number)*time.Minute + time.Hour), runs: 1})
		}
		writeRuns(t, database.Pool, other.project, planned)
	}
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{
		Blocked: []legion.BlockedIssue{{Issue: open, BlockedBy: []string{implemented}}},
	}, now.Add(-time.Hour))
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of every project changed no row")
	}
	run.exec(t, "analyze the database", `analyze`)

	// The narrow page, an event of the first tree's open child, and the admission page, which moves
	// the open child to the waiting line.
	run.at = run.at.Add(time.Minute)
	run.writeEvent(t, open, "implementer", "comment.created", `{}`, run.at.Add(-40*time.Second))
	narrow := tracePage(t, run, narrowPage)
	run.at = run.at.Add(time.Minute)
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{Waiting: []string{open}}, run.at)
	admission := tracePage(t, run, admissionPage)

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	explain := &explainer{t: t}
	// requireProbes holds each statement of the read name, sent where where says, to the check under
	// each plan.
	requireProbes := func(name, where string, sent []timedStatement) {
		if len(sent) == 0 {
			t.Errorf("%s: %s sent no statement of the read", name, where)
			return
		}
		for _, mode := range planModes {
			for _, statement := range sent {
				plan := explain.explain(mode, database.Pool, connection, statement.SQL, statement.Args)
				var probes []string
				for _, node := range explaintest.Nodes(t, plan) {
					if !strings.HasPrefix(node.Index, "graph_tuples") || !strings.Contains(node.IndexCond, "to_id") {
						continue
					}
					probes = append(probes, node.Index)
					if node.Index != workflowInboundIndex {
						t.Errorf("%s, %s %s: probes an issue's part_of tuples through %s (%s), want %s, which keys them by the near end's kind:\n%s",
							name, where, mode.name, node.Index, node.IndexCond, workflowInboundIndex, explaintest.Outline(t, plan))
					}
				}
				if len(probes) == 0 {
					t.Errorf("%s, %s %s: no scan of graph_tuples probes an issue's part_of tuples by an index condition on to_id:\n%s",
						name, where, mode.name, explaintest.Outline(t, plan))
					continue
				}
				t.Logf("%s, %s %s: probes an issue's part_of tuples through %v", name, where, mode.name, probes)
			}
		}
	}
	reads := boundedReads(database.Pool)
	for _, page := range []tracedPage{narrow, admission} {
		for _, name := range []string{"plans", "runs"} {
			requireProbes(name, page.name, sentRead(page, readNamed(t, reads, name)))
		}
	}

	// NewestPlan and IssueRunsRevision, the API's reads of one issue's newest plan and of its runs'
	// revision, which no pass sends: each reads each of the first tree's three issues on a traced
	// pool, and each statement of graph_tuples it sent is held to the same check.
	tracer := &timedTracer{}
	traced := storetest.Traced(t, database.Pool, tracer, nil)
	for _, read := range []struct {
		name string
		read func(issue string) error
	}{{"NewestPlan", func(issue string) error {
		_, err := workflowstore.NewestPlan(ctx, traced, issue)
		return err
	}}, {"IssueRunsRevision", func(issue string) error {
		_, err := workflowstore.IssueRunsRevision(ctx, traced, issue)
		return err
	}}} {
		for _, issue := range []string{root, implemented, open} {
			before := len(tracer.Statements())
			if err := read.read(issue); err != nil {
				t.Fatalf("%s of %s: %v", read.name, issue, err)
			}
			sent := slices.DeleteFunc(tracer.Statements()[before:], func(statement timedStatement) bool {
				return !strings.Contains(compactSQL(statement.SQL), "graph_tuples")
			})
			requireProbes(read.name, "the read of "+issue, sent)
		}
	}
}
