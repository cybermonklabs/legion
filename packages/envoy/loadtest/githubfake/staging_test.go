package githubfake_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const stagingRepository = "acme/widgets"

var stagedPush = githubfake.Push{
	Repository: stagingRepository, Actor: brokertokens.WriterAppSlug + "[bot]", SHA: strings.Repeat("5", 40),
	Ref: conflicts.StagingRef(conflicts.GitHubStagingRefs, "01a28aa3-3def-7501-b8e6-299d5c0be01a", 1),
}

func stagingReads(t *testing.T, base string) mergebotgithub.Reads {
	t.Helper()
	return mergebotgithub.New(appClient(t, base)).WithWriterApp(brokertokens.WriterAppID, brokertokens.WriterAppSlug).ForStaging(nil)
}

// A push of a staging ref the fake is told of starts one run of ci.yaml at its commit, which the
// merge bot's own reader (mergebotgithub.Reads.EventRuns, then RunJobs) finds under the ref: in
// progress, with a job ci in progress, until Options.StagingRunTime after the push, and then passed
// with its one job. Two refs at one commit are two runs, and another repository's commit has none.
// A push under the refs another tester takes starts no run, since ci.yaml's push trigger names
// GitHubStagingRefs alone.
func TestAStagingPushStartsARunThatPassesAfterTheStatedTime(t *testing.T) {
	t.Parallel()
	again := stagedPush
	again.Ref = conflicts.StagingRef(conflicts.GitHubStagingRefs, "01a28aa3-3def-7501-b8e6-299d5c0be01a", 2)
	built := stagedPush
	built.Ref = conflicts.StagingRef(conflicts.BuildStagingRefs, "01a28aa3-3def-7501-b8e6-299d5c0be01a", 1)
	for _, c := range []struct {
		name string
		took time.Duration
		done bool
	}{{"before the time", time.Hour, false}, {"after the time", 0, true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, StagingRunTime: c.took})
			reads := stagingReads(t, base)
			if runs, err := reads.EventRuns(t.Context(), stagingRepository, stagedPush.SHA, "push"); err != nil || len(runs) != 0 {
				t.Fatalf("before the push the bot read the runs %+v, %v; want none", runs, err)
			}
			before := time.Now().Truncate(time.Second)
			for _, push := range []githubfake.Push{stagedPush, again, built} {
				if err := githubfake.TellPush(t.Context(), testClient, base, push); err != nil {
					t.Fatalf("TellPush: %v", err)
				}
			}
			after := time.Now()
			runs, err := reads.EventRuns(t.Context(), stagingRepository, stagedPush.SHA, "push")
			if err != nil || len(runs) != 2 || runs[0].ID == runs[1].ID {
				t.Fatalf("the bot read the runs %+v, %v; want one of its own for each of the two refs under %s", runs, err, conflicts.GitHubStagingRefs)
			}
			branches := map[string]bool{}
			for _, run := range runs {
				branches[run.Branch] = true
				if run.Completed != c.done || c.done != (run.Conclusion == "success") || run.Attempt != 1 ||
					c.done && (run.CompletedAt.Before(before) || run.CompletedAt.After(after)) {
					t.Errorf("the bot read the run %+v; want completed %t, and where it is, passed %s after the push", run, c.done, c.took)
				}
				jobs, err := reads.RunJobs(t.Context(), stagingRepository, run.ID)
				if err != nil || len(jobs) != 1 {
					t.Fatalf("the bot read run %d's jobs %+v, %v; want its one job", run.ID, jobs, err)
				}
				job := jobs[0]
				if job.Name != mergebot.CICheck || job.HeadSHA != stagedPush.SHA || job.CheckRunID <= 0 || job.FailedSteps != 0 ||
					(job.Status == "completed") != c.done || job.Conclusion != run.Conclusion || !job.CompletedAt.Equal(run.CompletedAt) {
					t.Errorf("run %d's job is %+v; want ci at the staged commit, as far as its run %+v", run.ID, job, run)
				}
			}
			if !branches[stagedPush.Ref] || !branches[again.Ref] {
				t.Errorf("the runs name the branches %v; want the refs %s and %s", branches, stagedPush.Ref, again.Ref)
			}
			if runs, err := reads.EventRuns(t.Context(), "acme/gadgets", stagedPush.SHA, "push"); err != nil || len(runs) != 0 {
				t.Errorf("another repository's commit read the runs %+v, %v; want none", runs, err)
			}
		})
	}
}

// The merge bot stages a pull request only where its own ci passed at its head
// (mergebotgithub.Reads.OwnCI): the fake answers the run its head's CI is made of, completed and
// passed, with that run's one job ci, and no run for a head that draws no check run.
func TestTheMergeBotReadsAHeadsOwnCIPassed(t *testing.T) {
	t.Parallel()
	sample := sampleOf(nil, 0, 4)
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	reads := stagingReads(t, base)
	seen := map[int]bool{}
	for number := 1; len(seen) < 2; number++ {
		head := githubfake.HeadSHA(stagingRepository, number)
		count := sample.CheckRunCount(head)
		if seen[count] {
			continue
		}
		seen[count] = true
		want := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "no_run"}
		if count > 0 {
			ci := readHeadCI(t, base, mint(t, base, stagingRepository), stagingRepository, head)
			want = mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: ci.workflowRuns[0].ID}
		}
		if got := reads.OwnCI(t.Context(), stagingRepository, number, head, "main"); got != want {
			t.Errorf("the bot read #%d's own ci, whose head draws %d check runs, as %+v; want %+v", number, count, got, want)
		}
	}
}

// A push that names no repository, ref, whole commit or actor is refused by what it lacks, and a
// body that is no push too; the fake counts no request to PushesPath.
func TestTheFakeRefusesAPushItCannotRunCIFor(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	for lacks, edit := range map[string]func(*githubfake.Push){
		"owner/name": func(p *githubfake.Push) { p.Repository = "acme" },
		"no ref":     func(p *githubfake.Push) { p.Ref = "" },
		"whole":      func(p *githubfake.Push) { p.SHA = "abc1234" },
		"no actor":   func(p *githubfake.Push) { p.Actor = "" },
	} {
		push := stagedPush
		edit(&push)
		if err := githubfake.TellPush(t.Context(), testClient, base, push); err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), lacks) {
			t.Errorf("TellPush of %+v answered %v; want a 400 saying %q", push, err, lacks)
		}
	}
	if response, body := call(t, http.MethodPost, base+githubfake.PushesPath, "", []string{"no push"}, nil); response.StatusCode != http.StatusBadRequest {
		t.Errorf("a body that is no push answered %d %s; want 400", response.StatusCode, body)
	}
	if counts := countsOf(t, base); len(counts.Requests) != 0 || counts.Unhandled != 0 {
		t.Errorf("the fake counted %v and %d unhandled; want no request to %s counted", counts.Requests, counts.Unhandled, githubfake.PushesPath)
	}
}
