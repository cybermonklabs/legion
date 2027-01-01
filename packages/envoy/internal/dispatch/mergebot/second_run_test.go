//go:build testhooks

package mergebot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const testerBuildTarget = "//pkg:gen"

// R5 on the build service: when a group fails, the bot runs the failed tests once more at the same
// staging commit before it judges a cause, except a failure that the group's base already has. A
// test that then passes is flaky: the group goes on, and the test goes on main's failure document
// with an owner. A test that fails again is judged, and no test runs a third time.
func TestMergeBotRunsFailedTestsOnceMore(t *testing.T) {
	requireDatabaseInCI(t)

	t.Run("only_failed_tests_run", func(t *testing.T) {
		r, _, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		second := requireSecondRun(t, r, first, testerReachedTarget)
		plan := requireNamedPlanJournaledFirst(t, r, second, testerReachedTarget)
		ref, command := mergebot.BuildPlanCheckoutForTest(t, r.b.BuildTester, plan)
		if ref != first.SHA || !slices.Equal(mergebot.NamedTargetsForTest(t, command), []string{testerReachedTarget}) {
			t.Fatalf("the second run's plan Job tests %q with a command naming %q; want only %s at the staging commit %s",
				ref, mergebot.NamedTargetsForTest(t, command), testerReachedTarget, first.SHA)
		}
		finish(second, nil)
		r.step(t)
		batch := secondRunReports(t, records, second)
		if batch.Commit != first.SHA || batch.Selection == nil || !slices.Equal(batch.Selection.Reached, []string{testerReachedTarget}) ||
			len(batch.Reports) != 1 || batch.Reports[0].Target != testerReachedTarget || batch.Reports[0].Result != "PASSED" {
			t.Fatalf("the second run reported %+v; want only %s, passed, at %s", batch, testerReachedTarget, first.SHA)
		}
		if !slices.Equal(batch.Selection.Universe, []string{testerReachedTarget, testerUnrelatedTarget}) ||
			!slices.Equal(batch.Selection.NotSelected, []string{testerUnrelatedTarget}) {
			t.Fatalf("the second run's selection = %+v; want %s reached and %s not selected", batch.Selection, testerReachedTarget, testerUnrelatedTarget)
		}
		deliverPostRuleRun(t, r, second, first.Pushes[0].N, records)
		deliverPostRuleRun(t, r, second, second.Pushes[1].N, records)
		batches, err := r.s.TargetReportBatches(t.Context(), stagingRepo, first.SHA)
		if err != nil {
			t.Fatal(err)
		}
		if len(batches) != 1 || batches[0].Run != mergebot.BuildTargetRun(first, first.Pushes[0].N) {
			t.Fatalf("the commit's batches = %+v; want the first run's batch alone, not the second run's", batches)
		}
	})

	t.Run("every_test_retried_read_by_exact_push_only", func(t *testing.T) {
		r, _, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		failed := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		failed.Targets = append(failed.Targets, testerBuildFailure(testerUnrelatedTarget, "z/z.go").Targets...)
		finish(first, failed)
		second := requireSecondRun(t, r, first, testerReachedTarget, testerUnrelatedTarget)
		finish(second, nil)
		r.step(t)
		every := []string{testerReachedTarget, testerUnrelatedTarget}
		batch := secondRunReports(t, records, second)
		if sel := batch.Selection; sel == nil || !slices.Equal(sel.Reached, every) || !slices.Equal(sel.Universe, every) ||
			sel.NotSelected == nil || len(sel.NotSelected) != 0 || len(batch.Reports) != len(every) {
			t.Fatalf("the second run reported %+v; want every test reached and none left out, the shape of a full run's batch", batch)
		}
		deliverPostRuleRun(t, r, second, first.Pushes[0].N, records)
		deliverPostRuleRun(t, r, second, second.Pushes[1].N, records)
		retry, err := r.s.GroupTargetReports(t.Context(), second, second.Pushes[1].N)
		if err != nil || retry == nil {
			t.Fatalf("the exact read of the second run = %v, %v; want its batch", retry, err)
		}
		check := mergebot.GroupTargetCheck{ID: postRuleCheckID, Target: testerReachedTarget, Test: postRuleTestCase}
		if selected, passed := retry.Proves(2, "head-2", check); !selected || !passed {
			t.Fatalf("the second run proves %s: selected %t, passed %t; want its pass of %s", check.ID, selected, passed, testerReachedTarget)
		}
		batches, err := r.s.TargetReportBatches(t.Context(), stagingRepo, first.SHA)
		if err != nil {
			t.Fatal(err)
		}
		if len(batches) != 1 || batches[0].Run != mergebot.BuildTargetRun(first, first.Pushes[0].N) {
			t.Fatalf("the commit's batches = %+v; want the first run's batch alone, not the second run's full-shaped batch", batches)
		}
	})

	t.Run("full_second_run_reports_stay_with_the_commit", func(t *testing.T) {
		r, _, records, finish := testerBuildStaging(t)
		records.alterPush = func(push *mergebot.StagingPush) {
			if push.Reason == mergebot.PushSecondRun {
				push.Named = nil
			}
		}
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		second := requireSecondRun(t, r, first)
		requireNamedPlanJournaledFirst(t, r, second)
		finish(second, nil)
		r.step(t)
		deliverPostRuleRun(t, r, second, first.Pushes[0].N, records)
		deliverPostRuleRun(t, r, second, second.Pushes[1].N, records)
		batches, err := r.s.TargetReportBatches(t.Context(), stagingRepo, first.SHA)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{mergebot.BuildTargetRun(first, first.Pushes[0].N), mergebot.BuildTargetRun(first, second.Pushes[1].N)}
		var runs []string
		for _, batch := range batches {
			runs = append(runs, batch.Run)
		}
		if !slices.Equal(runs, want) {
			t.Fatalf("the commit's batches are of the runs %v; want %v, the first run and its second run of the full list", runs, want)
		}
		if full, err := r.s.GroupTargetReports(t.Context(), second, second.Pushes[1].N); err != nil || full == nil {
			t.Fatalf("the exact read of the full second run = %v, %v; want its batch", full, err)
		}
	})

	t.Run("full_second_run_of_another_plan_left_out", func(t *testing.T) {
		r, _, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		failed := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		failed.Targets = append(failed.Targets, testerBuildFailure(testerUnrelatedTarget, "z/z.go").Targets...)
		finish(first, failed)
		second := requireSecondRun(t, r, first, testerReachedTarget, testerUnrelatedTarget)
		finish(second, nil)
		r.step(t)
		deliverPostRuleRun(t, r, second, first.Pushes[0].N, records)
		deliverPostRuleRun(t, r, second, second.Pushes[1].N, records)
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set named=null where repo=$1 and staging=$2 and n=$3`,
			stagingRepo, first.ID, second.Pushes[1].N); err != nil {
			t.Fatal(err)
		}
		batches, err := r.s.TargetReportBatches(t.Context(), stagingRepo, first.SHA)
		if err != nil {
			t.Fatal(err)
		}
		if len(batches) != 1 || batches[0].Run != mergebot.BuildTargetRun(first, first.Pushes[0].N) {
			t.Fatalf("the commit's batches = %+v; want the first run's batch alone, not that of a second run of the full list whose plan named two targets", batches)
		}
		if retry, err := r.s.GroupTargetReports(t.Context(), second, second.Pushes[1].N); err != nil || retry != nil {
			t.Fatalf("the exact read of a second run of the full list whose plan named two targets = %v, %v; want none", retry, err)
		}
	})

	t.Run("build_only_second_run_lands", func(t *testing.T) {
		r, g, records, finish := testerBuildStagingWith(t, testerBuildTarget)
		postRuleTarget(t, r, 2)
		lease := r.b.WindowLease
		r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
		r.step(t)
		first := r.first(t)
		failed := testerBuildFailure(testerBuildTarget, "pkg/gen.go")
		failed.Targets[0].Status, failed.Targets[0].Records = "FAILED_TO_BUILD", nil
		failed.Targets[0].Class, failed.Targets[0].Exit, failed.Targets[0].Log = "spawn.NON_ZERO_EXIT", 1, "pkg/gen.go:1: syntax error"
		finish(first, failed)
		second := requireSecondRun(t, r, first, testerBuildTarget)
		finish(second, nil)
		r.step(t)
		r.b.WindowLease = lease
		deliverPostRuleRun(t, r, second, first.Pushes[0].N, records)
		deliverPostRuleRun(t, r, second, second.Pushes[1].N, records)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingPassed)
	})

	t.Run("passes_then_group_goes_on", func(t *testing.T) {
		r, g, _, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		second := requireSecondRun(t, r, first, testerReachedTarget)
		if merges := g.merges(); len(merges) != 0 {
			t.Fatalf("the group merged %v before its second run ended", merges)
		}
		finish(second, nil)
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingPassed)
		if s := r.first(t); len(s.Pushes) != 2 || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("staging = %+v, departures = %+v; want the group to merge whole after its passing second run", s, recoveryLeft(t, r))
		}
	})

	t.Run("flaky_test_recorded_with_owner", func(t *testing.T) {
		r, g, _, finish := testerBuildStaging(t)
		r.b.Modes[stagingRepo] = mergebot.ModeStage
		document := wireFlakyTestDocument(t, r, "flaky-owner@example.test")
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		second := requireSecondRun(t, r, first, testerReachedTarget)
		finish(second, nil)
		r.step(t)
		s := r.first(t)
		if s.Verdict != mergebot.StagingPassed || s.EndedMode != mergebot.ModeStage || s.EndedAt.IsZero() || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("staging = %+v; want a stage-mode pass with no departure after the flaky test passed", s)
		}
		for range 2 {
			if err := finishFailureRecords(t, r); err != nil {
				t.Fatal(err)
			}
		}
		events, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, first.Pushes[0].N)
		if err != nil {
			t.Fatal(err)
		}
		job := failedPartJob(t, events)
		evidence := testerFailureLink(t, r.b.BuildTester.Settings, events, job)
		text := document.text(t)
		var rows []string
		for line := range strings.Lines(text) {
			if strings.HasPrefix(line, "|") && strings.Contains(line, "`"+testerReachedTarget+"`") {
				rows = append(rows, line)
			}
		}
		run := fmt.Sprintf("%s %s/%d", stagingRepo, s.ID, s.Pushes[1].N)
		if len(rows) != 1 || !strings.Contains(rows[0], "flaky-owner@example.test") || !strings.Contains(rows[0], evidence) ||
			!strings.Contains(rows[0], "`"+s.SHA+"`") || !strings.Contains(rows[0], "`"+run+"`") || !strings.Contains(rows[0], "Flaky") {
			t.Fatalf("main's failure document rows for %s = %q; want one flaky row with its owner, the second run %s, the staging commit %s and the first run's object %s\n%s",
				testerReachedTarget, rows, run, s.SHA, evidence, text)
		}
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("fails_again_is_judged", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		second := requireSecondRun(t, r, first, testerReachedTarget)
		finish(second, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, testerReachedTarget, 2)
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
		if len(records.writes) != 0 || len(records.flaky) != 0 {
			t.Fatalf("a test that failed twice and made its member leave was recorded on main: writes %+v, flaky %+v", records.writes, records.flaky)
		}
		r.step(t)
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || !slices.Equal(stagedNumbers(all[1]), []int{1, 3, 4}) {
			t.Fatalf("stagings = %+v; want one regroup with only #1, #3 and #4", all)
		}
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("no_third_run", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		second := requireSecondRun(t, r, first, testerUnrelatedTarget)
		finish(second, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
		s := r.first(t)
		if len(s.Pushes) != 2 || len(r.builder.sent) != 2 {
			t.Fatalf("staging pushes = %+v, sent %v; want the first run and one second run, with no third", s.Pushes, r.builder.sent)
		}
		for range 2 {
			if err := finishFailureRecords(t, r); err != nil {
				t.Fatal(err)
			}
		}
		if len(records.writes) != 1 || records.writes[0].push != s.Pushes[1].N || records.writes[0].commit != g.main ||
			records.writes[0].failures[testerUnrelatedTarget] == "" || len(records.flaky) != 0 {
			t.Fatalf("main failure writes = %+v, flaky writes = %+v; want the second run's failure of %s at the landed %s and no flaky test",
				records.writes, records.flaky, testerUnrelatedTarget, g.main)
		}
	})

	t.Run("one_flaky_one_red_lands", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		failed := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		failed.Targets[0].Status = "TIMEOUT"
		failed.Targets = append(failed.Targets, testerBuildFailure(testerUnrelatedTarget, "z/z.go").Targets...)
		finish(first, failed)
		second := requireSecondRun(t, r, first, testerReachedTarget, testerUnrelatedTarget)
		finish(second, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
		for range 2 {
			if err := finishFailureRecords(t, r); err != nil {
				t.Fatal(err)
			}
		}
		flaky := map[string]string{testerReachedTarget: testerSecondRunEvidence(t, r, first, testerReachedTarget)}
		if len(records.flaky) != 1 || records.flaky[0].staging != first.ID || records.flaky[0].push != second.Pushes[1].N ||
			records.flaky[0].commit != first.SHA || !maps.Equal(records.flaky[0].failures, flaky) {
			t.Fatalf("flaky writes = %+v; want one for the second run at the staging commit %s with the first run's evidence %v",
				records.flaky, first.SHA, flaky)
		}
		red := map[string]string{testerUnrelatedTarget: testerSecondRunEvidence(t, r, second, testerUnrelatedTarget)}
		if len(records.writes) != 1 || records.writes[0].staging != first.ID || records.writes[0].push != second.Pushes[1].N ||
			records.writes[0].commit != g.main || !maps.Equal(records.writes[0].failures, red) {
			t.Fatalf("main failure writes = %+v; want one for the second run at the landed %s with %v", records.writes, g.main, red)
		}
		events, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, second.Pushes[1].N)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(events, func(e mergebot.BuildEvent) bool { return e.FlakyWritten }) ||
			!slices.ContainsFunc(events, func(e mergebot.BuildEvent) bool { return e.MainFailureWritten }) {
			t.Fatalf("second run journal = %+v; want the flaky record and the landed failure both acknowledged", events)
		}
	})

	t.Run("second_run_with_no_result_then_its_repeat", func(t *testing.T) {
		r, _, records, finish := testerBuildStaging(t)
		r.step(t)
		first := r.first(t)
		failed := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		failed.Targets = append(failed.Targets, testerBuildFailure(testerUnrelatedTarget, "z/z.go").Targets...)
		finish(first, failed)
		named := []string{testerReachedTarget, testerUnrelatedTarget}
		second := requireSecondRun(t, r, first, named...)
		plan := requireNamedPlanJournaledFirst(t, r, second, named...)
		launched, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, second.Pushes[1].N)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(launched, func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildJobCreated && e.Name == plan })
		if at < 0 {
			t.Fatalf("the second run journal = %+v; want the create of its plan Job %s", launched, plan)
		}
		if err := r.b.BuildTester.Manager.DeleteJob(t.Context(), plan, launched[at].UID); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		ended, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, second.Pushes[1].N)
		if err != nil {
			t.Fatal(err)
		}
		results := slices.DeleteFunc(ended, func(e mergebot.BuildEvent) bool { return e.Kind != mergebot.BuildResult })
		if len(results) != 1 || results[0].Result != "none" {
			t.Fatalf("the second run's results = %+v; want one result, none; %s", results, r.logs.String())
		}
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
		if records.attempts != 0 || len(records.flaky) != 0 {
			t.Fatalf("after a second run with no result: %d document writes, flaky writes %+v; want none", records.attempts, records.flaky)
		}
		var repeat mergebot.Staging
		for range 3 {
			if s := stagingByID(t, r, first.ID); len(s.Pushes) == 3 && !s.Pushes[2].SentAt.IsZero() {
				repeat = s
				break
			}
			r.step(t)
		}
		if len(repeat.Pushes) != 3 || repeat.Verdict != "" || repeat.Pushes[2].Reason != mergebot.PushRunsAgain ||
			!slices.Equal(repeat.Pushes[2].Named, named) || repeat.Pushes[2].NamedOf != first.Pushes[0].N {
			t.Fatalf("staging = %+v; want the second run of %v from push %d sent again; %s",
				stagingByID(t, r, first.ID), named, first.Pushes[0].N, r.logs.String())
		}
		finish(repeat, nil)
		r.step(t)
		for range 2 {
			if err := finishFailureRecords(t, r); err != nil {
				t.Fatal(err)
			}
		}
		flaky := map[string]string{
			testerReachedTarget:   testerSecondRunEvidence(t, r, first, testerReachedTarget),
			testerUnrelatedTarget: testerSecondRunEvidence(t, r, first, testerUnrelatedTarget),
		}
		if len(records.flaky) != 1 || records.flaky[0].staging != first.ID || records.flaky[0].push != repeat.Pushes[2].N ||
			records.flaky[0].commit != first.SHA || !maps.Equal(records.flaky[0].failures, flaky) {
			t.Fatalf("flaky writes = %+v; want one for the repeat, push %d, at the staging commit %s with the first run's evidence %v",
				records.flaky, repeat.Pushes[2].N, first.SHA, flaky)
		}
		events, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, repeat.Pushes[2].N)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(events, func(e mergebot.BuildEvent) bool { return e.FlakyWritten }) {
			t.Fatalf("the repeat's journal = %+v; want its flaky record acknowledged", events)
		}
	})

	t.Run("base_failure_not_run_again", func(t *testing.T) {
		r, g, _, finish := testerBuildStaging(t)
		recordTesterBuildBase(t, r, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		first := r.first(t)
		failed := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		failed.Targets = append(failed.Targets, testerBuildFailure(testerUnrelatedTarget, "z/z.go").Targets...)
		finish(first, failed)
		second := requireSecondRun(t, r, first, testerUnrelatedTarget)
		finish(second, nil)
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingPassed)
		if s := r.first(t); len(s.Pushes) != 2 {
			t.Fatalf("staging pushes = %+v; want one second run of %s alone", s.Pushes, testerUnrelatedTarget)
		}
	})

	t.Run("base_failure_alone_needs_no_second_run", func(t *testing.T) {
		r, g, _, finish := testerBuildStaging(t)
		recordTesterBuildBase(t, r, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
		if s := r.first(t); len(s.Pushes) != 1 || len(r.builder.sent) != 1 {
			t.Fatalf("staging pushes = %+v, sent %v; want no second run for a failure the base already has", s.Pushes, r.builder.sent)
		}
	})
}

func TestBuildRecoveryRecordsTheFinalCauseBeforeLanding(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	r.step(t)
	first := r.first(t)
	finish(first, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	pending := false
	records.beforePush = func(push mergebot.StagingPush) error {
		if push.Reason == mergebot.PushSecondRun {
			pending = true
			return fmt.Errorf("the bot stopped before recording the second push")
		}
		return nil
	}
	r.step(t)
	if s := r.first(t); !pending || s.Verdict != "" || len(s.Pushes) != 1 {
		t.Fatalf("staging = %+v; want the first run's comparison with the base journaled and no second push", s)
	}
	records.beforePush = nil
	r.b.BuildTester = mergebot.RestartBuildTesterForTest(t, r.b.BuildTester)
	r.b.BuildTester.SecondRuns = false
	r.landSteps(t, g, 4)
	requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 1 || records.writes[0].push != first.Pushes[0].N ||
		records.writes[0].commit != g.main || records.writes[0].failures[testerUnrelatedTarget] == "" {
		t.Fatalf("failure records = %+v; want the first run's judged failure on main", records.writes)
	}
}

func requireSecondRun(t *testing.T, r *stagingRig, first mergebot.Staging, named ...string) mergebot.Staging {
	t.Helper()
	for range 3 {
		s := stagingByID(t, r, first.ID)
		if s.Verdict != "" || !s.EndedAt.IsZero() {
			t.Fatalf("staging = %+v; want no verdict before the second run of %v; %s", s, named, r.logs.String())
		}
		if len(s.Pushes) == 2 && !s.Pushes[1].SentAt.IsZero() {
			push := s.Pushes[1]
			if push.Reason != mergebot.PushSecondRun || !slices.Equal(push.Named, named) || push.NamedOf != first.Pushes[0].N ||
				s.SHA != first.SHA || s.Tree != first.Tree {
				t.Fatalf("second push = %+v of staging %s at %s; want the second run of %v from push %d at %s",
					push, s.ID, s.SHA, named, first.Pushes[0].N, first.SHA)
			}
			return s
		}
		r.step(t)
	}
	s := stagingByID(t, r, first.ID)
	t.Fatalf("staging = %+v; want a sent second run of %v; %s", s, named, r.logs.String())
	return s
}

func requireNamedPlanJournaledFirst(t *testing.T, r *stagingRig, s mergebot.Staging, named ...string) string {
	t.Helper()
	push := s.Pushes[len(s.Pushes)-1].N
	for range 3 {
		events, err := r.s.BuildEvents(t.Context(), stagingRepo, s.ID, push)
		if err != nil {
			t.Fatal(err)
		}
		intent := slices.IndexFunc(events, func(e mergebot.BuildEvent) bool {
			return e.Kind == mergebot.BuildJobIntent && e.Role == mergebot.BuildRolePlan
		})
		if intent < 0 {
			r.step(t)
			continue
		}
		created := slices.IndexFunc(events, func(e mergebot.BuildEvent) bool {
			return e.Kind == mergebot.BuildJobCreated && e.Job == events[intent].Job
		})
		if created < intent || !slices.Equal(events[intent].Named, named) || events[intent].Commit != s.SHA {
			t.Fatalf("second run journal = %+v; want the plan Job's intent with %v at %s before its create", events, named, s.SHA)
		}
		return events[created].Name
	}
	t.Fatalf("the second run of staging %s started no plan Job", s.ID)
	return ""
}

func secondRunReports(t *testing.T, records *testerMainFailureStore, s mergebot.Staging) mergebot.BuildTargetReportBatch {
	t.Helper()
	run := fmt.Sprintf("%s/%d", s.ID, s.Pushes[len(s.Pushes)-1].N)
	body, ok := records.targetReports[run]
	if !ok {
		t.Fatalf("the second run %s published no target reports; published %d runs", run, len(records.targetReports))
	}
	var batch mergebot.BuildTargetReportBatch
	if err := json.Unmarshal(body, &batch); err != nil {
		t.Fatal(err)
	}
	return batch
}

func failedPartJob(t *testing.T, events []mergebot.BuildEvent) string {
	t.Helper()
	for _, e := range events {
		if e.Kind == mergebot.BuildResult && len(e.FailedParts) == 1 {
			return e.FailedParts[0].Job
		}
	}
	t.Fatalf("no failed result with one failed part in %+v", events)
	return ""
}

type flakyTestDocument struct {
	documents *docs.Service
	id        string
}

func (d flakyTestDocument) text(t *testing.T) string {
	t.Helper()
	text, err := d.documents.Text(t.Context(), d.id)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func wireFlakyTestDocument(t *testing.T, r *stagingRig, owner string) flakyTestDocument {
	t.Helper()
	ctx := t.Context()
	const issue = "TEST-90"
	if _, err := r.p.Exec(ctx, `insert into projects (key,name,default_assignee,visibility,owner) values('TEST','Test','alice','public','alice')`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(ctx, `insert into issues (key,project_key,number,title,status,repo,created_by,rank,assignee)
		values ('TEST-90','TEST',90,'Failures of main','todo','acme/widgets','{"kind":"user","id":"alice"}','U',$1)`, owner); err != nil {
		t.Fatal(err)
	}
	database := &store.Store{Pool: r.p}
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	actor := model.Actor{Kind: "user", ID: "alice"}
	tx, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	created, _, err := docs.CreateDocument(joined, documents, docs.NewArtifact{
		Project: new("TEST"), IssueKey: new(issue), RefPrefix: issue, Slug: "main-failures-md", Name: "main-failures.md", CreatedBy: actor,
	}, "# Failures of main\n")
	if err != nil {
		t.Fatal(err)
	}
	id := created.ID
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := documents.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatal(err)
	}
	teller := apiMoveDelivery.NewMergeBotTeller(core.Deps{Store: database, Docs: documents, Events: events.NewBroker()})
	noPackageOwner := func(context.Context, string, string, string) (string, error) { return "", nil }
	records, ok := r.b.Stagings.(*testerMainFailureStore)
	if !ok {
		t.Fatalf("the rig's bot holds %T, not the main failure store of testerBuildStaging", r.b.Stagings)
	}
	records.Store = r.s.WithMainFailureWriter(teller.MainFailureWriter(id, noPackageOwner))
	records.realWriter = true
	return flakyTestDocument{documents: documents, id: id}
}
