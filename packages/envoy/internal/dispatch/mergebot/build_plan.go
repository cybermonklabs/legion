package mergebot

import (
	"context"
	"encoding/json"
	"time"
)

// buildPlanRead is the read result of the plan Job and the inventory Job. lost says why the result
// of lostJob is not that Job's, and rejected says why the plan is refused.
type buildPlanRead struct {
	evidence          buildJobResult
	inventoryEvidence buildJobResult
	plan              buildPlan
	inventory         []buildTarget
	lost              string
	lostJob           *buildJobState
	rejected          string
}

// readPlan reads the plan of the ended plan Job and the target inventory of the ended inventory
// Job, each bound in bindings, and checks the plan against the inventory.
func (t *BuildTester) readPlan(ctx context.Context, s Staging, plan, inventory *buildJobState, bindings map[string]buildResultBinding, budget *int64) (buildPlanRead, error) {
	var out buildPlanRead
	var err error
	if out.evidence, out.lost, err = t.readJobResult(ctx, s, plan, bindings[plan.name], []string{BuildPlanObject}, budget); err != nil || out.lost != "" {
		out.lostJob = plan
		return out, err
	}
	if out.inventoryEvidence, out.lost, err = t.readJobResult(ctx, s, inventory, bindings[inventory.name], []string{BuildInventoryObject}, budget); err != nil || out.lost != "" {
		out.lostJob = inventory
		return out, err
	}
	if err := json.Unmarshal(out.evidence.objects[BuildPlanObject], &out.plan); err != nil {
		out.rejected = "plan.json does not decode: " + err.Error()
		return out, nil
	}
	if err := json.Unmarshal(out.inventoryEvidence.objects[BuildInventoryObject], &out.inventory); err != nil {
		out.rejected = "target inventory does not decode: " + err.Error()
		return out, nil
	}
	if out.evidence.manifest.TargetsSHA256 != out.plan.TargetsSHA256 {
		out.rejected = "the plan's manifest gives another list digest than plan.json"
		return out, nil
	}
	arch := map[string]string{}
	for _, part := range out.plan.Parts {
		for _, l := range part.Targets {
			arch[l] = BuildArchNative
			if part.Arch == BuildArchArm {
				arch[l] = BuildArchArm
			}
		}
	}
	out.inventory = nil
	for _, target := range out.plan.Targets {
		target.Platform = arch[target.Label]
		out.inventory = append(out.inventory, target)
	}
	for _, d := range out.plan.Dropped {
		target := buildTarget{Label: d.Label}
		if d.Reason == droppedIncompatible {
			target.Platform = buildPlatformNone
		}
		out.inventory = append(out.inventory, target)
	}
	if why := checkPlan(s, t.Settings, out.plan, out.inventory, t.Settings.Parts, plan.platforms); why != "" {
		out.rejected = "the plan is inconsistent: " + why
	}
	return out, nil
}

// launchPlanning submits the run's plan Job where the journal holds none, and then its inventory
// Job where the journal holds none, named after the plan Job's run key.
func (t *BuildTester) launchPlanning(ctx context.Context, s Staging, push int, run buildRunState, now time.Time) error {
	submit := func(req buildJobRequest) error {
		job := preparedBuildJob{req: req}
		if err := t.Settings.bindJobRequest(s, push, &job.req); err != nil {
			return err
		}
		var err error
		if job.body, job.oneShot, err = t.Settings.renderJob(job.req); err != nil {
			return err
		}
		return t.launch(ctx, s, push, &job, now)
	}
	if run.plan() == nil {
		if err := submit(buildJobRequest{Role: BuildRolePlan, Arch: BuildArchNative, Platforms: t.Settings.platforms()}); err != nil {
			return err
		}
		events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push)
		if err != nil {
			return err
		}
		run = foldBuildEvents(events)
	}
	plan := run.plan()
	if plan == nil || run.lost != "" || run.inventory() != nil {
		return nil
	}
	return submit(buildJobRequest{Role: BuildRoleInventory, Arch: BuildArchNative, PlanJob: plan.name, Platforms: plan.submittedPlatforms(t.Settings)})
}
