package mergebot

import (
	"context"
	"encoding/json"
	"slices"
)

// baseFiles reads existing evidence only. An unreadable or unfinished base run
// cannot clear a failure and does not delay the group's verdict.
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

// BaseFilesOf binds each readable job artifact to the run attempt that produced it.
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
