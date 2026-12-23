package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const FailedTargetsLimit = 32 << 20

type Reads struct {
	client   *githubapp.Client
	writer   *writerApp
	clock    clock.Clock
	attempts *completedAttempts
	staging  bool
	log      *slog.Logger
}

type writerApp struct {
	id   int64
	slug string
}

var _ mergebot.GitHubReads = Reads{}
var _ mergebot.StagingReads = Reads{}
var _ mergebot.LandReads = Reads{}

func New(client *githubapp.Client) Reads {
	return Reads{client: client, clock: clock.Real(), attempts: &completedAttempts{runs: map[attemptKey]completedAttempt{}}}
}

func (r Reads) ForStaging(log *slog.Logger) Reads {
	r.staging, r.log = true, log
	return r
}

func (r Reads) WithWriterApp(id int64, slug string) Reads {
	r.writer = &writerApp{id: id, slug: slug}
	return r
}

func (r Reads) writerSlug(ctx context.Context) (string, error) {
	if r.writer != nil {
		return r.writer.slug, nil
	}
	_, slug, err := r.client.AppIdentity(ctx)
	return slug, err
}

func (r Reads) listAttemptJobs(ctx context.Context, owner, repo string, run int64, attempt int) ([]delivery.FetchedJob, error) {
	jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.clock, r.client, owner, repo, run, attempt)
	if err != nil || !r.staging {
		return jobs, err
	}
	for i, job := range jobs {
		if job.Conclusion == nil || cievidence.Conclusion(*job.Conclusion).Class() != cievidence.ClassCancelled {
			continue
		}
		var messages []string
		if job.CheckRunID <= 0 {
			err = fmt.Errorf("job has no check-run id")
		} else {
			var token string
			token, err = r.client.RepositoryToken(ctx, owner, repo)
			if err == nil {
				messages, err = r.client.CheckRunAnnotationMessages(ctx, token, owner, repo, job.CheckRunID)
			}
		}
		if err != nil {
			log := r.log
			if log == nil {
				log = slog.Default()
			}
			log.WarnContext(ctx, "dispatch: merge bot: unreadable job annotations; treating as outside cancellation",
				"repo", owner+"/"+repo, "run", run, "job", job.Name, "check_run", job.CheckRunID, "error", err)
			continue
		}
		if job.StartedAt == nil || job.CompletedAt == nil || job.StartedAt.IsZero() || job.CompletedAt.IsZero() {
			continue
		}
		elapsed := job.CompletedAt.Sub(*job.StartedAt)
		if slices.ContainsFunc(messages, func(message string) bool {
			return jobTimeoutMessage(message, elapsed)
		}) {
			timeout := "timed_out"
			jobs[i].Conclusion = &timeout
		}
	}
	return jobs, nil
}

func jobTimeoutMessage(message string, elapsed time.Duration) bool {
	if elapsed < time.Minute {
		return false
	}
	remainder, ok := strings.CutPrefix(message, "The job running on runner ")
	if !ok {
		return false
	}
	runner, limit, ok := strings.Cut(remainder, " has exceeded the maximum execution time of ")
	if !ok || runner == "" || strings.ContainsAny(runner, "\r\n") {
		return false
	}
	minutesText, ok := strings.CutSuffix(limit, " minutes.")
	if !ok || minutesText == "" || minutesText[0] < '1' || minutesText[0] > '9' {
		return false
	}
	minutes, err := strconv.ParseUint(minutesText, 10, 64)
	return err == nil && minutes <= uint64(elapsed/time.Minute)
}

func (r Reads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	end, err := delivery.FetchPullRequestEnd(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	state := mergebot.PullRequestState{Head: end.Head, Base: end.Base, Merged: end.Merged, Closed: end.Closed, MergeCommit: end.MergeCommit}
	if end.MergedAt != nil {
		state.MergedAt = end.MergedAt.UTC()
	}
	return state, nil
}

func (r Reads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	jobs, err := r.listAttemptJobs(ctx, owner, name, run.ID, max(run.Attempt, 1))
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	var byName map[string]delivery.FetchedArtifact
	return RunFailuresOf(jobs, r.staging, func() (map[string]bool, error) {
		artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.ID, "")
		if err != nil {
			return nil, err
		}
		byName = make(map[string]delivery.FetchedArtifact, len(artifacts))
		names := make(map[string]bool, len(artifacts))
		for _, artifact := range artifacts {
			if artifact.Name == runner.BazelBEPArtifact && names[artifact.Name] {
				byName[artifact.Name] = delivery.FetchedArtifact{}
			} else {
				byName[artifact.Name] = artifact
			}
			names[artifact.Name] = true
		}
		return names, nil
	}, func(artifact string) (mergebot.FailedTargetEvidence, error) {
		if artifact == runner.BazelBEPArtifact {
			file, err := r.readBEPFailure(ctx, owner, name, run.ID, max(run.Attempt, 1), byName[artifact])
			if unusableArtifact(err) {
				return mergebot.FailedTargetEvidence{}, nil
			}
			return mergebot.FailedTargetEvidence{File: file}, err
		}
		data, err := delivery.ReadArtifactFile(ctx, r.clock, r.client, owner, name, byName[artifact], mergebot.FailedTargetsName, FailedTargetsLimit)
		if err != nil {
			return mergebot.FailedTargetEvidence{}, err
		}
		return mergebot.DecodeFailedTargets(data), nil
	})
}

func RunFailuresOf(jobs []delivery.FetchedJob, staging bool, uploaded func() (map[string]bool, error), read func(artifact string) (mergebot.FailedTargetEvidence, error)) (mergebot.RunFailures, error) {
	var failed []delivery.FetchedJob
	cancelled := 0
	oneJob := onlyCIJob(jobs)
	verdictName := mergebot.CIOKCheck
	for _, job := range jobs {
		if job.Conclusion != nil {
			switch cievidence.Conclusion(*job.Conclusion).Class() {
			case cievidence.ClassPass, cievidence.ClassNoResult:
				continue
			case cievidence.ClassCancelled:
				cancelled++
				continue
			case cievidence.ClassFail:
				if job.Name == verdictName && ranToAFailure(job) &&
					(!staging || (failedExactly(job.Conclusion) && !failedInSetup(job, oneJob))) {
					continue
				}
			}
		}
		failed = append(failed, job)
	}
	failures := mergebot.RunFailures{Cancelled: cancelled > 0}
	if len(failed) == 0 {
		failures.Jobs = make([]mergebot.FailedJob, 0, cancelled)
		for _, job := range jobs {
			if job.Conclusion != nil && cievidence.Conclusion(*job.Conclusion).Class() == cievidence.ClassCancelled {
				failures.Jobs = append(failures.Jobs, mergebot.FailedJob{CheckRunID: job.CheckRunID, Name: job.Name})
			}
		}
		return failures, nil
	}
	names, err := uploaded()
	if err != nil {
		return failures, err
	}
	failures.Jobs = make([]mergebot.FailedJob, len(failed))
	for k, job := range failed {
		entry := &failures.Jobs[k]
		entry.Name = job.Name
		entry.CheckRunID = job.CheckRunID
		artifact := mergebot.FailedTargetsArtifactPrefix + strconv.FormatInt(job.CheckRunID, 10)
		if oneJob {
			artifact = runner.BazelBEPArtifact
		}
		identified := oneJob || job.CheckRunID != 0
		entry.SetupOnly = identified && !names[artifact] && failedInSetup(job, oneJob)
		if !identified || !names[artifact] || !explains(job) {
			continue
		}
		evidence, err := read(artifact)
		if err != nil {
			return failures, err
		}
		entry.Evidence = evidence
	}
	return failures, nil
}

func failedInSetup(job delivery.FetchedJob, oneJob bool) bool {
	if job.Status != "completed" || !failedExactly(job.Conclusion) {
		return false
	}
	isSetup := mergebot.StagingSetupStep
	if oneJob {
		isSetup = mergebot.OneJobStagingSetupStep
	}
	first, workRan, laterFailed := "", false, false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch class := cievidence.Conclusion(*step.Conclusion).Class(); class {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			if first == "" && class == cievidence.ClassPass && !isSetup(step.Name) {
				workRan = true
			}
		case cievidence.ClassFail:
			if !failedExactly(step.Conclusion) {
				return false
			}
			if first == "" {
				first = step.Name
			} else {
				laterFailed = true
			}
		default:
			return false
		}
	}
	return first != "" && isSetup(first) && !(workRan && laterFailed)
}

func explains(job delivery.FetchedJob) bool {
	if job.Status != "completed" || !failedExactly(job.Conclusion) || len(job.Steps) == 0 {
		return false
	}
	groupsFailed := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch cievidence.Conclusion(*step.Conclusion).Class() {
		case cievidence.ClassCancelled, cievidence.ClassNotCompleted:
			return false
		case cievidence.ClassFail:
			if groupsFailed || !failedExactly(step.Conclusion) ||
				(step.Name != mergebot.FailedTargetsStep && !(job.Name == mergebot.CICheck && step.Name == runner.BazelBuildStep)) {
				return false
			}
			groupsFailed = true
		}
	}
	return groupsFailed
}

func failedExactly(conclusion *string) bool {
	return conclusion != nil && cievidence.Conclusion(*conclusion) == cievidence.ConclusionFailure
}

func ranToAFailure(job delivery.FetchedJob) bool {
	if job.Status != "completed" || len(job.Steps) == 0 {
		return false
	}
	failed := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch cievidence.Conclusion(*step.Conclusion).Class() {
		case cievidence.ClassCancelled, cievidence.ClassNotCompleted:
			return false
		case cievidence.ClassFail:
			failed = true
		}
	}
	return failed
}

func (r Reads) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	end, err := delivery.FetchPullRequestEnd(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	change := mergebot.MemberChange{Number: number}
	if end.Head != head {
		change.Truncated = true
		return change, nil
	}
	files, err := delivery.ListPullRequestFiles(ctx, r.clock, r.client, owner, name, number)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	if errors.As(err, &tooLarge) {
		change.Truncated = true
		return change, nil
	}
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	change.Truncated = len(files) < end.ChangedFiles
	after, err := delivery.FetchPullRequestEnd(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	if after.Head != head || after.ChangedFiles != end.ChangedFiles {
		return mergebot.MemberChange{Number: number, Truncated: true}, nil
	}
	for _, f := range files {
		switch f.Status {
		case "removed":
			change.Removed = append(change.Removed, f.Filename)
		case "added", "copied", "renamed":
			change.Files, change.Added = append(change.Files, f.Filename), append(change.Added, f.Filename)
			if f.Status == "renamed" && f.PreviousFilename != "" {
				change.Removed = append(change.Removed, f.PreviousFilename)
			}
		default:
			change.Files = append(change.Files, f.Filename)
		}
	}
	return change, nil
}

func botRepo(ctx context.Context, repo string) (context.Context, string, string, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return ctx, "", "", err
	}
	return githubrate.WithCaller(ctx, mergebot.GitHubCaller), owner, name, nil
}

func (r Reads) Commit(ctx context.Context, repo, sha string) (mergebot.Commit, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.Commit{}, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return mergebot.Commit{}, err
	}
	commit, err := r.client.GitCommit(ctx, token, owner, name, sha)
	return mergebot.Commit{Tree: commit.Tree, Parents: commit.Parents, CommittedAt: commit.CommittedAt}, err
}

func (r Reads) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	return r.client.Branch(ctx, token, owner, name, branch)
}

func (r Reads) checkApp() (int64, error) {
	app := r.client.AppID()
	if r.writer != nil {
		app = r.writer.id
	}
	if app <= 0 {
		return 0, errors.New("the merge bot's App id is unknown, so its merge-bot check runs cannot be told from another App's")
	}
	return app, nil
}

func (r Reads) MergeBotCheck(ctx context.Context, repo, head string) (string, error) {
	app, err := r.checkApp()
	if err != nil {
		return "", err
	}
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	runs, err := r.client.CheckRunsAt(ctx, token, owner, name, head, checknames.MergeBotCheck)
	if err != nil {
		return "", err
	}
	var latest githubapp.CheckRun
	for _, run := range runs {
		if run.AppID == app && run.HeadSHA == head && run.ID > latest.ID {
			latest = run
		}
	}
	return latest.Conclusion, nil
}

func (r Reads) EventRuns(ctx context.Context, repo, sha, event string) ([]mergebot.StagingRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	slug, err := r.writerSlug(ctx)
	if err != nil || slug == "" {
		return nil, fmt.Errorf("cannot identify the App whose %s runs are the bot's: %w", event, err)
	}
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, event, sha)
	if err != nil {
		return nil, err
	}
	var out []mergebot.StagingRun
	for _, run := range runs {
		if run.HeadSHA != sha || run.Event == nil || *run.Event != event || !strings.EqualFold(run.Actor, slug+"[bot]") {
			continue
		}
		if run.RunAttempt != nil && *run.RunAttempt > 1 {
			run, err = delivery.FetchMergeGroupAttempt(ctx, r.clock, r.client, owner, name, run.RunID, 1)
			if err != nil {
				return nil, err
			}
			if run.HeadSHA != sha {
				return nil, fmt.Errorf("%s run's first attempt answered another commit", event)
			}
		}
		out = append(out, stagingRunOf(run))
	}
	return out, nil
}
