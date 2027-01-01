package mergebot

import (
	"slices"
	"strings"
	"testing"
)

// checkPlan holds each listed target to the platform its inventory gives it: a part on amd64 or
// Kata runs amd64 targets, the Arm part runs arm64 targets, and the plan drops as incompatible
// only a target that the inventory finds on neither platform. The inventory gives a platform only
// to a target a part may run, so the plan may drop as manual or as a test suite only a target
// that has none: a selection that lost a target the inventory finds runnable calls it manual. The
// plan names the Arm platform it read, on which its Arm part tests.
func TestBuildPlanRefusesATargetOnAPartOfAnotherPlatform(t *testing.T) {
	t.Parallel()
	const armTest, nativeTest = "//r:arm_only_test", "//a:a_test"
	withPlatform := func(inventory []buildTarget, label, platform string) []buildTarget {
		inventory = slices.Clone(inventory)
		for i := range inventory {
			if inventory[i].Label == label {
				inventory[i].Platform = platform
			}
		}
		return inventory
	}
	for _, tc := range []struct {
		name, want  string
		kata        bool
		noSubmitted bool
		edit        func(p *buildPlan, inventory []buildTarget) []buildTarget
	}{
		{name: "platforms_agree"},
		{name: "kata_part_runs_amd64", kata: true},
		{name: "arm_target_on_a_native_part", want: `the plan gives target //r:arm_only_test, of platform "arm64" in the inventory, to part 1 on amd64`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Parts[0].Targets = append(p.Parts[0].Targets, armTest)
				p.Parts = p.Parts[:len(p.Parts)-1]
				return inventory
			}},
		{name: "native_target_on_the_arm_part", want: `the plan gives target //a:a_test, of platform "amd64" in the inventory, to part 3 on arm64`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Parts[0].Targets = slices.DeleteFunc(p.Parts[0].Targets, func(l string) bool { return l == nativeTest })
				p.Parts[2].Targets = append(p.Parts[2].Targets, nativeTest)
				return inventory
			}},
		{name: "arm_target_on_the_kata_part", kata: true, want: `the plan gives target //r:arm_only_test, of platform "arm64" in the inventory, to part 3 on kata`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, armTest, BuildArchArm)
			}},
		{name: "target_without_a_platform", want: `the plan gives target //a:a_test, of platform "" in the inventory, to part 1 on amd64`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, nativeTest, "")
			}},
		{name: "incompatible_target_on_a_platform", want: `the plan drops target //m:manual_library as incompatible, and the inventory gives it platform "amd64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Dropped[0].Reason = droppedIncompatible
				return withPlatform(inventory, "//m:manual_library", BuildArchNative)
			}},
		{name: "runnable_target_dropped_as_manual", want: `the plan drops target //m:manual_library as manual, and the inventory gives it platform "amd64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, "//m:manual_library", BuildArchNative)
			}},
		{name: "target_incompatible_on_both_dropped_as_manual", want: `the plan drops target //m:manual_library as manual, and the inventory gives it platform "none"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, "//m:manual_library", buildPlatformNone)
			}},
		{name: "runnable_target_dropped_as_a_test_suite", want: `the plan drops target //m:manual_library as test_suite, and the inventory gives it platform "arm64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Dropped[0].Reason = droppedTestSuite
				return withPlatform(inventory, "//m:manual_library", BuildArchArm)
			}},
		{name: "plan_names_no_arm_platform", want: "the plan names no Arm platform",
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Platforms.Arm = ""
				return inventory
			}},
		{name: "plan_read_another_native_platform_than_its_job_was_submitted_with",
			want: `the plan read the native platform "//example:amd64" and the Arm platform "//bazel/remote:linux_arm64", and Dispatch submitted its Job with "" and "//bazel/remote:linux_arm64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Platforms.Native = "//example:amd64"
				return inventory
			}},
		{name: "plan_job_intent_with_no_platforms", noSubmitted: true, want: "the plan Job's intent records no platforms"},
		{name: "plan_read_another_arm_platform_than_its_job_was_submitted_with",
			want: `the plan read the native platform "" and the Arm platform "//example:arm64", and Dispatch submitted its Job with "" and "//bazel/remote:linux_arm64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Platforms.Arm = "//example:arm64"
				return inventory
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.armPart()
			if tc.kata {
				r.extraArch = BuildArchKata
			}
			p, inventory := r.plan(), r.inventory()
			if tc.edit != nil {
				inventory = tc.edit(&p, inventory)
			}
			submitted := new(r.tester.Settings.platforms())
			if tc.noSubmitted {
				submitted = nil
			}
			got := checkPlan(r.s, r.tester.Settings, p, inventory, r.tester.Settings.Parts, submitted)
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("checkPlan() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The inventory comes from a Job of its own, which runs no part of the plan's command: the first
// read submits the plan Job and the inventory Job, each with its own run token, and the run sends
// no part until both have ended.
func TestBuildServiceTakesTheInventoryFromItsOwnJob(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	if read := r.read(); read.State != BuildPending {
		t.Fatalf("the first read: state %v (%s), want pending", read.State, read.Reason)
	}
	plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
	if len(plans) != 1 || len(inventories) != 1 {
		t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v, want one of each", plans, inventories)
	}
	plan, inventory := plans[0], inventories[0]
	if r.token(plan) == r.token(inventory) || strings.TrimSuffix(plan, "-plan")+"-inventory" != inventory {
		t.Fatalf("plan Job %s and inventory Job %s, want the inventory named after the plan's run key, with a token of its own", plan, inventory)
	}
	_, planCommand := BuildPlanCheckoutForTest(t, r.tester, r.jobName(plan))
	_, inventoryCommand := BuildPlanCheckoutForTest(t, r.tester, r.jobName(inventory))
	if !strings.Contains(inventoryCommand, "MB_ROLE='inventory'") || !strings.Contains(inventoryCommand, "mb_put all-targets.json") ||
		strings.Contains(inventoryCommand, "selected.query") || strings.Contains(inventoryCommand, "mb_put plan.json") {
		t.Fatalf("the inventory Job's command does not store the inventory alone, or runs the plan's selection:\n%s", inventoryCommand)
	}
	if strings.Contains(planCommand, "mb_put all-targets.json") {
		t.Fatalf("the plan Job's command stores an inventory:\n%s", planCommand)
	}
	objects := r.planObjects()
	r.run(plan, jobRun{objects: map[string][]byte{BuildPlanObject: objects[BuildPlanObject]}})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatalf("with the inventory Job still running: state %v (%s), part Jobs %v; want pending with none", read.State, read.Reason, r.jobsOf(BuildRolePart))
	}
	r.run(inventory, jobRun{objects: map[string][]byte{BuildInventoryObject: objects[BuildInventoryObject]}})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) {
		t.Fatalf("after both Jobs: state %v (%s), part Jobs %v; want pending with %d", read.State, read.Reason, r.jobsOf(BuildRolePart), len(r.plan().Parts))
	}
}

// A run gives no result where the inventory Job's inventory and the plan Job's plan disagree, or
// where either Job gives no result of its role.
func TestBuildServiceRefusesAPlanItsInventoryJobContradicts(t *testing.T) {
	t.Parallel()
	inventoryRun := func(inventory []buildTarget) jobRun {
		return jobRun{objects: map[string][]byte{BuildInventoryObject: mustJSON(inventory)}}
	}
	for _, tc := range []struct {
		name, want string
		plan       func(objects map[string][]byte) map[string][]byte
		inventory  func(r *buildRig) jobRun
	}{
		{name: "inventory_holds_a_target_the_plan_omits", want: `the plan omits targets in the inventory: ["//z:z_test"]`,
			inventory: func(r *buildRig) jobRun {
				return inventoryRun(append(r.inventory(), buildTarget{Label: "//z:z_test", Test: true, Platform: BuildArchNative}))
			}},
		{name: "plan_lists_a_target_the_inventory_lacks", want: "the plan changes or invents target //b:b_test",
			inventory: func(r *buildRig) jobRun {
				return inventoryRun(slices.DeleteFunc(r.inventory(), func(target buildTarget) bool { return target.Label == "//b:b_test" }))
			}},
		{name: "inventory_job_failed", want: "the Job ended Failed",
			inventory: func(*buildRig) jobRun { return jobRun{end: "failed:BackoffLimitExceeded"} }},
		{name: "inventory_job_stores_no_inventory", want: "object all-targets.json is not in the manifest",
			inventory: func(*buildRig) jobRun { return jobRun{objects: map[string][]byte{}} }},
		{name: "plan_job_stores_an_inventory", want: "the manifest names object all-targets.json, which a plan Job does not store",
			plan: func(objects map[string][]byte) map[string][]byte { return objects }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
			if len(plans) != 1 || len(inventories) != 1 {
				t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v, want one of each", plans, inventories)
			}
			objects := r.planObjects()
			planObjects := map[string][]byte{BuildPlanObject: objects[BuildPlanObject]}
			if tc.plan != nil {
				planObjects = tc.plan(objects)
			}
			r.run(plans[0], jobRun{objects: planObjects})
			run := inventoryRun(r.inventory())
			if tc.inventory != nil {
				run = tc.inventory(r)
			}
			if run.end != "" {
				r.finishJob(inventories[0], run)
			} else {
				r.run(inventories[0], run)
			}
			wantNoResult(t, r.atReadAgain(r.read()), tc.want)
			if parts := r.jobsOf(BuildRolePart); len(parts) != 0 {
				t.Fatalf("the run sent part Jobs %v of a plan that its inventory Job does not confirm", parts)
			}
		})
	}
}

// A run whose journal holds a plan Job and no inventory Job, such as one that a release before the
// inventory Job started, gets its inventory Job at the next read.
func TestBuildServiceSubmitsTheInventoryOfARunWithOnlyAPlan(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	if inventories := r.jobsOf(BuildRoleInventory); len(inventories) == 1 {
		name := r.jobName(inventories[0])
		r.jr.mu.Lock()
		r.jr.events = slices.DeleteFunc(r.jr.events, func(e BuildEvent) bool { return e.Job == inventories[0] })
		r.jr.mu.Unlock()
		r.mgr.remove(name)
	}
	if len(r.jobsOf(BuildRolePlan)) != 1 || len(r.jobsOf(BuildRoleInventory)) != 0 {
		t.Fatalf("the journal holds plan Jobs %v and inventory Jobs %v, want one plan Job alone", r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory))
	}
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRoleInventory)) != 1 {
		t.Fatalf("read of a run with only a plan Job: state %v (%s), inventory Jobs %v; want pending with one", read.State, read.Reason, r.jobsOf(BuildRoleInventory))
	}
}

// Dispatch records in the intents of a run's plan Job and inventory Job the platforms it submitted
// each with, and an inventory Job that it submits after a restart reads the plan Job's platforms,
// whatever the settings then give.
func TestBuildServiceRecordsThePlatformsItSubmitsThePlanWith(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	want := r.tester.Settings.platforms()
	plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
	if len(plans) != 1 || len(inventories) != 1 {
		t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v, want one of each", plans, inventories)
	}
	for _, job := range []string{plans[0], inventories[0]} {
		if got := r.jobEvent(job, BuildJobIntent).Platforms; got == nil || *got != want {
			t.Fatalf("the intent of %s records the platforms %+v, want the ones Dispatch submitted it with, %+v", job, got, want)
		}
	}
	name := r.jobName(inventories[0])
	r.jr.mu.Lock()
	r.jr.events = slices.DeleteFunc(r.jr.events, func(e BuildEvent) bool { return e.Job == inventories[0] })
	r.jr.mu.Unlock()
	r.mgr.remove(name)
	r.restart(func(bt *BuildTester) {
		bt.Settings.NativePlatform, bt.Settings.ArmPlatform = "//settings:amd64", "//settings:arm64"
	})
	r.read()
	inventories = r.jobsOf(BuildRoleInventory)
	if len(inventories) != 1 {
		t.Fatalf("the read after the restart made inventory Jobs %v, want one", inventories)
	}
	_, command := BuildPlanCheckoutForTest(t, r.tester, r.jobName(inventories[0]))
	for variable, value := range map[string]string{"MB_NATIVE_PLATFORM": want.Native, "MB_ARM_PLATFORM": want.Arm} {
		if !strings.Contains(command, variable+"="+shellQuote(value)+"\n") {
			t.Errorf("the inventory Job submitted after the restart does not set %s to %q, the plan Job's", variable, value)
		}
	}
	if got := r.jobEvent(inventories[0], BuildJobIntent).Platforms; got == nil || *got != want {
		t.Errorf("the intent of the inventory Job submitted after the restart records the platforms %+v, want the plan Job's %+v", got, want)
	}
}
