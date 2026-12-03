package delivery

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestADeployHistoryReadAFewRunsAtATimeAnswersWhatOneReadAnswers: ReadDeployHistory hands each
// repository's runs to the readers of their jobs a few at a time while it lists on, so every
// repository's deploy runs on main and their jobs of the names asked, each list's last short
// handful of runs among them, come back as ReadHistoryRows' one read answers them, and no run of
// another branch or kind, nor a job of another name.
func TestADeployHistoryReadAFewRunsAtATimeAnswersWhatOneReadAnswers(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	began := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	branch, event, other := "main", "push", "feature"
	success := DeliveryJobConclusionSuccess
	repos := []string{"acme/widgets", "acme/gadgets"}
	for r, repo := range repos {
		for i := range 7 {
			id := int64(1000*(r+1) + i)
			at := began.Add(time.Duration(i) * time.Hour)
			done := at.Add(10 * time.Minute)
			run := DeliveryRun{Repo: repo, RunID: id, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("sha%d", id), HeadCommitAt: at,
				StartedAt: at, URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id), HeadBranch: &branch, Event: &event}
			switch i {
			case 3:
				run.HeadBranch = &other
			case 5:
				run.Kind = DeliveryRunKindPRChecks
			}
			if err := UpsertRun(ctx, pool, run); err != nil {
				t.Fatalf("UpsertRun %d: %v", id, err)
			}
			var jobs []DeliveryRunJob
			for _, name := range []string{"apply", "plan", "notify"} {
				if name == "plan" && i%2 == 0 {
					continue
				}
				jobs = append(jobs, DeliveryRunJob{Repo: repo, RunID: id, Name: name, StartedAt: &at, CompletedAt: &done, Conclusion: &success})
			}
			if err := UpsertRunJobs(ctx, pool, repo, id, jobs, true); err != nil {
				t.Fatalf("UpsertRunJobs %d: %v", id, err)
			}
		}
	}
	names := []string{"apply", "plan"}
	want, err := ReadHistoryRows(ctx, pool, repos, names, began.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("ReadHistoryRows: %v", err)
	}
	got, _, err := ReadDeployHistory(ctx, pool, repos, names, 3, 2)
	if err != nil {
		t.Fatalf("ReadDeployHistory: %v", err)
	}
	for _, repo := range repos {
		if runs := len(want.Deploys[repo].Runs); runs != 5 {
			t.Fatalf("ReadHistoryRows read %d deploy runs on main of %s, want 5", runs, repo)
		}
		if !reflect.DeepEqual(got[repo], want.Deploys[repo]) {
			t.Errorf("ReadDeployHistory of %s read %d runs with the jobs of %d, ReadHistoryRows %d runs with the jobs of %d:\n%+v\nwant %+v",
				repo, len(got[repo].Runs), len(got[repo].Jobs), len(want.Deploys[repo].Runs), len(want.Deploys[repo].Jobs), got[repo], want.Deploys[repo])
		}
	}
}

// TestADeployHistoryReadForContainmentGivesTheSameContainmentAsTheFullRead:
// ReadDeployHistoryForContainment reads, of each deploy run on main, the fields the settings
// rewrite reads (Repo, RunID, Kind, StartedAt, CreatedAt, Conclusion, HeadBranch and Event), each
// as ReadHistoryRows' full read reads it and in its order, with every other field zero, and the
// same jobs; so ProductionApplies judges its runs as it judges the full read's, under a rule with
// an apply step and one without (the same deploys, the same unmatched runs with the same jobs, the
// same runs missing their step), and a ShippingIndex of its deploys ships each pull request by the
// deploy the full read's ships it by. The runs hold each of those fields set and unset, and every
// field it leaves zero set: a re-run created before its start, runs stored before created_at or
// event were, runs in progress, failed and cancelled, a workflow_dispatch run, a run that skipped
// its production job's caller and one holding no production job; beside them a run of another
// branch, one of none, and a PR-checks run, which neither read holds. Red where the read leaves out
// a field the rewrite reads.
func TestADeployHistoryReadForContainmentGivesTheSameContainmentAsTheFullRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	began := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	const apply, caller, staging = "deploy / production / apply", "deploy / production", "deploy / staging / apply"
	step := "terraform apply"
	plain := Production{JobNames: []string{apply}}
	stepped := Production{JobNames: []string{apply}, ApplyStep: &step}
	names := append(plain.JudgedJobNames(), staging)
	succeeded, failed, cancelled, skipped := DeliveryJobConclusionSuccess, DeliveryJobConclusionFailure, DeliveryJobConclusionCancelled, DeliveryJobConclusionSkipped
	repos := []string{"acme/widgets", "acme/gadgets"}
	// jobOf makes a job of the run, done but where its caller clears that, read for the apply step
	// with stepConclusion where that is set.
	type jobOf = func(name string, conclusion, stepConclusion *DeliveryJobConclusion) DeliveryRunJob
	type shape struct {
		what string
		// run sets the run's own fields over a run on main applied in every field; jobs makes its
		// jobs but notify, which every run holds and neither read asks for.
		run  func(run *DeliveryRun)
		jobs func(job jobOf) []DeliveryRunJob
	}
	applied := func(job jobOf) []DeliveryRunJob {
		return []DeliveryRunJob{job(apply, &succeeded, &succeeded), job(staging, &succeeded, nil)}
	}
	shapes := []shape{
		{"applied", func(*DeliveryRun) {}, applied},
		{"a re-run created before its start", func(run *DeliveryRun) {
			run.StartedAt, run.RunAttempt = run.StartedAt.Add(90*time.Minute), new(2)
			run.CompletedAt = new(run.StartedAt.Add(20 * time.Minute))
		}, applied},
		{"stored before created_at", func(run *DeliveryRun) { run.CreatedAt, run.RunAttempt = nil, nil }, applied},
		{"in progress", func(run *DeliveryRun) { run.CompletedAt, run.Conclusion = nil, nil }, func(job jobOf) []DeliveryRunJob {
			running := job(apply, nil, nil)
			running.CompletedAt = nil
			return []DeliveryRunJob{running}
		}},
		{"failed", func(run *DeliveryRun) { run.Conclusion = new(DeliveryRunConclusionFailure) }, func(job jobOf) []DeliveryRunJob {
			return []DeliveryRunJob{job(apply, &failed, nil)}
		}},
		{"cancelled", func(run *DeliveryRun) { run.Conclusion = new(DeliveryRunConclusionCancelled) }, func(job jobOf) []DeliveryRunJob {
			return []DeliveryRunJob{job(apply, &cancelled, nil)}
		}},
		{"run by hand", func(run *DeliveryRun) { run.Event = new("workflow_dispatch") }, applied},
		{"stored before event, its step skipped", func(run *DeliveryRun) { run.Event = nil }, func(job jobOf) []DeliveryRunJob {
			return []DeliveryRunJob{job(apply, &succeeded, &skipped)}
		}},
		{"its step missing", func(*DeliveryRun) {}, func(job jobOf) []DeliveryRunJob {
			missing := job(apply, &succeeded, nil)
			missing.ApplyStep = &step
			return []DeliveryRunJob{missing}
		}},
		{"its production job's caller skipped", func(*DeliveryRun) {}, func(job jobOf) []DeliveryRunJob {
			return []DeliveryRunJob{job(caller, &skipped, nil), job(staging, &succeeded, nil)}
		}},
		{"no production job", func(*DeliveryRun) {}, func(job jobOf) []DeliveryRunJob {
			return []DeliveryRunJob{job(staging, &succeeded, nil)}
		}},
		{"another branch", func(run *DeliveryRun) { run.HeadBranch = new("feature") }, applied},
		{"no branch", func(run *DeliveryRun) { run.HeadBranch = nil }, applied},
		{"a PR-checks run", func(run *DeliveryRun) {
			run.Kind, run.PRNumber, run.Event = DeliveryRunKindPRChecks, new(7), new("pull_request")
		}, applied},
	}
	for r, repo := range repos {
		for i, shape := range shapes {
			id := int64(1000*(r+1) + i)
			at := began.Add(time.Duration(i) * time.Hour)
			run := DeliveryRun{Repo: repo, RunID: id, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("sha%d", id), HeadCommitAt: at.Add(-time.Minute),
				StartedAt: at, CreatedAt: new(at), CompletedAt: new(at.Add(20 * time.Minute)), Conclusion: new(DeliveryRunConclusionSuccess),
				URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id), HeadBranch: new("main"), Event: new("push"), RunAttempt: new(1)}
			shape.run(&run)
			if err := UpsertRun(ctx, pool, run); err != nil {
				t.Fatalf("UpsertRun %d (%s): %v", id, shape.what, err)
			}
			job := func(name string, conclusion, stepConclusion *DeliveryJobConclusion) DeliveryRunJob {
				one := DeliveryRunJob{Repo: repo, RunID: id, Name: name, StartedAt: new(run.StartedAt.Add(time.Minute)),
					CompletedAt: new(run.StartedAt.Add(10 * time.Minute)), Conclusion: conclusion}
				if stepConclusion != nil {
					one.ApplyStep, one.ApplyStepConclusion = &step, stepConclusion
				}
				return one
			}
			jobs := append(shape.jobs(job), job("notify", &succeeded, nil))
			if err := UpsertRunJobs(ctx, pool, repo, id, jobs, !slices.ContainsFunc(jobs, jobUnfinished)); err != nil {
				t.Fatalf("UpsertRunJobs %d (%s): %v", id, shape.what, err)
			}
		}
	}
	want, err := ReadHistoryRows(ctx, pool, repos, names, began.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("ReadHistoryRows: %v", err)
	}
	got, _, err := ReadDeployHistoryForContainment(ctx, pool, repos, names, 3, 2)
	if err != nil {
		t.Fatalf("ReadDeployHistoryForContainment: %v", err)
	}
	for _, repo := range repos {
		full, narrow := want.Deploys[repo], got[repo]
		if runs := len(full.Runs); runs != len(shapes)-3 {
			t.Fatalf("ReadHistoryRows read %d deploy runs on main of %s, want %d", runs, repo, len(shapes)-3)
		}
		fields := make([]DeliveryRun, len(full.Runs))
		for i, run := range full.Runs {
			fields[i] = containmentFields(run)
		}
		if !reflect.DeepEqual(narrow.Runs, fields) {
			t.Errorf("ReadDeployHistoryForContainment of %s read the runs\n%+v\nwant the fields the rewrite reads of ReadHistoryRows' runs, every other zero:\n%+v", repo, narrow.Runs, fields)
		}
		if !reflect.DeepEqual(narrow.Jobs, full.Jobs) {
			t.Errorf("ReadDeployHistoryForContainment of %s read the jobs %+v, want ReadHistoryRows' %+v", repo, narrow.Jobs, full.Jobs)
		}
		for _, rule := range []struct {
			what       string
			production Production
		}{{"no apply step", plain}, {"an apply step", stepped}} {
			judged, wantJudged := ProductionApplies(narrow.Runs, narrow.Jobs, rule.production), ProductionApplies(full.Runs, full.Jobs, rule.production)
			if len(wantJudged.Applies) == 0 || len(wantJudged.Unmatched) == 0 || rule.production.ApplyStep != nil && len(wantJudged.StepMissing) == 0 {
				t.Fatalf("under %s the full read of %s judges %d deploys, %d unmatched runs and %d missing their step: want some of each",
					rule.what, repo, len(wantJudged.Applies), len(wantJudged.Unmatched), len(wantJudged.StepMissing))
			}
			if !reflect.DeepEqual(judged.Applies, wantJudged.Applies) {
				t.Errorf("under %s ProductionApplies of %s's narrow runs found the deploys %+v, of the full runs %+v", rule.what, repo, judged.Applies, wantJudged.Applies)
			}
			type unmatched struct {
				run  int64
				jobs []string
			}
			unmatchedOf := func(runs []UnmatchedRun) []unmatched {
				out := make([]unmatched, len(runs))
				for i, run := range runs {
					out[i] = unmatched{run.Run.RunID, run.JobNames}
				}
				return out
			}
			if got, want := unmatchedOf(judged.Unmatched), unmatchedOf(wantJudged.Unmatched); !reflect.DeepEqual(got, want) {
				t.Errorf("under %s ProductionApplies of %s's narrow runs found the unmatched runs %+v, of the full runs %+v", rule.what, repo, got, want)
			}
			if got, want := runIDsOf(judged.StepMissing), runIDsOf(wantJudged.StepMissing); !slices.Equal(got, want) {
				t.Errorf("under %s ProductionApplies of %s's narrow runs found the runs missing their step %v, of the full runs %v", rule.what, repo, got, want)
			}
			// A pull request merged half an hour into each run's hour, and before the first and
			// after the last; of the repository spelled otherwise, of another, and one not merged.
			index, wantIndex := NewShippingIndex(judged.Applies), NewShippingIndex(wantJudged.Applies)
			prs := []DeliveryPullRequest{{Repo: strings.ToUpper(repo), Number: 1, MergedAt: new(began)}, {Repo: "acme/elsewhere", Number: 2, MergedAt: new(began)}, {Repo: repo, Number: 3}}
			for hour := -1; hour <= len(shapes); hour++ {
				prs = append(prs, DeliveryPullRequest{Repo: repo, Number: 10 + hour, MergedAt: new(began.Add(time.Duration(hour)*time.Hour + 30*time.Minute))})
			}
			shipped := 0
			for _, pr := range prs {
				containing, wantContaining := index.Containing(pr, repo), wantIndex.Containing(pr, repo)
				if (containing == nil) != (wantContaining == nil) || containing != nil && *containing != *wantContaining {
					t.Errorf("under %s the narrow runs of %s ship %s#%d by %+v, the full runs by %+v", rule.what, repo, pr.Repo, pr.Number, containing, wantContaining)
				}
				if wantContaining != nil {
					shipped++
				}
			}
			if shipped == 0 {
				t.Errorf("under %s no deploy of %s's full runs ships a pull request: want some shipped", rule.what, repo)
			}
		}
	}
}

// containmentFields is run with the fields ReadDeployHistoryForContainment reads alone, every
// other zero.
func containmentFields(run DeliveryRun) DeliveryRun {
	return DeliveryRun{Repo: run.Repo, RunID: run.RunID, Kind: run.Kind, StartedAt: run.StartedAt, CreatedAt: run.CreatedAt,
		Conclusion: run.Conclusion, HeadBranch: run.HeadBranch, Event: run.Event}
}
