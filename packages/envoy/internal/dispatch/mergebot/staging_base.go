package mergebot

import (
	"context"
	"slices"
)

func (t *BuildTester) buildBaseFiles(ctx context.Context, s Staging) []BaseFile {
	if s.BaseSHA == "" || t.MainRunsAt == nil {
		return nil
	}
	read := func(ref BuildRunRef) (BuildRead, bool, error) {
		if !ref.valid() || ref.Staging == s.ID {
			return BuildRead{}, false, nil
		}
		events, err := t.Journal.BuildEvents(ctx, s.Repo, ref.Staging, ref.Push)
		if err != nil {
			t.log().Warn("cannot read the base build", "repo", s.Repo, "base", s.BaseSHA, "staging", ref.Staging, "push", ref.Push, "error", err)
			return BuildRead{}, false, err
		}
		i := slices.IndexFunc(events, BuildEvent.ReplayableResult)
		if i < 0 {
			return BuildRead{}, false, nil
		}
		event := events[i]
		if event.Repo != s.Repo || event.Staging != ref.Staging || event.Push != ref.Push || !mainRunAt(events[:i], event, s.BaseSHA) {
			return BuildRead{}, false, nil
		}
		result, _ := replayResult(events)
		if result.State != BuildPassed && result.State != BuildFailed {
			return BuildRead{}, false, nil
		}
		return result, true, nil
	}
	main, err := t.MainRunsAt(ctx, s.Repo, s.BaseSHA)
	if err != nil {
		t.log().Warn("cannot list full builds on main at the base", "repo", s.Repo, "base", s.BaseSHA, "error", err)
		return nil
	}
	if len(main) == 0 {
		plantStartBaseRun(ctx, t, s)
	}
	var accepted BuildRunRef
	var result BuildRead
	for _, ref := range main {
		run, ok, err := read(ref)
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
	return buildBaseFilesOf(accepted, result)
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
