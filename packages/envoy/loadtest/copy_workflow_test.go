package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestEachReplicaReadsItsOwnWorkflowPlanAndRatedRun(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "WFC", 1)
	const (
		planID   = "126904ab-c3d4-4567-89ab-cdef01234567"
		stepID   = "236904ab-c3d4-4567-89ab-cdef01234567"
		reportID = "346904ab-c3d4-4567-89ab-cdef01234567"
		globalID = "456904ab-c3d4-4567-89ab-cdef01234567"
	)
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'WFC-1' and is_primary`).Scan(&artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into handoffs (id, issue_key, phase, version, body, author)
		values ($1::uuid, 'WFC-1', 'retro', 1, 'Workflow report', '{"kind":"session","id":"legion-daemon:WFC"}')`, reportID); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	actor := model.Actor{Kind: "session", ID: "legion-daemon:WFC"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: planID, Issue: "WFC-1", Project: new("WFC"), Source: new(workflowstore.PlanSourceOwner), Generation: new(int64(1)),
		Document: workflowstore.PlanDocument{ArtifactID: artifactID, Version: 1},
		Tasks:    []workflowstore.PlanTask{{ID: "default", Steps: []string{"tester"}}},
	}, actor, at); err != nil {
		t.Fatal(err)
	}
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: stepID, Issue: "WFC-1", Project: new("WFC"), Task: new("default"), Kind: new(workflowstore.StepKindRetro),
		Place: new(0), Role: new("retro"), Generation: new(int64(1)), Report: new(reportID),
		Rating: &workflowstore.StepRating{Rating: 4, Reason: "Verified dispatch://WFC-1"},
	}, actor, at); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('definition', $1, 'definition', 'project', 'live', '{"name":"deployment-wide"}', now(), '{"kind":"system","id":"catalogue"}', 0)`, globalID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('definition', $1, 'name', 'value', 'deployment-wide', now(), '{"kind":"system","id":"catalogue"}', 0)`, globalID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var sourceTuples, sourceNodes, allSourceTuples int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from workflow_tuples where from_id in ($1, $2)),
		(select count(*) from workflow_nodes), (select count(*) from workflow_tuples)`, planID, stepID).Scan(&sourceTuples, &sourceNodes, &allSourceTuples); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	censusKinds := map[string]bool{}
	for _, count := range rec.Kinds {
		censusKinds[count.Kind] = true
		switch count.Kind {
		case copyKindWorkflowNodes:
			if count.Clone != int64(sourceNodes) || count.Copy != int64(sourceNodes+4) {
				t.Errorf("workflow node census = %+v, want %d source nodes and %d copied nodes", count, sourceNodes, sourceNodes+4)
			}
		case copyKindWorkflowTuples:
			if count.Clone != int64(allSourceTuples) || count.Copy != int64(allSourceTuples+2*sourceTuples) {
				t.Errorf("workflow tuple census = %+v, want %d source and %d copied tuples", count, allSourceTuples, allSourceTuples+2*sourceTuples)
			}
		}
	}
	for _, kind := range []string{copyKindWorkflowNodes, copyKindWorkflowTuples} {
		if !censusKinds[kind] {
			t.Errorf("the copy census has no count for %s", kind)
		}
	}
	idOf := func(id string, replica int) string {
		if replica == 0 {
			return id
		}
		return copyReplicaUUID(id, replica)
	}
	for replica := range 3 {
		key := fmt.Sprintf("WFC-%d", replica+1)
		plan, err := workflowstore.NewestPlan(ctx, database.Pool, key)
		if err != nil {
			t.Fatalf("read replica %d's plan: %v", replica, err)
		}
		if plan == nil || plan.ID != idOf(planID, replica) || plan.Issue != key || plan.Document == nil || plan.Document.ArtifactID != idOf(artifactID, replica) || plan.Document.Version != 1 || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "default" {
			t.Fatalf("replica %d's plan = %+v, want its own node, issue, document and source tasks", replica, plan)
		}
		runs, err := workflowstore.IssuesSteps(ctx, database.Pool, []string{key})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs[key].Steps) != 1 {
			t.Fatalf("replica %d reads %d runs, want its one rated retro", replica, len(runs[key].Steps))
		}
		run := runs[key].Steps[0]
		if run.ID != idOf(stepID, replica) || run.Issue != key || run.Report != idOf(reportID, replica) || run.Rating == nil || run.Rating.Rating != 4 || run.Rating.Reason != "Verified dispatch://"+key {
			t.Errorf("replica %d's run = %+v, want its own issue, report and rating", replica, run)
		}
		var held, matched int
		if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where
			(v.kind <> 'issue' or v.to_id = $3) and
			(v.kind <> 'artifact_id' or v.to_id = $4) and
			(v.kind <> 'report' or v.to_id = $5))
			from workflow_tuples v where v.from_id in ($1, $2)`, idOf(planID, replica), idOf(stepID, replica), key, idOf(artifactID, replica), idOf(reportID, replica)).Scan(&held, &matched); err != nil {
			t.Fatal(err)
		}
		if held != sourceTuples || matched != held {
			t.Errorf("replica %d has %d workflow tuples (%d with its own JSON identifiers), want all %d source tuples remapped", replica, held, matched, sourceTuples)
		}
	}
	var globals, globalTuples int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from workflow_nodes where kind = 'definition'),
		(select count(*) from workflow_tuples where from_kind = 'definition')`).Scan(&globals, &globalTuples); err != nil {
		t.Fatal(err)
	}
	if globals != 1 || globalTuples != 1 {
		t.Errorf("deployment-wide workflow definitions = %d nodes, %d tuples, want each once", globals, globalTuples)
	}
	for replica := 1; replica < 3; replica++ {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _, wrong := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{ID: idOf(stepID, replica), Issue: "WFC-1"}, actor, at)
		_ = tx.Rollback(ctx)
		if !errors.Is(wrong, workflowstore.ErrStepOtherIssue) {
			t.Errorf("replica %d's existing run under the source issue returned %v, want ErrStepOtherIssue", replica, wrong)
		}
	}
}
