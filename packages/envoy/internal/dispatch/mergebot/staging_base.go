package mergebot

import (
	"context"
	"slices"
)

// BuildPredecessor is the build run of the staging just ahead of a group, with the commit
// that staging tested.
type BuildPredecessor struct {
	Run    BuildRunRef
	Commit string
}

func (t *BuildTester) buildBaseFiles(ctx context.Context, s Staging) []BaseFile {
	if s.BaseSHA == "" {
		return nil
	}
	read := func(ref BuildRunRef, main bool) (BuildRead, bool, error) {
		if !ref.valid() || ref.Staging == s.ID {
			return BuildRead{}, false, nil
		}
		events, err := t.Journal.BuildEvents(ctx, s.Repo, ref.Staging, ref.Push)
		if err != nil {
			t.log().Warn("cannot read the base build", "repo", s.Repo, "base", s.BaseSHA, "staging", ref.Staging, "push", ref.Push, "error", err)
			return BuildRead{}, false, err
		}
		i := slices.IndexFunc(events, func(e BuildEvent) bool { return e.Kind == BuildResult })
		if i < 0 {
			return BuildRead{}, false, nil
		}
		event := events[i]
		if event.Repo != s.Repo || event.Staging != ref.Staging || event.Push != ref.Push ||
			(main && !mainRunAt(events[:i], event, s.BaseSHA)) ||
			(!main && event.MainCommit != "") {
			return BuildRead{}, false, nil
		}
		result, _ := replayResult(events)
		if result.State != BuildPassed && result.State != BuildFailed {
			return BuildRead{}, false, nil
		}
		return result, true, nil
	}
	var files []BaseFile
	predecessorState := BuildPending
	if t.PredecessorRunAt != nil {
		predecessor, err := t.PredecessorRunAt(ctx, s)
		if err != nil {
			t.log().Warn("cannot read the group's predecessor at the base", "repo", s.Repo, "base", s.BaseSHA, "staging", s.ID, "error", err)
			return nil
		}
		if predecessor.Run.valid() && predecessor.Commit != s.BaseSHA {
			t.log().Warn("the group's predecessor tested another commit than the base", "repo", s.Repo, "base", s.BaseSHA,
				"staging", s.ID, "predecessor", predecessor.Run.Staging, "commit", predecessor.Commit)
			predecessor = BuildPredecessor{}
		}
		run, accepted, err := read(predecessor.Run, false)
		if err != nil {
			return nil
		}
		if accepted {
			predecessorState = run.State
			files = buildBaseFilesOf(predecessor.Run, run)
		}
	}
	if t.MainRunsAt == nil {
		return files
	}
	main, err := t.MainRunsAt(ctx, s.Repo, s.BaseSHA)
	if err != nil {
		t.log().Warn("cannot list full builds on main at the base", "repo", s.Repo, "base", s.BaseSHA, "error", err)
		return nil
	}
	var accepted BuildRunRef
	var result BuildRead
	for _, ref := range main {
		run, ok, err := read(ref, true)
		if err != nil {
			return nil
		}
		if !ok {
			continue
		}
		if accepted.valid() {
			return nil
		}
		accepted, result = ref, run
	}
	if accepted.valid() && predecessorState != BuildPending && predecessorState != result.State {
		return nil
	}
	files = append(files, buildBaseFilesOf(accepted, result)...)
	if len(files) == 0 && t.Manager != nil {
		job := preparedBuildJob{req: buildJobRequest{Role: BuildRolePlan, Arch: BuildArchNative}}
		if err := t.Settings.bindJobRequest(s, 1, &job.req); err == nil {
			job.req.Commit = s.BaseSHA
			if job.body, err = t.Settings.renderJob(job.req); err == nil {
				_, _, _ = t.Manager.CreateJob(ctx, job.body)
			}
		}
	}
	return files
}

func mainRunAt(before []BuildEvent, result BuildEvent, commit string) bool {
	i := slices.IndexFunc(before, func(e BuildEvent) bool { return e.Kind == BuildMainIntent })
	if i < 0 || result.MainCommit != commit || result.MainBase == "" || result.MainTree == "" || result.MainBase == result.MainCommit {
		return false
	}
	intent := before[i]
	return intent.MainCommit == result.MainCommit && intent.MainBase == result.MainBase && intent.MainTree == result.MainTree
}

func buildBaseFilesOf(ref BuildRunRef, run BuildRead) []BaseFile {
	if !ref.valid() || run.State != BuildFailed || run.MissingTestOutput != "" || FindCause(run.Failures.Jobs, nil).Unknown != "" {
		return nil
	}
	var files []BaseFile
	for _, job := range run.Failures.Jobs {
		file := job.Evidence.File
		if job.SetupOnly || job.Name == "" || file.Version != FailedTargetsVersion || file.TargetsOnly || len(file.BazelOptions) == 0 {
			return nil
		}
		files = append(files, BaseFile{Build: ref, Job: job.Name, File: file})
	}
	return files
}

func BaseFilesOf(run BaseRun, jobs []FailedJob) []BaseFile {
	var files []BaseFile
	for _, job := range jobs {
		if !job.SetupOnly && job.Evidence.DecodeError == nil && job.Evidence.File != nil {
			files = append(files, BaseFile{Run: run.Run, Attempt: run.Attempt, Job: job.Name, File: job.Evidence.File})
		}
	}
	return files
}

func (f RunFailures) hasFailureRecords() bool {
	return slices.ContainsFunc(f.Jobs, func(job FailedJob) bool {
		file := job.Evidence.File
		return file != nil && file.Version == FailedTargetsVersion && slices.ContainsFunc(file.Targets, func(t FailedTarget) bool {
			return t.Status == "FAILED" && len(t.Records) > 0
		})
	})
}
