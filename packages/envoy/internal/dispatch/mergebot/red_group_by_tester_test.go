package mergebot_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

const (
	testerReachedTarget   = "//pkg:x_test"
	testerUnrelatedTarget = "//z:z_test"
	testerFailureRecord   = "expected a ready widget, got a pending widget"
)

func TestMergeBotPreservesMainFailureEvidenceFromARefusedDirectReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(string) string
	}{
		{"wrong_run", func(m string) string { return m + "\n\nTrain-Run: wrong-run" }},
		{"no_footer", func(string) string { return "Squash with no footer" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, records, finish := testerBuildStaging(t)
			r.group.Members = r.group.Members[:1]
			g.members = 1
			r.recordGroup(t)
			g.onMerge = func() {
				commit := g.commits[g.main]
				commit.Message = tc.edit(commit.Message)
				g.commits[g.main] = commit
			}
			r.step(t)
			started := r.first(t)
			finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
			second := finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
			r.step(t)
			r.step(t)
			commit := g.pulls[1].mergeCommit
			if !slices.Equal(g.merges(), []string{"merge #1 head-1"}) || commit == "" || g.main != commit ||
				landed(t, r) || !strings.Contains(landingFailure(t, r), noTrailers) {
				t.Fatalf("fixture did not reach a refused direct reply on main: commit=%q main=%q failure=%q calls=%v", commit, g.main, landingFailure(t, r), g.calls)
			}
			testerBuildResult(t, r, records, started, "failed", testerUnrelatedTarget)
			evidence := testerSecondRunEvidence(t, r, second, testerUnrelatedTarget)
			for range 2 {
				if err := finishFailureRecords(t, r); err != nil {
					t.Fatal(err)
				}
			}
			want := map[string]string{testerUnrelatedTarget: evidence}
			if len(records.writes) != 1 || records.writes[0].staging != started.ID || records.writes[0].push != second.Pushes[1].N || records.writes[0].commit != commit ||
				!maps.Equal(records.writes[0].failures, want) {
				rows, err := r.s.Merges(t.Context(), stagingRepo, started.ID)
				t.Fatalf("main failure writes = %+v, want one at %s with %v; journal=%+v err=%v", records.writes, commit, want, rows, err)
			}
		})
	}
}

// TestMergeBotWritesNoMainFailureRecordForAMergeIntoAnotherBranch checks that the main failure
// record never reads a squash that merged into another branch than the landing's as a commit of
// main, though it has the tested tree: its row records a refusal of its own kind, also where the
// squash carries another run's trailers. A squash on main that the bot refused for its trailers
// keeps its record, as the control of the same fixture.
func TestMergeBotWritesNoMainFailureRecordForAMergeIntoAnotherBranch(t *testing.T) {
	anotherRun := func(g *landingGitHub) {
		commit := g.commits[g.main]
		commit.Message += "\n\nTrain-Run: wrong-run"
		g.commits[g.main] = commit
	}
	for _, tc := range []struct {
		name, failure, kind string
		edit                func(g *landingGitHub)
		records             int
	}{
		{"merged_into_another_branch", "#1 merged into release, not " + botBranch, mergebot.RefusedAnotherBranch, func(g *landingGitHub) { g.pulls[1].base = "release" }, 0},
		{"another_branch_with_another_run", "#1 merged into release, not " + botBranch, mergebot.RefusedAnotherBranch, func(g *landingGitHub) {
			g.pulls[1].base = "release"
			anotherRun(g)
		}, 0},
		{"squash_on_main_with_another_run", noTrailers, mergebot.RefusedMergedOutside, anotherRun, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, records, finish := testerBuildStaging(t)
			r.group.Members = r.group.Members[:1]
			g.members = 1
			r.recordGroup(t)
			g.onMerge = func() {
				g.onMerge = nil
				tc.edit(g)
			}
			r.step(t)
			started := r.first(t)
			finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
			finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
			r.step(t)
			r.step(t)
			commit := g.pulls[1].mergeCommit
			rows, err := r.s.Merges(t.Context(), stagingRepo, started.ID)
			if err != nil || len(rows) != 1 || !rows[0].ConfirmedAt.IsZero() || rows[0].RefusedKind == "" || rows[0].Action != mergebot.MergeFailurePosted ||
				commit == "" || g.main != commit || landed(t, r) {
				t.Fatalf("fixture did not reach a refused squash at %s: failure=%q journal=%+v err=%v calls=%v", commit, landingFailure(t, r), rows, err, g.calls)
			}
			if failure := landingFailure(t, r); rows[0].RefusedKind != tc.kind || !strings.Contains(failure, tc.failure) {
				t.Errorf("the squash is refused as %s with the landing failure %q; want %s naming %q", rows[0].RefusedKind, failure, tc.kind, tc.failure)
			}
			for range 2 {
				if err := finishFailureRecords(t, r); err != nil {
					t.Fatal(err)
				}
			}
			if len(records.writes) != tc.records {
				t.Fatalf("main failure writes = %+v; want %d for a squash refused as %s", records.writes, tc.records, rows[0].RefusedKind)
			}
		})
	}
}

func TestMergeBotFoundBeforePostRetriesAnAtomicRefusal(t *testing.T) {
	r, g, _, finish := testerBuildStaging(t)
	r.group.Members = r.group.Members[:1]
	g.members = 1
	r.recordGroup(t)
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	g.mergeOutside(1)
	ctx := t.Context()
	if _, err := r.p.Exec(ctx, `create function reject_merge_refusal() returns trigger language plpgsql as $$
		begin
			if new.refused_kind = 'merged_outside_landing' then
				raise exception 'planted refusal write error';
			end if;
			return new;
		end $$;
		create trigger reject_merge_refusal before insert or update on merge_bot_merges
			for each row execute function reject_merge_refusal()`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if !strings.Contains(r.logs.String(), "planted refusal write error") {
		t.Fatalf("the refusal fault did not run: %s", r.logs.String())
	}
	before, err := r.s.Merges(ctx, stagingRepo, started.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(ctx, `drop trigger reject_merge_refusal on merge_bot_merges`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	r.step(t)
	rows, err := r.s.Merges(ctx, stagingRepo, started.ID)
	if len(before) != 0 || err != nil || len(rows) != 1 || !rows[0].ConfirmedAt.IsZero() ||
		rows[0].RefusedKind != mergebot.RefusedMergedOutside || landed(t, r) || len(g.posts()) != 0 {
		t.Fatalf("failed refusal left a journal intent or the retry accepted the outside squash: before=%+v after=%+v err=%v calls=%v", before, rows, err, g.calls)
	}
}

func TestMergeBotRedGroupByTester(t *testing.T) {
	requireDatabaseInCI(t)

	t.Run("github_passed_no_land", func(t *testing.T) {
		r, g := testerGitHubStaging(t, "success")
		r.step(t)
		r.step(t)
		s := r.first(t)
		if s.Tester != mergebot.TesterGitHub || s.Verdict != mergebot.StagingPassed || s.EndedAt.IsZero() || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
			t.Fatalf("staging = %+v; want a recorded pass of GitHub run 100 in stage mode", s)
		}
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("github_one_job_unrelated_failure_holds", func(t *testing.T) {
		r, g := testerGitHubStaging(t, "failure")
		r.g.failures[100] = testerGitHubFailure(t, testerUnrelatedTarget)
		requireGitHubFailureHeld(t, r, g, testerUnrelatedTarget)
	})

	t.Run("github_named_leaves", func(t *testing.T) {
		r, g := testerGitHubLeg(t, true)
		r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CICheck, Status: "in_progress"}}
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, testerReachedTarget, 2)
		s := r.first(t)
		if s.Tester != mergebot.TesterGitHub || s.EndedMode != mergebot.ModeStage || s.EndedAt.IsZero() || len(s.Halves) != 0 {
			t.Fatalf("staging = %+v; want a terminal stage verdict without splitting", s)
		}
		requireWholeTreeRecord(t, r, mergebot.CauseLeaves, []string{testerReachedTarget}, nil)

		r.step(t)
		all := r.all(t)
		if len(all) != 2 || all[1].Tester != mergebot.TesterGitHub || all[1].HalfOf != uuid.Nil ||
			!slices.Equal(stagedNumbers(all[1]), []int{1, 3, 4}) || len(all[1].Pushes) != 1 || all[1].Pushes[0].SentAt.IsZero() || len(r.builder.sent) != 2 {
			t.Fatalf("stagings = %+v, %d pushes sent; want one regroup with only #1, #3 and #4", all, len(r.builder.sent))
		}
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("github_missing_records_split", func(t *testing.T) {
		r, g := testerGitHubLeg(t, false)
		r.step(t)
		requireTesterSplit(t, r, mergebot.TesterGitHub, mergebot.ModeStage)
		requireWholeTreeRecord(t, r, mergebot.CauseVerdict("unknown"), nil, nil)
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("build_unrelated_failure_lands", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.step(t)
		started := r.first(t)
		finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		second := finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}

		result, _ := testerBuildResult(t, r, records, started, "failed", testerUnrelatedTarget)
		if len(result.FailedParts) != 1 || result.FailedParts[0].File == nil {
			t.Fatalf("result = %+v; want one accepted failed-target file", result)
		}
		part := result.FailedParts[0]
		if targets := part.File.Targets; len(targets) != 1 || targets[0].Label != testerUnrelatedTarget || !slices.Equal(targets[0].Records, []string{testerFailureRecord}) {
			t.Fatalf("failed targets = %+v; want %s with its failure record", targets, testerUnrelatedTarget)
		}
		evidence := testerSecondRunEvidence(t, r, second, testerUnrelatedTarget)
		if len(records.writes) != 1 {
			t.Fatalf("main failure writes = %+v; want one for %s with evidence %s", records.writes, testerUnrelatedTarget, evidence)
		}
		got := records.writes[0]
		want := map[string]string{testerUnrelatedTarget: evidence}
		if got.repo != stagingRepo || got.staging != started.ID || got.push != second.Pushes[1].N || got.commit != g.main || !maps.Equal(got.failures, want) {
			t.Fatalf("main failure write = %+v; want %s staging %s second run at merged commit %s with %v", got, stagingRepo, started.ID, g.main, want)
		}
	})

	t.Run("build_unrelated_failure_survives_auto_merge", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.group.Members = r.group.Members[:1]
		g.members = 1
		r.recordGroup(t)
		g.autoMerge[1] = true
		g.onMerge = func() {
			commit := g.commits[g.main]
			commit.Message += "\n\nTrain-Run: wrong-run"
			g.commits[g.main] = commit
		}
		r.step(t)
		started := r.first(t)
		finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		second := finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		r.step(t)
		r.step(t)
		commit := g.pulls[1].mergeCommit
		if !slices.Contains(g.calls, "auto-merge #1") || commit == "" || g.main != commit ||
			landed(t, r) || !strings.Contains(landingFailure(t, r), noTrailers) {
			t.Fatalf("fixture did not reach an unconfirmed auto-merge on main: commit=%q main=%q failure=%q calls=%v",
				commit, g.main, landingFailure(t, r), g.calls)
		}
		testerBuildResult(t, r, records, started, "failed", testerUnrelatedTarget)
		evidence := testerSecondRunEvidence(t, r, second, testerUnrelatedTarget)
		for range 2 {
			if err := finishFailureRecords(t, r); err != nil {
				t.Fatal(err)
			}
		}
		want := map[string]string{testerUnrelatedTarget: evidence}
		if len(records.writes) != 1 || records.writes[0].staging != started.ID || records.writes[0].push != second.Pushes[1].N ||
			records.writes[0].commit != commit || !maps.Equal(records.writes[0].failures, want) {
			t.Fatalf("main failure writes after auto-merge = %+v; want one at %s with %v", records.writes, commit, want)
		}
	})

	t.Run("build_base_match_lands", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		base := recordTesterBuildBase(t, r, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		started := r.first(t)
		finish(started, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
		_, events := testerBuildResult(t, r, records, started, "failed", testerReachedTarget)
		requireTesterBuildBase(t, events, base)
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
		if len(records.writes) != 0 {
			t.Fatalf("the base's known failure was reported as new: %+v", records.writes)
		}
	})

	t.Run("build_base_match_with_a_nul_lands", func(t *testing.T) {
		withNUL := func() *mergebot.FailedTargetsFile {
			file := testerBuildFailure(testerReachedTarget, "pkg/x.go")
			file.Targets[0].Records = []string{testerFailureRecord + "\x00 at a NUL"}
			return file
		}
		r, g, _, finish := testerBuildStaging(t)
		recordTesterBuildBase(t, r, withNUL())
		r.step(t)
		finish(r.first(t), withNUL())
		r.landSteps(t, g, 6)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	})

	t.Run("build_named_leaves", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.step(t)
		started := r.first(t)
		finish(started, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		finishSecondRun(t, r, finish, started, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, testerReachedTarget, 2)
		testerBuildResult(t, r, records, started, "failed", testerReachedTarget)

		r.step(t)
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || all[1].Tester != mergebot.TesterBuild || all[1].HalfOf != uuid.Nil ||
			!slices.Equal(stagedNumbers(all[1]), []int{1, 3, 4}) || len(all[1].Pushes) != 1 || all[1].Pushes[0].SentAt.IsZero() || len(r.builder.sent) != 3 {
			t.Fatalf("stagings = %+v, %d pushes sent; want the second run, then one regroup with only #1, #3 and #4", all, len(r.builder.sent))
		}
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("build_incomplete_records_split", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		r.step(t)
		started := r.first(t)
		file := testerBuildFailure(testerUnrelatedTarget, "z/z.go")
		file.Targets = append(file.Targets, file.Targets[0])
		finish(started, file)
		finishSecondRun(t, r, finish, started, file)
		r.step(t)
		requireTesterSplitAfter(t, r, mergebot.TesterBuild, mergebot.ModeLand, 2)

		result, events := testerBuildResult(t, r, records, started, "failed", testerUnrelatedTarget)
		parts := result.FailedParts
		if len(parts) != 1 || parts[0].File != nil || !strings.Contains(parts[0].DecodeError, testerUnrelatedTarget) {
			t.Fatalf("failed parts = %+v; want the failed part's repeated %s record rejected", parts, testerUnrelatedTarget)
		}
		testerFailureLink(t, r.b.BuildTester.Settings, events, parts[0].Job)
		requireNoTesterGitHubWrites(t, g)
	})

	t.Run("build_fix_group_lands", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		recordTesterBuildBase(t, r, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		r.step(t)
		started := r.first(t)
		finish(started, nil)
		r.step(t)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingPassed)
		testerBuildResult(t, r, records, started, "passed", "")
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
		if len(records.writes) != 0 {
			t.Fatalf("a passing fix group wrote failures: %+v", records.writes)
		}
	})

	t.Run("main_run_red_merges_on", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		next := r.group.Members[1]
		r.group.Members = r.group.Members[:1]
		g.members = 1
		r.recordGroup(t)
		r.step(t)
		first := r.first(t)
		finish(first, nil)
		r.step(t)
		r.step(t)
		landed := g.main
		if g.commits[landed].Tree != first.Tree || landed == first.SHA || len(g.merges()) != 1 {
			t.Fatalf("first landing = %s, %v; want exactly one merge to the staged tree", landed, g.merges())
		}
		testerBuildResult(t, r, records, first, "passed", "")
		intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, first.ID)
		if err != nil || len(intents) != 1 {
			t.Fatalf("main build intents = %+v, %v; want exactly one after landing", intents, err)
		}
		main := intents[0]
		if main.MainCommit != landed || main.MainBase != g.commits[landed].Parents[0] ||
			main.MainTree != g.commits[landed].Tree || main.Push <= first.Pushes[0].N {
			t.Fatalf("main intent = %+v; want distinct run of landed %s and its parent", main, landed)
		}
		tester := r.b.BuildTester
		requireSubmittedMainPlan(t, r, main)
		r.b.BuildTester = mergebot.RestartBuildTesterForTest(t, tester)
		failure := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		mainStaging := mergebot.Staging{Repo: stagingRepo, ID: first.ID, SHA: landed, BaseSHA: main.MainBase, Tree: main.MainTree,
			Tester: mergebot.TesterBuild, Pushes: []mergebot.StagingPush{{N: main.Push, SentAt: main.At, Ref: "refs/heads/main"}}}
		finish(mainStaging, failure)
		calls := slices.Clone(g.calls)
		r.b.Modes[stagingRepo], r.b.NewStagingTester = mergebot.ModeStage, mergebot.TesterGitHub
		mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
		if !slices.Equal(g.calls, calls) {
			t.Fatalf("recovering the owed main run in stage mode made GitHub writes: %v", g.calls)
		}
		r.b.Modes[stagingRepo], r.b.NewStagingTester = mergebot.ModeLand, mergebot.TesterBuild
		mainEvents, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, main.Push)
		if err != nil {
			t.Fatal(err)
		}
		mainRun := mergebot.BuildRunRef{Staging: first.ID, Push: main.Push}
		if runs, err := r.s.MainBuildRunsAt(t.Context(), stagingRepo, landed); err != nil || !slices.Equal(runs, []mergebot.BuildRunRef{mainRun}) {
			t.Fatalf("accepted main builds = %v, %v; want %v", runs, err, mainRun)
		}
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
		if len(records.writes) != 1 || records.writes[0].commit != landed || records.writes[0].push != main.Push {
			t.Fatalf("main failure writes = %+v; want only the landed full run", records.writes)
		}
		mainResult := slices.IndexFunc(mainEvents, func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildResult })
		if mainResult < 0 || slices.ContainsFunc(mainEvents[mainResult+1:], func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildResult }) {
			t.Fatalf("main build events = %+v; want precisely one accepted result", mainEvents)
		}
		result := mainEvents[mainResult]
		if result.Result != "failed" || result.Staging != first.ID || result.Push != main.Push ||
			result.MainCommit != landed || result.MainBase != main.MainBase || result.MainTree != main.MainTree || result.MissingTestOutput != "" ||
			result.TargetReportsDigest != "" || len(records.targetReports) != 1 {
			t.Fatalf("main result = %+v, group publications = %v; want the distinct main receipt without a group publication", result, slices.Sorted(maps.Keys(records.targetReports)))
		}
		parts := result.FailedParts
		if len(parts) != 1 || records.writes[0].failures[testerReachedTarget] != testerFailureLink(t, tester.Settings, mainEvents, parts[0].Job) {
			t.Fatalf("main failure record did not use the exact accepted part: %+v", records.writes[0])
		}

		g.applied = nil
		r.group.BaseSHA = landed
		r.group.Members = []mergebot.Member{next}
		r.recordGroup(t)
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || all[1].BaseSHA != landed {
			t.Fatalf("stagings = %+v; want the next staging on red main %s", all, landed)
		}
		second := all[1]
		finish(second, failure)
		r.step(t)
		r.step(t)
		all = r.all(t)
		if all[1].Verdict != mergebot.StagingLands || all[1].EndedAt.IsZero() || g.main == landed ||
			!slices.Equal(g.merges(), []string{"merge #1 head-1", "merge #2 head-2"}) {
			t.Fatalf("next staging = %+v, main = %s, merges = %v; want only the next tested head merged", all[1], g.main, g.merges())
		}
		_, events := testerBuildResult(t, r, records, second, "failed", testerReachedTarget)
		if len(records.targetReports) != 2 {
			t.Fatalf("group publications = %v; want one from each staging", slices.Sorted(maps.Keys(records.targetReports)))
		}
		requireTesterBuildBase(t, events, mainRun)
	})
}

func requireSubmittedMainPlan(t *testing.T, r *stagingRig, main mergebot.BuildEvent) {
	t.Helper()
	submitted, err := r.s.BuildEvents(t.Context(), main.Repo, main.Staging, main.Push)
	if err != nil {
		t.Fatal(err)
	}
	var plan mergebot.BuildEvent
	plans := 0
	for _, event := range submitted {
		if event.Kind == mergebot.BuildJobIntent && event.Role == mergebot.BuildRolePlan {
			plan = event
			plans++
		}
	}
	if plans != 1 {
		t.Fatalf("the landed main intent submitted %d plan Jobs before worker evidence; want one", plans)
	}
	idx := slices.IndexFunc(submitted, func(event mergebot.BuildEvent) bool {
		return event.Kind == mergebot.BuildJobCreated && event.Job == plan.Job && event.UID != ""
	})
	if idx < 0 {
		t.Fatalf("the landed main intent has no accepted manager create for its plan Job %q", plan.Job)
	}
	created := submitted[idx]
	tester := r.b.BuildTester
	job, found, err := tester.Manager.GetJob(t.Context(), created.Name)
	if err != nil || !found || job.UID != created.UID || plan.Token == "" ||
		job.Labels[tester.Settings.TokenLabel] != plan.Token {
		t.Fatalf("the manager did not hold the exact main plan Job: journal=%+v job=%+v found=%t err=%v", created, job, found, err)
	}
	ref, command := mergebot.BuildPlanCheckoutForTest(t, tester, created.Name)
	if ref != main.MainCommit || !strings.HasPrefix(command, "MB_ROLE='plan'\n") ||
		!strings.Contains(command, "\nMB_BASE='"+main.MainBase+"'\n") {
		t.Fatalf("the manager request did not pin the landed squash %q and its first parent %q: ref=%q", main.MainCommit, main.MainBase, ref)
	}
}

func TestMergeBotRecordsLostMainBuildAsUnknownWithoutRelaunch(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, _, finish := testerBuildStaging(t)
	r.step(t)
	first := r.first(t)
	finish(first, nil)
	r.step(t)
	r.landSteps(t, g, 4)
	intent := requireActualMainIntent(t, r, g, g.main)
	events, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, intent.Push)
	if err != nil {
		t.Fatal(err)
	}
	plan := slices.IndexFunc(events, func(e mergebot.BuildEvent) bool {
		return e.Kind == mergebot.BuildJobIntent && e.Role == mergebot.BuildRolePlan
	})
	if plan < 0 {
		t.Fatalf("no plan Job for the confirmed main run: %+v", events)
	}
	created := slices.IndexFunc(events, func(e mergebot.BuildEvent) bool {
		return e.Kind == mergebot.BuildJobCreated && e.Job == events[plan].Job
	})
	if created < 0 || events[created].UID == "" {
		t.Fatalf("no manager create receipt for the confirmed main plan Job: %+v", events)
	}
	const reason = "the manager Job stopped producing evidence"
	if err := r.s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: stagingRepo, Staging: first.ID,
		Push: intent.Push, Kind: mergebot.BuildJobLost, Job: events[plan].Job, Reason: reason}); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	r.step(t)
	after, err := r.s.BuildEvents(t.Context(), stagingRepo, first.ID, intent.Push)
	if err != nil || len(after) != len(events)+3 {
		t.Fatalf("a lost main run should retain its loss, guarded deletion and one result without resubmitting: before=%+v after=%+v err=%v", events, after, err)
	}
	lost, deleted, result := after[len(events)], after[len(events)+1], after[len(events)+2]
	if lost.Kind != mergebot.BuildJobLost || lost.Job != events[plan].Job || lost.Reason != reason ||
		deleted.Kind != mergebot.BuildJobDeleted || deleted.Job != lost.Job ||
		deleted.Name != events[created].Name || deleted.UID != events[created].UID {
		t.Fatalf("lost main plan journaled %+v and %+v; want the exact plan loss and UID-guarded deletion", lost, deleted)
	}
	if result.Kind != mergebot.BuildResult || result.Result != "none" || !strings.Contains(result.Reason, reason) ||
		result.MainCommit != intent.MainCommit || result.MainBase != intent.MainBase || result.MainTree != intent.MainTree {
		t.Fatalf("lost main result = %+v; want its exact identity and diagnostic", result)
	}
	if found, err := r.s.MainBuildRunsAt(t.Context(), stagingRepo, intent.MainCommit); err != nil || len(found) != 0 {
		t.Fatalf("lost main build supplied base evidence: %v, %v", found, err)
	}
	if log := r.logs.String(); !strings.Contains(log, "landed main build has no accepted result") || !strings.Contains(log, reason) {
		t.Fatalf("the lost main run should be diagnosed as unknown: %s", log)
	}
}

func TestMergeBotRedGroupRetriesTheFailureRecordAfterMerging(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	records.refuse = true
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.step(t)
	r.landSteps(t, g, 4)
	requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	_ = finishFailureRecords(t, r)
	if records.attempts == 0 || len(records.writes) != 0 {
		t.Fatalf("while the failure document refused writes: attempts=%d writes=%v", records.attempts, records.writes)
	}
	records.refuse = false
	for range 2 {
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(records.writes) != 1 || records.writes[0].commit != g.main || records.writes[0].staging != started.ID || len(g.merges()) != len(started.Members) {
		t.Fatalf("retry wrote %+v and called merges %v", records.writes, g.merges())
	}
}

func TestMergeBotRedGroupKeepsTheFailureRecordAfterMainMoves(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.landSteps(t, g, 4)
	requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	landed := g.main
	g.pushMain()
	if landed == g.main {
		t.Fatal("the control did not advance main after the confirmed landing")
	}
	r.b = &mergebot.Bot{Stagings: records, StagingGitHub: g, Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}}
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 1 || records.writes[0].commit != landed {
		t.Fatalf("confirmed landing at %s received no private record after main advanced: %+v", landed, records.writes)
	}
}

func TestMergeBotRedGroupOnlyRecordsTheRecoveredLastSquashAfterConfirmation(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	var landed string
	records.beforeConfirm = func(layers []mergebot.MergeLayer) error {
		for _, layer := range layers {
			if layer.Number == 4 {
				landed = layer.Commit
				records.beforeConfirm = nil
				return fmt.Errorf("the process stopped before recording the last merge")
			}
		}
		return nil
	}
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.step(t)
	if len(g.merges()) != len(started.Members) || landed == "" || g.main != landed || !r.first(t).EndedAt.IsZero() {
		t.Fatalf("control did not interrupt the last confirmation: merges=%v main=%s landed=%s", g.merges(), g.main, landed)
	}
	calls := slices.Clone(g.calls)
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 0 || !slices.Equal(g.calls, calls) || !r.first(t).EndedAt.IsZero() {
		t.Fatalf("the reporter handled an unsettled landing: records=%+v writes=%v", records.writes, g.calls)
	}
	posts, merges := g.posts(), g.merges()
	r.landSteps(t, g, 4)
	requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	if !slices.Equal(g.posts(), posts) || !slices.Equal(g.merges(), merges) {
		t.Fatalf("confirming the last squash repeated a GitHub write: posts=%v merges=%v", g.posts(), g.merges())
	}
	calls = slices.Clone(g.calls)
	r.b = &mergebot.Bot{Stagings: records, StagingGitHub: g, Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}}
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 1 || records.writes[0].commit != landed || !slices.Equal(g.calls, calls) {
		t.Fatalf("the confirmed landing gave records=%+v and GitHub writes=%v, want a record at %s with no new GitHub write", records.writes, g.calls, landed)
	}
}

func TestMergeBotRedGroupRecoversTheLastSquashInStageMode(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	var landed string
	records.beforeConfirm = func(layers []mergebot.MergeLayer) error {
		for _, layer := range layers {
			if layer.Number == 4 {
				landed = layer.Commit
				records.beforeConfirm = nil
				g.pushMain()
				return fmt.Errorf("the process stopped before recording the last merge")
			}
		}
		return nil
	}
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.landSteps(t, g, len(started.Members))
	if len(g.merges()) != len(started.Members) || landed == "" || g.main == landed {
		t.Fatalf("control did not interrupt confirmation after the last merge: merges=%v main=%s landed=%s", g.merges(), g.main, landed)
	}
	posts, merges := g.posts(), g.merges()
	r.b.Modes[stagingRepo] = mergebot.ModeStage
	r.step(t)
	if !slices.Equal(g.posts(), posts) || !slices.Equal(g.merges(), merges) {
		t.Fatalf("recovering the last squash in stage mode sent new GitHub writes: %v", g.calls)
	}
	r.b = &mergebot.Bot{Stagings: records, StagingGitHub: g, Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}}
	calls := slices.Clone(g.calls)
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 1 || records.writes[0].commit != landed || !slices.Equal(g.calls, calls) {
		t.Fatalf("stage-mode recovery wrote %+v and called GitHub writes %v, want a record at %s and no additional GitHub writes", records.writes, g.calls, landed)
	}
}

func TestMergeBotStageRecoveryRejectsAnInvalidFinalSquashTrailer(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	var landed string
	records.beforeConfirm = func(layers []mergebot.MergeLayer) error {
		if layer := layers[len(layers)-1]; layer.Number == 4 {
			landed = layer.Commit
			return fmt.Errorf("the process stopped before recording the last merge")
		}
		return nil
	}
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.landSteps(t, g, len(started.Members))
	if landed == "" || landed != g.main || len(g.merges()) != len(started.Members) {
		t.Fatalf("the last squash did not reach the confirmation boundary: main=%s last=%s calls=%v", g.main, landed, g.calls)
	}
	records.beforeConfirm = nil
	commit := g.commits[landed]
	commit.Message = "Squash with the wrong run\n\nTrain-Run: wrong-run"
	g.commits[landed] = commit
	r.b.Modes[stagingRepo] = mergebot.ModeStage
	r.step(t)
	actions, err := r.s.Merges(t.Context(), stagingRepo, started.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != len(started.Members) || !actions[len(actions)-1].ConfirmedAt.IsZero() || landingFailure(t, r) == "" {
		t.Fatalf("stage recovery confirmed a squash with the wrong run: actions=%+v failure=%q", actions, landingFailure(t, r))
	}
}

func TestMergeBotBuildServiceRollback(t *testing.T) {
	requireDatabaseInCI(t)
	for _, tc := range []struct {
		name string
		next bool
	}{
		{name: "rollback_inflight_build_staging"},
		{name: "rollback_next_staging_new", next: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, records, finish := testerBuildStaging(t)
			r.step(t)
			started := r.first(t)
			if started.Tester != mergebot.TesterBuild || len(started.Pushes) != 1 ||
				len(r.builder.sent) != 1 || r.builder.sent[0].Ref != started.Pushes[0].Ref {
				t.Fatalf("first staging %s with tester %q, sent %v; want one recorded build-service push", started.ID, started.Tester, r.builder.sent)
			}
			r.b.Modes[stagingRepo], r.b.NewStagingTester = mergebot.ModeStage, mergebot.TesterGitHub
			finish(started, nil)
			r.step(t)
			finished := r.first(t)
			if finished.ID != started.ID || finished.Tester != mergebot.TesterBuild || finished.Verdict != mergebot.StagingPassed ||
				finished.EndedMode != mergebot.ModeStage || finished.EndedAt.IsZero() || len(r.builder.sent) != 1 {
				t.Fatalf("after rollback: staging %s with tester %q, verdict %q in mode %q, sent %v; want the build staging to pass in stage mode without another push",
					finished.ID, finished.Tester, finished.Verdict, finished.EndedMode, r.builder.sent)
			}
			testerBuildResult(t, r, records, started, "passed", "")
			requireNoTesterGitHubWrites(t, g)
			if !tc.next {
				return
			}

			const baseWithTrigger = "base-with-staging-trigger"
			r.group.BaseSHA = baseWithTrigger
			r.recordGroup(t)
			r.step(t)
			all := r.all(t)
			if len(all) != 2 || len(r.builder.sent) != 2 {
				t.Fatalf("after restoring the trigger: %d stagings, %d pushes; want a new staging and push", len(all), len(r.builder.sent))
			}
			next := all[1]
			push := r.builder.sent[1]
			if next.ID == started.ID || next.Tester != mergebot.TesterGitHub || next.BaseSHA != baseWithTrigger ||
				push.Base != baseWithTrigger || !strings.HasPrefix(push.Ref, "automation/merge-bot/") {
				t.Fatalf("next staging %s with tester %q at base %q, push to %q from base %q; want a new GitHub staging on %s",
					next.ID, next.Tester, next.BaseSHA, push.Ref, push.Base, baseWithTrigger)
			}
			r.g.noRuns = false
			r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 201, Attempt: 1, Completed: true}, Branch: push.Ref}}
			r.g.jobs[201] = []mergebot.RunJob{{Name: mergebot.CICheck, HeadSHA: next.SHA, Status: "completed", Conclusion: "success"}}
			r.step(t)
			next = r.all(t)[1]
			if next.Verdict != mergebot.StagingPassed || next.EndedAt.IsZero() || len(next.Pushes) != 1 || next.Pushes[0].Run != 201 {
				t.Fatalf("next staging = %+v; want the pass of GitHub run 201", next)
			}
		})
	}
}

func TestMergeBotRedGroupKeepsTheAcceptedEvidenceLocation(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	second := finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.step(t)
	testerBuildResult(t, r, records, started, "failed", testerUnrelatedTarget)
	want := testerSecondRunEvidence(t, r, second, testerUnrelatedTarget)
	r.b.BuildTester.Settings.Bucket = "other-bucket"
	r.b.BuildTester.Settings.Prefix = "other-prefix/"
	r.b.WindowLease = lease
	r.step(t)
	r.landSteps(t, g, 4)
	requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 1 || records.writes[0].failures[testerUnrelatedTarget] != want {
		t.Fatalf("private record = %+v, want accepted object %s", records.writes, want)
	}
}

func TestMergeBotRedGroupLandingDoesNotWriteTheDocument(t *testing.T) {
	requireDatabaseInCI(t)
	r, g, records, finish := testerBuildStaging(t)
	r.step(t)
	started := r.first(t)
	finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	finishSecondRun(t, r, finish, started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
	r.step(t)
	r.landSteps(t, g, 4)
	requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	if records.attempts != 0 {
		t.Fatalf("the staging step tried %d private document writes before the record worker ran", records.attempts)
	}
	if err := finishFailureRecords(t, r); err != nil {
		t.Fatal(err)
	}
	if len(records.writes) != 1 {
		t.Fatalf("record worker writes = %+v, want one", records.writes)
	}
}

func finishFailureRecords(t *testing.T, r *stagingRig) error {
	t.Helper()
	return r.b.RecordMainFailureStep(t.Context(), stagingRepo)
}

func finishSecondRun(t *testing.T, r *stagingRig, finish func(mergebot.Staging, *mergebot.FailedTargetsFile), first mergebot.Staging, failed *mergebot.FailedTargetsFile) mergebot.Staging {
	t.Helper()
	for range 3 {
		s := stagingByID(t, r, first.ID)
		if len(s.Pushes) == 2 && !s.Pushes[1].SentAt.IsZero() {
			if s.Verdict != "" || s.Pushes[1].Reason != mergebot.PushSecondRun || len(s.Pushes[1].Named) == 0 {
				t.Fatalf("staging = %+v; want a sent second run with no verdict", s)
			}
			finish(s, failed)
			return s
		}
		r.step(t)
	}
	t.Fatalf("staging = %+v; want a sent second run; %s", stagingByID(t, r, first.ID), r.logs.String())
	return mergebot.Staging{}
}

func testerSecondRunEvidence(t *testing.T, r *stagingRig, s mergebot.Staging, label string) string {
	t.Helper()
	push := s.Pushes[len(s.Pushes)-1].N
	events, err := r.s.BuildEvents(t.Context(), s.Repo, s.ID, push)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind != mergebot.BuildResult {
			continue
		}
		for _, part := range e.FailedParts {
			if part.File != nil && slices.ContainsFunc(part.File.Targets, func(target mergebot.FailedTarget) bool { return target.Label == label }) {
				return testerFailureLink(t, r.b.BuildTester.Settings, events, part.Job)
			}
		}
	}
	t.Fatalf("push %d of staging %s has no failed part for %s: %+v", push, s.ID, label, events)
	return ""
}

func stagingByID(t *testing.T, r *stagingRig, id uuid.UUID) mergebot.Staging {
	t.Helper()
	for _, s := range r.all(t) {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no staging %s", id)
	return mergebot.Staging{}
}

func testerGitHubStaging(t *testing.T, conclusion string) (*stagingRig, *landingGitHub) {
	t.Helper()
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.NewStagingTester = mergebot.TesterGitHub
	job := mergebot.RunJob{Name: mergebot.CICheck, HeadSHA: "sha", Status: "completed", Conclusion: conclusion, Steps: 1}
	if conclusion == "failure" {
		job.FailedSteps, job.FailedInGroupsStep = 1, true
	}
	r.g.jobs[100] = []mergebot.RunJob{job}
	return r, g
}

func testerGitHubLeg(t *testing.T, artifact bool) (*stagingRig, *landingGitHub) {
	t.Helper()
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.NewStagingTester = mergebot.TesterGitHub
	setupEvidence(t, r, mergebot.FailedTargetsStep, "", artifact)
	return r, g
}

func testerGitHubFailure(t *testing.T, label string) mergebot.RunFailures {
	t.Helper()
	bep := fmt.Sprintf(`{"id":{"started":{}},"started":{"uuid":"d6250b80-231d-4d24-9bd9-f634c58ce028","command":"test"}}
{"id":{"testSummary":{"label":%q,"configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":1,"runCount":1,"attemptCount":1}}
{"id":{"buildFinished":{}},"children":[{"buildMetrics":{}}],"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}
{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`, label)
	file, err := mergebot.FailedTargetsFromBEP(strings.NewReader(bep))
	if err != nil || file == nil {
		t.Fatalf("one-job Bazel evidence = %+v, %v", file, err)
	}
	file.OOMKills = &mergebot.OOMKills{Machine: new(0)}
	return wholeTreeFailures(mergebot.CICheck, file)
}

func requireGitHubFailureHeld(t *testing.T, r *stagingRig, g *landingGitHub, label string) {
	t.Helper()
	r.step(t)
	requireTesterSplit(t, r, mergebot.TesterGitHub, mergebot.ModeStage)
	requireWholeTreeRecord(t, r, mergebot.CauseSplits, []string{label}, nil)
	requireNoTesterGitHubWrites(t, g)
}

func requireTesterSplit(t *testing.T, r *stagingRig, tester, mode string) {
	t.Helper()
	requireTesterSplitAfter(t, r, tester, mode, 1)
}

func requireTesterSplitAfter(t *testing.T, r *stagingRig, tester, mode string, pushes int) {
	t.Helper()
	requireDepartures(t, r, mergebot.StagingSplits)
	s := r.first(t)
	if s.Tester != tester || s.EndedMode != mode || s.EndedAt.IsZero() || len(s.Pushes) != pushes || len(s.Cancels) != 0 ||
		!reflect.DeepEqual(s.Halves, [][]int{{1, 2}, {3, 4}}) {
		t.Fatalf("staging = %+v; want %s to split after %d runs in %s, into #1 and #2, then #3 and #4", s, tester, pushes, mode)
	}
}

func requireNoTesterGitHubWrites(t *testing.T, g *landingGitHub) {
	t.Helper()
	if merges, posts := g.merges(), g.posts(); len(merges) != 0 || len(posts) != 0 || g.main != "base" {
		t.Fatalf("main = %s, merges = %v, check writes = %v; want main unchanged and no merge or check writes", g.main, merges, posts)
	}
}

func testerBuildFailure(label, input string) *mergebot.FailedTargetsFile {
	return &mergebot.FailedTargetsFile{
		Version:      mergebot.FailedTargetsVersion,
		Complete:     true,
		GlobalNames:  []string{"MODULE.bazel"},
		Packages:     []string{"", "pkg", "other", "z"},
		BazelOptions: []string{"--config=ci"},
		LegDefects:   &[]string{},
		Targets: []mergebot.FailedTarget{{
			Label: label, Status: "FAILED", Inputs: []string{path.Dir(input) + "/BUILD.bazel", input}, Records: []string{testerFailureRecord},
		}},
	}
}

type testerMainFailureWrite struct {
	repo     string
	staging  uuid.UUID
	push     int
	commit   string
	failures map[string]string
}

type testerMainFailureStore struct {
	*mergebotstore.Store
	writes        []testerMainFailureWrite
	flaky         []testerMainFailureWrite
	attempts      int
	refuse        bool
	realWriter    bool
	beforeConfirm func([]mergebot.MergeLayer) error
	beforePush    func(mergebot.StagingPush) error
	alterPush     func(*mergebot.StagingPush)
	targetReports map[string]json.RawMessage
}

func (s *testerMainFailureStore) RecordMainFailures(ctx context.Context, repo string, batch mergebot.MainFailureBatch, failures map[string]string) error {
	s.attempts++
	if s.refuse {
		return fmt.Errorf("the configured failure document is unavailable")
	}
	write := testerMainFailureWrite{repo, batch.Run.Staging, batch.Run.Push, batch.Commit, maps.Clone(failures)}
	if batch.Flaky {
		s.flaky = append(s.flaky, write)
	} else {
		s.writes = append(s.writes, write)
	}
	if s.realWriter {
		return s.Store.RecordMainFailures(ctx, repo, batch, failures)
	}
	return nil
}

func (s *testerMainFailureStore) ConfirmMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, found bool) error {
	if s.beforeConfirm != nil {
		if err := s.beforeConfirm(layers); err != nil {
			return err
		}
	}
	return s.Store.ConfirmMerge(ctx, id, layers, found)
}

func (s *testerMainFailureStore) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, run int64, push mergebot.StagingPush) (bool, error) {
	if s.beforePush != nil {
		if err := s.beforePush(push); err != nil {
			return false, err
		}
	}
	if s.alterPush != nil {
		s.alterPush(&push)
	}
	return s.Store.IntendPush(ctx, repo, id, after, run, push)
}

func testerBuildStaging(t *testing.T) (*stagingRig, *landingGitHub, *testerMainFailureStore, func(mergebot.Staging, *mergebot.FailedTargetsFile)) {
	t.Helper()
	return testerBuildStagingOn(t, newStagingRig(t))
}

func testerBuildStagingWith(t *testing.T, builds ...string) (*stagingRig, *landingGitHub, *testerMainFailureStore, func(mergebot.Staging, *mergebot.FailedTargetsFile)) {
	t.Helper()
	return testerBuildStagingBuilds(t, newStagingRig(t), builds)
}

// testerBuildStagingOn wires r, whose group may hold the stacks given, to land by the build tester.
func testerBuildStagingOn(t *testing.T, r *stagingRig, stacks ...[]int) (*stagingRig, *landingGitHub, *testerMainFailureStore, func(mergebot.Staging, *mergebot.FailedTargetsFile)) {
	t.Helper()
	return testerBuildStagingBuilds(t, r, nil, stacks...)
}

func testerBuildStagingBuilds(t *testing.T, r *stagingRig, builds []string, stacks ...[]int) (*stagingRig, *landingGitHub, *testerMainFailureStore, func(mergebot.Staging, *mergebot.FailedTargetsFile)) {
	t.Helper()
	g := wireLandingGitHub(r, stacks...)
	records := &testerMainFailureStore{Store: r.s, targetReports: map[string]json.RawMessage{}}
	r.b.Stagings = records
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.NewStagingTester = mergebot.TesterBuild
	r.g.noRuns = true
	tester, finish := mergebot.NewBuildLandingRigWithBuildTargetsForTest(t, r.s, []string{"--config=ci"}, builds, testerReachedTarget, testerUnrelatedTarget)
	tester.MainRunsAt = r.s.MainBuildRunsAt
	publish := tester.PublishTargetReports
	tester.PublishTargetReports = func(ctx context.Context, repo, run, commit string, body []byte) error {
		if err := publish(ctx, repo, run, commit, body); err != nil {
			return err
		}
		if _, ok := records.targetReports[run]; ok {
			return fmt.Errorf("published reports twice for staging run %s", run)
		}
		records.targetReports[run] = slices.Clone(body)
		return nil
	}
	r.b.BuildTester = tester
	return r, g, records, finish
}

func recordTesterBuildBase(t *testing.T, r *stagingRig, file *mergebot.FailedTargetsFile) mergebot.BuildRunRef {
	t.Helper()
	return recordTesterBuildBaseOn(t, r, file, "earlier")
}

func recordTesterBuildBaseOn(t *testing.T, r *stagingRig, file *mergebot.FailedTargetsFile, mainBase string) mergebot.BuildRunRef {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings
		(repo,id,group_id,base_sha,members,sha,tree,commits,started_at,ended_at,started_mode,ended_mode,verdict,tester)
		values ($1,$2,$3,'earlier','[{"number":99,"head":"prior-head"}]','earlier-staging-tip','base-tree','["earlier-staging-tip"]',now()-interval '2 days',now()-interval '1 day','land','land','lands','build')`,
		stagingRepo, id, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.p.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at)
		values ($1,$2,1,$3,'first',now()-interval '2 days')`, stagingRepo, id, "automation/merge-bot-build/"+id.String()+"/1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.p.Exec(t.Context(), `insert into merge_bot_merges (repo,staging,action,main_before,confirmed_at,layers)
		values ($1,$2,'found_done','earlier',now()-interval '1 day',
			jsonb_build_array(jsonb_build_object('number',99,'head','prior-head','commit',$3::text,'parent','earlier','tree','base-tree')))`,
		stagingRepo, id, r.group.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	ref := mergebot.BuildRunRef{Staging: id, Push: 2}
	intent := mergebot.BuildEvent{Repo: stagingRepo, Staging: id, Push: ref.Push, Kind: mergebot.BuildMainIntent,
		MainCommit: r.group.BaseSHA, MainBase: mainBase, MainTree: "base-tree"}
	if err := r.s.AppendBuildEvent(t.Context(), intent); err != nil {
		t.Fatal(err)
	}
	result := intent
	result.Kind, result.Result = mergebot.BuildResult, "failed"
	result.FailedParts = []mergebot.BuildFailedPart{{Job: "base-p2", File: file}}
	if err := r.s.AppendBuildEvent(t.Context(), result); err != nil {
		t.Fatal(err)
	}
	return ref
}

func requireTesterBuildBase(t *testing.T, events []mergebot.BuildEvent, base mergebot.BuildRunRef) {
	t.Helper()
	want := []mergebot.BuildRunRef{base}
	for _, event := range events {
		if cause := event.Cause; cause != nil {
			if !slices.Equal(cause.BaseBuilds, want) || len(cause.Omitted) != 1 ||
				cause.Omitted[0].Label != testerReachedTarget || !slices.Equal(cause.Omitted[0].BaseBuilds, want) {
				t.Fatalf("recorded cause = %+v; want %s omitted using %+v", cause, testerReachedTarget, want)
			}
			return
		}
	}
	t.Fatal("the build journal did not retain the accepted cause")
}

func requireBuildTesterLanding(t *testing.T, r *stagingRig, g *landingGitHub, verdict mergebot.StagingVerdict) {
	t.Helper()
	requireDepartures(t, r, verdict)
	s := r.first(t)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if merges := g.merges(); !slices.Equal(merges, want) {
		t.Fatalf("merge calls = %v; want %v; %s", merges, want, r.logs.String())
	}
	if s.Tester != mergebot.TesterBuild || s.EndedAt.IsZero() || landingFailure(t, r) != "" || g.main == s.BaseSHA || g.commits[g.main].Tree != s.Tree {
		t.Fatalf("build staging = %+v, main = %s (%+v); want successful landing on the tested tree; %s", s, g.main, g.commits[g.main], r.logs.String())
	}
	for _, head := range []string{"head-1", "head-2", "head-3", "head-4"} {
		if got := g.check(head); got != "success" {
			t.Fatalf("merge-bot check on %s = %q; want success", head, got)
		}
	}
}

func testerBuildResult(t *testing.T, r *stagingRig, records *testerMainFailureStore, staging mergebot.Staging, want, failedTarget string) (mergebot.BuildEvent, []mergebot.BuildEvent) {
	t.Helper()
	if len(staging.Pushes) != 1 {
		t.Fatalf("staging pushes = %+v; want one Build Service run", staging.Pushes)
	}
	push := staging.Pushes[0].N
	events, err := r.s.BuildEvents(t.Context(), staging.Repo, staging.ID, push)
	if err != nil {
		t.Fatal(err)
	}
	var results []mergebot.BuildEvent
	for _, e := range events {
		if e.Kind == mergebot.BuildResult {
			results = append(results, e)
		}
	}
	if len(results) != 1 || results[0].Result != want {
		t.Fatalf("build results = %+v; want exactly one %q result; %s", results, want, r.logs.String())
	}
	run := fmt.Sprintf("%s/%d", staging.ID, push)
	body := records.targetReports[run]
	result := results[0]
	if len(body) == 0 || result.TargetReportsDigest != fmt.Sprintf("%x", sha256.Sum256(body)) ||
		result.Staging != staging.ID || result.Push != push || result.MainCommit != "" || result.MissingTestOutput != "" {
		t.Fatalf("build result = %+v, report bytes for %s = %s; want the accepted group publication", result, run, body)
	}
	var batch mergebot.BuildTargetReportBatch
	if err := json.Unmarshal(body, &batch); err != nil {
		t.Fatal(err)
	}
	members := make([]mergebot.BuildReportMember, 0, len(staging.Members))
	for _, member := range staging.Members {
		members = append(members, mergebot.BuildReportMember{Number: member.Number, Head: member.Head})
	}
	targets := []string{testerReachedTarget, testerUnrelatedTarget}
	expected := mergebot.BuildTargetReportBatch{
		Run: run, Commit: staging.SHA,
		Selection: &mergebot.BuildTargetSelection{
			Commit: staging.SHA, Base: staging.BaseSHA, Reached: targets, Universe: targets, NotSelected: []string{}, Members: members,
		},
	}
	for _, target := range targets {
		status := "PASSED"
		if target == failedTarget {
			status = "FAILED"
		}
		expected.Reports = append(expected.Reports, mergebot.BuildTargetReport{
			Target: target, Result: status, Members: members,
			Cases: []mergebot.BuildTestCase{{Name: "fixture.WorkerTest.TestReportCase", Status: status}},
		})
	}
	if !reflect.DeepEqual(batch, expected) {
		t.Fatalf("published target reports = %s; want selection %+v and reports %+v", body, expected.Selection, expected.Reports)
	}
	return result, events
}

func testerFailureLink(t *testing.T, settings mergebot.BuildSettings, events []mergebot.BuildEvent, job string) string {
	t.Helper()
	for _, e := range events {
		if e.Kind == mergebot.BuildEvidence && e.Job == job {
			for _, object := range e.Objects {
				if object.Name == mergebot.BuildFailedObject && object.Generation > 0 {
					return fmt.Sprintf("https://console.cloud.google.com/storage/browser/_details/%s/%s/%s/failed-targets.json;generation=%d",
						settings.Bucket, strings.Trim(settings.Prefix, "/"), job, object.Generation)
				}
			}
		}
	}
	t.Fatalf("job %q had no accepted failed-targets.json generation", job)
	return ""
}
