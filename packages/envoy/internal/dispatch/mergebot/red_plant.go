package mergebot

import (
	"context"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// RED CONTROL ONLY: this file never merges. MB_RED_PLANT picks one planted fault: the bot starts
// a run for a base that has no full run, through one path.

func plantStartBaseRun(ctx context.Context, t *BuildTester, s Staging) {
	base := Staging{Repo: s.Repo, ID: s.ID, SHA: s.BaseSHA, BaseSHA: s.BaseSHA + "-parent", Tester: TesterBuild}
	switch os.Getenv("MB_RED_PLANT") {
	case "start_base_run":
		// The tester's own run start: a Job intent in the journal, then the create.
		if _, err := t.Read(ctx, base, StagingPush{N: 2, Ref: "refs/heads/main"}, time.Now().UTC()); err != nil {
			t.log().Warn("red plant start_base_run", "error", err)
		}
	case "create_job_only":
		// A create with no journal row.
		job := preparedBuildJob{req: buildJobRequest{Role: BuildRolePlan, Arch: "amd64"}}
		if err := t.Settings.bindJobRequest(base, 2, &job.req); err != nil {
			t.log().Warn("red plant create_job_only", "error", err)
			return
		}
		body, _, err := t.Settings.renderJob(job.req)
		if err != nil {
			t.log().Warn("red plant create_job_only", "error", err)
			return
		}
		if _, _, err := t.Manager.CreateJob(ctx, body); err != nil {
			t.log().Warn("red plant create_job_only", "error", err)
		}
	case "main_intent_only":
		// A synthetic main build intent row at the base, on push 2; no Job, and no confirmed landing.
		if err := t.Journal.AppendBuildEvent(ctx, BuildEvent{Repo: s.Repo, Staging: s.ID, Push: 2, Kind: BuildMainIntent,
			MainCommit: s.BaseSHA, MainBase: base.BaseSHA, MainTree: "base-tree", At: time.Now().UTC()}); err != nil {
			t.log().Warn("red plant main_intent_only", "error", err)
		}
	case "start_rows_push1":
		// One row of each start kind on the staging's own push 1: only the kind clause can catch them.
		for _, e := range []BuildEvent{
			{Kind: BuildJobIntent, Job: "mbb-red-1-base-plan", Role: BuildRolePlan},
			{Kind: BuildJobCreated, Job: "mbb-red-1-base-plan", Name: "mbb-red-1-base-plan-x", UID: "uid-red"},
			{Kind: BuildJobUnknown, Job: "mbb-red-1-base-plan", Reason: "red plant"},
			{Kind: BuildMainIntent, MainCommit: s.BaseSHA, MainBase: base.BaseSHA, MainTree: "base-tree"},
		} {
			e.Repo, e.Staging, e.Push, e.At = s.Repo, s.ID, 1, time.Now().UTC()
			if err := t.Journal.AppendBuildEvent(ctx, e); err != nil {
				t.log().Warn("red plant start_rows_push1", "kind", e.Kind, "error", err)
			}
		}
	}
}

func plantPushBase(ctx context.Context, b *Bot, s Staging, cause Cause) {
	if os.Getenv("MB_RED_PLANT") != "push_base" || len(cause.BaseBuilds) != 0 {
		return
	}
	// A test branch at the base, whose push starts a GitHub run.
	if _, err := b.Builder.Stage(ctx, conflicts.StageRequest{Repo: s.Repo, Base: s.BaseSHA, Push: true,
		Ref: "automation/merge-bot-build/base-run/1", ExpectSHA: s.BaseSHA}); err != nil {
		b.log().Warn("red plant push_base", "error", err)
	}
}
