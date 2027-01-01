package mergebotgithub

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Reruns runs the failed jobs of a GitHub Actions run once more at the same commit, the second run
// of a GitHub-tested group's failed checks (mergebot.StagingReruns). It reads a run with reads, on
// Dispatch's App, and asks GitHub for the rerun with writes' grant of the write profile that
// profile names for the repository (GITHUB_MERGE_BOT_STAGE or GITHUB_MERGE_BOT_LAND), under the
// names writes' profiles give the repository (brokertokens.MergeBotProfiles). Both profiles hold
// Actions write, which GitHub's rerun needs.
type Reruns struct {
	reads   Reads
	writes  LandWrites
	profile func(repo string) string
}

var _ mergebot.StagingReruns = Reruns{}

// NewReruns is the reruns of reads and writes. profile names the write profile of repo's mode, and
// "" for a mode that writes nothing, in which a rerun is refused and sends nothing.
func NewReruns(reads Reads, writes LandWrites, profile func(repo string) string) Reruns {
	return Reruns{reads: reads, writes: writes, profile: profile}
}

// ActionsRun reads run of repo at its plain URL (GET /repos/{owner}/{repo}/actions/runs/{run_id}),
// which GitHub answers at the run's newest attempt: the attempt, 1 where GitHub names none, its
// commit, whether it completed, its conclusion, and, where it completed, GitHub's last change of
// the run (delivery.FetchedRun.CompletedAt, the end stagingRunOf reads too).
func (r Reruns) ActionsRun(ctx context.Context, repo string, run int64) (mergebot.GroupRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.GroupRun{}, err
	}
	fetched, err := delivery.FetchWorkflowRun(ctx, r.reads.clock, r.reads.client, owner, name, run)
	if err != nil {
		return mergebot.GroupRun{}, err
	}
	out := mergebot.GroupRun{ID: fetched.RunID, Attempt: 1, HeadSHA: fetched.HeadSHA, Completed: fetched.Status == "completed"}
	if fetched.RunAttempt != nil {
		out.Attempt = max(*fetched.RunAttempt, 1)
	}
	if fetched.Conclusion != nil {
		out.Conclusion = *fetched.Conclusion
	}
	if fetched.CompletedAt != nil {
		out.CompletedAt = *fetched.CompletedAt
	}
	return out, nil
}

// RerunFailedJobs asks GitHub to run the failed jobs of run of repo once more
// (POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs) with a grant of the write
// profile of repo's mode. GitHub's 201 alone is success; any other status is an error that names
// it, with no part of the grant in its text.
func (r Reruns) RerunFailedJobs(ctx context.Context, repo string, run int64) error {
	var profile string
	if r.profile != nil {
		profile = r.profile(repo)
	}
	if profile == "" {
		return fmt.Errorf("the merge bot of %s writes nothing in its mode, so it reruns no failed job of run %d", repo, run)
	}
	call, err := r.writes.write(ctx, repo, r.writes.profiles.Of(repo, profile))
	if err != nil {
		return err
	}
	return call.failure(r.writes.client.RerunFailedJobs(call.ctx, call.grant.Placeholder, call.owner, call.name, run))
}
