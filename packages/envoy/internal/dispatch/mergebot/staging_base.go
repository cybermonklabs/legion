package mergebot

import (
	"context"
	"encoding/json"
	"slices"
)

func (b *Bot) baseFiles(ctx context.Context, repo, sha string, cache *causeCache) []BaseFile {
	if sha == "" {
		return nil
	}
	ahead, err := b.Stagings.StagingRunsAt(ctx, repo, sha)
	if err != nil {
		b.log().Warn("cannot list staging runs at the base", "repo", repo, "base", sha, "error", err)
	}
	main, err := b.StagingGitHub.MainRunsAt(ctx, repo, sha)
	if err != nil {
		b.log().Warn("cannot list main runs at the base", "repo", repo, "base", sha, "error", err)
	}
	var files []BaseFile
	seen := make(map[int64]bool, len(ahead)+len(main))
	read := func(id int64, dispatch bool) {
		if id <= 0 || seen[id] {
			return
		}
		seen[id] = true
		run, err := b.StagingGitHub.RunState(ctx, repo, sha, id)
		if err != nil {
			b.log().Warn("cannot read base run status", "repo", repo, "run", id, "error", err)
			return
		}
		if run.ID != id || !run.Completed || run.Attempt <= 0 {
			return
		}
		if dispatch {
			inputs, err := b.StagingGitHub.MainRunInputs(ctx, repo, sha, id)
			if err != nil || !eligibleMainInputs(inputs) {
				return
			}
		}
		failures, err := readRunFailures(ctx, b.StagingGitHub, repo, run, cache)
		if err != nil {
			b.log().Warn("cannot read base run's failed targets", "repo", repo, "run", id, "attempt", run.Attempt, "error", err)
			return
		}
		files = append(files, BaseFilesOf(BaseRun{Run: id, Attempt: run.Attempt}, failures.Jobs)...)
	}
	for _, id := range ahead {
		read(id, false)
	}
	for _, run := range main {
		read(run.ID, true)
	}
	return files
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
			(main && (event.MainCommit != s.BaseSHA || event.MainBase == "" || event.MainTree == "")) ||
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
		ref, err := t.PredecessorRunAt(ctx, s)
		if err != nil {
			t.log().Warn("cannot read the group's predecessor at the base", "repo", s.Repo, "base", s.BaseSHA, "staging", s.ID, "error", err)
			return nil
		}
		run, accepted, err := read(ref, false)
		if err != nil {
			return nil
		}
		if accepted {
			predecessorState = run.State
			files = buildBaseFilesOf(ref, run)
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
	return append(files, buildBaseFilesOf(accepted, result)...)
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

func eligibleMainInputs(raw json.RawMessage) bool {
	var inputs map[string]json.RawMessage
	if json.Unmarshal(raw, &inputs) != nil || inputs == nil {
		return false
	}
	for name, value := range inputs {
		switch name {
		case "request_id", "migration-base":
			if len(value) == 0 || value[0] != '"' {
				return false
			}
		case "fresh", "daily-comparison":
			if string(value) != `false` && string(value) != `"false"` {
				return false
			}
		case "job", "two-builds-previous":
			if string(value) != `""` {
				return false
			}
		default:
			return false
		}
	}
	return true
}
