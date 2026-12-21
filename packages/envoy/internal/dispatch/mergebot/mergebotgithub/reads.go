// Package mergebotgithub implements the merge bot's outcome, staging and landing GitHub
// interfaces through Dispatch's GitHub App and delivery's readers.
package mergebotgithub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// FailedTargetsLimit bounds one failed-target file and its artifact's zip (delivery.ReadArtifactFile):
// a target's inputs are about 2 MB at the whole tree of cybermonklabs/legion (mergebot's
// FailedTargetsFile), so a file holds a dozen such targets within it, and one past it names no
// cause.
const FailedTargetsLimit = 32 << 20

// Reads supplies the bot's narrow GitHub read interfaces on the same App client and caches.
type Reads struct {
	client *githubapp.Client
	// writer is the App whose token makes the bot's pushes and check runs, so GitHub names it as
	// their actor (WithWriterApp); nil is the client's own App.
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

// New is the reads on client, waiting between a page's tries on the real clock.
func New(client *githubapp.Client) Reads {
	return Reads{client: client, clock: clock.Real(), attempts: &completedAttempts{runs: map[attemptKey]completedAttempt{}}}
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

// writerSlug is the slug of the App the bot's writes are made as: the one WithWriterApp named,
// else the client's own, which an App without a slug does not identify.
func (r Reads) writerSlug(ctx context.Context) (string, error) {
	if r.writer != nil {
		return r.writer.slug, nil
	}
	_, slug, err := r.client.AppIdentity(ctx)
	return slug, err
}

// listAttemptJobs is shared by both evidence views. Only staging asks whether
// a cancelled job stopped at its own timeout; queue attribution is unchanged.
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

// jobTimeoutMessage requires GitHub's complete timeout message and an elapsed
// job duration that reached its stated limit, not a warning that quotes a phrase.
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

// ReviewDecision checks the refused pull request at its tested head. A decision at a later
// head, a partial response, or an unread decision proves no review refusal.
func (r Reads) ReviewDecision(ctx context.Context, repo string, number int, head string) (string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	const query = `query($owner:String!,$name:String!,$number:Int!){
		repository(owner:$owner,name:$name){pullRequest(number:$number){headRefOid reviewDecision}}
	}`
	body, status, headers, err := r.client.GraphQL(ctx, token, query, map[string]any{"owner": owner, "name": name, "number": number})
	if err == nil {
		err = githubapp.CheckResponse(status, headers, body)
	}
	if err != nil {
		return "", err
	}
	var response struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					Head     string          `json:"headRefOid"`
					Decision json.RawMessage `json:"reviewDecision"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return "", err
	}
	if len(response.Errors) != 0 {
		return "", errors.New("GitHub returned errors reading the review decision")
	}
	pr := response.Data.Repository.PullRequest
	if pr.Head != head || pr.Head == "" {
		return "", fmt.Errorf("the review decision's head %q does not match the refused head %q", pr.Head, head)
	}
	if len(pr.Decision) == 0 {
		return "", errors.New("GitHub omitted the review decision")
	}
	var decision string
	if err := json.Unmarshal(pr.Decision, &decision); err != nil {
		return "", fmt.Errorf("read GitHub review decision: %w", err)
	}
	return decision, nil
}

// FailedTargets is what the jobs of run's attempt say of its failure (mergebot.RunFailures): the
// failed-target file of each failed job, in the jobs' order, and whether a job was cancelled beside
// them. A producer must upload each file as the artifact named
// mergebot.FailedTargetsArtifactPrefix plus the job's check run id. The attempt's
// jobs list supplies that id in check_run_url (delivery.FetchedJob.CheckRunID).
// The test legs of ci.yaml upload it on a merge group and on the bot's staging run, after a
// failed verdict (.github/scripts/ci-leg.sh failed-targets); a run of any other CI has none, and
// missing files leave causes unknown. Each conclusion is read by its class in the one table of
// conclusion classes (cievidence.Conclusion.Class). Only a pass or no result (success,
// neutral and skipped) counts as passed: they carry no failed work to explain. Other
// conclusions, including missing or unrecognized values, retain an unexplained entry.
// ci-ok's fail is aggregation only where it ran to a failure (ranToAFailure), since it runs
// no configuration groups of its own.
//
// A file may cover only the configuration-group step (mergebot.FailedTargetsStep),
// not other work in the job. It explains the job only when explains says the job
// failed there alone. Every other failed job is a nil entry, so mergebot.FindCause
// keeps its cause unknown and the group splits. This includes jobs that failed in
// other or several steps, had cancelled, timed-out or incomplete steps, had no
// listed steps, or uploaded no file. A job cancelled while another failed (fail-fast) never ran its tests:
// it is no entry, and it sets Cancelled, which forbids the group to land. Where no job failed, each
// cancelled job is a nil entry, an unexplained failure, and Cancelled is set too (the rule is
// beside mergebot.FailedTargetsStep). An artifact of another attempt's job is no entry.
// A listed artifact that cannot be read whole is a read error, not a final unexplained
// job: the bot retries it within its recovery reach.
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
			byName[artifact.Name] = artifact
			names[artifact.Name] = true
		}
		return names, nil
	}, func(artifact string) ([]byte, error) {
		return delivery.ReadArtifactFile(ctx, r.clock, r.client, owner, name, byName[artifact], mergebot.FailedTargetsName, FailedTargetsLimit)
	})
}

// RunFailuresOf is FailedTargets' rule over one attempt's jobs, shared with ci-ok's check of its
// own run (merge-bot-check untouched). uploaded is called at most once, and only when a job
// failed; read only for a job that its failed-target file explains.
// For staging the caller's scratch slice is compacted to exclude the advisory selection relay.
func RunFailuresOf(jobs []delivery.FetchedJob, staging bool, uploaded func() (map[string]bool, error), read func(artifact string) ([]byte, error)) (mergebot.RunFailures, error) {
	if staging {
		jobs = slices.DeleteFunc(jobs, func(job delivery.FetchedJob) bool {
			return job.Name == mergebot.SelectionReportJob
		})
	}
	var failed []delivery.FetchedJob
	cancelled := 0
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
				// Staging keeps setup-only failures and non-failure fail-class
				// conclusions as their own evidence, not aggregate failures.
				if job.Name == verdictName && ranToAFailure(job) &&
					(!staging || (failedExactly(job.Conclusion) && !failedInSetup(job))) {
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
		entry.SetupOnly = job.CheckRunID != 0 && !names[artifact] && failedInSetup(job)
		if job.CheckRunID == 0 || !names[artifact] || !explains(job) {
			continue
		}
		data, err := read(artifact)
		if err != nil {
			return failures, err
		}
		entry.TargetsFile = data
	}
	return failures, nil
}

// failedInSetup is whether job failed in setup: GitHub completed it with the conclusion failure,
// every step it lists completed with a pass, no result or the conclusion failure, and the first
// failed step, in the listing's step order, is a setup step (mergebot.StagingSetupStep).
//   - When the setup step failed before any of the job's work ran, the steps after it ran only
//     because their `if:` runs after a failure, as a leg's verdict and its events check do on a
//     leg that ran no test, so their failures are not read: running again after a setup that
//     passes runs them again.
//   - When work ran first, as a Bazel leg's test step does, which records the tests' status and
//     passes, the setup step after it (an evidence upload, a Post step, Complete job) is the
//     failure only if no step after it failed: a failed Judge this leg is the leg's own result.
//
// A cancelled, timed-out or unfinished step refuses.
func failedInSetup(job delivery.FetchedJob) bool {
	if job.Status != "completed" || !failedExactly(job.Conclusion) {
		return false
	}
	first, workRan, laterFailed := "", false, false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch class := cievidence.Conclusion(*step.Conclusion).Class(); class {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			if first == "" && class == cievidence.ClassPass && !mergebot.StagingSetupStep(step.Name) {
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
	return first != "" && mergebot.StagingSetupStep(first) && !(workRan && laterFailed)
}

// explains is whether job's failed-target file explains its failure: GitHub completed the job
// with the conclusion failure, every step it lists completed, none was cancelled or left
// unfinished, and exactly one failed, the step that runs the job's configuration groups, with
// the conclusion failure. A job GitHub lists no step of, or a step with no conclusion, is not
// explained, and neither is one whose own conclusion or a failed step's is another of the fail
// class (failedExactly).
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
			if step.Name != mergebot.FailedTargetsStep || groupsFailed || !failedExactly(step.Conclusion) {
				return false
			}
			groupsFailed = true
		}
	}
	return groupsFailed
}

// failedExactly is whether GitHub gave the conclusion failure, the one word of the fail class
// that a failed-target file can explain. A conclusion of the fail class that is not failure, one
// GitHub does not document or a timed_out step among them, is ambiguous evidence of what failed:
// a timed-out groups step can leave a partial file. Such a job stays unexplained, so its cause
// stays unknown.
func failedExactly(conclusion *string) bool {
	return conclusion != nil && cievidence.Conclusion(*conclusion) == cievidence.ConclusionFailure
}

// ranToAFailure is whether GitHub completed job and lists its steps, each completed with a
// conclusion that is neither cancelled nor unfinished, and one or more of them failed: the job
// ran its work and that work failed, as ci-ok's check of every job fails when another job did.
// A job that never ran its steps (action_required, startup_failure and stale list none) or was
// stopped inside one did not.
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

// botRepo names repo's owner and name, and marks ctx with the bot's GitHub caller.
func botRepo(ctx context.Context, repo string) (context.Context, string, string, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return ctx, "", "", err
	}
	return githubrate.WithCaller(ctx, mergebot.GitHubCaller), owner, name, nil
}

// Commit reads the root tree, the parents and the committer date of the commit sha.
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

// checkApp is the App that posts the bot's merge-bot check (WithWriterApp, else the reads' own
// App): GitHub takes the check from that App alone. Reads of an App whose id is unknown cannot tell
// its runs from another's, so they answer an error.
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

// MergeBotCheck reads the merge-bot check runs at head and answers the conclusion of the latest one
// the App that posts the bot's check posted (checkApp), "" where it posted none.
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
	runs, err := r.client.CheckRunsAt(ctx, token, owner, name, head, mergewindow.BotCheckRunName)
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

// EventRuns lists ci.yaml's runs of event at the exact commit that the App making the bot's writes
// started (writerSlug), each as its first attempt: a staging's push run (mergebot.StagingRunEvent).
// A run another account's push started at the same commit is none of the bot's, whatever its
// branch. The caller picks the run of its own branch.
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
		// REST names an App's account by its slug with GitHub's "[bot]" suffix.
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
