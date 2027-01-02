// Package mergebotgithub implements the merge bot's outcome, staging and landing GitHub
// interfaces through Dispatch's GitHub App and delivery's readers.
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// FailedTargetsLimit bounds one failed-target file and its artifact's zip (delivery.ReadArtifactFile):
// a target's inputs are about 2 MB at the whole tree of cybermonklabs/legion (mergebot's
// FailedTargetsFile), so a file holds a dozen such targets within it, and one past it names no
// cause.
const FailedTargetsLimit = 32 << 20

// CIWorkflow is the workflow file whose runs the bot reads: GitHub's ci.yaml, the file its runs
// listings name.
const CIWorkflow = ".github/workflows/ci.yaml"

// Reads supplies the bot's narrow GitHub read interfaces on the same App client and caches.
type Reads struct {
	client   *githubapp.Client
	writer   *writerApp
	clock    clock.Clock
	attempts *completedAttempts
	ownCI    *ownCIKept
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

// New is the reads on client, waiting between a page's tries on the real clock.
func New(client *githubapp.Client) Reads {
	return Reads{client: client, clock: clock.Real(), attempts: &completedAttempts{runs: map[attemptKey]completedAttempt{}}, ownCI: &ownCIKept{}}
}

// ForStaging adds staging-only failure classification while preserving the
// ordinary queue reader's interpretation. Fetching and parsing stay shared.
func (r Reads) ForStaging(log *slog.Logger) Reads {
	r.staging, r.log = true, log
	return r
}

// WithWriterApp names the App the bot's writes are made as, where that is not the client's own:
// only that App's push runs and merge-bot check runs are the bot's.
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

func (r Reads) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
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
			r.logger().WarnContext(ctx, "dispatch: merge bot: unreadable job annotations; treating as outside cancellation",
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

// PullRequest reads pull request number of repo (delivery.FetchPullRequestEnd): its head now, and
// whether and when it merged.
func (r Reads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	end, err := delivery.FetchPullRequestEnd(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	state := mergebot.PullRequestState{Head: end.Head, Base: end.Base, BaseSHA: end.BaseSHA, Merged: end.Merged, Closed: end.Closed, MergeCommit: end.MergeCommit}
	if end.MergedAt != nil {
		state.MergedAt = end.MergedAt.UTC()
	}
	return state, nil
}

// FailedTargets is what the jobs of run's attempt say of its failure (mergebot.RunFailures): the
// failed-target file of each failed job, in the jobs' order, and whether a job was cancelled beside
// them. A producer must upload each file as the artifact named
// mergebot.FailedTargetsArtifactPrefix plus the job's check run id. The attempt's
// jobs list supplies that id in check_run_url (delivery.FetchedJob.CheckRunID).
// Historical split CI runs upload it after a failed test leg. Missing files leave causes
// unknown. Each conclusion is read by its class in the one table of
// conclusion classes (cievidence.Conclusion.Class). Only a pass or no result (success,
// neutral and skipped) counts as passed: they carry no failed work to explain. Other
// conclusions, including missing or unrecognized values, retain an unexplained entry.
// ci-ok's fail is aggregation only where it ran to a failure (ranToAFailure), since it runs
// no configuration groups of its own.
//
// A file may cover only the configuration-group step (mergebot.FailedTargetsStep),
// not other work in the job. It explains the job only when explains says the job
// failed there alone. When another step failed after the build, keep the
// diagnostic labels but leave the cause unknown.
// Other unexplained failures get a nil entry. This includes jobs that failed in
// other or several steps, had cancelled, timed-out or incomplete steps, had no
// listed steps, or uploaded no file. A job cancelled while another failed (fail-fast) never ran its tests:
// it is no entry, and it sets Cancelled, which forbids the group to land. Where no job failed, each
// cancelled job is a nil entry, an unexplained failure, and Cancelled is set too (the rule is
// beside mergebot.FailedTargetsStep). An artifact of another attempt's job is no entry.
// The bot retries a required artifact it cannot read within its recovery reach.
// A missing diagnostic leaves the two failed steps unexplained.
func (r Reads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	jobs, err := r.listAttemptJobs(ctx, owner, name, run.ID, max(run.Attempt, 1))
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	_, ciIndex := runJobLayout(jobs, r.staging)
	var ciHead, extraFailure string
	if ciIndex >= 0 {
		ci := jobs[ciIndex]
		ciHead, extraFailure = ci.HeadSHA, failureAfterBuild(ci)
	}
	var byName map[string]delivery.FetchedArtifact
	failures, err := RunFailuresOf(jobs, r.staging, func() (map[string]bool, error) {
		artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.ID, "")
		if err != nil {
			if extraFailure != "" {
				// Let RunFailuresOf keep the unexplained job even when we
				// cannot find out whether it uploaded a diagnostic.
				return nil, nil
			}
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
			file, err := r.readBEPFailure(ctx, owner, name, run, ciHead, byName[artifact])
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
	if err != nil || extraFailure == "" || len(failures.Jobs) != 1 {
		return failures, err
	}
	artifact, ok := byName[runner.BazelBEPArtifact]
	if !ok {
		return failures, ctx.Err()
	}
	file, err := r.readBEPFailure(ctx, owner, name, run, ciHead, artifact)
	if err != nil {
		// This job already has an unknown cause. Losing an optional diagnostic
		// must not prevent recording it. Respect cancellation of the caller.
		return failures, ctx.Err()
	}
	if file != nil && file.TargetsOnly && !file.Complete {
		// Even zero out-of-memory kills cannot explain another failed step.
		file.Infrastructure = strings.TrimSpace(file.Infrastructure + " " + extraFailure)
		failures.Jobs[0].Evidence.File = file
	}
	return failures, nil
}

// RunFailuresOf keeps one-job failures as work failures, not as a roll-up.
func RunFailuresOf(jobs []delivery.FetchedJob, staging bool, uploaded func() (map[string]bool, error), read func(artifact string) (mergebot.FailedTargetEvidence, error)) (mergebot.RunFailures, error) {
	var failed []delivery.FetchedJob
	cancelled := 0
	_, ciIndex := runJobLayout(jobs, staging)
	oneJob := ciIndex >= 0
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

func failureAfterBuild(job delivery.FetchedJob) string {
	if job.Status != "completed" || !failedExactly(job.Conclusion) {
		return ""
	}
	var buildFailed bool
	var reason string
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return ""
		}
		switch cievidence.Conclusion(*step.Conclusion).Class() {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			continue
		}
		if !failedExactly(step.Conclusion) {
			return ""
		}
		switch {
		case !buildFailed && step.Name == runner.BazelBuildStep:
			buildFailed = true
		case !buildFailed || step.Name == runner.BazelBuildStep:
			return ""
		case step.Name == "Check for runner out-of-memory kills":
			reason = "The runner memory check failed."
		case reason == "":
			reason = "Another step failed after the build."
		}
	}
	return reason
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

// Changes is the change of pull request number of repo at head: each file GitHub lists for it
// (delivery.ListPullRequestFiles) where the pull request is still at head, by GitHub's status of
// it: a removed file's path in Removed; an added or copied file's path in Files and Added; a
// renamed file's new path in Files and Added, and its previous path in Removed; and every other
// file's path in Files. Truncated is set when the listing is shorter than GitHub's count, when a
// page of it passes the bound a page is read within even 10 to a page
// (*githubapp.PullRequestFilesPageTooLargeError), which the same head meets again, or when the
// head or count differs before and after the file read. A moved head names no historical change,
// and its files must not identify a cause.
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

// Commit reads the root tree, the parents, the committer date and the message of the commit sha.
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
	return mergebot.Commit{Tree: commit.Tree, Parents: commit.Parents, CommittedAt: commit.CommittedAt, Message: commit.Message}, err
}

// BranchHead reads the commit branch of repo points at now.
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

// WorkflowsTree reads the tree object id of .github/workflows at the commit sha, with one subtree
// read; a commit without the directory answers "". Two commits hold the same workflow files where
// their ids are equal.
func (r Reads) WorkflowsTree(ctx context.Context, repo, sha string) (string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	dir, err := r.client.Dir(ctx, token, owner, name, sha, ".github/workflows", func(string, notes.Kind) bool { return false })
	return dir.SHA, err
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

func (r Reads) mergeBotCheckRuns(ctx context.Context, repo, head string) (int64, []githubapp.CheckRun, error) {
	app, err := r.checkApp()
	if err != nil {
		return 0, nil, err
	}
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return 0, nil, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return 0, nil, err
	}
	runs, err := r.client.CheckRunsAt(ctx, token, owner, name, head, checknames.MergeBotCheck)
	return app, runs, err
}

// MergeBotCheck reads the conclusion of the latest merge-bot check posted by the writer App.
func (r Reads) MergeBotCheck(ctx context.Context, repo, head string) (string, error) {
	app, runs, err := r.mergeBotCheckRuns(ctx, repo, head)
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

// CheckRunForPost finds the writer App's completed check for this exact post.
func (r Reads) CheckRunForPost(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	app, runs, err := r.mergeBotCheckRuns(ctx, repo, post.HeadSHA)
	if err != nil {
		return 0, err
	}
	var id int64
	for _, run := range runs {
		if run.AppID == app && run.HeadSHA == post.HeadSHA && run.Name == post.Name &&
			run.ExternalID == post.ExternalID && run.Status == "completed" && run.Conclusion == post.Conclusion {
			id = max(id, run.ID)
		}
	}
	return id, nil
}

// EventRuns lists ci.yaml's runs of event at the exact commit on branch ref that the App making the
// bot's writes started (writerSlug), each as its first attempt: a staging push's run
// (mergebot.StagingRunEvent). A run another account's push started at the same commit is none of
// the bot's, whatever its branch. It reads no attempt of a run on another branch, so another
// staging's rerun at the same commit cannot fail it.
func (r Reads) EventRuns(ctx context.Context, repo, sha, event, ref string) ([]mergebot.StagingRun, error) {
	return r.eventRuns(ctx, repo, sha, event, func(run delivery.FetchedRun) bool {
		return run.HeadBranch != nil && *run.HeadBranch == ref
	})
}

// EventRun is the bot's run of event at the exact commit whose id is run, as its first attempt. It
// reads no other run's attempts, so another run of the bot at the same commit, such as one a
// retried staging's older ref started, cannot fail it.
func (r Reads) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	if run == 0 {
		return nil, nil
	}
	return r.eventRuns(ctx, repo, sha, event, func(listed delivery.FetchedRun) bool {
		return listed.RunID == run
	})
}

func (r Reads) eventRuns(ctx context.Context, repo, sha, event string, keep func(delivery.FetchedRun) bool) ([]mergebot.StagingRun, error) {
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
		if !keep(run) || run.HeadSHA != sha || run.Event == nil || *run.Event != event || !strings.EqualFold(run.Actor, slug+"[bot]") {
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
